package catalog

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/drk1rd/roundhouse/internal/config"
	"github.com/drk1rd/roundhouse/internal/secret"
)

// MCPServer is a stored MCP server. Header values are never returned, only
// a hint of each.
type MCPServer struct {
	Name        string            `json:"name"`
	URL         string            `json:"url"`
	HeaderHints map[string]string `json:"headers"` // header -> hint of its value
	Tools       []string          `json:"tools"`
	CreatedAt   time.Time         `json:"created_at,omitzero"`
	UpdatedAt   time.Time         `json:"updated_at,omitzero"`
}

// MCPSpec is what an admin sends to add or change an MCP server. Headers
// nil keeps the stored ones when updating; an empty map removes them.
type MCPSpec struct {
	URL     string             `json:"url"`
	Headers *map[string]string `json:"headers"`
	Tools   []string           `json:"tools"`
}

// MCPServers lists the stored MCP servers.
func (s *Store) MCPServers(ctx context.Context, q Querier) ([]MCPServer, error) {
	rows, err := q.Query(ctx, `SELECT name, url, header_hint, tools, created_at, updated_at FROM mcp_servers ORDER BY name`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (MCPServer, error) {
		var m MCPServer
		err := r.Scan(&m.Name, &m.URL, &m.HeaderHints, &m.Tools, &m.CreatedAt, &m.UpdatedAt)
		return m, err
	})
}

// LoadMCP returns the stored servers with their headers decrypted.
func (s *Store) LoadMCP(ctx context.Context, q Querier) (map[string]config.MCPServer, error) {
	rows, err := q.Query(ctx, `SELECT name, url, headers, tools FROM mcp_servers`)
	if err != nil {
		return nil, err
	}
	type row struct {
		name, url string
		headers   []byte
		tools     []string
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
		var x row
		return x, r.Scan(&x.name, &x.url, &x.headers, &x.tools)
	})
	if err != nil {
		return nil, err
	}
	out := map[string]config.MCPServer{}
	for _, x := range list {
		m := config.MCPServer{URL: x.url, Tools: x.tools, Headers: map[string]secret.Secret{}}
		if len(x.headers) > 0 {
			if s.Sealer == nil {
				return nil, fmt.Errorf("the database has MCP server credentials but server.secret_key is not set")
			}
			plain, err := s.Sealer.Open(x.headers, "mcp/"+x.name)
			if err != nil {
				return nil, fmt.Errorf("mcp server %s: %w", x.name, err)
			}
			var h map[string]string
			if err := json.Unmarshal(plain, &h); err != nil {
				return nil, err
			}
			for k, v := range h {
				m.Headers[k] = secret.Secret(v)
			}
		}
		out[x.name] = m
	}
	return out, nil
}

// PutMCP adds or changes an MCP server.
func (s *Store) PutMCP(ctx context.Context, tx pgx.Tx, name string, spec MCPSpec, create bool) error {
	tools := spec.Tools
	if tools == nil {
		tools = []string{}
	}
	var sealed []byte
	hints := map[string]string{}
	if spec.Headers != nil && len(*spec.Headers) > 0 {
		if s.Sealer == nil {
			return ErrNoSecret
		}
		plain, err := json.Marshal(*spec.Headers)
		if err != nil {
			return err
		}
		if sealed, err = s.Sealer.Seal(plain, "mcp/"+name); err != nil {
			return err
		}
		for k, v := range *spec.Headers {
			hints[k] = Hint(v)
		}
	}
	if create {
		_, err := tx.Exec(ctx, `INSERT INTO mcp_servers (name, url, headers, header_hint, tools) VALUES ($1, $2, $3, $4, $5)`,
			name, spec.URL, sealed, hints, tools)
		return mapErr(err)
	}
	var tag interface{ RowsAffected() int64 }
	var err error
	if spec.Headers == nil {
		tag, err = tx.Exec(ctx, `UPDATE mcp_servers SET url = $2, tools = $3, updated_at = now() WHERE name = $1`, name, spec.URL, tools)
	} else {
		tag, err = tx.Exec(ctx, `UPDATE mcp_servers SET url = $2, tools = $3, headers = $4, header_hint = $5, updated_at = now() WHERE name = $1`,
			name, spec.URL, tools, sealed, hints)
	}
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteMCP removes an MCP server.
func (s *Store) DeleteMCP(ctx context.Context, tx pgx.Tx, name string) error {
	tag, err := tx.Exec(ctx, `DELETE FROM mcp_servers WHERE name = $1`, name)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
