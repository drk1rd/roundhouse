// Package prompts keeps versioned prompt templates. An application sends
//
//	{"prompt": {"id": "support-reply", "variables": {"name": "Ana"}}, "messages": [...]}
//
// and the gateway puts the template's messages (with {{name}} filled in)
// before the request's own, adds the template's model and parameters where
// the request has none, and tags the request prompt=support-reply and
// prompt_version=N. Each prompt has a live version and optionally a canary
// version that gets a share of traffic.
package prompts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// Message is one templated message.
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// Template is one version's content.
type Template struct {
	Messages []Message      `json:"messages"`
	Model    string         `json:"model,omitempty"`  // used when the request names none
	Params   map[string]any `json:"params,omitempty"` // temperature, max_tokens... (request values win)
}

// Version is a stored version.
type Version struct {
	Version   int       `json:"version"`
	Template  Template  `json:"template"`
	Note      string    `json:"note"`
	CreatedBy string    `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
}

// Prompt is a prompt with its versions.
type Prompt struct {
	Name          string    `json:"name"`
	Description   string    `json:"description"`
	LiveVersion   int       `json:"live_version"`
	CanaryVersion int       `json:"canary_version,omitempty"`
	CanaryPercent int       `json:"canary_percent"`
	Versions      []Version `json:"versions"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// Store holds every prompt in memory, loaded from Postgres.
type Store struct {
	DB      *pgxpool.Pool
	Changed func()
	snap    atomic.Pointer[map[string]*Prompt]
}

// Errors.
var (
	ErrNotFound   = errors.New("no such prompt")
	ErrBadRequest = errors.New("invalid prompt")
)

func bad(f string, a ...any) error { return fmt.Errorf("%w: %s", ErrBadRequest, fmt.Sprintf(f, a...)) }

// Load reads every prompt and version.
func (s *Store) Load(ctx context.Context) error {
	if s.DB == nil {
		return nil
	}
	rows, err := s.DB.Query(ctx, `SELECT name, description, coalesce(live_version, 0), coalesce(canary_version, 0), canary_percent, updated_at FROM prompts`)
	if err != nil {
		return err
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (*Prompt, error) {
		p := &Prompt{}
		return p, r.Scan(&p.Name, &p.Description, &p.LiveVersion, &p.CanaryVersion, &p.CanaryPercent, &p.UpdatedAt)
	})
	if err != nil {
		return err
	}
	m := map[string]*Prompt{}
	for _, p := range list {
		m[p.Name] = p
	}
	rows, err = s.DB.Query(ctx, `SELECT prompt, version, template, note, created_by, created_at FROM prompt_versions ORDER BY prompt, version`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var v Version
		var raw []byte
		if err := rows.Scan(&name, &v.Version, &raw, &v.Note, &v.CreatedBy, &v.CreatedAt); err != nil {
			return err
		}
		_ = json.Unmarshal(raw, &v.Template)
		if p := m[name]; p != nil {
			p.Versions = append(p.Versions, v)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	s.snap.Store(&m)
	return nil
}

// Run reloads every interval until ctx ends.
func (s *Store) Run(ctx context.Context, every time.Duration) {
	if s.DB == nil {
		return
	}
	for {
		_ = s.Load(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

func (s *Store) all() map[string]*Prompt {
	if p := s.snap.Load(); p != nil {
		return *p
	}
	return map[string]*Prompt{}
}

// List returns every prompt, sorted.
func (s *Store) List() []*Prompt {
	out := []*Prompt{}
	for _, p := range s.all() {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Get returns one prompt.
func (s *Store) Get(name string) (*Prompt, bool) {
	p, ok := s.all()[name]
	return p, ok
}

var nameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)

// Create adds a prompt with its first version, made live.
func (s *Store) Create(ctx context.Context, name, description string, t Template, by string) (*Prompt, error) {
	if !nameRe.MatchString(name) {
		return nil, bad("name must be 1-100 letters, digits, '.', '-' or '_'")
	}
	if err := check(t); err != nil {
		return nil, err
	}
	err := pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO prompts (name, description, live_version) VALUES ($1, $2, 1)`, name, description); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO prompt_versions (prompt, version, template, created_by) VALUES ($1, 1, $2, $3)`, name, t, by)
		return err
	})
	if err != nil {
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "23505" {
			return nil, bad("a prompt named %s exists", name)
		}
		return nil, err
	}
	return s.after(ctx, name)
}

// AddVersion stores a new version; it is not live until released.
func (s *Store) AddVersion(ctx context.Context, name string, t Template, note, by string) (*Prompt, error) {
	if err := check(t); err != nil {
		return nil, err
	}
	tag, err := s.DB.Exec(ctx, `INSERT INTO prompt_versions (prompt, version, template, note, created_by)
		SELECT $1, coalesce(max(version), 0) + 1, $2, $3, $4 FROM prompt_versions WHERE prompt = $1
		AND EXISTS (SELECT 1 FROM prompts WHERE name = $1)`, name, t, note, by)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, ErrNotFound
	}
	return s.after(ctx, name)
}

// Release sets the live version and the canary (version 0 or percent 0: none).
func (s *Store) Release(ctx context.Context, name string, live, canary, percent int) (*Prompt, error) {
	p, ok := s.Get(name)
	if !ok {
		return nil, ErrNotFound
	}
	has := func(v int) bool {
		for _, x := range p.Versions {
			if x.Version == v {
				return true
			}
		}
		return false
	}
	if !has(live) || (canary != 0 && !has(canary)) {
		return nil, bad("no such version")
	}
	if percent < 0 || percent > 100 {
		return nil, bad("canary_percent must be between 0 and 100")
	}
	var c any
	if canary != 0 && percent > 0 {
		c = canary
	} else {
		percent = 0
	}
	if _, err := s.DB.Exec(ctx, `UPDATE prompts SET live_version = $2, canary_version = $3, canary_percent = $4, updated_at = now() WHERE name = $1`,
		name, live, c, percent); err != nil {
		return nil, err
	}
	return s.after(ctx, name)
}

// Delete removes a prompt and its versions.
func (s *Store) Delete(ctx context.Context, name string) error {
	tag, err := s.DB.Exec(ctx, `DELETE FROM prompts WHERE name = $1`, name)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return s.reload(ctx)
}

func (s *Store) after(ctx context.Context, name string) (*Prompt, error) {
	if err := s.reload(ctx); err != nil {
		return nil, err
	}
	p, _ := s.Get(name)
	return p, nil
}

func (s *Store) reload(ctx context.Context) error {
	err := s.Load(ctx)
	if s.Changed != nil {
		s.Changed()
	}
	return err
}

func check(t Template) error {
	if len(t.Messages) == 0 {
		return bad("a template needs at least one message")
	}
	for i, m := range t.Messages {
		switch m.Role {
		case "system", "developer", "user", "assistant":
		default:
			return bad("messages[%d].role must be system, developer, user or assistant", i)
		}
	}
	return nil
}

var varRe = regexp.MustCompile(`\{\{\s*([A-Za-z_][A-Za-z0-9_.-]*)\s*\}\}`)

// Variables lists a template's {{variables}}.
func Variables(t Template) []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range t.Messages {
		for _, v := range varRe.FindAllStringSubmatch(m.Content, -1) {
			if !seen[v[1]] {
				seen[v[1]] = true
				out = append(out, v[1])
			}
		}
	}
	return out
}

// Applied is the outcome of Apply.
type Applied struct {
	Body    []byte
	Name    string
	Version int
}

// Apply renders the request's "prompt" field into its body. format is
// "chat" (OpenAI) or "messages" (Anthropic: system text goes to "system").
// A body without "prompt" comes back unchanged with ok false.
func (s *Store) Apply(body []byte, format string) (Applied, bool, error) {
	ref := gjson.GetBytes(body, "prompt")
	if !ref.IsObject() {
		return Applied{Body: body}, false, nil
	}
	name := ref.Get("id").Str
	p, found := s.Get(name)
	if !found {
		return Applied{}, true, bad("unknown prompt %q", name)
	}
	ver := p.LiveVersion
	if v := ref.Get("version"); v.Exists() {
		ver = int(v.Int())
	} else if p.CanaryVersion != 0 && p.CanaryPercent > 0 && rand.IntN(100) < p.CanaryPercent { //nolint:gosec // traffic split, not security
		ver = p.CanaryVersion
	}
	var t *Template
	for i := range p.Versions {
		if p.Versions[i].Version == ver {
			t = &p.Versions[i].Template
		}
	}
	if t == nil {
		return Applied{}, true, bad("prompt %s has no version %d", name, ver)
	}
	vars := map[string]string{}
	ref.Get("variables").ForEach(func(k, v gjson.Result) bool {
		vars[k.Str] = v.String()
		return true
	})
	var missing []string
	render := func(s string) string {
		return varRe.ReplaceAllStringFunc(s, func(m string) string {
			k := varRe.FindStringSubmatch(m)[1]
			v, ok := vars[k]
			if !ok {
				missing = append(missing, k)
				return m
			}
			return v
		})
	}
	var system []string
	msgs := []map[string]string{}
	for _, m := range t.Messages {
		c := render(m.Content)
		if format == "messages" && (m.Role == "system" || m.Role == "developer") {
			system = append(system, c)
			continue
		}
		msgs = append(msgs, map[string]string{"role": m.Role, "content": c})
	}
	if len(missing) > 0 {
		return Applied{}, true, bad("prompt %s needs variables: %s", name, strings.Join(missing, ", "))
	}
	out, _ := sjson.DeleteBytes(body, "prompt")
	all := make([]any, 0, len(msgs))
	for _, m := range msgs {
		all = append(all, m)
	}
	gjson.GetBytes(out, "messages").ForEach(func(_, m gjson.Result) bool {
		all = append(all, json.RawMessage(m.Raw))
		return true
	})
	out, _ = sjson.SetBytes(out, "messages", all)
	if len(system) > 0 {
		sys := strings.Join(system, "\n\n")
		if cur := gjson.GetBytes(out, "system"); cur.Type == gjson.String && cur.Str != "" {
			sys += "\n\n" + cur.Str
		}
		out, _ = sjson.SetBytes(out, "system", sys)
	}
	if t.Model != "" && gjson.GetBytes(out, "model").Str == "" {
		out, _ = sjson.SetBytes(out, "model", t.Model)
	}
	for k, v := range t.Params {
		if !gjson.GetBytes(out, k).Exists() {
			out, _ = sjson.SetBytes(out, k, v)
		}
	}
	return Applied{Body: out, Name: name, Version: ver}, true, nil
}

// VersionTag renders a version for tags.
func VersionTag(v int) string { return strconv.Itoa(v) }
