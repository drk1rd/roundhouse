package proxy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/drk1rd/roundhouse/internal/cache"
	"github.com/drk1rd/roundhouse/internal/reqctx"
	"github.com/drk1rd/roundhouse/internal/router"
	"github.com/drk1rd/roundhouse/internal/semcache"
	"github.com/drk1rd/roundhouse/internal/usage"
)

// semanticQuery is a prompt's place in the semantic cache.
type semanticQuery struct {
	scope string
	vec   []float32
}

// maxEmbedChars bounds the text embedded for a prompt (its end is kept:
// the latest turns matter most).
const maxEmbedChars = 8000

// semanticScope keys answers by model, application (unless the model's
// cache is global), endpoint and every request field other than the
// conversation, so a cached answer is only reused for the same settings
// (tools, temperature, response format...).
func semanticScope(keyScope, alias, endpoint string, body []byte) string {
	for _, f := range []string{"messages", "system", "user", "metadata", "stream", "stream_options", "model"} {
		if b, err := sjson.DeleteBytes(body, f); err == nil {
			body = b
		}
	}
	sum := sha256.Sum256(body)
	return alias + "|" + keyScope + "|" + endpoint + "|" + hex.EncodeToString(sum[:8])
}

// promptText is what gets embedded: every turn, with its role.
func promptText(body []byte) string {
	var sb strings.Builder
	if sys := gjson.GetBytes(body, "system"); sys.Exists() { // Anthropic format
		sb.WriteString("system: " + flatten(sys) + "\n")
	}
	gjson.GetBytes(body, "messages").ForEach(func(_, m gjson.Result) bool {
		sb.WriteString(m.Get("role").Str + ": " + flatten(m.Get("content")) + "\n")
		return true
	})
	s := sb.String()
	if len(s) > maxEmbedChars {
		s = s[len(s)-maxEmbedChars:]
	}
	return s
}

func flatten(c gjson.Result) string {
	if c.Type == gjson.String {
		return c.Str
	}
	var parts []string
	c.ForEach(func(_, p gjson.Result) bool {
		if t := p.Get("text"); t.Exists() {
			parts = append(parts, t.Str)
		}
		return true
	})
	return strings.Join(parts, " ")
}

// semanticLookup embeds the prompt and looks for a close enough answer.
// Any failure means no semantic caching for this request.
func (h *Handler) semanticLookup(r *http.Request, o op, route *router.Route, body []byte) (*semanticQuery, *semcache.Entry, float64) {
	mc := route.Model.Cache
	if h.Semantic == nil || mc == nil || mc.Semantic == nil || (o.name() != "chat" && o.name() != "messages") {
		return nil, nil, 0
	}
	text := strings.TrimSpace(promptText(body))
	if text == "" {
		return nil, nil, 0
	}
	vec, err := h.embed(r, mc.Semantic.EmbeddingModel, text)
	if err != nil {
		h.Log.Warn("semantic cache: embedding the prompt failed", "model", mc.Semantic.EmbeddingModel, "err", err)
		return nil, nil, 0
	}
	scope := reqctx.From(r.Context()).Key.Name
	if mc.Scope == "global" {
		scope = "*"
	}
	q := &semanticQuery{scope: semanticScope(scope, route.Alias, o.name(), body), vec: vec}
	threshold := mc.Semantic.Threshold
	if threshold == 0 {
		threshold = 0.95
	}
	e, sim := h.Semantic.Search(q.scope, vec, threshold, time.Now())
	return q, e, sim
}

// embed gets an embedding through this gateway's own embeddings endpoint,
// so the call has failover, limits and cost accounting like any other. It
// is recorded under the same application.
func (h *Handler) embed(r *http.Request, model, text string) ([]float32, error) {
	reqBody, _ := sjson.SetBytes([]byte(`{}`), "model", model)
	reqBody, _ = sjson.SetBytes(reqBody, "input", text)
	info := reqctx.From(r.Context())
	sub := &reqctx.Info{ID: reqctx.NewID(), TraceID: info.TraceID, Key: info.Key, Tags: info.Tags, Internal: true}
	ctx, cancel := context.WithTimeout(reqctx.With(r.Context(), sub), 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "/v1/embeddings", bytes.NewReader(reqBody))
	if err != nil {
		return nil, err
	}
	req.RemoteAddr, req.Header = r.RemoteAddr, http.Header{"User-Agent": {"roundhouse-semantic-cache"}}
	bw := &bufferWriter{header: http.Header{}, status: http.StatusOK}
	h.serve(bw, req, embeddingsOp{})
	if bw.status != http.StatusOK {
		return nil, errors.New("embeddings answered " + strconv.Itoa(bw.status) + ": " + gjson.GetBytes(bw.buf.Bytes(), "error.message").Str)
	}
	arr := gjson.GetBytes(bw.buf.Bytes(), "data.0.embedding").Array()
	if len(arr) == 0 {
		return nil, errors.New("embeddings returned no vector")
	}
	v := make([]float32, len(arr))
	for i, x := range arr {
		v[i] = float32(x.Float())
	}
	return semcache.Normalize(v), nil
}

// serveSemantic answers from a semantic cache entry.
func (h *Handler) serveSemantic(w http.ResponseWriter, rec *usage.Record, e *semcache.Entry, sim float64) {
	w.Header().Set("X-Gateway-Cache-Similarity", strconv.FormatFloat(sim, 'f', 4, 64))
	h.serveCached(w, rec, &cache.Entry{Body: e.Body, Provider: e.Provider, UpstreamModel: e.UpstreamModel, CreatedAt: e.CreatedAt}, "semantic-hit")
}

// semanticStore keeps a fresh answer for prompts like this one.
func (h *Handler) semanticStore(route *router.Route, rec *usage.Record, body []byte, q *semanticQuery) {
	if q == nil || body == nil || rec.Status != usage.StatusOK || rec.HTTPStatus != http.StatusOK {
		return
	}
	now := time.Now()
	e := &semcache.Entry{Vec: q.vec, Body: body, Provider: rec.Provider, UpstreamModel: rec.UpstreamModel,
		CreatedAt: now, ExpiresAt: now.Add(route.Model.Cache.TTL.D())}
	go h.Semantic.Add(context.Background(), q.scope, e)
}

// bufferWriter collects a response in memory.
type bufferWriter struct {
	header http.Header
	status int
	buf    bytes.Buffer
}

func (b *bufferWriter) Header() http.Header         { return b.header }
func (b *bufferWriter) WriteHeader(code int)        { b.status = code }
func (b *bufferWriter) Write(p []byte) (int, error) { return b.buf.Write(p) }
