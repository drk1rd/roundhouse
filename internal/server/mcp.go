package server

import (
	"context"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/drk1rd/roundhouse/internal/apierr"
	"github.com/drk1rd/roundhouse/internal/catalog"
	"github.com/drk1rd/roundhouse/internal/config"
	"github.com/drk1rd/roundhouse/internal/mcp"
	"github.com/drk1rd/roundhouse/internal/secret"
	"github.com/drk1rd/roundhouse/internal/version"
)

// newMCPGateway builds the MCP gateway with the config file's servers.
func (s *Server) newMCPGateway() *mcp.Gateway {
	g := &mcp.Gateway{Sink: s.api.Sink, Log: s.log, Version: version.Version}
	if pol := s.api.Payloads; pol != nil {
		g.Payloads = func(key string) (bool, int) { return pol.Applies(key, "mcp") }
	}
	g.Replace(mcpUpstreams(s.cfg.MCPServers, nil))
	return g
}

var mcpHTTP = &http.Client{Timeout: 10 * time.Minute}

// mcpUpstreams merges the config file's servers with the database's (the
// file wins on a name clash) into gateway upstreams.
func mcpUpstreams(file, db map[string]config.MCPServer) map[string]*mcp.Upstream {
	out := map[string]*mcp.Upstream{}
	add := func(name string, m config.MCPServer) {
		out[name] = &mcp.Upstream{Name: name, URL: m.URL, Headers: m.Headers, Allowed: m.Tools, HTTP: mcpHTTP}
	}
	for n, m := range db {
		add(n, m)
	}
	for n, m := range file {
		add(n, m)
	}
	return out
}

// reloadMCP loads the database's MCP servers and installs them.
func (s *Server) reloadMCP(ctx context.Context) error {
	if s.catalog == nil {
		return nil
	}
	db, err := s.catalog.LoadMCP(ctx, s.db)
	if err != nil {
		return err
	}
	s.mcp.Replace(mcpUpstreams(s.cfg.MCPServers, db))
	return nil
}

func (s *Server) registerMCPSettings(mux *http.ServeMux) {
	h := func(pattern string, f http.HandlerFunc) { mux.Handle(pattern, s.admin(f)) }
	h("GET /admin/api/settings/mcp", s.listMCP)
	h("POST /admin/api/settings/mcp/{name}/refresh", s.refreshMCP)
	h("POST /admin/api/settings/test-mcp", s.testMCP)
	if s.catalog == nil {
		return
	}
	h("POST /admin/api/settings/mcp", s.createMCP)
	h("PUT /admin/api/settings/mcp/{name}", s.updateMCP)
	h("DELETE /admin/api/settings/mcp/{name}", s.deleteMCP)
}

type mcpView struct {
	mcp.Status
	Source  string            `json:"source"` // config | db
	Headers map[string]string `json:"headers"`
	Allowed []string          `json:"allowed_tools"`
}

func (s *Server) listMCP(w http.ResponseWriter, r *http.Request) {
	hints := map[string]map[string]string{}
	source := map[string]string{}
	for n, m := range s.cfg.MCPServers {
		source[n] = "config"
		hints[n] = map[string]string{}
		for k, v := range m.Headers {
			hints[n][k] = catalog.Hint(v.Reveal())
		}
	}
	if s.catalog != nil {
		list, err := s.catalog.MCPServers(r.Context(), s.db)
		if err != nil {
			s.dbFail(w, err)
			return
		}
		for _, m := range list {
			if _, ok := source[m.Name]; !ok {
				source[m.Name] = "db"
				hints[m.Name] = m.HeaderHints
			}
		}
	}
	out := []mcpView{}
	for _, u := range s.mcp.Servers() {
		if r.URL.Query().Get("refresh") == "1" {
			ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
			_, _ = u.Tools(ctx, true)
			cancel()
		}
		v := mcpView{Status: u.Status(), Source: source[u.Name], Headers: hints[u.Name], Allowed: append([]string{}, u.Allowed...)}
		if v.Headers == nil {
			v.Headers = map[string]string{}
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	writeJSON(w, http.StatusOK, map[string]any{"data": out, "can_edit": s.catalog != nil, "can_store_secrets": s.catalog != nil && s.catalog.Sealer != nil})
}

type mcpInput struct {
	Name    string             `json:"name"`
	URL     string             `json:"url"`
	Headers *map[string]string `json:"headers"`
	Tools   []string           `json:"tools"`
}

func (in *mcpInput) check(creating bool) *apierr.Error {
	if creating && (!nameRe.MatchString(in.Name) || strings.Contains(in.Name, mcp.Sep)) {
		return apierr.BadRequest("name: use 1-63 lowercase letters, digits, '-' or '_' (no double underscore).").WithParam("name")
	}
	u, err := url.Parse(strings.TrimSpace(in.URL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return apierr.BadRequest("url: must be an http or https URL.").WithParam("url")
	}
	in.URL = u.String()
	if in.Headers != nil {
		for k, v := range *in.Headers {
			if k == "" || strings.ContainsAny(k, " :\r\n") || strings.ContainsAny(v, "\r\n") {
				return apierr.BadRequest("headers: invalid header " + k).WithParam("headers")
			}
		}
	}
	return nil
}

func (s *Server) mcpChange(w http.ResponseWriter, r *http.Request, f func(tx pgx.Tx) error) bool {
	err := s.catalog.Tx(r.Context(), f)
	if !s.catalogResult(w, err, "mcp_server") {
		return false
	}
	if err := s.reloadMCP(r.Context()); err != nil {
		s.dbFail(w, err)
		return false
	}
	if s.shared != nil {
		s.shared.PublishKeysChanged(context.Background())
	}
	return true
}

func (s *Server) createMCP(w http.ResponseWriter, r *http.Request) {
	var in mcpInput
	if !decodeBody(w, r, &in) {
		return
	}
	if e := in.check(true); e != nil {
		apierr.Write(w, e)
		return
	}
	if _, ok := s.cfg.MCPServers[in.Name]; ok {
		apierr.Write(w, conflict("mcp_server_exists", "An MCP server named "+in.Name+" is defined in the config file."))
		return
	}
	if !s.mcpChange(w, r, func(tx pgx.Tx) error {
		return s.catalog.PutMCP(r.Context(), tx, in.Name, catalog.MCPSpec{URL: in.URL, Headers: in.Headers, Tools: in.Tools}, true)
	}) {
		return
	}
	s.log.Info("mcp server added", "server", in.Name)
	writeJSON(w, http.StatusCreated, map[string]string{"name": in.Name})
}

func (s *Server) updateMCP(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if _, ok := s.cfg.MCPServers[name]; ok {
		apierr.Write(w, conflict("defined_in_config", "This MCP server is defined in the config file; change it there."))
		return
	}
	var in mcpInput
	if !decodeBody(w, r, &in) {
		return
	}
	if e := in.check(false); e != nil {
		apierr.Write(w, e)
		return
	}
	if !s.mcpChange(w, r, func(tx pgx.Tx) error {
		return s.catalog.PutMCP(r.Context(), tx, name, catalog.MCPSpec{URL: in.URL, Headers: in.Headers, Tools: in.Tools}, false)
	}) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"name": name})
}

func (s *Server) deleteMCP(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if _, ok := s.cfg.MCPServers[name]; ok {
		apierr.Write(w, conflict("defined_in_config", "This MCP server is defined in the config file; remove it there."))
		return
	}
	if !s.mcpChange(w, r, func(tx pgx.Tx) error { return s.catalog.DeleteMCP(r.Context(), tx, name) }) {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) refreshMCP(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	for _, u := range s.mcp.Servers() {
		if u.Name != name {
			continue
		}
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		_, err := u.Tools(ctx, true)
		st := u.Status()
		resp := map[string]any{"status": st, "ok": err == nil}
		if err != nil {
			resp["error"] = err.Error()
		}
		writeJSON(w, http.StatusOK, resp)
		return
	}
	apierr.Write(w, apierr.New(http.StatusNotFound, apierr.TypeNotFound, "mcp_server_not_found", "No such MCP server."))
}

// testMCP connects to an MCP server that is not saved yet and lists its tools.
func (s *Server) testMCP(w http.ResponseWriter, r *http.Request) {
	var in mcpInput
	if !decodeBody(w, r, &in) {
		return
	}
	if e := in.check(false); e != nil {
		apierr.Write(w, e)
		return
	}
	h := map[string]secret.Secret{}
	if in.Headers != nil {
		for k, v := range *in.Headers {
			h[k] = secret.Secret(v)
		}
	}
	u := &mcp.Upstream{Name: "test", URL: in.URL, Headers: h, Allowed: in.Tools, HTTP: &http.Client{Timeout: 20 * time.Second}}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	tools, err := u.Tools(ctx, true)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	names := make([]string, 0, len(tools))
	for _, t := range tools {
		names = append(names, t.Name)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "tools": names, "protocol": u.Status().Protocol})
}
