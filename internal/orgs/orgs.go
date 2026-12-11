// Package orgs holds teams and customers (groups above applications) and
// tiers (named limit templates). An application may belong to a team or a
// customer; a team may belong to a customer. Limits and budgets apply at
// every level: a request must fit its application, its team and its
// customer.
package orgs

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/drk1rd/roundhouse/internal/auth"
)

// Kinds of group.
const (
	Team     = "team"
	Customer = "customer"
)

// Group is a team or a customer.
type Group struct {
	Name      string            `json:"name"`
	Kind      string            `json:"kind"`
	Parent    string            `json:"parent,omitempty"` // a team's customer
	Tags      map[string]string `json:"tags"`
	Limits    auth.Limits       `json:"limits"`
	CreatedAt time.Time         `json:"created_at,omitzero"`
	UpdatedAt time.Time         `json:"updated_at,omitzero"`
}

// Tier is a named set of limits for applications. An application's own
// non-zero limits win over its tier's.
type Tier struct {
	Name        string      `json:"name"`
	Description string      `json:"description"`
	Limits      auth.Limits `json:"limits"`
	CreatedAt   time.Time   `json:"created_at,omitzero"`
	UpdatedAt   time.Time   `json:"updated_at,omitzero"`
}

type snapshot struct {
	groups map[string]*Group
	tiers  map[string]*Tier
}

// Store keeps teams, customers and tiers in memory, loaded from Postgres.
type Store struct {
	DB   *pgxpool.Pool // nil: no groups or tiers
	snap atomic.Pointer[snapshot]
	// Changed is called after a change (to tell other instances).
	Changed func()
}

// Errors.
var (
	ErrNotFound   = errors.New("not found")
	ErrExists     = errors.New("already exists")
	ErrBadRequest = errors.New("invalid")
	ErrInUse      = errors.New("in use")
)

func (s *Store) load() *snapshot {
	if p := s.snap.Load(); p != nil {
		return p
	}
	return &snapshot{groups: map[string]*Group{}, tiers: map[string]*Tier{}}
}

// Load reads every group and tier.
func (s *Store) Load(ctx context.Context) error {
	if s.DB == nil {
		return nil
	}
	rows, err := s.DB.Query(ctx, `SELECT name, kind, coalesce(parent, ''), tags, rpm, tpm,
		coalesce(daily_budget_usd, 0)::float8, coalesce(monthly_budget_usd, 0)::float8, budget_mode, created_at, updated_at FROM groups`)
	if err != nil {
		return err
	}
	groups, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (*Group, error) {
		g := &Group{}
		err := r.Scan(&g.Name, &g.Kind, &g.Parent, &g.Tags, &g.Limits.RPM, &g.Limits.TPM,
			&g.Limits.DailyBudgetUSD, &g.Limits.MonthlyBudgetUSD, &g.Limits.BudgetMode, &g.CreatedAt, &g.UpdatedAt)
		return g, err
	})
	if err != nil {
		return err
	}
	rows, err = s.DB.Query(ctx, `SELECT name, description, rpm, tpm, coalesce(daily_budget_usd, 0)::float8,
		coalesce(monthly_budget_usd, 0)::float8, budget_mode, created_at, updated_at FROM tiers`)
	if err != nil {
		return err
	}
	tiers, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (*Tier, error) {
		t := &Tier{}
		err := r.Scan(&t.Name, &t.Description, &t.Limits.RPM, &t.Limits.TPM, &t.Limits.DailyBudgetUSD,
			&t.Limits.MonthlyBudgetUSD, &t.Limits.BudgetMode, &t.CreatedAt, &t.UpdatedAt)
		return t, err
	})
	if err != nil {
		return err
	}
	snap := &snapshot{groups: map[string]*Group{}, tiers: map[string]*Tier{}}
	for _, g := range groups {
		if g.Tags == nil {
			g.Tags = map[string]string{}
		}
		snap.groups[g.Name] = g
	}
	for _, t := range tiers {
		snap.tiers[t.Name] = t
	}
	s.snap.Store(snap)
	return nil
}

// Run reloads every interval until ctx ends (picks up other instances' changes).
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

// Groups lists every group.
func (s *Store) Groups() []*Group {
	snap := s.load()
	out := make([]*Group, 0, len(snap.groups))
	for _, g := range snap.groups {
		out = append(out, g)
	}
	return out
}

// Tiers lists every tier.
func (s *Store) Tiers() []*Tier {
	snap := s.load()
	out := make([]*Tier, 0, len(snap.tiers))
	for _, t := range snap.tiers {
		out = append(out, t)
	}
	return out
}

// Group returns one group.
func (s *Store) Group(name string) (*Group, bool) {
	g, ok := s.load().groups[name]
	return g, ok
}

// Chain is a key's groups, nearest first: its team, then that team's
// customer (or just its customer).
func (s *Store) Chain(k *auth.Key) []*Group {
	if k == nil || k.Group == "" {
		return nil
	}
	snap := s.load()
	var out []*Group
	name := k.Group
	for range 2 {
		g, ok := snap.groups[name]
		if !ok {
			break
		}
		out = append(out, g)
		if g.Parent == "" {
			break
		}
		name = g.Parent
	}
	return out
}

// ChainNames is Chain's names, for the budget tracker.
func (s *Store) ChainNames(k *auth.Key) []string {
	var out []string
	for _, g := range s.Chain(k) {
		out = append(out, g.Name)
	}
	return out
}

// Limits returns the key's limits with its tier filling any that are zero.
func (s *Store) Limits(k *auth.Key) auth.Limits {
	l := k.Limits
	if k.Tier == "" {
		return l
	}
	t, ok := s.load().tiers[k.Tier]
	if !ok {
		return l
	}
	if l.RPM == 0 {
		l.RPM = t.Limits.RPM
	}
	if l.TPM == 0 {
		l.TPM = t.Limits.TPM
	}
	if l.DailyBudgetUSD == 0 && l.MonthlyBudgetUSD == 0 {
		l.DailyBudgetUSD, l.MonthlyBudgetUSD, l.BudgetMode = t.Limits.DailyBudgetUSD, t.Limits.MonthlyBudgetUSD, t.Limits.BudgetMode
	}
	return l
}

// Tags returns the team and customer tags for a key's requests.
func (s *Store) Tags(k *auth.Key) map[string]string {
	out := map[string]string{}
	for _, g := range s.Chain(k) {
		out[g.Kind] = g.Name
		for a, b := range g.Tags {
			if _, ok := out[a]; !ok {
				out[a] = b
			}
		}
	}
	return out
}

var nameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)

// GroupSpec is what an admin sends. Nil fields are unchanged on update.
type GroupSpec struct {
	Name             *string            `json:"name"`
	Kind             *string            `json:"kind"`
	Parent           *string            `json:"parent"`
	Tags             *map[string]string `json:"tags"`
	RPM              *int               `json:"rpm"`
	TPM              *int               `json:"tpm"`
	DailyBudgetUSD   *float64           `json:"daily_budget_usd"`
	MonthlyBudgetUSD *float64           `json:"monthly_budget_usd"`
	BudgetMode       *string            `json:"budget_mode"`
}

func bad(msg string) error { return fmt.Errorf("%w: %s", ErrBadRequest, msg) }

func checkLimits(rpm, tpm *int, day, month *float64, mode *string) error {
	for _, v := range []*int{rpm, tpm} {
		if v != nil && (*v < 0 || *v > 100_000_000) {
			return bad("rpm and tpm must be between 0 and 100000000")
		}
	}
	for _, v := range []*float64{day, month} {
		if v != nil && (*v < 0 || *v > 1e9) {
			return bad("budgets must be between 0 and 1000000000")
		}
	}
	if mode != nil && *mode != auth.BudgetHard && *mode != auth.BudgetSoft {
		return bad("budget_mode must be hard or soft")
	}
	return nil
}

func (s *Store) checkGroup(spec GroupSpec, name, kind string) error {
	if !nameRe.MatchString(name) {
		return bad("name must be 1-100 letters, digits, '.', '-' or '_'")
	}
	if kind != Team && kind != Customer {
		return bad("kind must be team or customer")
	}
	if spec.Parent != nil && *spec.Parent != "" {
		if kind != Team {
			return bad("only a team can belong to a customer")
		}
		p, ok := s.load().groups[*spec.Parent]
		if !ok || p.Kind != Customer {
			return bad("parent must be an existing customer")
		}
	}
	return checkLimits(spec.RPM, spec.TPM, spec.DailyBudgetUSD, spec.MonthlyBudgetUSD, spec.BudgetMode)
}

func nz[T comparable](p *T) any {
	var zero T
	if p == nil || *p == zero {
		return nil
	}
	return *p
}

func or[T any](p *T, d T) T {
	if p == nil {
		return d
	}
	return *p
}

// CreateGroup adds a team or customer.
func (s *Store) CreateGroup(ctx context.Context, spec GroupSpec) (*Group, error) {
	name, kind := or(spec.Name, ""), or(spec.Kind, "")
	if err := s.checkGroup(spec, name, kind); err != nil {
		return nil, err
	}
	_, err := s.DB.Exec(ctx, `INSERT INTO groups (name, kind, parent, tags, rpm, tpm, daily_budget_usd, monthly_budget_usd, budget_mode)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`, name, kind, nz(spec.Parent), or(spec.Tags, map[string]string{}),
		or(spec.RPM, 0), or(spec.TPM, 0), nz(spec.DailyBudgetUSD), nz(spec.MonthlyBudgetUSD), or(spec.BudgetMode, auth.BudgetHard))
	if err != nil {
		return nil, mapErr(err)
	}
	return s.after(ctx, name)
}

// UpdateGroup changes a group. Its name and kind are fixed.
func (s *Store) UpdateGroup(ctx context.Context, name string, spec GroupSpec) (*Group, error) {
	g, ok := s.Group(name)
	if !ok {
		return nil, ErrNotFound
	}
	if err := s.checkGroup(spec, name, g.Kind); err != nil {
		return nil, err
	}
	if spec.Parent != nil && *spec.Parent == name {
		return nil, bad("a group cannot contain itself")
	}
	parent := g.Parent
	if spec.Parent != nil {
		parent = *spec.Parent
	}
	l := g.Limits
	tags := g.Tags
	if spec.Tags != nil {
		tags = *spec.Tags
	}
	_, err := s.DB.Exec(ctx, `UPDATE groups SET parent = $2, tags = $3, rpm = $4, tpm = $5, daily_budget_usd = $6,
		monthly_budget_usd = $7, budget_mode = $8, updated_at = now() WHERE name = $1`, name, nz(&parent), tags,
		or(spec.RPM, l.RPM), or(spec.TPM, l.TPM), nz(ptr(or(spec.DailyBudgetUSD, l.DailyBudgetUSD))),
		nz(ptr(or(spec.MonthlyBudgetUSD, l.MonthlyBudgetUSD))), or(spec.BudgetMode, l.BudgetMode))
	if err != nil {
		return nil, mapErr(err)
	}
	return s.after(ctx, name)
}

func ptr[T any](v T) *T { return &v }

// DeleteGroup removes a group; its applications and teams are left without one.
func (s *Store) DeleteGroup(ctx context.Context, name string) error {
	tag, err := s.DB.Exec(ctx, `DELETE FROM groups WHERE name = $1`, name)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return s.reload(ctx)
}

// TierSpec is what an admin sends for a tier.
type TierSpec struct {
	Name             *string  `json:"name"`
	Description      *string  `json:"description"`
	RPM              *int     `json:"rpm"`
	TPM              *int     `json:"tpm"`
	DailyBudgetUSD   *float64 `json:"daily_budget_usd"`
	MonthlyBudgetUSD *float64 `json:"monthly_budget_usd"`
	BudgetMode       *string  `json:"budget_mode"`
}

// PutTier creates or replaces a tier.
func (s *Store) PutTier(ctx context.Context, spec TierSpec, create bool) (*Tier, error) {
	name := or(spec.Name, "")
	if !nameRe.MatchString(name) {
		return nil, bad("name must be 1-100 letters, digits, '.', '-' or '_'")
	}
	if err := checkLimits(spec.RPM, spec.TPM, spec.DailyBudgetUSD, spec.MonthlyBudgetUSD, spec.BudgetMode); err != nil {
		return nil, err
	}
	args := []any{name, or(spec.Description, ""), or(spec.RPM, 0), or(spec.TPM, 0), nz(spec.DailyBudgetUSD), nz(spec.MonthlyBudgetUSD), or(spec.BudgetMode, auth.BudgetHard)}
	var err error
	var tag pgconn.CommandTag
	if create {
		tag, err = s.DB.Exec(ctx, `INSERT INTO tiers (name, description, rpm, tpm, daily_budget_usd, monthly_budget_usd, budget_mode)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`, args...)
	} else {
		tag, err = s.DB.Exec(ctx, `UPDATE tiers SET description = $2, rpm = $3, tpm = $4, daily_budget_usd = $5,
			monthly_budget_usd = $6, budget_mode = $7, updated_at = now() WHERE name = $1`, args...)
	}
	if err != nil {
		return nil, mapErr(err)
	}
	if tag.RowsAffected() == 0 {
		return nil, ErrNotFound
	}
	if err := s.reload(ctx); err != nil {
		return nil, err
	}
	t := s.load().tiers[name]
	return t, nil
}

// DeleteTier removes a tier; its applications keep only their own limits.
func (s *Store) DeleteTier(ctx context.Context, name string) error {
	tag, err := s.DB.Exec(ctx, `DELETE FROM tiers WHERE name = $1`, name)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return s.reload(ctx)
}

func (s *Store) after(ctx context.Context, name string) (*Group, error) {
	if err := s.reload(ctx); err != nil {
		return nil, err
	}
	g, _ := s.Group(name)
	return g, nil
}

func (s *Store) reload(ctx context.Context) error {
	err := s.Load(ctx)
	if s.Changed != nil {
		s.Changed()
	}
	return err
}

func mapErr(err error) error {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		switch pe.Code {
		case "23505":
			return ErrExists
		case "23503":
			return bad("unknown parent")
		}
	}
	return err
}
