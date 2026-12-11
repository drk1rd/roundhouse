// Package secret holds a string type that never prints its value.
//
// Provider keys, admin tokens and anything else sensitive should be stored as
// Secret so that a stray log line, %v or JSON dump shows "[REDACTED]" instead
// of the value.
package secret

import "log/slog"

const redacted = "[REDACTED]"

// Secret is a string that redacts itself in logs, fmt output and JSON.
type Secret string

// Reveal returns the raw value. Call it only where the value is sent upstream.
func (s Secret) Reveal() string { return string(s) }

// Empty reports whether the secret has no value.
func (s Secret) Empty() bool { return s == "" }

func (s Secret) String() string   { return redacted }
func (s Secret) GoString() string { return redacted }

// LogValue implements slog.LogValuer.
func (s Secret) LogValue() slog.Value { return slog.StringValue(redacted) }

// MarshalText keeps the value out of JSON, YAML and text encoders.
func (s Secret) MarshalText() ([]byte, error) { return []byte(redacted), nil }
