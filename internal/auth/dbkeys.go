package auth

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Errors returned by DBKeys. Messages are safe to show admins.
var (
	ErrNotFound   = errors.New("no such key")
	ErrNameTaken  = errors.New("a key with this name already exists")
	ErrConfigKey  = errors.New("this key is defined in the config file; change it there")
	ErrBadRequest = errors.New("invalid key settings")

	errEndpointMode = fmt.Errorf("%w: endpoint_mode must be off, url_and_key or url_only", ErrBadRequest)
)

// KeySpec is what an admin sets on a key. Nil fields are left unchanged by
// Update.
type KeySpec struct {
	Name             *string            `json:"name"`
	Models           *[]string          `json:"models"`
	Tags             *map[string]string `json:"tags"`
	RPM              *int               `json:"rpm"`
	TPM              *int               `json:"tpm"`
	DailyBudgetUSD   *float64           `json:"daily_budget_usd"`
	MonthlyBudgetUSD *float64           `json:"monthly_budget_usd"`
	BudgetMode       *string            `json:"budget_mode"`
	ExpiresAt        *time.Time         `json:"expires_at"`
	Disabled         *bool              `json:"disabled"`
	AllowOverrides   *bool              `json:"allow_overrides"`
	MCPTools         *[]string          `json:"mcp_tools"`
	Group            *string            `json:"group"` // "" removes it
	Tier             *string            `json:"tier"`  // "" removes it
}

func (s *KeySpec) validate(creating bool) error {
	bad := func(msg string) error { return fmt.Errorf("%w: %s", ErrBadRequest, msg) }
	if creating && (s.Name == nil || *s.Name == "") {
		return bad("name is required")
	}
	if s.Name != nil {
		n := *s.Name
		if n == "" || len(n) > 100 || strings.ContainsAny(n, "/?#% \t\n") {
			return bad("name must be 1-100 characters with no spaces, '/', '?', '#' or '%'")
		}
	}
	for _, v := range []*int{s.RPM, s.TPM} {
		if v != nil && (*v < 0 || *v > 100_000_000) {
			return bad("rpm and tpm must be between 0 and 100000000")
		}
	}
	for _, v := range []*float64{s.DailyBudgetUSD, s.MonthlyBudgetUSD} {
		if v != nil && (*v < 0 || *v > 1e9) {
			return bad("budgets must be between 0 and 1000000000")
		}
	}
	if s.BudgetMode != nil && *s.BudgetMode != BudgetHard && *s.BudgetMode != BudgetSoft {
		return bad("budget_mode must be hard or soft")
	}
	if s.Models != nil {
		for _, m := range *s.Models {
			if m == "" {
				return bad("models must not contain empty strings")
			}
		}
	}
	if s.MCPTools != nil {
		for _, m := range *s.MCPTools {
			if m == "" {
				return bad("mcp_tools must not contain empty strings")
			}
		}
	}
	if s.Tags != nil && len(*s.Tags) > 50 {
		return bad("at most 50 tags")
	}
	return nil
}

// DBKeys manages keys in the virtual_keys table and keeps the Store's
// snapshot in step with it.
type DBKeys struct {
	DB    *pgxpool.Pool
	Store *Store
	// Changed, if set, is called after a key is created, updated, rotated
	// or revoked (e.g. to tell other nodes to reload now).
	Changed func()
}

func (d *DBKeys) loadAndNotify(ctx context.Context) error {
	err := d.Load(ctx)
	if d.Changed != nil {
		d.Changed()
	}
	return err
}

const keyCols = `id::text, name, key_hash, key_prefix, prev_key_hash, prev_valid_until, models, tags,
	rpm, tpm, coalesce(daily_budget_usd, 0)::float8, coalesce(monthly_budget_usd, 0)::float8,
	budget_mode, expires_at, disabled, created_at, updated_at, allow_overrides,
	endpoint_hash, coalesce(endpoint_hint, ''), endpoint_mode, mcp_tools, coalesce(group_name, ''), coalesce(tier, '')`

func scanKey(row pgx.CollectableRow) (*Key, error) {
	k := &Key{Source: SourceDB}
	var hash, prev, ep []byte
	var prevUntil *time.Time
	err := row.Scan(&k.ID, &k.Name, &hash, &k.Prefix, &prev, &prevUntil, &k.Models, &k.Tags,
		&k.Limits.RPM, &k.Limits.TPM, &k.Limits.DailyBudgetUSD, &k.Limits.MonthlyBudgetUSD,
		&k.Limits.BudgetMode, &k.ExpiresAt, &k.Disabled, &k.CreatedAt, &k.UpdatedAt, &k.AllowOverrides,
		&ep, &k.EndpointHint, &k.EndpointMode, &k.MCPTools, &k.Group, &k.Tier)
	if err != nil {
		return nil, err
	}
	if len(ep) == 32 {
		copy(k.endpoint[:], ep)
	} else {
		k.EndpointMode, k.EndpointHint = EndpointOff, ""
	}
	var c credential
	copy(c.hash[:], hash)
	k.creds = append(k.creds, c)
	if len(prev) == 32 && prevUntil != nil {
		var p credential
		copy(p.hash[:], prev)
		p.until = prevUntil
		k.creds = append(k.creds, p)
	}
	return k, nil
}

// Load reads every live key into the Store.
func (d *DBKeys) Load(ctx context.Context) error {
	rows, err := d.DB.Query(ctx, "SELECT "+keyCols+" FROM virtual_keys WHERE revoked_at IS NULL")
	if err != nil {
		return err
	}
	keys, err := pgx.CollectRows(rows, scanKey)
	if err != nil {
		return err
	}
	d.Store.SetDBKeys(keys)
	return nil
}

// Run reloads keys every interval, so changes made by another node (or
// directly in the database) take effect.
func (d *DBKeys) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := d.Load(ctx); err != nil && ctx.Err() == nil {
				d.Store.log.Warn("reloading virtual keys failed; keeping the current set", "err", err)
			}
		}
	}
}

// Create makes a key and returns its secret, which is never stored.
func (d *DBKeys) Create(ctx context.Context, spec KeySpec) (string, *Key, error) {
	if err := spec.validate(true); err != nil {
		return "", nil, err
	}
	if d.Store.IsConfigKey(*spec.Name) {
		return "", nil, ErrNameTaken
	}
	secret, hash := newSecret()
	mode := BudgetHard
	if spec.BudgetMode != nil {
		mode = *spec.BudgetMode
	}
	models := []string{}
	if spec.Models != nil {
		models = *spec.Models
	}
	tags := map[string]string{}
	if spec.Tags != nil {
		tags = *spec.Tags
	}
	mcpTools := []string{}
	if spec.MCPTools != nil {
		mcpTools = *spec.MCPTools
	}
	rows, err := d.DB.Query(ctx, `INSERT INTO virtual_keys
		(name, key_hash, key_prefix, models, tags, rpm, tpm, daily_budget_usd, monthly_budget_usd,
		 budget_mode, expires_at, disabled, allow_overrides, mcp_tools, group_name, tier)
		VALUES ($1, $2, $3, $4, $5, $6, $7, nullif($8::numeric, 0), nullif($9::numeric, 0), $10, $11, $12, $13, $14, $15, $16)
		RETURNING `+keyCols,
		*spec.Name, hash[:], DisplayPrefix(secret), models, tags, deref(spec.RPM), deref(spec.TPM),
		deref(spec.DailyBudgetUSD), deref(spec.MonthlyBudgetUSD), mode, spec.ExpiresAt, deref(spec.Disabled), deref(spec.AllowOverrides), mcpTools, nilIfEmpty(derefS(spec.Group)), nilIfEmpty(derefS(spec.Tier)))
	if err != nil {
		return "", nil, err
	}
	k, err := pgx.CollectExactlyOneRow(rows, scanKey)
	if err != nil {
		return "", nil, mapErr(err)
	}
	return secret, k, d.loadAndNotify(ctx)
}

// Update changes the fields set in spec.
func (d *DBKeys) Update(ctx context.Context, name string, spec KeySpec) (*Key, error) {
	if err := spec.validate(false); err != nil {
		return nil, err
	}
	if d.Store.IsConfigKey(name) {
		return nil, ErrConfigKey
	}
	if spec.Name != nil && *spec.Name != name && d.Store.IsConfigKey(*spec.Name) {
		return nil, ErrNameTaken
	}
	var sets []string
	var args []any
	set := func(col string, v any) {
		args = append(args, v)
		sets = append(sets, fmt.Sprintf("%s = $%d", col, len(args)))
	}
	if spec.Name != nil {
		set("name", *spec.Name)
	}
	if spec.Models != nil {
		set("models", *spec.Models)
	}
	if spec.Tags != nil {
		set("tags", *spec.Tags)
	}
	if spec.RPM != nil {
		set("rpm", *spec.RPM)
	}
	if spec.TPM != nil {
		set("tpm", *spec.TPM)
	}
	if spec.DailyBudgetUSD != nil {
		set("daily_budget_usd", nilIfZero(*spec.DailyBudgetUSD))
	}
	if spec.MonthlyBudgetUSD != nil {
		set("monthly_budget_usd", nilIfZero(*spec.MonthlyBudgetUSD))
	}
	if spec.BudgetMode != nil {
		set("budget_mode", *spec.BudgetMode)
	}
	if spec.ExpiresAt != nil {
		set("expires_at", spec.ExpiresAt)
	}
	if spec.Disabled != nil {
		set("disabled", *spec.Disabled)
	}
	if spec.MCPTools != nil {
		set("mcp_tools", *spec.MCPTools)
	}
	if spec.Group != nil {
		set("group_name", nilIfEmpty(*spec.Group))
	}
	if spec.Tier != nil {
		set("tier", nilIfEmpty(*spec.Tier))
	}
	if spec.AllowOverrides != nil {
		set("allow_overrides", *spec.AllowOverrides)
	}
	if len(sets) == 0 {
		return nil, fmt.Errorf("%w: nothing to change", ErrBadRequest)
	}
	args = append(args, name)
	rows, err := d.DB.Query(ctx, fmt.Sprintf(`UPDATE virtual_keys SET %s, updated_at = now()
		WHERE name = $%d AND revoked_at IS NULL RETURNING %s`, strings.Join(sets, ", "), len(args), keyCols), args...)
	if err != nil {
		return nil, err
	}
	k, err := pgx.CollectExactlyOneRow(rows, scanKey)
	if err != nil {
		return nil, mapErr(err)
	}
	return k, d.loadAndNotify(ctx)
}

// Rotate replaces a key's secret. The old secret keeps working for grace
// (0 = stops at once), so clients can switch without downtime.
func (d *DBKeys) Rotate(ctx context.Context, name string, grace time.Duration) (string, *Key, error) {
	if d.Store.IsConfigKey(name) {
		return "", nil, ErrConfigKey
	}
	secret, hash := newSecret()
	var until *time.Time
	if grace > 0 {
		t := time.Now().Add(grace)
		until = &t
	}
	rows, err := d.DB.Query(ctx, `UPDATE virtual_keys SET
		prev_key_hash = CASE WHEN $3::timestamptz IS NULL THEN NULL ELSE key_hash END,
		prev_valid_until = $3, key_hash = $2, key_prefix = $4, updated_at = now()
		WHERE name = $1 AND revoked_at IS NULL RETURNING `+keyCols,
		name, hash[:], until, DisplayPrefix(secret))
	if err != nil {
		return "", nil, err
	}
	k, err := pgx.CollectExactlyOneRow(rows, scanKey)
	if err != nil {
		return "", nil, mapErr(err)
	}
	return secret, k, d.loadAndNotify(ctx)
}

// Revoke stops a key for good. The row is kept so usage history still
// makes sense, and the name can be reused.
func (d *DBKeys) Revoke(ctx context.Context, name string) error {
	if d.Store.IsConfigKey(name) {
		return ErrConfigKey
	}
	tag, err := d.DB.Exec(ctx, `UPDATE virtual_keys SET revoked_at = now(), disabled = true,
		prev_key_hash = NULL, prev_valid_until = NULL, updated_at = now(),
		endpoint_hash = NULL, endpoint_hint = NULL, endpoint_mode = 'off'
		WHERE name = $1 AND revoked_at IS NULL`, name)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return d.loadAndNotify(ctx)
}

// SetEndpoint sets how an application's private URL may be used. A new
// token is made when regenerate is set or the application has none; it is
// returned once (only its hash is stored). Mode off removes the URL.
func (d *DBKeys) SetEndpoint(ctx context.Context, name, mode string, regenerate bool) (string, *Key, error) {
	if d.Store.IsConfigKey(name) {
		return "", nil, ErrConfigKey
	}
	var token string
	var rows pgx.Rows
	var err error
	switch mode {
	case EndpointOff:
		rows, err = d.DB.Query(ctx, `UPDATE virtual_keys SET endpoint_hash = NULL, endpoint_hint = NULL,
			endpoint_mode = 'off', updated_at = now() WHERE name = $1 AND revoked_at IS NULL RETURNING `+keyCols, name)
	case EndpointURLAndKey, EndpointURLOnly:
		cur, ok := d.Store.Get(name)
		if !ok {
			return "", nil, ErrNotFound
		}
		if regenerate || cur.EndpointMode == EndpointOff {
			var h [32]byte
			if token, h, err = GenerateEndpoint(); err != nil {
				return "", nil, err
			}
			rows, err = d.DB.Query(ctx, `UPDATE virtual_keys SET endpoint_hash = $2, endpoint_hint = $3,
				endpoint_mode = $4, updated_at = now() WHERE name = $1 AND revoked_at IS NULL RETURNING `+keyCols,
				name, h[:], EndpointHintOf(token), mode)
		} else {
			rows, err = d.DB.Query(ctx, `UPDATE virtual_keys SET endpoint_mode = $2, updated_at = now()
				WHERE name = $1 AND revoked_at IS NULL RETURNING `+keyCols, name, mode)
		}
	default:
		return "", nil, errEndpointMode
	}
	if err != nil {
		return "", nil, err
	}
	k, err := pgx.CollectExactlyOneRow(rows, scanKey)
	if err != nil {
		return "", nil, mapErr(err)
	}
	return token, k, d.loadAndNotify(ctx)
}

func newSecret() (string, [32]byte) {
	secret, _, err := Generate()
	if err != nil {
		panic("auth: crypto/rand failed: " + err.Error())
	}
	return secret, sha256.Sum256([]byte(secret))
}

func mapErr(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "23505" {
		return ErrNameTaken
	}
	if errors.As(err, &pe) && pe.Code == "23503" {
		return fmt.Errorf("%w: no such team, customer or tier", ErrBadRequest)
	}
	return err
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

func nilIfZero(v float64) any {
	if v == 0 {
		return nil
	}
	return v
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func derefS(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
