// Package apierr writes errors in the OpenAI error format:
//
//	{"error":{"message":"...","type":"...","param":null,"code":"..."}}
//
// Every error Roundhouse returns uses this shape, so OpenAI SDKs raise their
// normal typed exceptions.
package apierr

import (
	"encoding/json"
	"net/http"
	"strconv"
)

// Error types, matching OpenAI's where one exists.
const (
	TypeInvalidRequest    = "invalid_request_error"
	TypeAuthentication    = "authentication_error"
	TypePermission        = "permission_error"
	TypeNotFound          = "not_found_error"
	TypeRateLimit         = "rate_limit_error"
	TypeInsufficientQuota = "insufficient_quota" // OpenAI's type for spent quota
	TypeUpstream          = "upstream_error"
	TypeTimeout           = "timeout_error"
	TypeServer            = "server_error"
)

// Error is an API error with its HTTP status.
type Error struct {
	Status     int     `json:"-"`
	Message    string  `json:"message"`
	Type       string  `json:"type"`
	Param      *string `json:"param"`
	Code       *string `json:"code"`
	RetryAfter int     `json:"-"` // seconds; sets Retry-After when > 0
}

func (e *Error) Error() string { return e.Message }

// New builds an Error. An empty code is sent as null.
func New(status int, typ, code, msg string) *Error {
	e := &Error{Status: status, Type: typ, Message: msg}
	if code != "" {
		e.Code = &code
	}
	return e
}

// WithParam sets the param field.
func (e *Error) WithParam(p string) *Error { e.Param = &p; return e }

// JSON returns the error body.
func (e *Error) JSON() []byte {
	b, _ := json.Marshal(struct {
		Error *Error `json:"error"`
	}{e})
	return b
}

// Write sends e as the response.
func Write(w http.ResponseWriter, e *Error) {
	h := w.Header()
	h.Set("Content-Type", "application/json")
	if e.RetryAfter > 0 {
		h.Set("Retry-After", strconv.Itoa(e.RetryAfter))
	}
	w.WriteHeader(e.Status)
	_, _ = w.Write(e.JSON())
}

// Common errors.

func BadRequest(msg string) *Error {
	return New(http.StatusBadRequest, TypeInvalidRequest, "", msg)
}

func Unauthorized(msg string) *Error {
	return New(http.StatusUnauthorized, TypeAuthentication, "invalid_api_key", msg)
}

func ModelNotFound(model string) *Error {
	return New(http.StatusNotFound, TypeNotFound, "model_not_found",
		"The model `"+model+"` does not exist or you do not have access to it.").WithParam("model")
}

func Internal() *Error {
	return New(http.StatusInternalServerError, TypeServer, "", "Internal server error.")
}
