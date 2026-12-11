package config

import (
	"github.com/drk1rd/roundhouse/internal/secrets"

	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// interpolate replaces ${VAR} and ${VAR:-default} in every scalar value of the
// YAML tree. It works on parsed scalars, not raw text, so a value containing
// quotes or colons can't break the YAML. "$${" writes a literal "${".
//
// A reference to an unset variable with no default is an error: a missing
// secret must stop startup, not turn into an empty string.
func interpolate(n *yaml.Node, lookup func(string) (string, bool)) error {
	if n.Kind == yaml.ScalarNode {
		if !strings.Contains(n.Value, "${") {
			return nil
		}
		v, err := expand(n.Value, lookup)
		if err != nil {
			return fmt.Errorf("line %d: %w", n.Line, err)
		}
		n.Value = v
		// Let the value's type be resolved again, so "${PORT}" can fill an
		// int field. Quoted scalars stay strings.
		if n.Style&(yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle) == 0 {
			n.Tag = ""
		}
		return nil
	}
	for _, c := range n.Content {
		if err := interpolate(c, lookup); err != nil {
			return err
		}
	}
	return nil
}

func expand(s string, lookup func(string) (string, bool)) (string, error) {
	var b strings.Builder
	for {
		i := strings.Index(s, "${")
		if i < 0 {
			b.WriteString(s)
			return b.String(), nil
		}
		if i > 0 && s[i-1] == '$' { // "$${" escape
			b.WriteString(s[:i-1])
			b.WriteString("${")
			s = s[i+2:]
			continue
		}
		b.WriteString(s[:i])
		end := strings.IndexByte(s[i:], '}')
		if end < 0 {
			return "", fmt.Errorf("unclosed ${ in %q", s)
		}
		expr := s[i+2 : i+end]
		name, def, hasDef := strings.Cut(expr, ":-")
		ref := secrets.IsRef(name)
		if !ref && !validEnvName(name) {
			return "", fmt.Errorf("invalid variable name %q", name)
		}
		v, ok := lookup(name)
		switch {
		case ok && v != "":
			b.WriteString(v)
		case hasDef:
			b.WriteString(def)
		case ref:
			return "", fmt.Errorf("the secret %s could not be read", name)
		default:
			return "", fmt.Errorf("environment variable %s is not set", name)
		}
		s = s[i+end+1:]
	}
}

func validEnvName(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		switch {
		case r == '_', r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z':
		case r >= '0' && r <= '9' && i > 0:
		default:
			return false
		}
	}
	return true
}
