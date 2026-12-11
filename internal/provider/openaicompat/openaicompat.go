// Package openaicompat talks to any API shaped like OpenAI's: OpenRouter,
// OpenAI, Gemini's /v1beta/openai endpoint, Groq, Together, DeepSeek, Mistral,
// xAI, vLLM, Ollama and so on. Bodies pass through as raw bytes.
package openaicompat

import (
	"bytes"
	"context"
	"net/http"
	"net/url"

	"github.com/tidwall/gjson"

	"github.com/drk1rd/roundhouse/internal/config"
	"github.com/drk1rd/roundhouse/internal/keys"
	"github.com/drk1rd/roundhouse/internal/provider"
	"github.com/drk1rd/roundhouse/internal/version"
)

// Client is one provider account.
type Client struct {
	name    string
	baseURL string
	headers http.Header
	keys    []config.ProviderKey
	pool    *keys.Pool
	http    *http.Client

	// Azure OpenAI: the model is the deployment, which goes in the path;
	// the key goes in the api-key header.
	azure      bool
	apiVersion string
}

// New builds a Client with its own tuned connection pool. The key pool's
// index i must be p.Keys[i].
func New(name string, p config.Provider, pool *keys.Pool) *Client {
	return &Client{
		name:       name,
		baseURL:    p.BaseURL,
		headers:    provider.Headers(p.Headers),
		keys:       p.Keys,
		pool:       pool,
		http:       provider.NewHTTPClient(p.Timeouts.Connect.D()),
		azure:      p.Type == "azure_openai",
		apiVersion: p.APIVersion,
	}
}

// Name is the provider name from the config.
func (c *Client) Name() string { return c.name }

// Keys is the provider's key pool.
func (c *Client) Keys() *keys.Pool { return c.pool }

// Chat implements router.Upstream.
func (c *Client) Chat(ctx context.Context, body []byte, stream bool, key int) (*provider.Response, error) {
	return c.post(ctx, "/chat/completions", body, stream, key)
}

// Embeddings implements router.Embedder.
func (c *Client) Embeddings(ctx context.Context, body []byte, key int) (*provider.Response, error) {
	return c.post(ctx, "/embeddings", body, false, key)
}

// Responses implements router.ResponsesNative. Providers without the
// Responses API answer 404, which is returned to the client.
func (c *Client) Responses(ctx context.Context, body []byte, stream bool, key int) (*provider.Response, error) {
	return c.post(ctx, "/responses", body, stream, key)
}

func (c *Client) post(ctx context.Context, path string, body []byte, stream bool, key int) (*provider.Response, error) {
	resp, err := c.Do(ctx, path, body, key) //nolint:bodyclose // the caller closes Response.Body
	if err != nil {
		return nil, err
	}
	return provider.FromHTTP(resp, stream), nil
}

// Do sends one request. The key goes in a header only, never the URL.
func (c *Client) Do(ctx context.Context, path string, body []byte, key int) (*http.Response, error) {
	u := c.baseURL + path
	if c.azure {
		// {endpoint}/openai/deployments/{deployment}/chat/completions?api-version=...
		deployment := gjson.GetBytes(body, "model").Str
		u = c.baseURL + "/openai/deployments/" + url.PathEscape(deployment) + path + "?api-version=" + url.QueryEscape(c.apiVersion)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	for k, v := range c.headers {
		req.Header[k] = v
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "roundhouse/"+version.Version)
	if c.azure {
		req.Header.Set("Api-Key", c.keys[key].Value.Reveal())
	} else {
		req.Header.Set("Authorization", "Bearer "+c.keys[key].Value.Reveal())
	}
	return c.http.Do(req)
}
