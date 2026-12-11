// Package anthropic talks to the Anthropic Messages API (api.anthropic.com
// or anything compatible with it).
//
// OpenAI-format chat requests are translated to Messages and back.
// Anthropic-format requests (/v1/messages) pass through untouched, so prompt
// caching, extended thinking and beta features keep working.
package anthropic

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"

	"github.com/drk1rd/roundhouse/internal/config"
	"github.com/drk1rd/roundhouse/internal/keys"
	"github.com/drk1rd/roundhouse/internal/provider"
	"github.com/drk1rd/roundhouse/internal/reqctx"
	"github.com/drk1rd/roundhouse/internal/sse"
	"github.com/drk1rd/roundhouse/internal/translate"
	"github.com/drk1rd/roundhouse/internal/version"
)

const maxBody = 64 << 20

// Client is one Anthropic account.
type Client struct {
	name       string
	baseURL    string
	apiVersion string
	maxTokens  int
	headers    http.Header
	keys       []config.ProviderKey
	pool       *keys.Pool
	http       *http.Client
}

// New builds a client. The key pool's index i must be p.Keys[i].
func New(name string, p config.Provider, pool *keys.Pool) *Client {
	return &Client{
		name: name, baseURL: p.BaseURL, apiVersion: p.APIVersion, maxTokens: p.MaxTokens,
		headers: provider.Headers(p.Headers), keys: p.Keys, pool: pool,
		http: provider.NewHTTPClient(p.Timeouts.Connect.D()),
	}
}

func (c *Client) Name() string     { return c.name }
func (c *Client) Keys() *keys.Pool { return c.pool }

// Chat translates an OpenAI chat request to Messages, and the reply back.
func (c *Client) Chat(ctx context.Context, body []byte, stream bool, key int) (*provider.Response, error) {
	mb, err := translate.ChatToMessages(body, c.maxTokens)
	if err != nil {
		return nil, &provider.Error{Class: provider.ClassBadRequest, Status: http.StatusBadRequest, Message: err.Error()}
	}
	resp, err := c.post(ctx, mb, key, false)
	if err != nil {
		return nil, err
	}
	r := provider.FromHTTP(resp, false)
	if !r.OK() {
		return r, nil
	}
	if stream {
		r.Events = translate.MessagesStreamToChat(sse.NewReader(resp.Body))
		return r, nil
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, err
	}
	if out, err := translate.MessagesResponseToChat(b); err == nil {
		b = out
	} else {
		return nil, fmt.Errorf("anthropic: translating response: %w", err)
	}
	r.Body = io.NopCloser(bytes.NewReader(b))
	return r, nil
}

// Messages passes an Anthropic-format request through (router.MessagesNative).
func (c *Client) Messages(ctx context.Context, body []byte, stream bool, key int) (*provider.Response, error) {
	resp, err := c.post(ctx, body, key, true) //nolint:bodyclose // the caller closes Response.Body
	if err != nil {
		return nil, err
	}
	return provider.FromHTTP(resp, stream), nil
}

// post sends to /v1/messages. Client beta flags are forwarded only for
// native requests, where the client chose them.
func (c *Client) post(ctx context.Context, body []byte, key int, native bool) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/v1/messages", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	for k, v := range c.headers {
		req.Header[k] = v
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "roundhouse/"+version.Version)
	req.Header.Set("Anthropic-Version", c.apiVersion)
	req.Header.Set("X-Api-Key", c.keys[key].Value.Reveal())
	if native {
		if beta := reqctx.From(ctx).AnthropicBeta; beta != "" {
			req.Header.Set("Anthropic-Beta", beta)
		}
	}
	return c.http.Do(req)
}
