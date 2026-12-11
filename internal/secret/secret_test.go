package secret

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

func TestSecretNeverPrints(t *testing.T) {
	s := Secret("sk-very-secret")
	var buf bytes.Buffer
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("x", "key", s, "struct", struct{ K Secret }{s})
	j, _ := json.Marshal(map[string]Secret{"k": s})
	out := strings.Join([]string{
		buf.String(), string(j), fmt.Sprint(s), fmt.Sprintf("%v %+v %#v %s", s, s, s, s),
	}, "\n")
	if strings.Contains(out, "sk-very-secret") {
		t.Fatalf("secret leaked:\n%s", out)
	}
	if s.Reveal() != "sk-very-secret" {
		t.Fatal("Reveal broken")
	}
}
