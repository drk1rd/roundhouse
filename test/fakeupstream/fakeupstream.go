// Package fakeupstream is a scriptable OpenAI-compatible server for tests.
// Each upstream model name gets a script of steps; each request takes the
// next step, and the last step repeats.
package fakeupstream

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"time"

	"github.com/tidwall/gjson"
)

// Step is one scripted response.
type Step struct {
	Status  int               // default 200
	Headers map[string]string // e.g. Retry-After
	Body    string            // JSON body (non-stream, or the error body for non-2xx)

	// Streaming. Events are written as "data: <e>\n\n" in order.
	Events     []string
	Comments   int           // keep-alive comments sent before the first event
	Delay      time.Duration // before the response headers
	FirstDelay time.Duration // after headers, before the first event
	DropAfter  int           // if > 0, close the connection after this many events
	Named      bool          // also write "event: <type>" from each event's JSON type, as Anthropic does
	HangAfter  int           // if > 0, go silent after this many events
	Hang       bool          // never respond (until the client gives up)
}

// Request is what the fake received.
type Request struct {
	Model  string
	Auth   string
	Body   []byte
	Path   string // including the query string
	Header http.Header
}

// Server is the fake upstream.
type Server struct {
	extra map[string]http.HandlerFunc
	*httptest.Server
	mu       sync.Mutex
	scripts  map[string][]Step
	pos      map[string]int
	requests []Request
	funcs    map[string]func(int) Step
	calls    map[string]int

	// Models, if set, is served at GET /models (a pricing catalogue).
	Models string
}

// New starts a fake upstream.
func New() *Server {
	s := &Server{scripts: map[string][]Step{}, pos: map[string]int{}}
	s.Server = httptest.NewServer(http.HandlerFunc(s.handle))
	return s
}

// Script sets the responses for an upstream model.
func (s *Server) Script(model string, steps ...Step) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.scripts[model] = steps
	s.pos[model] = 0
}

// ScriptKey sets responses for one model when called with one upstream key
// (the raw key, e.g. "k1"). It takes priority over Script for that key.
func (s *Server) ScriptKey(model, key string, steps ...Step) {
	s.Script(model+"\x00Bearer "+key, steps...)
}

// Func makes every request for model run f instead of a script, for
// randomised chaos tests. f must be safe for concurrent use.
func (s *Server) Func(model string, f func(n int) Step) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.funcs == nil {
		s.funcs = map[string]func(int) Step{}
	}
	s.funcs[model] = f
}

// Count returns how many requests the fake received for model.
func (s *Server) Count(model string) int {
	n := 0
	for _, r := range s.Requests() {
		if r.Model == model {
			n++
		}
	}
	return n
}

// Requests returns everything received so far.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request(nil), s.requests...)
}

// Handle sets a handler for requests whose path contains prefix (files,
// batches...), instead of the model scripts.
func (s *Server) Handle(prefix string, h http.HandlerFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.extra == nil {
		s.extra = map[string]http.HandlerFunc{}
	}
	s.extra[prefix] = h
}

func (s *Server) handle(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	for prefix, h := range s.extra {
		if strings.Contains(r.URL.Path, prefix) {
			s.mu.Unlock()
			h(w, r)
			return
		}
	}
	s.mu.Unlock()
	if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/models") {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, s.Models)
		return
	}
	body, _ := io.ReadAll(r.Body)
	model := gjson.GetBytes(body, "model").String()
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
		r.Body = io.NopCloser(bytes.NewReader(body))
		if err := r.ParseMultipartForm(32 << 20); err == nil {
			model = r.FormValue("model")
		}
	}
	s.mu.Lock()
	auth := r.Header.Get("Authorization")
	if auth == "" { // Anthropic and Azure put the key elsewhere
		auth = r.Header.Get("X-Api-Key") + r.Header.Get("Api-Key")
	}
	s.requests = append(s.requests, Request{Model: model, Auth: auth, Body: body, Path: r.URL.RequestURI(), Header: r.Header.Clone()})
	id := model
	if _, ok := s.scripts[model+"\x00"+auth]; ok {
		id = model + "\x00" + auth
	}
	steps := s.scripts[id]
	var st Step
	if f := s.funcs[model]; f != nil {
		if s.calls == nil {
			s.calls = map[string]int{}
		}
		s.calls[model]++
		n := s.calls[model]
		s.mu.Unlock()
		st, steps = f(n), []Step{{}}
		s.mu.Lock()
	} else if len(steps) > 0 {
		i := s.pos[id]
		if i >= len(steps) {
			i = len(steps) - 1
		}
		st = steps[i]
		s.pos[id]++
	}
	s.mu.Unlock()

	if len(steps) == 0 {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprintf(w, `{"error":{"message":"no script for model %s","code":404}}`, model)
		return
	}
	if st.Hang {
		<-r.Context().Done()
		return
	}
	if !sleep(r, st.Delay) {
		return
	}
	for k, v := range st.Headers {
		w.Header().Set(k, v)
	}
	status := st.Status
	if status == 0 {
		status = http.StatusOK
	}
	stream := gjson.GetBytes(body, "stream").Bool()
	if st.Events == nil || status != http.StatusOK || (!stream && st.Body != "") {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, st.Body)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(status)
	rc := http.NewResponseController(w)
	_ = rc.Flush()
	for range st.Comments {
		_, _ = io.WriteString(w, ": OPENROUTER PROCESSING\n\n")
		_ = rc.Flush()
	}
	if !sleep(r, st.FirstDelay) {
		return
	}
	for i, e := range st.Events {
		if st.DropAfter > 0 && i == st.DropAfter {
			// Abort mid-stream: the client sees an unexpected EOF.
			panic(http.ErrAbortHandler)
		}
		if st.HangAfter > 0 && i == st.HangAfter {
			<-r.Context().Done()
			return
		}
		if st.Named {
			_, _ = io.WriteString(w, "event: "+gjson.Get(e, "type").Str+"\n")
		}
		_, _ = io.WriteString(w, "data: "+e+"\n\n")
		_ = rc.Flush()
	}
}

func sleep(r *http.Request, d time.Duration) bool {
	if d <= 0 {
		return true
	}
	select {
	case <-time.After(d):
		return true
	case <-r.Context().Done():
		return false
	}
}

// AnthropicMessage builds an Anthropic Messages response body.
func AnthropicMessage(text string, in, out int) string {
	return fmt.Sprintf(`{"id":"msg_1","type":"message","role":"assistant","model":"claude","content":[{"type":"text","text":%q}],"stop_reason":"end_turn","usage":{"input_tokens":%d,"output_tokens":%d}}`, text, in, out)
}

// AnthropicStream builds a full Anthropic event stream (use with Named).
func AnthropicStream(words ...string) []string {
	ev := []string{
		`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude","content":[],"usage":{"input_tokens":12,"output_tokens":1}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`{"type":"ping"}`,
	}
	for _, w := range words {
		ev = append(ev, fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":%q}}`, w))
	}
	return append(ev,
		`{"type":"content_block_stop","index":0}`,
		fmt.Sprintf(`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":%d}}`, len(words)),
		`{"type":"message_stop"}`)
}

// AnthropicError builds an Anthropic error body.
func AnthropicError(typ, msg string) string {
	return fmt.Sprintf(`{"type":"error","error":{"type":%q,"message":%q}}`, typ, msg)
}

// Chunk builds a chat.completion.chunk with some content.
func Chunk(content string) string {
	return fmt.Sprintf(`{"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":%q},"finish_reason":null}]}`, content)
}

// FinishChunk builds the chunk that ends the reply.
func FinishChunk() string {
	return `{"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`
}

// UsageChunk builds the include_usage chunk (empty choices).
func UsageChunk(prompt, completion int, cost float64) string {
	return fmt.Sprintf(`{"id":"c1","object":"chat.completion.chunk","choices":[],"usage":{"prompt_tokens":%d,"completion_tokens":%d,"total_tokens":%d,"cost":%g}}`,
		prompt, completion, prompt+completion, cost)
}

// Stream builds a full successful stream.
func Stream(words ...string) []string {
	var ev []string
	for _, w := range words {
		ev = append(ev, Chunk(w))
	}
	return append(ev, FinishChunk(), UsageChunk(10, len(words), 0.0001), "[DONE]")
}

// Completion builds a non-stream response body.
func Completion(content string) string {
	return fmt.Sprintf(`{"id":"r1","object":"chat.completion","model":"x","choices":[{"index":0,"message":{"role":"assistant","content":%q},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":%d,"total_tokens":%d,"cost":0.00025}}`,
		content, len(strings.Fields(content)), 10+len(strings.Fields(content)))
}

// ErrorBody builds an OpenAI-style error body.
func ErrorBody(code int, msg string) string {
	return fmt.Sprintf(`{"error":{"message":%q,"code":%d}}`, msg, code)
}
