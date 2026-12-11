package proxy

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/drk1rd/roundhouse/internal/apierr"
	"github.com/drk1rd/roundhouse/internal/provider"
	"github.com/drk1rd/roundhouse/internal/router"
	"github.com/drk1rd/roundhouse/internal/sse"
	"github.com/drk1rd/roundhouse/internal/usage"
)

// passOp is a non-streaming endpoint sent as it is to providers that have
// it: image generation, speech, transcription and rerank. Model routing,
// failover, limits, budgets and recording work as for chat. Multipart
// uploads (audio files, image edits) travel inside a JSON envelope
// (see wrapMultipart) and are rebuilt for each target.
type passOp struct {
	endpoint string // images | image_edits | speech | transcriptions | translations | rerank
	path     string // the provider path, e.g. /images/generations
	raw      bool   // the reply is not JSON (audio)
}

// Envelope fields for multipart uploads.
const (
	envMultipart   = "_multipart"
	envContentType = "_content_type"
)

func (o passOp) name() string   { return o.endpoint }
func (passOp) streams() bool    { return false }
func (o passOp) rawReply() bool { return o.raw }

func (passOp) supported(up router.Upstream) bool {
	_, ok := up.(router.Passthrough)
	return ok
}

func (passOp) prepare(body []byte, model string, _ bool) ([]byte, error) {
	return sjson.SetBytes(body, "model", model)
}

func (o passOp) call(ctx context.Context, up router.Upstream, body []byte, _ bool, key int) (*provider.Response, error) {
	p := up.(router.Passthrough)
	if mp := gjson.GetBytes(body, envMultipart); mp.Exists() {
		data, ct, err := rebuildMultipart(body)
		if err != nil {
			return nil, &provider.Error{Class: provider.ClassBadRequest, Status: 400, Message: err.Error()}
		}
		return p.Pass(ctx, o.path, ct, data, false, key)
	}
	return p.Pass(ctx, o.path, "application/json", body, false, key)
}

func (passOp) estimate(body []byte) int {
	n := 0
	for _, f := range []string{"prompt", "input", "query", "text"} {
		n += len(gjson.GetBytes(body, f).String()) / 4
	}
	gjson.GetBytes(body, "documents").ForEach(func(_, d gjson.Result) bool {
		n += len(d.String()) / 4
		return true
	})
	return n + 1
}

func (o passOp) bodyError(b []byte) *provider.Error {
	if !o.raw && isErrorChunk(b) {
		return provider.FromErrorBody(b)
	}
	return nil
}

// usage reads whatever the provider reports: OpenAI-style prompt and
// completion tokens, input and output tokens (images, newer audio models),
// total tokens, or Cohere's billed search units.
func (o passOp) usage(b []byte, rec *usage.Record) {
	if o.raw {
		return
	}
	u := gjson.GetBytes(b, "usage")
	first := func(names ...string) int64 {
		for _, n := range names {
			if v := u.Get(n).Int(); v > 0 {
				return v
			}
		}
		return 0
	}
	rec.PromptTokens = first("prompt_tokens", "input_tokens", "total_tokens")
	rec.CompletionTokens = first("completion_tokens", "output_tokens")
	if su := gjson.GetBytes(b, "meta.billed_units.search_units").Int(); su > 0 && rec.PromptTokens == 0 {
		rec.PromptTokens = su
	}
	readCost(u, rec)
}

func (passOp) firstError(*sse.Event) *provider.Error             { return nil }
func (passOp) forward(*exec, *sse.Writer, *sse.Event) bool       { return true }
func (passOp) complete(*exec, *sse.Writer) bool                  { return true }
func (passOp) streamError(*sse.Writer, *apierr.Error) error      { return nil }
func (passOp) writeError(w http.ResponseWriter, e *apierr.Error) { apierr.Write(w, e) }

// wrapMultipart turns a multipart upload into the JSON envelope serve
// works with: {"model": ..., "_multipart": base64, "_content_type": ...}.
func wrapMultipart(r *http.Request, limit int64) ([]byte, *apierr.Error) {
	raw, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, limit))
	if err != nil {
		return nil, apierr.New(http.StatusRequestEntityTooLarge, apierr.TypeInvalidRequest, "request_too_large", "The upload is too large.")
	}
	ct := r.Header.Get("Content-Type")
	_, params, err := mime.ParseMediaType(ct)
	if err != nil || params["boundary"] == "" {
		return nil, apierr.BadRequest("Send this endpoint multipart/form-data.")
	}
	mr := multipart.NewReader(bytes.NewReader(raw), params["boundary"])
	model := ""
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, apierr.BadRequest("Could not read the multipart body.")
		}
		if part.FormName() == "model" {
			b, _ := io.ReadAll(io.LimitReader(part, 512))
			model = strings.TrimSpace(string(b))
		}
		_ = part.Close()
	}
	if model == "" {
		return nil, apierr.BadRequest("`model` is required.").WithParam("model")
	}
	env, _ := sjson.SetBytes([]byte(`{}`), "model", model)
	env, _ = sjson.SetBytes(env, envMultipart, base64.StdEncoding.EncodeToString(raw))
	env, _ = sjson.SetBytes(env, envContentType, ct)
	return env, nil
}

// rebuildMultipart writes the envelope's upload again with its model field
// set to the envelope's (the target's) model.
func rebuildMultipart(env []byte) ([]byte, string, error) {
	raw, err := base64.StdEncoding.DecodeString(gjson.GetBytes(env, envMultipart).Str)
	if err != nil {
		return nil, "", err
	}
	_, params, err := mime.ParseMediaType(gjson.GetBytes(env, envContentType).Str)
	if err != nil {
		return nil, "", err
	}
	model := gjson.GetBytes(env, "model").Str
	mr := multipart.NewReader(bytes.NewReader(raw), params["boundary"])
	var out bytes.Buffer
	mw := multipart.NewWriter(&out)
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, "", err
		}
		w, err := mw.CreatePart(part.Header)
		if err != nil {
			return nil, "", err
		}
		if part.FormName() == "model" {
			_, _ = io.WriteString(w, model)
		} else if _, err := io.Copy(w, part); err != nil {
			return nil, "", err
		}
		_ = part.Close()
	}
	if err := mw.Close(); err != nil {
		return nil, "", err
	}
	return out.Bytes(), mw.FormDataContentType(), nil
}

// Images handles POST /v1/images/generations.
func (h *Handler) Images(w http.ResponseWriter, r *http.Request) {
	h.serve(w, r, passOp{endpoint: "images", path: "/images/generations"})
}

// ImageEdits handles POST /v1/images/edits (multipart).
func (h *Handler) ImageEdits(w http.ResponseWriter, r *http.Request) {
	h.serveMultipart(w, r, passOp{endpoint: "image_edits", path: "/images/edits"})
}

// Speech handles POST /v1/audio/speech; the reply is audio.
func (h *Handler) Speech(w http.ResponseWriter, r *http.Request) {
	h.serve(w, r, passOp{endpoint: "speech", path: "/audio/speech", raw: true})
}

// Transcriptions handles POST /v1/audio/transcriptions (multipart).
func (h *Handler) Transcriptions(w http.ResponseWriter, r *http.Request) {
	h.serveMultipart(w, r, passOp{endpoint: "transcriptions", path: "/audio/transcriptions"})
}

// Translations handles POST /v1/audio/translations (multipart).
func (h *Handler) Translations(w http.ResponseWriter, r *http.Request) {
	h.serveMultipart(w, r, passOp{endpoint: "translations", path: "/audio/translations"})
}

// Rerank handles POST /v1/rerank (Cohere, Jina, vLLM and others).
func (h *Handler) Rerank(w http.ResponseWriter, r *http.Request) {
	h.serve(w, r, passOp{endpoint: "rerank", path: "/rerank"})
}

func (h *Handler) serveMultipart(w http.ResponseWriter, r *http.Request, o passOp) {
	env, aerr := wrapMultipart(r, h.MaxBodyBytes)
	if aerr != nil {
		apierr.Write(w, aerr)
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(env))
	r.ContentLength = int64(len(env))
	h.serve(w, r, o)
}
