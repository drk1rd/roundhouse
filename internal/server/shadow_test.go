package server

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	fu "github.com/drk1rd/roundhouse/test/fakeupstream"
)

func TestShadowAndFeedback(t *testing.T) {
	e := setupFull(t, `
models:
  smart:
    targets: [ { provider: primary, model: model-a } ]
    shadow: { model: candidate, percent: 100 }
  candidate:
    targets: [ { provider: backup, model: model-b } ]
`, "", true)
	e.up.Script("model-a", fu.Step{Events: fu.Stream("from a")})
	e.up.Script("model-b", fu.Step{Body: fu.Completion("from b")})

	resp := e.post(t, `{"model":"smart","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	evs := strings.Join(events(t, resp), "")
	id := resp.Header.Get("X-Request-Id")
	if !strings.Contains(evs, "from a") || strings.Contains(evs, "from b") || id == "" {
		t.Fatalf("client got %s (id %q)", evs, id)
	}
	// The shadow copy goes to the candidate, without streaming, in the background.
	deadline := time.Now().Add(3 * time.Second)
	for e.up.Count("model-b") == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	reqs := e.up.Requests()
	var shadow []byte
	for _, r := range reqs {
		if r.Model == "model-b" {
			shadow = r.Body
		}
	}
	if shadow == nil || gjson.GetBytes(shadow, "stream").Bool() {
		t.Fatalf("shadow request %s", shadow)
	}
	var sawShadow bool
	for range 2 {
		rec := e.sink.last(t)
		if rec.Tags["shadow"] == "candidate" && rec.Tags["shadow_of"] == id && rec.RequestedModel == "candidate" {
			sawShadow = true
		}
	}
	if !sawShadow {
		t.Fatal("no shadow record tagged with the original request")
	}

	// Feedback on the original request, then a summary by model.
	req, _ := http.NewRequest(http.MethodPost, e.gw.URL+"/v1/feedback", strings.NewReader(`{"request_id":"`+id+`","score":4,"comment":"good"}`))
	req.Header.Set("Authorization", "Bearer "+e.key)
	r2, err := http.DefaultClient.Do(req)
	if err != nil || r2.StatusCode != 200 {
		t.Fatalf("feedback: %v %v", err, r2)
	}
	r2.Body.Close()
	var sum string
	for range 100 {
		_, sum = e.admin(t, http.MethodGet, "/admin/api/feedback?group_by=model", "")
		if gjson.Get(sum, "data.#").Int() > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if gjson.Get(sum, "data.0.group").Str != "smart" || gjson.Get(sum, "data.0.avg_score").Float() != 4 {
		t.Fatalf("summary %s", sum)
	}
	// Another application can't score this request.
	req, _ = http.NewRequest(http.MethodPost, e.gw.URL+"/v1/feedback", strings.NewReader(`{"request_id":"`+id+`","score":-5}`))
	req.Header.Set("Authorization", "Bearer "+e.limited)
	r3, _ := http.DefaultClient.Do(req)
	r3.Body.Close()
	_, sum = e.admin(t, http.MethodGet, "/admin/api/feedback?group_by=model", "")
	if gjson.Get(sum, "data.0.avg_score").Float() != 4 {
		t.Fatalf("another application changed the score: %s", sum)
	}
}
