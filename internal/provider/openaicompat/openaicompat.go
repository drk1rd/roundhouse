// Package openaicompat talks to any API shaped like OpenAI's: OpenRouter,
// OpenAI, Gemini's /v1beta/openai endpoint, Groq, Together, DeepSeek, Mistral,
// xAI, vLLM, Ollama and so on. Bodies pass through as raw bytes.
package openaicompat

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"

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

	// Vertex AI: each "key" is a Google service-account JSON; with none,
	// the machine's default credentials are used. Tokens are refreshed
	// automatically.
	tokens []oauth2.TokenSource
}

// New builds a Client with its own tuned connection pool. The key pool's
// index i must be p.Keys[i].
func New(name string, p config.Provider, pool *keys.Pool) *Client {
	c := &Client{
		name:       name,
		baseURL:    p.BaseURL,
		headers:    provider.Headers(p.Headers),
		keys:       p.Keys,
		pool:       pool,
		http:       provider.NewHTTPClient(p.Timeouts.Connect.D()),
		azure:      p.Type == "azure_openai",
		apiVersion: p.APIVersion,
	}
	if p.Type == "vertex" {
		c.tokens = vertexTokens(p)
	}
	return c
}

const cloudPlatform = "https://www.googleapis.com/auth/cloud-platform"

// vertexTokens builds one token source per service account, or one from
// the default credentials (GOOGLE_APPLICATION_CREDENTIALS, workload
// identity, the metadata server). Errors surface on the first call.
func vertexTokens(p config.Provider) []oauth2.TokenSource {
	if len(p.Keys) == 0 {
		return []oauth2.TokenSource{&lazyDefault{}}
	}
	out := make([]oauth2.TokenSource, len(p.Keys))
	for i, k := range p.Keys {
		creds, err := google.CredentialsFromJSONWithType(context.Background(), []byte(k.Value.Reveal()), google.ServiceAccount, cloudPlatform)
		if err != nil {
			out[i] = errSource{fmt.Errorf("service account %s: %w", k.Label, err)}
			continue
		}
		out[i] = oauth2.ReuseTokenSource(nil, creds.TokenSource)
	}
	return out
}

type errSource struct{ err error }

func (e errSource) Token() (*oauth2.Token, error) { return nil, e.err }

// lazyDefault finds the default credentials on first use.
type lazyDefault struct {
	once sync.Once
	ts   oauth2.TokenSource
	err  error
}

func (l *lazyDefault) Token() (*oauth2.Token, error) {
	l.once.Do(func() {
		creds, err := google.FindDefaultCredentials(context.Background(), cloudPlatform)
		if err != nil {
			l.err = err
			return
		}
		l.ts = oauth2.ReuseTokenSource(nil, creds.TokenSource)
	})
	if l.err != nil {
		return nil, l.err
	}
	return l.ts.Token()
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

// Pass sends a request to any path (images, audio, rerank) with its own
// content type. It implements router.Passthrough.
func (c *Client) Pass(ctx context.Context, path, contentType string, body []byte, stream bool, key int) (*provider.Response, error) {
	resp, err := c.Raw(ctx, http.MethodPost, path, contentType, bytes.NewReader(body), gjson.GetBytes(body, "model").Str, key) //nolint:bodyclose // the caller closes Response.Body
	if err != nil {
		return nil, err
	}
	return provider.FromHTTP(resp, stream), nil
}

// Raw sends any method and body (files, batches). model is the Azure
// deployment for model-scoped paths; empty otherwise.
func (c *Client) Raw(ctx context.Context, method, path, contentType string, body io.Reader, model string, key int) (*http.Response, error) {
	u := c.baseURL + path
	if c.azure {
		if model != "" {
			u = c.baseURL + "/openai/deployments/" + url.PathEscape(model) + path
		} else {
			u = c.baseURL + "/openai" + path
		}
		sep := "?"
		if strings.Contains(path, "?") {
			sep = "&"
		}
		u += sep + "api-version=" + url.QueryEscape(c.apiVersion)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, err
	}
	for k, v := range c.headers {
		req.Header[k] = v
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("User-Agent", "roundhouse/"+version.Version)
	if err := c.auth(req, key); err != nil {
		return nil, err
	}
	return c.http.Do(req)
}

func (c *Client) auth(req *http.Request, key int) error {
	switch {
	case c.tokens != nil:
		tok, err := c.tokens[key].Token()
		if err != nil {
			return &provider.Error{Class: provider.ClassAuth, Message: "Google credentials: " + err.Error()}
		}
		req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	case c.azure:
		req.Header.Set("Api-Key", c.keys[key].Value.Reveal())
	default:
		req.Header.Set("Authorization", "Bearer "+c.keys[key].Value.Reveal())
	}
	return nil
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
	if err := c.auth(req, key); err != nil {
		return nil, err
	}
	return c.http.Do(req)
}
