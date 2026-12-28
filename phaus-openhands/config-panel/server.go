package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

//go:embed web/*
var embeddedWebFS embed.FS

const (
	maxAPIRequestBytes  = 256 * 1024
	maxLLMProbeBytes    = 64 * 1024
	maxWorkspaceEntries = 200
)

type ServerOptions struct {
	Store             *ConfigStore
	Docker            *DockerClient
	UpstreamURL       string
	ProjectsDir       string
	TrustProxyHeaders bool
}

type Server struct {
	store             *ConfigStore
	docker            *DockerClient
	upstream          *url.URL
	proxy             *httputil.ReverseProxy
	projectsDir       string
	trustProxyHeaders bool
	staticFS          http.Handler
	indexHTML         []byte
	llmHTTPClient     *http.Client
}

func NewServer(opts ServerOptions) (*Server, error) {
	if opts.Store == nil {
		return nil, errors.New("store is required")
	}
	upstream, err := url.Parse(strings.TrimRight(opts.UpstreamURL, "/"))
	if err != nil || upstream.Scheme == "" || upstream.Host == "" {
		return nil, fmt.Errorf("invalid upstream URL %q", opts.UpstreamURL)
	}

	sub, err := fs.Sub(embeddedWebFS, "web")
	if err != nil {
		return nil, err
	}
	indexHTML, err := fs.ReadFile(sub, "index.html")
	if err != nil {
		return nil, err
	}

	s := &Server{
		store:             opts.Store,
		docker:            opts.Docker,
		upstream:          upstream,
		projectsDir:       opts.ProjectsDir,
		trustProxyHeaders: opts.TrustProxyHeaders,
		staticFS:          http.StripPrefix("/config/static/", http.FileServer(http.FS(sub))),
		indexHTML:         indexHTML,
		llmHTTPClient: &http.Client{
			Timeout: 6 * time.Second,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}

	rp := &httputil.ReverseProxy{
		FlushInterval: -1, // stream SSE and chunked responses immediately
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(s.upstream)
			pr.SetXForwarded()
			// Preserve the client-facing host so OpenHands redirects/links stay on Umbrel's URL.
			pr.Out.Host = pr.In.Host
		},
		ModifyResponse: func(resp *http.Response) error {
			loc := resp.Header.Get("Location")
			if loc != "" && strings.HasPrefix(loc, s.upstream.String()) {
				trimmed := strings.TrimPrefix(loc, s.upstream.String())
				if trimmed == "" {
					trimmed = "/"
				}
				resp.Header.Set("Location", trimmed)
			}
			return nil
		},
		ErrorHandler: s.proxyErrorHandler,
	}
	s.proxy = rp
	return s, nil
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	switch {
	case p == "/config/healthz":
		s.handleHealthz(w, r)
	case p == "/config/widget/stats":
		s.handleWidgetStats(w, r)
	case p == "/config" || p == "/config/":
		s.handleIndex(w, r)
	case strings.HasPrefix(p, "/config/static/"):
		setPanelSecurityHeaders(w, false)
		w.Header().Set("Cache-Control", "no-cache")
		s.staticFS.ServeHTTP(w, r)
	case strings.HasPrefix(p, "/config/api/"):
		s.handleAPI(w, r)
	default:
		s.proxy.ServeHTTP(w, r)
	}
}

func setPanelSecurityHeaders(w http.ResponseWriter, noStore bool) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("Content-Security-Policy",
		"default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'")
	if noStore {
		w.Header().Set("Cache-Control", "no-store")
	}
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	setPanelSecurityHeaders(w, true)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeJSONError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{
		"error":   code,
		"message": message,
	})
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}
	setPanelSecurityHeaders(w, true)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = w.Write(s.indexHTML)
	}
}

func (s *Server) handleAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		if err := s.checkCSRF(r); err != nil {
			writeJSONError(w, http.StatusForbidden, "csrf_rejected", err.Error())
			return
		}
	}

	switch r.URL.Path {
	case "/config/api/config":
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, http.StatusOK, s.store.View())
		case http.MethodPut:
			s.handleSaveConfig(w, r)
		default:
			writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET or PUT")
		}
	case "/config/api/raw-env":
		if r.Method != http.MethodGet {
			writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET")
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"customEnv": s.store.RawCustomEnv()})
	case "/config/api/status":
		if r.Method != http.MethodGet {
			writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET")
			return
		}
		s.handleStatus(w, r)
	case "/config/api/logs":
		if r.Method != http.MethodGet {
			writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET")
			return
		}
		s.handleLogs(w, r)
	case "/config/api/restart":
		if r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use POST")
			return
		}
		s.handleRestart(w, r)
	case "/config/api/test-llm":
		if r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use POST")
			return
		}
		s.handleTestLLM(w, r)
	case "/config/api/workspace":
		if r.Method != http.MethodGet {
			writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET")
			return
		}
		s.handleWorkspace(w, r)
	default:
		writeJSONError(w, http.StatusNotFound, "not_found", "unknown API endpoint")
	}
}

func (s *Server) checkCSRF(r *http.Request) error {
	if sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))); sfs == "cross-site" {
		return errors.New("cross-site requests are not allowed")
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin != "" {
		u, err := url.Parse(origin)
		if err != nil || u.Host == "" {
			return errors.New("invalid Origin header")
		}
		allowedHosts := []string{r.Host}
		if s.trustProxyHeaders {
			if xfh := r.Header.Get("X-Forwarded-Host"); xfh != "" {
				first := strings.TrimSpace(strings.Split(xfh, ",")[0])
				if first != "" {
					allowedHosts = append(allowedHosts, first)
				}
			}
		}
		matched := false
		for _, h := range allowedHosts {
			if sameHost(u.Host, h) {
				matched = true
				break
			}
		}
		if !matched {
			return fmt.Errorf("Origin %q does not match request host", u.Host)
		}
	}
	return nil
}

func sameHost(a, b string) bool {
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

func decodeJSONBody(w http.ResponseWriter, r *http.Request, dst any) error {
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if ct != "" && !strings.HasPrefix(ct, "application/json") {
		return errors.New("Content-Type must be application/json")
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxAPIRequestBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return errors.New("request body must contain a single JSON object")
	}
	return nil
}

func (s *Server) handleSaveConfig(w http.ResponseWriter, r *http.Request) {
	var req ConfigUpdateRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	view, err := s.store.ApplyUpdate(req)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "validation_failed", err.Error())
		return
	}

	resp := map[string]any{
		"saved":     true,
		"restarted": false,
		"config":    view,
	}
	if req.Restart {
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		if err := s.docker.Restart(ctx); err != nil {
			resp["restartError"] = err.Error()
		} else {
			_ = s.store.MarkApplied()
			resp["restarted"] = true
			resp["config"] = s.store.View()
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	var containerStatus ContainerStatus
	if s.docker != nil {
		containerStatus = s.docker.Status(ctx)
	}
	view := s.store.View()
	runtimeMode := s.store.RuntimeMode()

	warnings := make([]string, 0)
	if runtimeMode == "docker" && containerStatus.Found && !containerStatus.HasDockerSocket && !containerStatus.HasDockerHostEnv {
		warnings = append(warnings,
			"Docker runtime is selected, but the OpenHands container has neither /var/run/docker.sock mounted nor DOCKER_HOST configured. Mount a Docker daemon socket or switch back to local runtime.")
	}
	if view.Security.AllowLANSessionKey {
		warnings = append(warnings,
			"AGENT_CANVAS_ALLOW_LAN_SESSION_KEY is enabled. Ensure access stays restricted behind Umbrel app proxy auth or a trusted LAN.")
	}
	if !containerStatus.ProxyReachable {
		warnings = append(warnings,
			"Docker socket proxy is unreachable. Config changes still save to disk, but restart and logs require the proxy.")
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"container":     containerStatus,
		"restartNeeded": view.RestartNeeded,
		"appliedAt":     view.AppliedAt,
		"updatedAt":     view.UpdatedAt,
		"runtimeMode":   runtimeMode,
		"warnings":      warnings,
		"upstreamUrl":   s.upstream.String(),
		"timestamp":     time.Now().UTC().Format(time.RFC3339),
	})
}

func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	tail := 150
	if raw := r.URL.Query().Get("tail"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 1000 {
			writeJSONError(w, http.StatusBadRequest, "invalid_tail", "tail must be between 1 and 1000")
			return
		}
		tail = parsed
	}
	if s.docker == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "docker_unavailable", "docker client not configured")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	logs, err := s.docker.Logs(ctx, tail)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, "logs_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"tail":      tail,
		"logs":      logs,
		"timestamp": time.Now().UTC().Format(time.RFC3339),
	})
}

func (s *Server) handleRestart(w http.ResponseWriter, r *http.Request) {
	if s.docker == nil || !s.docker.Enabled() {
		writeJSONError(w, http.StatusServiceUnavailable, "docker_unavailable", "docker socket proxy is not configured")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	if err := s.docker.Restart(ctx); err != nil {
		writeJSONError(w, http.StatusBadGateway, "restart_failed", err.Error())
		return
	}
	_ = s.store.MarkApplied()
	writeJSON(w, http.StatusOK, map[string]any{
		"restarted": true,
		"config":    s.store.View(),
		"timestamp": time.Now().UTC().Format(time.RFC3339),
	})
}

type testLLMRequest struct {
	Model       string `json:"model"`
	BaseURL     string `json:"baseUrl"`
	APIKey      string `json:"apiKey"`
	UseSavedKey bool   `json:"useSavedKey"`
}

func (s *Server) handleTestLLM(w http.ResponseWriter, r *http.Request) {
	var req testLLMRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}

	saved := s.store.LLMSettings()
	model := strings.TrimSpace(req.Model)
	if model == "" {
		model = saved.Model
	}
	baseURL := strings.TrimSpace(req.BaseURL)
	if baseURL == "" {
		baseURL = saved.BaseURL
	}
	apiKey := req.APIKey
	if req.UseSavedKey || apiKey == "" {
		apiKey = saved.APIKey
	}

	if err := validateHTTPURL(baseURL, "LLM base URL"); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_base_url", err.Error())
		return
	}

	endpoint, headers := buildLLMProbe(model, baseURL, apiKey)
	if endpoint == "" {
		writeJSONError(w, http.StatusBadRequest, "unknown_provider",
			"Provide a Base URL or use a recognized model prefix (anthropic/, openai/, deepseek/, gemini/, openrouter/, ollama/).")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
	defer cancel()

	probeReq, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_endpoint", err.Error())
		return
	}
	for k, v := range headers {
		probeReq.Header.Set(k, v)
	}

	start := time.Now()
	resp, err := s.llmHTTPClient.Do(probeReq)
	latencyMs := time.Since(start).Milliseconds()
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":        false,
			"endpoint":  endpoint,
			"latencyMs": latencyMs,
			"message":   fmt.Sprintf("Connection failed: %s", sanitizeProbeError(err, apiKey)),
		})
		return
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxLLMProbeBytes))
	modelsSample := extractModelsSample(body)
	ok := resp.StatusCode >= 200 && resp.StatusCode < 300
	msg := fmt.Sprintf("Endpoint responded with HTTP %d", resp.StatusCode)
	if ok {
		if len(modelsSample) > 0 {
			msg = fmt.Sprintf("Connected (HTTP %d). Found %d model(s) in sample.", resp.StatusCode, len(modelsSample))
		} else {
			msg = fmt.Sprintf("Connected (HTTP %d).", resp.StatusCode)
		}
	} else if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		msg = fmt.Sprintf("Endpoint reachable, but authentication failed (HTTP %d). Check your API key.", resp.StatusCode)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           ok,
		"statusCode":   resp.StatusCode,
		"endpoint":     endpoint,
		"latencyMs":    latencyMs,
		"message":      msg,
		"modelsSample": modelsSample,
	})
}

func buildLLMProbe(model, baseURL, apiKey string) (string, map[string]string) {
	headers := map[string]string{"Accept": "application/json"}
	lowerModel := strings.ToLower(model)
	cleanBase := strings.TrimRight(baseURL, "/")

	if cleanBase != "" {
		if (strings.HasPrefix(lowerModel, "ollama/") || strings.Contains(cleanBase, ":11434")) && !strings.HasSuffix(cleanBase, "/v1") {
			return cleanBase + "/api/tags", headers
		}
		if strings.Contains(cleanBase, "anthropic.com") {
			if apiKey != "" {
				headers["x-api-key"] = apiKey
			}
			headers["anthropic-version"] = "2023-06-01"
			if strings.HasSuffix(cleanBase, "/v1") {
				return cleanBase + "/models", headers
			}
			return cleanBase + "/v1/models", headers
		}
		if apiKey != "" {
			headers["Authorization"] = "Bearer " + apiKey
		}
		return cleanBase + "/models", headers
	}

	switch {
	case strings.HasPrefix(lowerModel, "anthropic/"):
		if apiKey != "" {
			headers["x-api-key"] = apiKey
		}
		headers["anthropic-version"] = "2023-06-01"
		return "https://api.anthropic.com/v1/models", headers
	case strings.HasPrefix(lowerModel, "openai/"):
		if apiKey != "" {
			headers["Authorization"] = "Bearer " + apiKey
		}
		return "https://api.openai.com/v1/models", headers
	case strings.HasPrefix(lowerModel, "deepseek/"):
		if apiKey != "" {
			headers["Authorization"] = "Bearer " + apiKey
		}
		return "https://api.deepseek.com/models", headers
	case strings.HasPrefix(lowerModel, "gemini/"):
		if apiKey != "" {
			headers["x-goog-api-key"] = apiKey
		}
		return "https://generativelanguage.googleapis.com/v1beta/models", headers
	case strings.HasPrefix(lowerModel, "openrouter/"):
		if apiKey != "" {
			headers["Authorization"] = "Bearer " + apiKey
		}
		return "https://openrouter.ai/api/v1/models", headers
	default:
		return "", headers
	}
}

func sanitizeProbeError(err error, apiKey string) string {
	msg := err.Error()
	if apiKey != "" {
		msg = strings.ReplaceAll(msg, apiKey, "[redacted]")
	}
	return msg
}

func extractModelsSample(body []byte) []string {
	var parsed struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil
	}
	out := make([]string, 0, 8)
	for _, m := range parsed.Data {
		if m.ID != "" {
			out = append(out, m.ID)
			if len(out) >= 8 {
				return out
			}
		}
	}
	for _, m := range parsed.Models {
		if m.Name != "" {
			out = append(out, m.Name)
			if len(out) >= 8 {
				return out
			}
		}
	}
	return out
}

type workspaceEntry struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	IsDir   bool   `json:"isDir"`
	Size    int64  `json:"size"`
	ModTime string `json:"modTime"`
}

func (s *Server) handleWorkspace(w http.ResponseWriter, r *http.Request) {
	root := filepath.Clean(s.projectsDir)
	if root == "" {
		writeJSON(w, http.StatusOK, map[string]any{
			"exists":  false,
			"root":    "/projects",
			"path":    "/projects",
			"entries": []workspaceEntry{},
		})
		return
	}

	sub := strings.TrimSpace(r.URL.Query().Get("subpath"))
	sub = strings.TrimPrefix(sub, "/")
	target := filepath.Clean(filepath.Join(root, sub))

	rel, err := filepath.Rel(root, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		writeJSONError(w, http.StatusBadRequest, "invalid_path", "subpath escapes /projects")
		return
	}

	info, err := os.Stat(target)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeJSON(w, http.StatusOK, map[string]any{
				"exists":    false,
				"root":      "/projects",
				"path":      "/projects",
				"entries":   []workspaceEntry{},
				"truncated": false,
			})
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "workspace_read_failed", err.Error())
		return
	}
	if !info.IsDir() {
		writeJSONError(w, http.StatusBadRequest, "not_a_directory", "requested path is not a directory")
		return
	}

	// Guard against symlink escapes out of root.
	resolvedRoot, errRoot := filepath.EvalSymlinks(root)
	resolvedTarget, errTarget := filepath.EvalSymlinks(target)
	if errRoot == nil && errTarget == nil {
		resolvedRel, errRel := filepath.Rel(resolvedRoot, resolvedTarget)
		if errRel != nil || resolvedRel == ".." || strings.HasPrefix(resolvedRel, ".."+string(os.PathSeparator)) {
			writeJSONError(w, http.StatusBadRequest, "invalid_path", "symlink escapes /projects")
			return
		}
	}

	dirEntries, err := os.ReadDir(target)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "workspace_read_failed", err.Error())
		return
	}

	sort.Slice(dirEntries, func(i, j int) bool {
		if dirEntries[i].IsDir() != dirEntries[j].IsDir() {
			return dirEntries[i].IsDir()
		}
		return strings.ToLower(dirEntries[i].Name()) < strings.ToLower(dirEntries[j].Name())
	})

	truncated := len(dirEntries) > maxWorkspaceEntries
	if truncated {
		dirEntries = dirEntries[:maxWorkspaceEntries]
	}

	displayPrefix := "/projects"
	if rel != "." {
		displayPrefix = "/projects/" + filepath.ToSlash(rel)
	}

	entries := make([]workspaceEntry, 0, len(dirEntries))
	for _, de := range dirEntries {
		fi, err := de.Info()
		if err != nil {
			continue
		}
		entries = append(entries, workspaceEntry{
			Name:    de.Name(),
			Path:    displayPrefix + "/" + de.Name(),
			IsDir:   de.IsDir(),
			Size:    fi.Size(),
			ModTime: fi.ModTime().UTC().Format(time.RFC3339),
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"exists":    true,
		"root":      "/projects",
		"path":      displayPrefix,
		"relPath":   filepath.ToSlash(rel),
		"entries":   entries,
		"truncated": truncated,
	})
}

func (s *Server) proxyErrorHandler(w http.ResponseWriter, r *http.Request, err error) {
	w.Header().Set("Cache-Control", "no-store")
	isNetErr := false
	var ne net.Error
	if errors.As(err, &ne) {
		isNetErr = true
	}
	msg := "OpenHands is currently unavailable or restarting."
	if isNetErr {
		msg = "OpenHands did not respond in time (it may still be booting or restarting)."
	}

	if strings.Contains(r.Header.Get("Accept"), "text/html") {
		setPanelSecurityHeaders(w, true)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<meta http-equiv="refresh" content="5">
<title>OpenHands Starting</title>
<link rel="stylesheet" href="/config/static/styles.css">
</head>
<body class="fallback-body">
  <main class="fallback-card">
    <h1>OpenHands is starting…</h1>
    <p>`+msg+`</p>
    <p class="muted">This page refreshes automatically every 5 seconds.</p>
    <div class="fallback-actions">
      <a class="btn btn-primary" href="/config">Open Config Panel</a>
      <a class="btn btn-secondary" href="/canvas">Retry Canvas</a>
    </div>
  </main>
</body>
</html>`)
		return
	}

	writeJSONError(w, http.StatusServiceUnavailable, "openhands_unavailable", msg)
}
