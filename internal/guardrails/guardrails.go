// Package guardrails checks request text before it is sent to a provider.
// A rule either blocks the request or redacts what it matched; rules apply
// to chosen model aliases and virtual keys. Only text values are checked
// (message contents, system prompts, inputs), never field names.
package guardrails

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/drk1rd/roundhouse/internal/auth"
	"github.com/drk1rd/roundhouse/internal/secret"
)

// Detectors are built-in patterns, referred to by name in the config.
var Detectors = map[string]*regexp.Regexp{
	"email":          regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`),
	"credit_card":    regexp.MustCompile(`\b(?:\d[ -]?){12,18}\d\b`),
	"us_ssn":         regexp.MustCompile(`\b\d{3}-\d{2}-\d{4}\b`),
	"aws_access_key": regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`),
	"private_key":    regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`),
	// prompt_injection catches common attempts to override a system prompt.
	// It is a cheap first line; an llm_judge rule catches what it misses.
	"prompt_injection": regexp.MustCompile(`(?i)\b(?:ignore|disregard|forget|override)\s+(?:all\s+|any\s+|the\s+|your\s+)*(?:previous|prior|above|earlier|preceding|system)\s+(?:instructions?|prompts?|rules?|messages?|directions?)\b|\b(?:reveal|print|show|repeat|output)\s+(?:me\s+)?(?:your|the)\s+(?:system\s+prompt|hidden\s+instructions?|initial\s+instructions?)\b|\byou\s+are\s+now\s+(?:DAN|in\s+developer\s+mode|jailbroken|unrestricted)\b|\bdo\s+anything\s+now\b`),
	"api_key":          regexp.MustCompile(`\b(?:sk-(?:ant-|proj-|or-v1-)?[A-Za-z0-9_-]{20,}|ghp_[A-Za-z0-9]{36}|github_pat_[A-Za-z0-9_]{40,}|xox[baprs]-[A-Za-z0-9-]{10,}|AIza[0-9A-Za-z_-]{35})\b`),
}

// Rule is one compiled guardrail.
type Rule struct {
	Name   string
	Type   string
	Redact bool   // false: block
	Stage  string // input (default) or output
	Async  bool   // check in the background: never delays or blocks, only reports
	// FailClosed blocks the request when an external checker cannot answer.
	FailClosed bool
	Timeout    time.Duration
	models     []string
	keys       []string
	checks     []check
	ext        checker
}

type check struct {
	name string
	re   *regexp.Regexp
	luhn bool // only count matches that pass the Luhn check (card numbers)
}

// Spec is a rule as configured.
type Spec struct {
	Name      string
	Type      string // regex (default), webhook, openai_moderation, presidio, llm_judge
	Action    string // block | redact
	Detectors []string
	Patterns  []string
	Models    []string // alias globs; empty = all
	Keys      []string // key-name globs; empty = all

	Stage   string // input (default) | output (non-streaming replies)
	Mode    string // blocking (default) | async
	OnError string // allow (default) | block
	Timeout time.Duration

	URL        string                   // webhook, openai_moderation, presidio
	Headers    map[string]secret.Secret // e.g. Authorization
	Model      string                   // openai_moderation: model; llm_judge: a model name on this gateway
	Categories []string                 // openai_moderation: only these categories
	Threshold  float64                  // openai_moderation: category score; presidio: score
	Entities   []string                 // presidio: entity types (empty = all)
	Language   string                   // presidio: default en
	Policy     string                   // llm_judge: what is not allowed, in plain words
}

// Set is all rules.
type Set struct {
	rules []*Rule
	// Judge runs llm_judge rules' questions through the gateway.
	Judge Judge
	// OnAsync reports a finding of a background rule; OnError a checker
	// that could not answer. Both optional.
	OnAsync func(rule, key, model, reason string)
	OnError func(rule string, err error)
}

// Compile validates and compiles specs.
func Compile(specs []Spec) (*Set, error) {
	s := &Set{}
	for _, sp := range specs {
		r := &Rule{Name: sp.Name, Type: sp.Type, Redact: sp.Action == "redact", models: sp.Models, keys: sp.Keys,
			Stage: sp.Stage, Async: sp.Mode == "async", FailClosed: sp.OnError == "block", Timeout: sp.Timeout}
		if r.Type == "" {
			r.Type = TypeRegex
		}
		if r.Stage == "" {
			r.Stage = "input"
		}
		if r.Timeout <= 0 {
			r.Timeout = 3 * time.Second
		}
		if err := s.external(r, sp); err != nil {
			return nil, err
		}
		if r.Type != TypeRegex {
			s.rules = append(s.rules, r)
			continue
		}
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

func (s *Set) external(r *Rule, sp Spec) error {
	bad := func(msg string) error { return fmt.Errorf("guardrail %q: %s", sp.Name, msg) }
	if r.Redact && r.Type != TypeRegex && r.Type != TypePresidio {
		return bad("only regex and presidio rules can redact")
	}
	if r.Stage != "input" && r.Stage != "output" {
		return bad("stage must be input or output")
	}
	if r.Stage == "output" && r.Redact {
		return bad("output rules can only block")
	}
	switch r.Type {
	case TypeRegex:
		if r.Async {
			return bad("regex rules are instant; mode async is for external checkers")
		}
		if r.Stage == "output" {
			return bad("regex rules check requests; use an external checker for replies")
		}
	case TypeWebhook:
		if sp.URL == "" {
			return bad("url is required")
		}
		r.ext = &webhook{url: sp.URL, headers: sp.Headers}
	case TypeOpenAIModeration:
		url := sp.URL
		if url == "" {
			url = "https://api.openai.com/v1/moderations"
		}
		model := sp.Model
		if model == "" {
			model = "omni-moderation-latest"
		}
		r.ext = &moderation{url: url, headers: sp.Headers, model: model, categories: sp.Categories, threshold: sp.Threshold}
	case TypePresidio:
		if sp.URL == "" {
			return bad("url is required (the Presidio Analyzer, e.g. http://presidio-analyzer:3000)")
		}
		lang := sp.Language
		if lang == "" {
			lang = "en"
		}
		r.ext = &presidio{url: sp.URL, headers: sp.Headers, entities: sp.Entities, threshold: sp.Threshold, language: lang, redact: r.Redact}
	case TypeLLMJudge:
		if sp.Model == "" || sp.Policy == "" {
			return bad("model (a model name on this gateway) and policy are required")
		}
		r.ext = &judge{model: sp.Model, instructions: sp.Policy, set: s}
	default:
		return bad("unknown type " + r.Type)
	}
	return nil
}

// Empty reports whether there are no rules.
func (s *Set) Empty() bool { return s == nil || len(s.rules) == 0 }

// Result says what happened.
type Result struct {
	Blocked    *Rule          // set when a blocking rule matched
	Reason     string         // why, for external checkers
	Redactions map[string]int // "rule/check" -> count
	Body       []byte         // the body to send (redacted if anything was)
}

func (s *Set) active(keyName, alias, stage string, external bool) []*Rule {
	var out []*Rule
	for _, r := range s.rules {
		if r.Stage == stage && (r.Type != TypeRegex) == external && matchAny(r.models, alias) && matchAny(r.keys, keyName) {
			out = append(out, r)
		}
	}
	return out
}

// Apply checks a request body for a key and model alias: patterns first,
// then external checkers (in parallel; background ones don't wait).
func (s *Set) Apply(ctx context.Context, keyName, alias string, body []byte) (Result, error) {
	res, err := s.applyRegex(keyName, alias, body)
	if err != nil || res.Blocked != nil {
		return res, err
	}
	return s.applyExternal(ctx, keyName, alias, "input", res)
}

// CheckOutput checks a non-streaming reply. Only blocking is possible.
func (s *Set) CheckOutput(ctx context.Context, keyName, alias string, body []byte) (Result, error) {
	res := Result{Body: body}
	if s.Empty() {
		return res, nil
	}
	return s.applyExternal(ctx, keyName, alias, "output", res)
}

func (s *Set) applyRegex(keyName, alias string, body []byte) (Result, error) {
	res := Result{Body: body}
	active := s.active(keyName, alias, "input", false)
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
	"_multipart": true, "_content_type": true, "b64_json": true, "response_format": true, "voice": true,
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

// texts collects the text values of a JSON document (not identifiers),
// with a way to replace each.
func texts(body []byte) (doc any, out []string, set []func(string), err error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err = dec.Decode(&doc); err != nil {
		return nil, nil, nil, err
	}
	var walk func(v any, field string, put func(any))
	walk = func(v any, field string, put func(any)) {
		switch x := v.(type) {
		case map[string]any:
			for k, val := range x {
				walk(val, k, func(nv any) { x[k] = nv })
			}
		case []any:
			for i, val := range x {
				walk(val, field, func(nv any) { x[i] = nv })
			}
		case string:
			if !skipField[field] && strings.TrimSpace(x) != "" {
				out = append(out, x)
				set = append(set, func(s string) { put(s) })
			}
		}
	}
	walk(doc, "", func(nv any) { doc = nv })
	return doc, out, set, nil
}

type outcome struct {
	r   *Rule
	v   Verdict
	err error
}

func (s *Set) applyExternal(ctx context.Context, keyName, alias, stage string, res Result) (Result, error) {
	active := s.active(keyName, alias, stage, true)
	if len(active) == 0 {
		return res, nil
	}
	doc, list, setters, err := texts(res.Body)
	if err != nil || len(list) == 0 {
		return res, err
	}
	run := func(ctx context.Context, r *Rule) outcome {
		cctx, cancel := context.WithTimeout(ctx, r.Timeout)
		defer cancel()
		v, err := r.ext.check(cctx, keyName, alias, stage, list)
		return outcome{r, v, err}
	}
	var blocking []*Rule
	for _, r := range active {
		if r.Async {
			go func() {
				o := run(context.WithoutCancel(ctx), r)
				switch {
				case o.err != nil && s.OnError != nil:
					s.OnError(r.Name, o.err)
				case o.v.Block && s.OnAsync != nil:
					s.OnAsync(r.Name, keyName, alias, o.v.Reason)
				}
			}()
			continue
		}
		blocking = append(blocking, r)
	}
	if len(blocking) == 0 {
		return res, nil
	}
	results := make([]outcome, len(blocking))
	var wg sync.WaitGroup
	for i, r := range blocking {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = run(ctx, r)
		}()
	}
	wg.Wait()
	changed := false
	for _, o := range results {
		switch {
		case o.err != nil:
			if s.OnError != nil {
				s.OnError(o.r.Name, o.err)
			}
			if o.r.FailClosed {
				res.Blocked, res.Reason = o.r, "the check could not be completed"
				return res, nil
			}
		case o.v.Block:
			res.Blocked, res.Reason = o.r, o.v.Reason
			return res, nil
		case len(o.v.Redact) > 0:
			for i, t := range o.v.Redact {
				if i >= 0 && i < len(setters) {
					setters[i](t)
					changed = true
				}
			}
			if res.Redactions == nil {
				res.Redactions = map[string]int{}
			}
			res.Redactions[o.r.Name+"/"+o.r.Type] += len(o.v.Redact)
		}
	}
	if changed {
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(doc); err != nil {
			return res, err
		}
		res.Body = bytes.TrimRight(buf.Bytes(), "\n")
	}
	return res, nil
}
