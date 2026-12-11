package auth_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/drk1rd/roundhouse/internal/auth"
	"github.com/drk1rd/roundhouse/internal/config"
	"github.com/drk1rd/roundhouse/internal/store/storetest"
)

func ptr[T any](v T) *T { return &v }

func authWith(s *auth.Store, key string) *auth.Key {
	r, _ := http.NewRequest("GET", "/", nil)
	r.Header.Set("Authorization", "Bearer "+key)
	k, _ := s.Authenticate(r)
	return k
}

func TestDBKeysLifecycle(t *testing.T) {
	db := storetest.DB(t)
	ctx := context.Background()
	_, cfgHash, _ := auth.Generate()
	store := auth.NewStore([]config.VirtualKey{{Name: "from-config", KeySHA256: cfgHash}},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	dk := &auth.DBKeys{DB: db, Store: store}

	secret, k, err := dk.Create(ctx, auth.KeySpec{
		Name: ptr("billing"), Models: ptr([]string{"smart"}), RPM: ptr(60),
		DailyBudgetUSD: ptr(5.0), Tags: ptr(map[string]string{"team": "payments"}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if k.Limits.RPM != 60 || k.Limits.DailyBudgetUSD != 5 || k.Limits.BudgetMode != "hard" || k.Prefix == "" {
		t.Fatalf("created = %+v", k)
	}
	if got := authWith(store, secret); got == nil || got.Name != "billing" || got.Tags["team"] != "payments" {
		t.Fatal("new key does not authenticate")
	}

	// Names are unique, including against config keys.
	if _, _, err := dk.Create(ctx, auth.KeySpec{Name: ptr("billing")}); !errors.Is(err, auth.ErrNameTaken) {
		t.Fatalf("duplicate name: %v", err)
	}
	if _, _, err := dk.Create(ctx, auth.KeySpec{Name: ptr("from-config")}); !errors.Is(err, auth.ErrNameTaken) {
		t.Fatalf("config name: %v", err)
	}
	if _, err := dk.Update(ctx, "from-config", auth.KeySpec{RPM: ptr(1)}); !errors.Is(err, auth.ErrConfigKey) {
		t.Fatalf("config key update: %v", err)
	}
	if _, _, err := dk.Create(ctx, auth.KeySpec{Name: ptr("bad name")}); !errors.Is(err, auth.ErrBadRequest) {
		t.Fatalf("bad name: %v", err)
	}

	// Update applies immediately.
	if _, err := dk.Update(ctx, "billing", auth.KeySpec{TPM: ptr(1000), DailyBudgetUSD: ptr(0.0)}); err != nil {
		t.Fatal(err)
	}
	got := authWith(store, secret)
	if got.Limits.TPM != 1000 || got.Limits.RPM != 60 || got.Limits.DailyBudgetUSD != 0 {
		t.Fatalf("after update: %+v", got.Limits)
	}

	// Rotation with a grace period: both secrets work, then only the new.
	newSecret, _, err := dk.Rotate(ctx, "billing", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if authWith(store, secret) == nil || authWith(store, newSecret) == nil {
		t.Fatal("both secrets should work during the grace period")
	}
	third, _, err := dk.Rotate(ctx, "billing", 0)
	if err != nil {
		t.Fatal(err)
	}
	if authWith(store, newSecret) != nil || authWith(store, secret) != nil || authWith(store, third) == nil {
		t.Fatal("rotation without grace must stop old secrets at once")
	}

	// Disabled and revoked keys stop working; the name can be reused.
	if _, err := dk.Update(ctx, "billing", auth.KeySpec{Disabled: ptr(true)}); err != nil {
		t.Fatal(err)
	}
	if authWith(store, third) != nil {
		t.Fatal("disabled key accepted")
	}
	if err := dk.Revoke(ctx, "billing"); err != nil {
		t.Fatal(err)
	}
	if err := dk.Revoke(ctx, "billing"); !errors.Is(err, auth.ErrNotFound) {
		t.Fatalf("double revoke: %v", err)
	}
	if _, _, err := dk.Create(ctx, auth.KeySpec{Name: ptr("billing")}); err != nil {
		t.Fatalf("name reuse after revoke: %v", err)
	}

	// A fresh store picks keys up from the database.
	store2 := auth.NewStore(nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := (&auth.DBKeys{DB: db, Store: store2}).Load(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := store2.Get("billing"); !ok {
		t.Fatal("reload lost the key")
	}
}
