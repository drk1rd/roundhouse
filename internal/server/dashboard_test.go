package server

import (
	"io"
	"io/fs"
	"net/http"
	"strings"
	"testing"

	"github.com/drk1rd/roundhouse/web"
)

func TestDashboardServed(t *testing.T) {
	e := setup(t)
	resp, err := http.Get(e.gw.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("GET / = %d", resp.StatusCode)
	}
	if _, err := fs.Stat(web.Dist(), "index.html"); err != nil {
		if !strings.Contains(string(body), "not built") {
			t.Fatalf("unbuilt dashboard page: %s", body)
		}
		t.Skip("dashboard not built; run npm run build in web/ to test the full page")
	}
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self'") {
		t.Errorf("CSP = %q", csp)
	}
	if !strings.Contains(string(body), "<div id=\"app\">") {
		t.Fatalf("index not served: %s", body)
	}
	// Every asset index.html references is served with a long cache.
	for _, part := range strings.Split(string(body), "\"/assets/")[1:] {
		name := "/assets/" + part[:strings.IndexByte(part, '"')]
		r, err := http.Get(e.gw.URL + name)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		if r.StatusCode != 200 || !strings.Contains(r.Header.Get("Cache-Control"), "immutable") {
			t.Errorf("%s: %d %q", name, r.StatusCode, r.Header.Get("Cache-Control"))
		}
	}
	// API paths still answer in OpenAI error format, not with the SPA.
	r, _ := http.Get(e.gw.URL + "/v1/nope")
	b, _ := io.ReadAll(r.Body)
	r.Body.Close()
	if r.StatusCode != 404 || !strings.Contains(string(b), `"error"`) {
		t.Errorf("unknown API path: %d %s", r.StatusCode, b)
	}
}
