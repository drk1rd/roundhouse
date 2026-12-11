package server

import (
	"testing"

	"github.com/drk1rd/roundhouse/internal/usage"
	fu "github.com/drk1rd/roundhouse/test/fakeupstream"
)

const cacheModels = `
models:
  cached:
    targets: [ { provider: primary, model: model-a } ]
    cache: { ttl: 1h }
  shared:
    targets: [ { provider: primary, model: model-a } ]
    cache: { ttl: 1h, scope: global }
  plain:
    targets: [ { provider: primary, model: model-a } ]
`

const q = `{"model":"cached","messages":[{"role":"user","content":"what is 2+2"}]}`

func TestCacheHitSkipsUpstream(t *testing.T) {
	other, item := keyItem("other-app", "")
	e := setupFull(t, cacheModels, "", false, item)
	e.up.Script("model-a", fu.Step{Body: fu.Completion("four"), Events: fu.Stream("four")})

	r1 := e.post(t, q)
	b1 := readBody(t, r1)
	if r1.Header.Get("X-Gateway-Cache") != "miss" {
		t.Fatalf("first: cache %q", r1.Header.Get("X-Gateway-Cache"))
	}
	e.sink.last(t)
	r2 := e.post(t, `{"model":"cached","user":"someone-else","messages":[{"role":"user","content":"what is 2+2"}]}`)
	b2 := readBody(t, r2)
	if r2.Header.Get("X-Gateway-Cache") != "hit" || b2 != b1 || r2.Header.Get("X-Gateway-Provider") != "primary" {
		t.Fatalf("second: cache %q body equal %v", r2.Header.Get("X-Gateway-Cache"), b2 == b1)
	}
	if n := e.up.Count("model-a"); n != 1 {
		t.Fatalf("upstream called %d times, want 1", n)
	}
	rec := e.sink.last(t)
	if !rec.CacheHit || rec.Provider != "cache" || rec.CostUSD != 0 || rec.PromptTokens != 0 || rec.Status != usage.StatusOK {
		t.Errorf("hit record = %+v", rec)
	}

	// Another application doesn't see this app's cached answer.
	if r := e.postAs(t, other, q); r.Header.Get("X-Gateway-Cache") != "miss" {
		t.Errorf("cache leaked across keys: %q", r.Header.Get("X-Gateway-Cache"))
	}
	e.sink.last(t)

	// no-store bypasses; refresh re-fetches and replaces.
	if r := e.post(t, q, "X-Gateway-Cache", "no-store"); r.Header.Get("X-Gateway-Cache") != "" {
		t.Errorf("no-store: %q", r.Header.Get("X-Gateway-Cache"))
	}
	e.sink.last(t)
	if r := e.post(t, q, "X-Gateway-Cache", "refresh"); r.Header.Get("X-Gateway-Cache") != "refresh" {
		t.Errorf("refresh: %q", r.Header.Get("X-Gateway-Cache"))
	}
	e.sink.last(t)
	if n := e.up.Count("model-a"); n != 4 {
		t.Errorf("upstream calls = %d, want 4 (miss, other app, no-store, refresh)", n)
	}

	// Streams are never cached.
	events(t, e.post(t, `{"model":"cached","stream":true,"messages":[{"role":"user","content":"what is 2+2"}]}`))
	e.sink.last(t)
	if n := e.up.Count("model-a"); n != 5 {
		t.Errorf("stream should call upstream (calls = %d)", n)
	}
}

func TestGlobalScopeAndErrorsNotCached(t *testing.T) {
	other, item := keyItem("other-app", "")
	e := setupFull(t, cacheModels, "", false, item)
	e.up.Script("model-a", fu.Step{Status: 500, Body: fu.ErrorBody(500, "boom")}, fu.Step{Status: 500, Body: fu.ErrorBody(500, "boom")},
		fu.Step{Body: fu.Completion("ok")})
	body := `{"model":"shared","messages":[{"role":"user","content":"x"}]}`
	if r := e.post(t, body); r.StatusCode != 502 {
		t.Fatalf("status %d", r.StatusCode)
	}
	e.sink.last(t)
	if r := e.post(t, body); r.StatusCode != 200 || r.Header.Get("X-Gateway-Cache") != "miss" {
		t.Fatalf("an error must not be cached: %d %q", r.StatusCode, r.Header.Get("X-Gateway-Cache"))
	}
	e.sink.last(t)
	// Global scope: another key gets the same cached answer.
	if r := e.postAs(t, other, body); r.Header.Get("X-Gateway-Cache") != "hit" {
		t.Fatalf("global scope: %q", r.Header.Get("X-Gateway-Cache"))
	}
	e.sink.last(t)
	// A model without cache config is never cached.
	e.post(t, `{"model":"plain","messages":[]}`)
	e.sink.last(t)
	if r := e.post(t, `{"model":"plain","messages":[]}`); r.Header.Get("X-Gateway-Cache") != "" {
		t.Errorf("plain model cached: %q", r.Header.Get("X-Gateway-Cache"))
	}
}
