// Package guardrails checks request text before it is sent to a provider.
// A rule either blocks the request or redacts what it matched; rules apply
// to chosen model aliases and virtual keys. Only text values are checked
// (message contents, system prompts, inputs), never field names.
package guardrails

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/drk1rd/roundhouse/internal/auth"
)

// Detectors are built-in patterns, referred to by name in the config.
var Detectors = map[string]*regexp.Regexp{
	"email":          regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`),
	"credit_card":    regexp.MustCompile(`\b(?:\d[ -]?){12,18}\d\b`),
	"us_ssn":         regexp.MustCompile(`\b\d{3}-\d{2}-\d{4}\b`),
	"aws_access_key": regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`),
	"private_key":    regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`),
	"api_key":        regexp.MustCompile(`\b(?:sk-(?:ant-|proj-|or-v1-)?[A-Za-z0-9_-]{20,}|ghp_[A-Za-z0-9]{36}|github_pat_[A-Za-z0-9_]{40,}|xox[baprs]-[A-Za-z0-9-]{10,}|AIza[0-9A-Za-z_-]{35})\b`),
}

// Rule is one compiled guardrail.
type Rule struct {
	Name   string
	Redact bool // false: block
	models []string
	keys   []string
	checks []check
}

type check struct {
	name string
	re   *regexp.Regexp
	luhn bool // only count matches that pass the Luhn check (card numbers)
}

// Spec is a rule as configured.
type Spec struct {
	Name      string
	Action    string // block | redact
	Detectors []string
	Patterns  []string
	Models    []string // alias globs; empty = all
	Keys      []string // key-name globs; empty = all
}

// Set is all rules.
type Set struct{ rules []*Rule }

// Compile validates and compiles specs.
func Compile(specs []Spec) (*Set, error) {
	s := &Set{}
	for _, sp := range specs {
		r := &Rule{Name: sp.Name, Redact: sp.Action == "redact", models: sp.Models, keys: sp.Keys}
		for _, d := range sp.Detectors {
			re, ok := Detectors[d]
			if !ok {
				return nil, fmt.Errorf("guardrail %q: unknown detector %q", sp.Name, d)
			}
			r.checks = append(r.checks, check{name: d, re: re, luhn: d == "credit_card"})
		}
		for i, p := range sp.Patterns {
			re, err := regexp.Compile(p)
			if err != nil {
				return nil, fmt.Errorf("guardrail %q: pattern %d: %w", sp.Name, i+1, err)
			}
			r.checks = append(r.checks, check{name: fmt.Sprintf("pattern_%d", i+1), re: re})
		}
		s.rules = append(s.rules, r)
	}
	return s, nil
}

// Empty reports whether there are no rules.
func (s *Set) Empty() bool { return s == nil || len(s.rules) == 0 }

// Result says what happened.
type Result struct {
	Blocked    *Rule          // set when a blocking rule matched
	Redactions map[string]int // "rule/check" -> count
	Body       []byte         // the body to send (redacted if anything was)
}

// Apply checks a request body for a key and model alias.
func (s *Set) Apply(keyName, alias string, body []byte) (Result, error) {
	res := Result{Body: body}
	var active []*Rule
	for _, r := range s.rules {
		if matchAny(r.models, alias) && matchAny(r.keys, keyName) {
			active = append(active, r)
		}
	}
	if len(active) == 0 {
		return res, nil
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return res, err
	}
	changed := false
	var walk func(v any, field string) any
	walk = func(v any, field string) any {
		switch x := v.(type) {
		case map[string]any:
			for k, val := range x {
				x[k] = walk(val, k)
			}
		case []any:
			for i, val := range x {
				x[i] = walk(val, field)
			}
		case string:
			if skipField[field] {
				return x
			}
			for _, r := range active {
				for _, c := range r.checks {
					n := 0
					out := c.re.ReplaceAllStringFunc(x, func(m string) string {
						if c.luhn && !luhn(m) {
							return m
						}
						n++
						return "[REDACTED " + c.name + "]"
					})
					if n == 0 {
						continue
					}
					if !r.Redact {
						if res.Blocked == nil {
							res.Blocked = r
						}
						continue
					}
					if res.Redactions == nil {
						res.Redactions = map[string]int{}
					}
					res.Redactions[r.Name+"/"+c.name] += n
					x, changed = out, true
				}
			}
			return x
		}
		return v
	}
	doc = walk(doc, "")
	if res.Blocked != nil || !changed {
		return res, nil
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(doc); err != nil {
		return res, err
	}
	res.Body = bytes.TrimRight(buf.Bytes(), "\n")
	return res, nil
}

// skipField lists fields whose values are identifiers, not text.
var skipField = map[string]bool{
	"model": true, "role": true, "type": true, "id": true, "tool_call_id": true, "tool_use_id": true,
	"name": true, "media_type": true, "data": true, "url": true, "file_data": true, "image_url": true,
}

// Summary renders redaction counts for a response header, sorted.
func Summary(m map[string]int) string {
	parts := make([]string, 0, len(m))
	for k, v := range m {
		parts = append(parts, fmt.Sprintf("%s=%d", k, v))
	}
	sort.Strings(parts)
	return strings.Join(parts, ", ")
}

func matchAny(globs []string, s string) bool {
	if len(globs) == 0 {
		return true
	}
	for _, g := range globs {
		if auth.Match(g, s) {
			return true
		}
	}
	return false
}

// luhn validates a card-number candidate (ignoring spaces and dashes).
func luhn(s string) bool {
	sum, n, double := 0, 0, false
	for i := len(s) - 1; i >= 0; i-- {
		c := s[i]
		if c == ' ' || c == '-' {
			continue
		}
		d := int(c - '0')
		if double {
			if d *= 2; d > 9 {
				d -= 9
			}
		}
		sum += d
		double = !double
		n++
	}
	return n >= 13 && sum%10 == 0
}
