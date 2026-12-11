// Package secrets resolves secret references in the config file, so keys
// can live in a secret manager instead of environment variables:
//
//	${OPENAI_API_KEY}                                   environment variable
//	${file:/run/secrets/openai}                         a file (Docker and Kubernetes secrets)
//	${vault:secret/openai#api_key}                      HashiCorp Vault KV v2 (VAULT_ADDR, VAULT_TOKEN)
//	${aws-sm:prod/openai#api_key}                       AWS Secrets Manager (the default AWS credentials)
//	${gcp-sm:projects/p/secrets/openai/versions/latest} Google Secret Manager (default Google credentials)
//
// The part after # picks a field when the secret is a JSON object.
package secrets

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"golang.org/x/oauth2/google"
)

// Schemes a reference may use.
var Schemes = []string{"file:", "vault:", "aws-sm:", "gcp-sm:"}

// IsRef reports whether a ${...} name is a secret reference.
func IsRef(name string) bool {
	for _, s := range Schemes {
		if strings.HasPrefix(name, s) {
			return true
		}
	}
	return false
}

// Resolver reads references. Its zero value works; Env defaults to
// os.LookupEnv.
type Resolver struct {
	Env  func(string) (string, bool)
	HTTP *http.Client

	once sync.Once
	sm   *secretsmanager.Client
	smE  error

	mu   sync.Mutex
	errs []string
}

// Errors describes the references that could not be read.
func (r *Resolver) Errors() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.errs, "; ")
}

// Lookup resolves an environment variable or a secret reference. An
// unreadable reference is reported through err; Lookup's bool is false.
func (r *Resolver) Lookup(name string) (string, bool) {
	v, err := r.Resolve(context.Background(), name)
	if err != nil {
		if IsRef(name) {
			r.mu.Lock()
			r.errs = append(r.errs, err.Error())
			r.mu.Unlock()
		}
		return "", false
	}
	return v, true
}

// Resolve resolves one ${...} name.
func (r *Resolver) Resolve(ctx context.Context, name string) (string, error) {
	env := r.Env
	if env == nil {
		env = os.LookupEnv
	}
	if !IsRef(name) {
		v, ok := env(name)
		if !ok {
			return "", fmt.Errorf("environment variable %s is not set", name)
		}
		return v, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	scheme, rest, _ := strings.Cut(name, ":")
	ref, field, _ := strings.Cut(rest, "#")
	var v string
	var err error
	switch scheme {
	case "file":
		var b []byte
		b, err = os.ReadFile(ref) //nolint:gosec // the operator names the file in their own config
		v = strings.TrimRight(string(b), "\r\n")
	case "vault":
		v, err = r.vault(ctx, ref, field)
		field = "" // vault fields are picked from the KV data
	case "aws-sm":
		v, err = r.awsSM(ctx, ref)
	case "gcp-sm":
		v, err = r.gcpSM(ctx, ref)
	}
	if err != nil {
		return "", fmt.Errorf("secret %s: %w", name, err)
	}
	if field != "" {
		var m map[string]any
		if err := json.Unmarshal([]byte(v), &m); err != nil {
			return "", fmt.Errorf("secret %s: not a JSON object, so #%s cannot be picked", name, field)
		}
		f, ok := m[field]
		if !ok {
			return "", fmt.Errorf("secret %s: no field %s", name, field)
		}
		v = fmt.Sprint(f)
	}
	return v, nil
}

func (r *Resolver) client() *http.Client {
	if r.HTTP != nil {
		return r.HTTP
	}
	return &http.Client{Timeout: 15 * time.Second}
}

// vault reads KV v2: "mount/path" becomes /v1/mount/data/path.
func (r *Resolver) vault(ctx context.Context, ref, field string) (string, error) {
	addr := strings.TrimRight(os.Getenv("VAULT_ADDR"), "/")
	if addr == "" {
		return "", errors.New("VAULT_ADDR is not set")
	}
	token := os.Getenv("VAULT_TOKEN")
	if f := os.Getenv("VAULT_TOKEN_FILE"); token == "" && f != "" {
		b, err := os.ReadFile(f) //nolint:gosec // the operator's token file
		if err != nil {
			return "", err
		}
		token = strings.TrimSpace(string(b))
	}
	mount, path, ok := strings.Cut(ref, "/")
	if !ok {
		return "", errors.New("use vault:<mount>/<path>#<field>")
	}
	if !strings.HasPrefix(path, "data/") {
		path = "data/" + path
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, addr+"/v1/"+mount+"/"+path, nil) //nolint:gosec // VAULT_ADDR and the path come from the operator's own environment and config
	if err != nil {
		return "", err
	}
	req.Header.Set("X-Vault-Token", token)
	if ns := os.Getenv("VAULT_NAMESPACE"); ns != "" {
		req.Header.Set("X-Vault-Namespace", ns)
	}
	resp, err := r.client().Do(req) //nolint:gosec // see above
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("vault answered HTTP %d", resp.StatusCode)
	}
	var out struct {
		Data struct {
			Data map[string]any `json:"data"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return "", err
	}
	if field == "" {
		if len(out.Data.Data) != 1 {
			return "", errors.New("the secret has several fields; name one with #field")
		}
		for _, v := range out.Data.Data {
			return fmt.Sprint(v), nil
		}
	}
	v, ok := out.Data.Data[field]
	if !ok {
		return "", fmt.Errorf("no field %s", field)
	}
	return fmt.Sprint(v), nil
}

func (r *Resolver) awsSM(ctx context.Context, id string) (string, error) {
	r.once.Do(func() {
		cfg, err := awsconfig.LoadDefaultConfig(context.Background())
		if err != nil {
			r.smE = err
			return
		}
		r.sm = secretsmanager.NewFromConfig(cfg)
	})
	if r.smE != nil {
		return "", r.smE
	}
	out, err := r.sm.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{SecretId: &id})
	if err != nil {
		return "", err
	}
	if out.SecretString != nil {
		return *out.SecretString, nil
	}
	return string(out.SecretBinary), nil
}

func (r *Resolver) gcpSM(ctx context.Context, name string) (string, error) {
	if !strings.Contains(name, "/versions/") {
		name += "/versions/latest"
	}
	creds, err := google.FindDefaultCredentials(ctx, "https://www.googleapis.com/auth/cloud-platform")
	if err != nil {
		return "", err
	}
	tok, err := creds.TokenSource.Token()
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://secretmanager.googleapis.com/v1/"+name+":access", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	resp, err := r.client().Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("secret manager answered HTTP %d", resp.StatusCode)
	}
	var out struct {
		Payload struct {
			Data string `json:"data"`
		} `json:"payload"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return "", err
	}
	b, err := base64.StdEncoding.DecodeString(out.Payload.Data)
	return string(b), err
}
