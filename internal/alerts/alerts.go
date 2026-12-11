// Package alerts tells operators when something needs attention: a provider
// key was rejected, a model's circuit opened, a key is near its budget, a
// model's error rate spiked, or usage records can't reach the database.
//
// Events go to webhooks (Slack-format or generic JSON) from a background
// goroutine, so raising one never blocks a request. Each (kind, subject) is
// sent at most once per cooldown.
package alerts

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/drk1rd/roundhouse/internal/secret"
	"github.com/drk1rd/roundhouse/internal/version"
)

// Kind is what happened.
type Kind string

const (
	KeyParked       Kind = "key_parked"       // a provider rejected a key (401/403/402)
	KeyRecovered    Kind = "key_recovered"    // a parked key works again
	CircuitOpen     Kind = "circuit_open"     // a model keeps failing; traffic is skipping it
	CircuitClosed   Kind = "circuit_closed"   // it recovered
	BudgetThreshold Kind = "budget_threshold" // a virtual key crossed a share of its budget
	ErrorSpike      Kind = "error_spike"      // a model's error rate is high
	UsageSpilling   Kind = "usage_spilling"   // the database is unreachable; usage goes to disk
	UsageLost       Kind = "usage_lost"       // usage records could not be stored at all
	SpendSpike      Kind = "spend_spike"      // an application spent far above its usual hourly rate
	BudgetForecast  Kind = "budget_forecast"  // a monthly budget is forecast to be exceeded
	GuardrailFlag   Kind = "guardrail_flag"   // a background (async) guardrail flagged a request
)

// AllKinds lists every kind, for config validation.
var AllKinds = []Kind{KeyParked, KeyRecovered, CircuitOpen, CircuitClosed, BudgetThreshold, ErrorSpike, UsageSpilling, UsageLost, SpendSpike, BudgetForecast, GuardrailFlag}

// Severity orders events.
type Severity string

const (
	Info     Severity = "info"
	Warning  Severity = "warning"
	Critical Severity = "critical"
)

// Event is one alert.
type Event struct {
	Kind     Kind              `json:"kind"`
	Severity Severity          `json:"severity"`
	Subject  string            `json:"subject"` // what it is about, e.g. "openrouter/or-main"
	Title    string            `json:"title"`
	Text     string            `json:"text"`
	Fields   map[string]string `json:"fields,omitempty"`
	Time     time.Time         `json:"time"`
}

// Webhook is one destination.
type Webhook struct {
	URL    secret.Secret // Slack webhook URLs embed a token: keep them out of logs
	Format string        // slack | json
	Kinds  map[Kind]bool // empty = every kind
}

// Notifier delivers events.
type Notifier struct {
	hooks    []Webhook
	cooldown time.Duration
	log      *slog.Logger
	client   *http.Client
	ch       chan Event
	now      func() time.Time

	mu   sync.Mutex
	last map[string]time.Time
	done chan struct{}
}

// New builds a notifier. With no webhooks, events are only logged.
func New(hooks []Webhook, cooldown time.Duration, log *slog.Logger) *Notifier {
	return &Notifier{
		hooks: hooks, cooldown: cooldown, log: log,
		client: &http.Client{Timeout: 10 * time.Second},
		ch:     make(chan Event, 256), now: time.Now,
		last: map[string]time.Time{}, done: make(chan struct{}),
	}
}

// Notify queues an event. It never blocks; if the queue is full the event
// is logged and dropped.
func (n *Notifier) Notify(e Event) {
	if n == nil {
		return
	}
	if e.Time.IsZero() {
		e.Time = n.now()
	}
	n.mu.Lock()
	k := string(e.Kind) + "\x00" + e.Subject
	if t, ok := n.last[k]; ok && n.now().Sub(t) < n.cooldown {
		n.mu.Unlock()
		return
	}
	n.last[k] = n.now()
	n.mu.Unlock()

	level := slog.LevelWarn
	switch e.Severity {
	case Info:
		level = slog.LevelInfo
	case Critical:
		level = slog.LevelError
	}
	n.log.Log(context.Background(), level, "alert", "kind", e.Kind, "subject", e.Subject, "text", e.Text)
	select {
	case n.ch <- e:
	default:
		n.log.Warn("alert queue full; alert not delivered", "kind", e.Kind)
	}
}

// Run delivers events until ctx ends.
func (n *Notifier) Run(ctx context.Context) {
	defer close(n.done)
	for {
		select {
		case <-ctx.Done():
			return
		case e := <-n.ch:
			for _, h := range n.hooks {
				if len(h.Kinds) > 0 && !h.Kinds[e.Kind] {
					continue
				}
				n.deliver(ctx, h, e)
			}
		}
	}
}

func (n *Notifier) deliver(ctx context.Context, h Webhook, e Event) {
	body := payload(h.Format, e)
	for attempt, wait := range []time.Duration{0, time.Second, 5 * time.Second} {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.URL.Reveal(), bytes.NewReader(body))
		if err != nil {
			n.log.Error("alert webhook: bad request", "format", h.Format)
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", "roundhouse/"+version.Version)
		resp, err := n.client.Do(req)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode < 300 {
				return
			}
			if resp.StatusCode < 500 && resp.StatusCode != http.StatusTooManyRequests {
				n.log.Error("alert webhook rejected the alert", "status", resp.StatusCode, "kind", e.Kind)
				return
			}
		}
		// The URL holds a secret, so only the error type is logged.
		n.log.Warn("alert webhook delivery failed; retrying", "attempt", attempt+1, "kind", e.Kind)
	}
}

var label = map[Severity]string{Info: "[RESOLVED]", Warning: "[WARNING]", Critical: "[CRITICAL]"}

func payload(format string, e Event) []byte {
	if format != "slack" {
		b, _ := json.Marshal(struct {
			Event
			Source string `json:"source"`
		}{e, "roundhouse"})
		return b
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "%s *%s*\n%s", label[e.Severity], e.Title, e.Text)
	keys := make([]string, 0, len(e.Fields))
	for k := range e.Fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(&sb, "\n- %s: %s", k, e.Fields[k])
	}
	b, _ := json.Marshal(map[string]string{"text": sb.String()})
	return b
}
