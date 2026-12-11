// Package openaicompat talks to any API shaped like OpenAI's: OpenRouter,
// OpenAI, Gemini's /v1beta/openai endpoint, Groq, Together, DeepSeek, Mistral,
// xAI, vLLM, Ollama and so on. Bodies pass through as raw bytes.
package openaicompat

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"time"

	"github.com/drk1rd/roundhouse/internal/config"
	"github.com/drk1rd/roundhouse/internal/keys"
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
}

// New builds a Client with its own tuned connection pool. The key pool's
// index i must be p.Keys[i].
func New(name string, p config.Provider, pool *keys.Pool) *Client {
	dialer := &net.Dialer{Timeout: p.Timeouts.Connect.D(), KeepAlive: 30 * time.Second}
	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          1024,
		MaxIdleConnsPerHost:   256,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   p.Timeouts.Connect.D(),
		ExpectContinueTimeout: time.Second,
	}
	h := http.Header{}
	for k, v := range p.Headers {
		h.Set(k, v)
	}
	return &Client{
		name:    name,
		baseURL: p.BaseURL,
		headers: h,
		keys:    p.Keys,
		pool:    pool,
		// No client timeout: streams can run for minutes. The router bounds
		// every attempt with a context instead.
		http: &http.Client{Transport: tr},
	}
}

// Name is the provider name from the config.
func (c *Client) Name() string { return c.name }

// Keys is the provider's key pool.
func (c *Client) Keys() *keys.Pool { return c.pool }

// Do sends one request. The key goes in the Authorization header only.
func (c *Client) Do(ctx context.Context, path string, body []byte, key int) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	for k, v := range c.headers {
		req.Header[k] = v
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "roundhouse/"+version.Version)
	req.Header.Set("Authorization", "Bearer "+c.keys[key].Value.Reveal())
	return c.http.Do(req)
}
