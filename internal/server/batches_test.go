package server

import (
	"bytes"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/drk1rd/roundhouse/internal/pricing"
)

// fakeBatchAPI is a provider's Files and Batch API in memory.
type fakeBatchAPI struct {
	mu     sync.Mutex
	files  map[string]string
	status string
	auths  []string
}

func (f *fakeBatchAPI) handler(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.auths = append(f.auths, r.Header.Get("Authorization"))
	w.Header().Set("Content-Type", "application/json")
	p := r.URL.Path
	switch {
	case r.Method == http.MethodPost && strings.HasSuffix(p, "/files"):
		_ = r.ParseMultipartForm(1 << 20)
		file, _, _ := r.FormFile("file")
		b, _ := io.ReadAll(file)
		id := fmt.Sprintf("file-%d", len(f.files)+1)
		f.files[id] = string(b)
		fmt.Fprintf(w, `{"id":%q,"object":"file","purpose":"batch","bytes":%d}`, id, len(b))
	case strings.HasSuffix(p, "/content"):
		w.Header().Set("Content-Type", "application/jsonl")
		id := strings.TrimSuffix(strings.TrimPrefix(p[strings.Index(p, "/files/"):], "/files/"), "/content")
		_, _ = io.WriteString(w, f.files[id])
	case r.Method == http.MethodPost && strings.HasSuffix(p, "/batches"):
		f.status = "in_progress"
		_, _ = io.WriteString(w, `{"id":"batch_1","object":"batch","status":"in_progress","input_file_id":"file-1"}`)
	case strings.Contains(p, "/batches/batch_1"):
		out := ""
		if f.status == "completed" {
			f.files["file-out"] = `{"custom_id":"a","response":{"status_code":200,"body":{"model":"model-a","usage":{"prompt_tokens":1000,"completion_tokens":500}}}}` + "\n" +
				`{"custom_id":"b","response":{"status_code":200,"body":{"model":"model-a","usage":{"prompt_tokens":1000,"completion_tokens":500}}}}` + "\n"
			out = `,"output_file_id":"file-out"`
		}
		fmt.Fprintf(w, `{"id":"batch_1","object":"batch","status":%q%s}`, f.status, out)
	default:
		w.WriteHeader(404)
	}
}

func TestFilesAndBatches(t *testing.T) {
	e := setupFull(t, defaultModels, `reliability: { retry_backoff: 1ms }
batches: { provider: backup }`, true)
	api := &fakeBatchAPI{files: map[string]string{}}
	e.up.Handle("/files", api.handler)
	e.up.Handle("/batches", api.handler)
	e.srv.prices.SetStatic(map[string]map[string]pricing.Price{"backup": {"model-a": {Input: 1e-6, Output: 2e-6}}})

	var mp bytes.Buffer
	mw := multipart.NewWriter(&mp)
	_ = mw.WriteField("purpose", "batch")
	fw, _ := mw.CreateFormFile("file", "in.jsonl")
	_, _ = io.WriteString(fw, `{"custom_id":"a","method":"POST","url":"/v1/chat/completions","body":{"model":"model-a"}}`)
	_ = mw.Close()
	resp := e.postMedia(t, "/v1/files", mw.FormDataContentType(), mp.Bytes())
	b := readBody(t, resp)
	if resp.StatusCode != 200 || gjson.Get(b, "id").Str != "file-1" {
		t.Fatalf("upload: %d %s", resp.StatusCode, b)
	}
	if api.auths[0] != "Bearer kb" {
		t.Fatalf("upload went with %q, want the backup provider's key", api.auths[0])
	}

	resp = e.postMedia(t, "/v1/batches", "application/json", []byte(`{"input_file_id":"file-1","endpoint":"/v1/chat/completions","completion_window":"24h"}`))
	if b := readBody(t, resp); resp.StatusCode != 200 || gjson.Get(b, "id").Str != "batch_1" {
		t.Fatalf("batch: %d %s", resp.StatusCode, b)
	}

	// Another application can't see or use them.
	get := func(key, path string) (int, string) {
		req, _ := http.NewRequest(http.MethodGet, e.gw.URL+path, nil)
		req.Header.Set("Authorization", "Bearer "+key)
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		return r.StatusCode, readBody(t, r)
	}
	if code, b := get(e.limited, "/v1/batches/batch_1"); code != 404 {
		t.Fatalf("another application saw the batch: %d %s", code, b)
	}
	if code, b := get(e.limited, "/v1/files"); code != 200 || gjson.Get(b, "data.#").Int() != 0 {
		t.Fatalf("another application's file list: %d %s", code, b)
	}
	if code, b := get(e.key, "/v1/files"); code != 200 || gjson.Get(b, "data.0.id").Str != "file-1" {
		t.Fatalf("own file list: %d %s", code, b)
	}

	// When the batch completes, reading it records the tokens and the cost
	// at half price: 2 x (1000 x $1 + 500 x $2) per million = $0.004, so $0.002.
	api.mu.Lock()
	api.status = "completed"
	api.mu.Unlock()
	if code, b := get(e.key, "/v1/batches/batch_1"); code != 200 || gjson.Get(b, "status").Str != "completed" {
		t.Fatalf("batch get: %d %s", code, b)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		rec := e.sink.last(t)
		if rec.Endpoint == "batch" {
			if rec.VirtualKey != "svc" || rec.PromptTokens != 2000 || rec.CompletionTokens != 1000 || rec.CostUSD < 0.00199 || rec.CostUSD > 0.00201 {
				t.Fatalf("batch record %+v", rec)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no batch usage recorded")
		}
	}
	// The output file is readable by the batch's owner.
	if code, b := get(e.key, "/v1/files/file-out/content"); code != 200 || !strings.Contains(b, "custom_id") {
		t.Fatalf("output: %d %s", code, b)
	}
}
