package alerts

import (
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestCooldownDedupes(t *testing.T) {
	n := New(nil, time.Hour, slog.New(slog.NewTextHandler(io.Discard, nil)))
	now := time.Unix(1_000_000, 0)
	n.now = func() time.Time { return now }
	for range 3 {
		n.Notify(Event{Kind: CircuitOpen, Subject: "p/m"})
	}
	n.Notify(Event{Kind: CircuitOpen, Subject: "p/other"})
	if len(n.ch) != 2 {
		t.Fatalf("queued %d, want 2 (one per subject)", len(n.ch))
	}
	now = now.Add(2 * time.Hour)
	n.Notify(Event{Kind: CircuitOpen, Subject: "p/m"})
	if len(n.ch) != 3 {
		t.Fatal("cooldown should have expired")
	}
	var nilN *Notifier
	nilN.Notify(Event{}) // safe
}

func TestSlackPayload(t *testing.T) {
	b := string(payload("slack", Event{Severity: Critical, Title: "T", Text: "body", Fields: map[string]string{"b": "2", "a": "1"}}))
	if !strings.Contains(b, `:rotating_light: *T*\nbody\n• a: 1\n• b: 2`) {
		t.Fatalf("slack payload = %s", b)
	}
}
