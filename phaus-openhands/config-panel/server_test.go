package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type errRoundTripper struct {
	err error
}

func (rt errRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, rt.err
}

func newTestServer(t *testing.T, upstreamURL string, dockerURL string) (*Server, string, string) {
	t.Helper()
	cfgDir := t.TempDir()
	projDir := t.TempDir()
	store := NewConfigStore(cfgDir, 0)
	if err := store.Init(); err != nil {
		t.Fatalf("store.Init: %v", err)
	}
	docker := NewDockerClient(dockerURL, "phaus-openhands_openhands_1")
	srv, err := NewServer(ServerOptions{
		Store:             store,
		Docker:            docker,
		UpstreamURL:       upstreamURL,
		ProjectsDir:       projDir,
		TrustProxyHeaders: true,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	return srv, cfgDir, projDir
}

func TestConfigPanelAssetsAndHealthz(t *testing.T) {
	srv, _, _ := newTestServer(t, "http://127.0.0.1:1", "")

	for _, path := range []string{"/config", "/config/", "/config/healthz", "/config/static/styles.css", "/config/static/app.js"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: status %d, want 200", path, rec.Code)
		}
		if rec.Header().Get("Content-Security-Policy") == "" {
			t.Fatalf("GET %s: missing CSP header", path)
		}
		if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("GET %s: missing nosniff header", path)
		}
	}
}

func TestConfigSaveSecretsMaskingAndRestartState(t *testing.T) {
	var restarted bool
	dockerHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/restart"):
			restarted = true
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	srv, cfgDir, _ := newTestServer(t, "http://openhands.internal:8000", "http://docker-proxy.internal:2375")
	srv.docker.httpClient.Transport = handlerRoundTripper{handler: dockerHandler}

	// Initial GET must never leak generated secrets.
	getReq := httptest.NewRequest(http.MethodGet, "/config/api/config", nil)
	getRec := httptest.NewRecorder()
	srv.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET config: %d", getRec.Code)
	}
	if strings.Contains(getRec.Body.String(), srv.store.state.Config.Security.OHSecretKey) {
		t.Fatal("GET /config/api/config leaked plaintext OH_SECRET_KEY")
	}

	// Save LLM API key and custom env (edited=true), without restarting.
	body := map[string]any{
		"llm": map[string]any{
			"preset":  "openai",
			"model":   "openai/gpt-5",
			"baseUrl": "https://api.openai.com/v1",
			"apiKey":  map[string]string{"action": "set", "value": "sk-test-secret-9876"},
		},
		"runtime": map[string]any{
			"mode":           "local",
			"image":          "ghcr.io/openhands/agent-server:latest-python",
			"memory":         "4g",
			"cpus":           2,
			"pidsLimit":      512,
			"idleTtlSeconds": 1200,
		},
		"security": map[string]any{
			"localBackendApiKey": map[string]string{"action": "keep"},
			"ohSecretKey":        map[string]string{"action": "keep"},
			"automationKvSecret": map[string]string{"action": "generate"},
			"disableTelemetry":   true,
			"logLevel":           "INFO",
			"automationLogLevel": "WARNING",
		},
		"workspace": map[string]any{
			"containerDefaultPath": "/projects",
		},
		"advanced": map[string]any{
			"customEnv":       "EXTRA_TOKEN=customsecret4321\nFEATURE_X=on",
			"customEnvEdited": true,
			"syncConfigToml":  true,
			"configToml":      "[llm]\nmodel = \"openai/gpt-5\"\n",
		},
		"restart": false,
	}
	raw, _ := json.Marshal(body)
	putReq := httptest.NewRequest(http.MethodPut, "/config/api/config", bytes.NewReader(raw))
	putReq.Header.Set("Content-Type", "application/json")
	putRec := httptest.NewRecorder()
	srv.ServeHTTP(putRec, putReq)
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT config: %d (%s)", putRec.Code, putRec.Body.String())
	}
	if strings.Contains(putRec.Body.String(), "sk-test-secret-9876") {
		t.Fatal("PUT response leaked plaintext API key")
	}
	if strings.Contains(putRec.Body.String(), "customsecret4321") {
		t.Fatal("PUT response leaked plaintext custom env secret")
	}

	// Verify artifacts on disk.
	envBytes, err := os.ReadFile(filepath.Join(cfgDir, envFileName))
	if err != nil {
		t.Fatalf("read openhands.env: %v", err)
	}
	envText := string(envBytes)
	if !strings.Contains(envText, "LLM_API_KEY=sk-test-secret-9876\n") || !strings.Contains(envText, "EXTRA_TOKEN=customsecret4321\n") {
		t.Fatalf("unexpected openhands.env:\n%s", envText)
	}
	if _, err := os.Stat(filepath.Join(cfgDir, syncMarkerFileName)); err != nil {
		t.Fatalf("expected sync-config-toml marker: %v", err)
	}

	// Second save with customEnvEdited=false and apiKey keep must preserve both.
	body["advanced"].(map[string]any)["customEnv"] = ""
	body["advanced"].(map[string]any)["customEnvEdited"] = false
	body["llm"].(map[string]any)["apiKey"] = map[string]string{"action": "keep"}
	body["restart"] = true
	raw2, _ := json.Marshal(body)
	putReq2 := httptest.NewRequest(http.MethodPut, "/config/api/config", bytes.NewReader(raw2))
	putReq2.Header.Set("Content-Type", "application/json")
	putRec2 := httptest.NewRecorder()
	srv.ServeHTTP(putRec2, putReq2)
	if putRec2.Code != http.StatusOK {
		t.Fatalf("PUT config 2: %d (%s)", putRec2.Code, putRec2.Body.String())
	}
	if !restarted {
		t.Fatal("expected OpenHands restart when restart=true")
	}

	var saveResp struct {
		Restarted bool       `json:"restarted"`
		Config    ConfigView `json:"config"`
	}
	if err := json.Unmarshal(putRec2.Body.Bytes(), &saveResp); err != nil {
		t.Fatalf("decode saveResp: %v", err)
	}
	if !saveResp.Restarted || saveResp.Config.RestartNeeded {
		t.Fatalf("expected restarted=true and restartNeeded=false, got %+v", saveResp)
	}
	if srv.store.RawCustomEnv() != "EXTRA_TOKEN=customsecret4321\nFEATURE_X=on" {
		t.Fatalf("custom env was lost: %q", srv.store.RawCustomEnv())
	}
	if !saveResp.Config.LLM.APIKey.Configured || saveResp.Config.LLM.APIKey.Preview != "••••••••9876" {
		t.Fatalf("expected masked preserved key, got %+v", saveResp.Config.LLM.APIKey)
	}
}

func TestCSRFProtection(t *testing.T) {
	srv, _, _ := newTestServer(t, "http://127.0.0.1:1", "")

	cases := []struct {
		name    string
		headers map[string]string
		want    int
	}{
		{"cross-site sec-fetch", map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		{"mismatched origin", map[string]string{"Origin": "https://evil.example"}, http.StatusForbidden},
		{"matching origin", map[string]string{"Origin": "http://example.com"}, http.StatusServiceUnavailable},
		{"matching forwarded host", map[string]string{"Origin": "https://umbrel.local:16162", "X-Forwarded-Host": "umbrel.local:16162"}, http.StatusServiceUnavailable},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "http://example.com/config/api/restart", nil)
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("got status %d, want %d (%s)", rec.Code, tc.want, rec.Body.String())
			}
		})
	}
}

func TestTestLLMEndpoint(t *testing.T) {
	var seenAuth string
	mockLLM := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			seenAuth = r.Header.Get("Authorization")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5"},{"id":"gpt-5-mini"}]}`))
		case "/api/tags":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"models":[{"name":"qwen2.5-coder:32b"}]}`))
		default:
			http.NotFound(w, r)
		}
	})

	srv, _, _ := newTestServer(t, "http://openhands.internal:8000", "")
	srv.llmHTTPClient.Transport = handlerRoundTripper{handler: mockLLM}

	// OpenAI-compatible probe
	reqBody := `{"model":"openai/gpt-5","baseUrl":"http://llm.internal/v1","apiKey":"sk-abc"}`
	req := httptest.NewRequest(http.MethodPost, "/config/api/test-llm", strings.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("test-llm OpenAI: %d (%s)", rec.Code, rec.Body.String())
	}
	if seenAuth != "Bearer sk-abc" {
		t.Fatalf("expected Bearer auth header, got %q", seenAuth)
	}
	if !strings.Contains(rec.Body.String(), `"gpt-5"`) {
		t.Fatalf("expected model sample, got %s", rec.Body.String())
	}

	// Ollama probe
	reqBody2 := `{"model":"ollama/qwen2.5-coder:32b","baseUrl":"http://ollama.internal:11434"}`
	req2 := httptest.NewRequest(http.MethodPost, "/config/api/test-llm", strings.NewReader(reqBody2))
	req2.Header.Set("Content-Type", "application/json")
	rec2 := httptest.NewRecorder()
	srv.ServeHTTP(rec2, req2)
	if !strings.Contains(rec2.Body.String(), `"qwen2.5-coder:32b"`) {
		t.Fatalf("expected ollama model sample, got %s", rec2.Body.String())
	}
}

func TestWorkspaceBrowserBlocksTraversalAndSymlinks(t *testing.T) {
	srv, _, projDir := newTestServer(t, "http://127.0.0.1:1", "")
	outsideDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(outsideDir, "secret.txt"), []byte("nope"), 0o600)
	_ = os.Mkdir(filepath.Join(projDir, "demo"), 0o755)
	_ = os.WriteFile(filepath.Join(projDir, "demo", "README.md"), []byte("hi"), 0o644)
	_ = os.Symlink(outsideDir, filepath.Join(projDir, "escape"))

	// Valid listing
	req := httptest.NewRequest(http.MethodGet, "/config/api/workspace?subpath=demo", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "README.md") {
		t.Fatalf("valid workspace listing failed: %d (%s)", rec.Code, rec.Body.String())
	}

	// Traversal blocked
	req = httptest.NewRequest(http.MethodGet, "/config/api/workspace?subpath=../../etc", nil)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for traversal, got %d", rec.Code)
	}

	// Symlink escape blocked
	req = httptest.NewRequest(http.MethodGet, "/config/api/workspace?subpath=escape", nil)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for symlink escape, got %d (%s)", rec.Code, rec.Body.String())
	}
}

func TestReverseProxyForwardingAndFallback(t *testing.T) {
	var seenHost, seenXFF string
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenHost = r.Host
		seenXFF = r.Header.Get("X-Forwarded-For")
		if r.URL.Path == "/redirect" {
			w.Header().Set("Location", "http://openhands.internal:8000/canvas")
			w.WriteHeader(http.StatusFound)
			return
		}
		_, _ = w.Write([]byte("canvas-ok:" + r.URL.Path))
	})

	srv, _, _ := newTestServer(t, "http://openhands.internal:8000", "")
	srv.proxy.Transport = handlerRoundTripper{handler: upstream}
	req := httptest.NewRequest(http.MethodGet, "http://umbrel.local:16162/canvas", nil)
	req.RemoteAddr = "192.168.1.50:54321"
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "canvas-ok:/canvas" {
		t.Fatalf("proxy failed: %d %q", rec.Code, rec.Body.String())
	}
	if seenHost != "umbrel.local:16162" || seenXFF == "" {
		t.Fatalf("expected preserved Host and X-Forwarded-For, got host=%q xff=%q", seenHost, seenXFF)
	}

	// Internal upstream Location header is rewritten to relative path.
	reqRedir := httptest.NewRequest(http.MethodGet, "http://umbrel.local:16162/redirect", nil)
	recRedir := httptest.NewRecorder()
	srv.ServeHTTP(recRedir, reqRedir)
	if recRedir.Code != http.StatusFound || recRedir.Header().Get("Location") != "/canvas" {
		t.Fatalf("expected rewritten redirect to /canvas, got %d %q", recRedir.Code, recRedir.Header().Get("Location"))
	}

	// Friendly 503 HTML fallback when upstream is unreachable.
	srv.proxy.Transport = errRoundTripper{err: errors.New("connection refused")}
	reqDown := httptest.NewRequest(http.MethodGet, "http://umbrel.local:16162/canvas", nil)
	reqDown.Header.Set("Accept", "text/html")
	recDown := httptest.NewRecorder()
	srv.ServeHTTP(recDown, reqDown)
	if recDown.Code != http.StatusServiceUnavailable || !strings.Contains(recDown.Body.String(), "/config") {
		t.Fatalf("expected 503 fallback with /config link, got %d %q", recDown.Code, recDown.Body.String())
	}

	// JSON 503 fallback for API clients.
	reqAPI := httptest.NewRequest(http.MethodGet, "http://umbrel.local:16162/api/conversations", nil)
	reqAPI.Header.Set("Accept", "application/json")
	recAPI := httptest.NewRecorder()
	srv.ServeHTTP(recAPI, reqAPI)
	if recAPI.Code != http.StatusServiceUnavailable || !strings.Contains(recAPI.Body.String(), "openhands_unavailable") {
		t.Fatalf("expected JSON 503 fallback, got %d %q", recAPI.Code, recAPI.Body.String())
	}
}
