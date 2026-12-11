package server

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	fu "github.com/drk1rd/roundhouse/test/fakeupstream"
)

const mediaModels = `
models:
  draw:
    targets: [ { provider: primary, model: img-a }, { provider: backup, model: img-b } ]
  voice:
    targets: [ { provider: primary, model: tts-a } ]
  hear:
    targets: [ { provider: primary, model: stt-a }, { provider: backup, model: stt-b } ]
  rank:
    targets: [ { provider: primary, model: rr-a } ]
`

func (e *env) postMedia(t *testing.T, path, ct string, body []byte) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, e.gw.URL+path, bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+e.key)
	req.Header.Set("Content-Type", ct)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestImagesAudioRerank(t *testing.T) {
	e := setupWith(t, mediaModels, "")
	// Images fail over like chat.
	e.up.Script("img-a", fu.Step{Status: 503, Body: fu.ErrorBody(503, "busy")})
	e.up.Script("img-b", fu.Step{Body: `{"created":1,"data":[{"b64_json":"aGk="}],"usage":{"input_tokens":12,"output_tokens":1000}}`})
	resp := e.postMedia(t, "/v1/images/generations", "application/json", []byte(`{"model":"draw","prompt":"a red bicycle"}`))
	b := readBody(t, resp)
	if resp.StatusCode != 200 || gjson.Get(b, "data.0.b64_json").Str != "aGk=" || resp.Header.Get("X-Gateway-Provider") != "backup" {
		t.Fatalf("images: %d %s", resp.StatusCode, b)
	}
	rec := e.sink.last(t)
	if rec.Endpoint != "images" || rec.PromptTokens != 12 || rec.CompletionTokens != 1000 {
		t.Fatalf("images record %+v", rec)
	}
	if p := e.up.Requests(); !strings.HasSuffix(p[len(p)-1].Path, "/images/generations") {
		t.Fatalf("path %s", p[len(p)-1].Path)
	}

	// Speech returns audio bytes as they are.
	e.up.Script("tts-a", fu.Step{Body: "ID3\x00binary-audio"})
	resp = e.postMedia(t, "/v1/audio/speech", "application/json", []byte(`{"model":"voice","input":"Hello","voice":"alloy"}`))
	b = readBody(t, resp)
	if resp.StatusCode != 200 || b != "ID3\x00binary-audio" {
		t.Fatalf("speech: %d %q", resp.StatusCode, b)
	}
	e.sink.last(t)

	// Transcription: a multipart upload, with its model rewritten for each target.
	var mp bytes.Buffer
	mw := multipart.NewWriter(&mp)
	_ = mw.WriteField("model", "hear")
	fw, _ := mw.CreateFormFile("file", "a.wav")
	_, _ = fw.Write([]byte("RIFF....WAVE"))
	_ = mw.Close()
	e.up.Script("stt-a", fu.Step{Status: 500, Body: fu.ErrorBody(500, "down")})
	e.up.Script("stt-b", fu.Step{Body: `{"text":"hello world","usage":{"type":"tokens","input_tokens":40,"output_tokens":3}}`})
	resp = e.postMedia(t, "/v1/audio/transcriptions", mw.FormDataContentType(), mp.Bytes())
	b = readBody(t, resp)
	if resp.StatusCode != 200 || gjson.Get(b, "text").Str != "hello world" {
		t.Fatalf("transcription: %d %s", resp.StatusCode, b)
	}
	last := e.up.Requests()[len(e.up.Requests())-1]
	if last.Model != "stt-b" || !bytes.Contains(last.Body, []byte("RIFF....WAVE")) {
		t.Fatalf("upstream got model %q body %q", last.Model, last.Body)
	}
	if rec := e.sink.last(t); rec.Endpoint != "transcriptions" || rec.PromptTokens != 40 {
		t.Fatalf("transcription record %+v", rec)
	}

	// Rerank.
	e.up.Script("rr-a", fu.Step{Body: `{"results":[{"index":1,"relevance_score":0.9}],"meta":{"billed_units":{"search_units":1}}}`})
	resp = e.postMedia(t, "/v1/rerank", "application/json", []byte(`{"model":"rank","query":"q","documents":["a","b"]}`))
	if b := readBody(t, resp); resp.StatusCode != 200 || gjson.Get(b, "results.0.index").Int() != 1 {
		t.Fatalf("rerank: %d %s", resp.StatusCode, b)
	}
	e.sink.last(t)

	// A multipart body without a model is refused before any call.
	var bad bytes.Buffer
	bw := multipart.NewWriter(&bad)
	_ = bw.WriteField("language", "en")
	_ = bw.Close()
	resp = e.postMedia(t, "/v1/audio/transcriptions", bw.FormDataContentType(), bad.Bytes())
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Fatalf("no model: %d", resp.StatusCode)
	}
}
