// Package audit records who changed what through the admin API and the
// console, and who signed in. Entries are written off the request path.
package audit

import (
	"context"
	"encoding/json"
	"log/slog"
	"regexp"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Entry is one audited action.
type Entry struct {
	ID     int64           `json:"id"`
	At     time.Time       `json:"at"`
	Actor  string          `json:"actor"`
	Via    string          `json:"via"`
	Role   string          `json:"role"`
	Action string          `json:"action"`
	Target string          `json:"target"`
	Status int             `json:"status"`
	IP     string          `json:"ip"`
	Detail json.RawMessage `json:"detail,omitempty"`
}

// Log writes entries to Postgres (and always to the process log).
type Log struct {
	DB  *pgxpool.Pool // nil: process log only
	Log *slog.Logger
	ch  chan Entry
}

// Start runs the writer until ctx ends.
func (l *Log) Start(ctx context.Context) {
	l.ch = make(chan Entry, 1024)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case e := <-l.ch:
				l.write(e)
			}
		}
	}()
}

func (l *Log) write(e Entry) {
	if l.DB == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var detail any
	if len(e.Detail) > 0 {
		detail = e.Detail
	}
	if _, err := l.DB.Exec(ctx, `INSERT INTO audit_log (at, actor, via, role, action, target, status, ip, detail)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`, e.At, e.Actor, e.Via, e.Role, e.Action, e.Target, e.Status, e.IP, detail); err != nil {
		l.Log.Warn("audit: write failed", "err", err)
	}
}

// Record queues an entry. It never blocks the caller.
func (l *Log) Record(e Entry) {
	if e.At.IsZero() {
		e.At = time.Now()
	}
	l.Log.Info("audit", "actor", e.Actor, "via", e.Via, "role", e.Role, "action", e.Action, "target", e.Target, "status", e.Status)
	if l.ch == nil {
		return
	}
	select {
	case l.ch <- e:
	default:
		l.Log.Warn("audit: queue full, entry kept in the process log only", "action", e.Action)
	}
}

// Query filters the log.
type Query struct {
	Actor  string
	Action string // substring
	Before int64  // id cursor
	Limit  int
}

// List returns entries, newest first.
func (l *Log) List(ctx context.Context, q Query) ([]Entry, error) {
	if q.Limit <= 0 || q.Limit > 500 {
		q.Limit = 100
	}
	sql := `SELECT id, at, actor, via, role, action, target, status, ip, coalesce(detail, 'null'::jsonb) FROM audit_log WHERE true`
	args := []any{}
	add := func(cond string, v any) {
		args = append(args, v)
		sql += " AND " + cond + " $" + strconv.Itoa(len(args))
	}
	if q.Actor != "" {
		add("actor =", q.Actor)
	}
	if q.Action != "" {
		add("action ILIKE '%' || ", q.Action)
		sql += " || '%'"
	}
	if q.Before > 0 {
		add("id <", q.Before)
	}
	args = append(args, q.Limit)
	sql += " ORDER BY id DESC LIMIT $" + strconv.Itoa(len(args))
	rows, err := l.DB.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Entry, error) {
		var e Entry
		var d []byte
		err := r.Scan(&e.ID, &e.At, &e.Actor, &e.Via, &e.Role, &e.Action, &e.Target, &e.Status, &e.IP, &d)
		if string(d) != "null" {
			e.Detail = d
		}
		return e, err
	})
}

var secretField = regexp.MustCompile(`(?i)^(value|values|key|keys|secret|secret_access_key|session_token|access_key_id|token|password|client_secret|headers|authorization|aws)$`)

// Redact returns a JSON body with secret-looking fields replaced, cut to a
// few KB. Non-JSON bodies are dropped.
func Redact(body []byte) json.RawMessage {
	if len(body) == 0 {
		return nil
	}
	var v any
	if json.Unmarshal(body, &v) != nil {
		return nil
	}
	v = redact(v, 0)
	b, err := json.Marshal(v)
	if err != nil || len(b) > 8<<10 {
		return json.RawMessage(`{"note":"body too large to keep"}`)
	}
	return b
}

func redact(v any, depth int) any {
	if depth > 8 {
		return "..."
	}
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			if secretField.MatchString(k) {
				switch val.(type) {
				case nil, bool:
				default:
					x[k] = "[redacted]"
				}
				continue
			}
			x[k] = redact(val, depth+1)
		}
		return x
	case []any:
		for i := range x {
			x[i] = redact(x[i], depth+1)
		}
		return x
	}
	return v
}
