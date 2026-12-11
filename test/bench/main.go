// Command bench measures how much latency an LLM gateway adds. It starts a
// fixed-response upstream, drives it directly and through the gateway with
// the same concurrent load, and reports latency percentiles for each and
// the difference (the gateway's overhead).
//
//	go run ./test/bench -c 32 -d 10s                 # Roundhouse, in process
//	go run ./test/bench -serve-upstream :9999        # only the upstream, for other gateways
//	go run ./test/bench -upstream http://127.0.0.1:9999 \
//	    -target http://127.0.0.1:4000 -key sk-... -model bench -name LiteLLM
//
// Any OpenAI-compatible gateway can be measured the same way: point it at
// the -serve-upstream address, with a model that maps to the upstream model
// "m", and pass its base URL as -target.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/drk1rd/roundhouse/internal/auth"
	"github.com/drk1rd/roundhouse/internal/config"
	"github.com/drk1rd/roundhouse/internal/server"
)

const completion = `{"id":"r","object":"chat.completion","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"Hello from the benchmark upstream."},"finish_reason":"stop"}],"usage":{"prompt_tokens":12,"completion_tokens":7,"total_tokens":19}}`

func main() {
	conc := flag.Int("c", 32, "concurrent clients")
	dur := flag.Duration("d", 10*time.Second, "duration of each run")
	stream := flag.Bool("stream", false, "benchmark streaming requests")
	serveUp := flag.String("serve-upstream", "", "only run the fixed upstream on this address (for other gateways)")
	upURL := flag.String("upstream", "", "an upstream started with -serve-upstream (default: start one in process)")
	target := flag.String("target", "", "base URL of a gateway to measure instead of an in-process Roundhouse")
	targetKey := flag.String("key", "", "API key for -target")
	model := flag.String("model", "bench", "model name to request from the gateway")
	name := flag.String("name", "Roundhouse", "gateway name for the report")
	flag.DurationVar(&upstreamDelay, "latency", 0, "delay the upstream adds before answering (simulates a provider)")
	asJSON := flag.Bool("json", false, "print the results as JSON")
	flag.Parse()

	if *serveUp != "" {
		fmt.Fprintf(os.Stderr, "fixed upstream on %s (POST /chat/completions or /v1/chat/completions, model m)\n", *serveUp)
		srv := &http.Server{Addr: *serveUp, Handler: http.HandlerFunc(upstream), ReadHeaderTimeout: 5 * time.Second}
		fail(srv.ListenAndServe())
	}
	up := strings.TrimPrefix(strings.TrimSuffix(*upURL, "/"), "http://")
	if up == "" {
		up = listen(http.HandlerFunc(upstream))
	}
	key, hash, _ := auth.Generate()
	cfg, err := config.Parse([]byte(fmt.Sprintf(`
usage: { log_requests: false }
providers:
  up: { type: openai_compat, base_url: "http://%s", keys: [ k ] }
models:
  bench: { targets: [ { provider: up, model: m } ] }
virtual_keys: [ { name: bench, key_sha256: %s } ]
`, up, hash)), func(string) (string, bool) { return "", false })
	if err != nil {
		fail(err)
	}
	gwURL := strings.TrimSuffix(*target, "/")
	auth := "Bearer " + *targetKey
	if gwURL == "" {
		log := slog.New(slog.NewTextHandler(io.Discard, nil))
		srv, err := server.New(cfg, log, server.Options{})
		if err != nil {
			fail(err)
		}
		gwURL, auth = "http://"+listen(srv.Handler()), "Bearer "+key
	}

	body := fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"Say hello."}]}`, *model)
	if *stream {
		body = fmt.Sprintf(`{"model":%q,"stream":true,"messages":[{"role":"user","content":"Say hello."}]}`, *model)
	}
	client := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: *conc * 2, MaxIdleConns: *conc * 4}}

	run := func(url, auth string) result {
		// Warm up connections first.
		load(client, url, auth, body, *conc, time.Second)
		return load(client, url, auth, body, *conc, *dur)
	}
	direct := run("http://"+up+"/chat/completions", "Bearer k")
	via := run(gwURL+"/v1/chat/completions", auth)

	if *asJSON {
		out := map[string]any{
			"gateway": *name, "os": runtime.GOOS + "/" + runtime.GOARCH, "cpus": runtime.NumCPU(), "go": runtime.Version(),
			"concurrency": *conc, "seconds": dur.Seconds(), "stream": *stream, "upstream_latency_ms": upstreamDelay.Milliseconds(),
			"direct": direct.summary(), "gateway_result": via.summary(),
			"added_us": map[string]int64{
				"p50": (via.p(50) - direct.p(50)).Microseconds(), "p90": (via.p(90) - direct.p(90)).Microseconds(),
				"p99": (via.p(99) - direct.p(99)).Microseconds(),
			},
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(out)
		return
	}
	fmt.Printf("%s overhead benchmark\n\n", *name)
	fmt.Printf("- %s, %d CPUs, %s\n- %d concurrent clients, %s per run, stream=%v, upstream latency %s\n\n",
		runtime.GOOS+"/"+runtime.GOARCH, runtime.NumCPU(), runtime.Version(), *conc, *dur, *stream, upstreamDelay)
	fmt.Printf("| | Requests/s | p50 | p90 | p99 | Errors |\n|---|---:|---:|---:|---:|---:|\n")
	direct.row("Direct to upstream")
	via.row("Through " + *name)
	fmt.Printf("| **Added by %s** | | **%s** | **%s** | **%s** | |\n", *name,
		fmtD(via.p(50)-direct.p(50)), fmtD(via.p(90)-direct.p(90)), fmtD(via.p(99)-direct.p(99)))
}

// upstreamDelay simulates a provider's response time.
var upstreamDelay time.Duration

func (r result) summary() map[string]any {
	return map[string]any{
		"requests_per_second": float64(len(r.lat)) / r.dur.Seconds(), "errors": r.errors,
		"p50_us": r.p(50).Microseconds(), "p90_us": r.p(90).Microseconds(), "p99_us": r.p(99).Microseconds(),
	}
}

func upstream(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	if upstreamDelay > 0 {
		time.Sleep(upstreamDelay)
	}
	if bytes.Contains(b, []byte(`"stream":true`)) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, word := range []string{"Hello", " from", " the", " benchmark", "."} {
			fmt.Fprintf(w, "data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":%q},\"finish_reason\":null}]}\n\n", word)
		}
		_, _ = io.WriteString(w, "data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"choices\":[],\"usage\":{\"prompt_tokens\":12,\"completion_tokens\":5,\"total_tokens\":17}}\n\ndata: [DONE]\n\n")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, completion)
}

func listen(h http.Handler) string {
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		fail(err)
	}
	go func() { _ = http.Serve(ln, h) }()
	return ln.Addr().String()
}

type result struct {
	lat    []time.Duration
	errors int
	dur    time.Duration
}

func load(c *http.Client, url, auth, body string, conc int, d time.Duration) result {
	var mu sync.Mutex
	var res result
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	start := time.Now()
	var wg sync.WaitGroup
	for range conc {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var local []time.Duration
			errs := 0
			for ctx.Err() == nil {
				t := time.Now()
				req, _ := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(body))
				req.Header.Set("Authorization", auth)
				req.Header.Set("Content-Type", "application/json")
				resp, err := c.Do(req)
				if err != nil {
					if ctx.Err() != nil {
						break // cut off by the end of the run
					}
					errs++
					continue
				}
				_, _ = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				if resp.StatusCode != 200 {
					errs++
					continue
				}
				local = append(local, time.Since(t))
			}
			mu.Lock()
			res.lat = append(res.lat, local...)
			res.errors += errs
			mu.Unlock()
		}()
	}
	wg.Wait()
	res.dur = time.Since(start)
	sort.Slice(res.lat, func(i, j int) bool { return res.lat[i] < res.lat[j] })
	return res
}

func (r result) p(q float64) time.Duration {
	if len(r.lat) == 0 {
		return 0
	}
	i := int(float64(len(r.lat)-1) * q / 100)
	return r.lat[i]
}

func (r result) row(name string) {
	fmt.Printf("| %s | %s | %s | %s | %s | %d |\n", name, fmt.Sprintf("%.0f", float64(len(r.lat))/r.dur.Seconds()),
		fmtD(r.p(50)), fmtD(r.p(90)), fmtD(r.p(99)), r.errors)
}

func fmtD(d time.Duration) string {
	if d < time.Millisecond {
		return fmt.Sprintf("%d µs", d.Microseconds())
	}
	return fmt.Sprintf("%.2f ms", float64(d.Microseconds())/1000)
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}
