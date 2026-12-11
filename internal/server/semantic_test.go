package server

import (
	"strconv"
	"strings"
	"testing"
	"time"

	fu "github.com/drk1rd/roundhouse/test/fakeupstream"
)

func embedding(v ...float64) string {
	parts := make([]string, len(v))
	for i, x := range v {
		parts[i] = strconv.FormatFloat(x, 'f', -1, 64)
	}
	return `{"object":"list","data":[{"object":"embedding","index":0,"embedding":[` + strings.Join(parts, ",") + `]}],"model":"e","usage":{"prompt_tokens":5,"total_tokens":5}}`
}

// A prompt that means the same as an earlier one gets the earlier answer;
// an unrelated prompt does not.
func TestSemanticCache(t *testing.T) {
	e := setupWith(t, `
models:
  smart:
    targets: [ { provider: primary, model: model-a } ]
    cache: { ttl: 1h, semantic: { embedding_model: embed, threshold: 0.9 } }
  embed:
    targets: [ { provider: primary, model: model-e } ]
`, "")
	e.up.Script("model-e",
		fu.Step{Body: embedding(1, 0, 0)},
		fu.Step{Body: embedding(0.99, 0.1, 0)},
		fu.Step{Body: embedding(0, 1, 0)},
	)
	e.up.Script("model-a", fu.Step{Body: fu.Completion("Paris")}, fu.Step{Body: fu.Completion("Blue")})
	ask := func(q string) (string, string) {
		resp := e.post(t, `{"model":"smart","messages":[{"role":"user","content":"`+q+`"}]}`)
		b := readBody(t, resp)
		if resp.StatusCode != 200 {
			t.Fatalf("%q: %d %s", q, resp.StatusCode, b)
		}
		return b, resp.Header.Get("X-Gateway-Cache")
	}
	b, c := ask("What is the capital of France?")
	if !strings.Contains(b, "Paris") || c != "miss" {
		t.Fatalf("first: %s %s", c, b)
	}
	for i := 0; i < 100 && e.srv.api.Semantic.Len() == 0; i++ {
		time.Sleep(5 * time.Millisecond)
	}
	b, c = ask("Which city is France's capital?")
	if !strings.Contains(b, "Paris") || c != "semantic-hit" {
		t.Fatalf("paraphrase: %s %s", c, b)
	}
	if n := e.up.Count("model-a"); n != 1 {
		t.Fatalf("model-a called %d times, want 1", n)
	}
	b, c = ask("What colour is the sky?")
	if !strings.Contains(b, "Blue") || c != "miss" {
		t.Fatalf("unrelated: %s %s", c, b)
	}
	// The embedding calls are recorded as the application's own requests.
	if n := e.up.Count("model-e"); n != 3 {
		t.Fatalf("embedding calls %d", n)
	}
}
