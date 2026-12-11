// Package provider defines upstream providers and how their failures are
// classified. The router decides what to do about a failure from its Class
// alone, so every adapter must map its errors onto these classes.
package provider

import (
	"bytes"
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tidwall/gjson"
)

// Upstream is one configured provider account with a pool of keys.
type Upstream interface {
	Name() string
	// NumKeys is the size of the key pool.
	NumKeys() int
	// KeyLabel names key i for logs and usage records. Never the secret.
	KeyLabel(i int) string
	// NextKey returns the index to try first; callers walk forward from it.
	NextKey() int
	// Do POSTs body to path (e.g. "/chat/completions") using key i.
	Do(ctx context.Context, path string, body []byte, key int) (*http.Response, error)
}

// Class is what kind of failure happened.
type Class string

const (
	ClassRateLimited   Class = "rate_limited"   // 429: try another key
	ClassAuth          Class = "auth"           // 401/403: key is bad, try another key
	ClassPayment       Class = "payment"        // 402: key out of credit, try another key
	ClassUpstream5xx   Class = "upstream_5xx"   // 5xx: retry once, then next target
	ClassTimeout       Class = "timeout"        // connect/TTFT/idle timeout: next target
	ClassNetwork       Class = "network"        // connection refused/reset: next target
	ClassContextLength Class = "context_length" // prompt too large: next target
	ClassContentFilter Class = "content_filter" // refused by a safety filter: return
	ClassBadRequest    Class = "bad_request"    // other 4xx: return to client
	ClassCancelled     Class = "cancelled"      // the client went away
)

// KeyLevel reports whether the failure belongs to the key, not the target.
func (c Class) KeyLevel() bool {
	return c == ClassRateLimited || c == ClassAuth || c == ClassPayment
}

// Error is a classified upstream failure.
type Error struct {
	Class      Class
	Status     int    // upstream HTTP status, 0 if none
	Code       string // upstream error code, if it sent one
	Message    string
	RetryAfter time.Duration
}

func (e *Error) Error() string {
	if e.Status > 0 {
		return string(e.Class) + " (" + strconv.Itoa(e.Status) + "): " + e.Message
	}
	return string(e.Class) + ": " + e.Message
}

// FromResponse classifies a non-2xx upstream response with its body.
func FromResponse(status int, h http.Header, body []byte) *Error {
	msg, code := ErrorMessage(body)
	if msg == "" {
		msg = http.StatusText(status)
	}
	e := &Error{Status: status, Code: code, Message: msg, Class: Classify(status, code, msg)}
	if h != nil {
		e.RetryAfter = ParseRetryAfter(h.Get("Retry-After"), time.Now())
	}
	return e
}

// FromErrorBody classifies an error object sent with a 2xx status, such as
// OpenRouter's in-stream {"error":{"code":502,"message":...}} event.
func FromErrorBody(body []byte) *Error {
	msg, code := ErrorMessage(body)
	status := http.StatusBadGateway
	if n, err := strconv.Atoi(code); err == nil && n >= 400 && n < 600 {
		status = n
	}
	return &Error{Status: status, Code: code, Message: msg, Class: Classify(status, code, msg)}
}

// Classify maps a status, error code and message to a Class.
func Classify(status int, code, msg string) Class {
	lc := strings.ToLower(code + " " + msg)
	switch {
	case containsAny(lc, "context_length", "context length", "maximum context", "context window",
		"prompt is too long", "too many tokens", "reduce the length"):
		return ClassContextLength
	case containsAny(lc, "content_filter", "content_policy", "content policy", "safety system"):
		return ClassContentFilter
	}
	switch {
	case status == http.StatusTooManyRequests:
		return ClassRateLimited
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return ClassAuth
	case status == http.StatusPaymentRequired:
		return ClassPayment
	case status == http.StatusRequestTimeout || status == http.StatusGatewayTimeout || status == 524:
		return ClassTimeout
	case status >= 500:
		return ClassUpstream5xx
	default:
		return ClassBadRequest
	}
}

// ErrorMessage pulls message and code out of an OpenAI-style error body.
func ErrorMessage(body []byte) (msg, code string) {
	body = bytes.TrimSpace(body)
	if gjson.ValidBytes(body) {
		r := gjson.ParseBytes(body)
		e := r.Get("error")
		switch {
		case e.IsObject():
			msg, code = e.Get("message").String(), e.Get("code").String()
			if code == "" {
				code = e.Get("type").String()
			}
		case e.Type == gjson.String:
			msg = e.String()
		default:
			msg = r.Get("message").String()
		}
		if msg != "" {
			return truncate(msg), code
		}
	}
	return truncate(string(body)), ""
}

// ParseRetryAfter reads seconds or an HTTP date. Zero means absent or bad.
func ParseRetryAfter(v string, now time.Time) time.Duration {
	if v == "" {
		return 0
	}
	if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n > 0 {
		return time.Duration(n) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil && t.After(now) {
		return t.Sub(now)
	}
	return 0
}

func containsAny(s string, subs ...string) bool {
	for _, x := range subs {
		if strings.Contains(s, x) {
			return true
		}
	}
	return false
}

func truncate(s string) string {
	const max = 1000
	if len(s) > max {
		return s[:max] + "…"
	}
	return s
}
