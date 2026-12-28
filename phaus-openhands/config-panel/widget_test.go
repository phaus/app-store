package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFormatCompactDuration(t *testing.T) {
	cases := []struct {
		d    time.Duration
		want string
	}{
		{-5 * time.Second, "0s"},
		{42 * time.Second, "42s"},
		{15 * time.Minute, "15m"},
		{3 * time.Hour, "3h"},
		{3*time.Hour + 20*time.Minute, "3h 20m"},
		{48 * time.Hour, "2d"},
		{52 * time.Hour, "2d 4h"},
	}
	for _, tc := range cases {
		if got := formatCompactDuration(tc.d); got != tc.want {
			t.Fatalf("formatCompactDuration(%v) = %q, want %q", tc.d, got, tc.want)
		}
	}
}

func TestBuildWidgetStatsStates(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	running := buildWidgetStats(ContainerStatus{
		ProxyReachable: true,
		Found:          true,
		State:          "running",
		Health:         "healthy",
		StartedAt:      now.Add(-52 * time.Hour).Format(time.RFC3339Nano),
		RestartCount:   1,
	}, "docker", true, 1, now)

	if running.Type != "four-stats" || len(running.Items) != 4 {
		t.Fatalf("unexpected widget header: %+v", running)
	}
	if running.Items[0].Text != "Running" || running.Items[0].Subtext != "healthy" {
		t.Fatalf("unexpected status item: %+v", running.Items[0])
	}
	if running.Items[1].Text != "2d 4h" || running.Items[1].Subtext != "1 restart" {
		t.Fatalf("unexpected uptime item: %+v", running.Items[1])
	}
	if running.Items[2].Text != "Docker" || running.Items[2].Subtext != "restart needed" {
		t.Fatalf("unexpected runtime item: %+v", running.Items[2])
	}
	if running.Items[3].Text != "1" || running.Items[3].Subtext != "folder" {
		t.Fatalf("unexpected projects item: %+v", running.Items[3])
	}

	offline := buildWidgetStats(ContainerStatus{ProxyReachable: false}, "local", false, 0, now)
	if offline.Items[0].Text != "Unknown" || offline.Items[0].Subtext != "no proxy" {
		t.Fatalf("unexpected offline status item: %+v", offline.Items[0])
	}
	if offline.Items[1].Text != "—" || offline.Items[1].Subtext != "no proxy" {
		t.Fatalf("unexpected offline uptime item: %+v", offline.Items[1])
	}
	if offline.Items[2].Text != "Local" || offline.Items[2].Subtext != "in sync" {
		t.Fatalf("unexpected offline runtime item: %+v", offline.Items[2])
	}
	if offline.Items[3].Text != "0" || offline.Items[3].Subtext != "folders" {
		t.Fatalf("unexpected offline projects item: %+v", offline.Items[3])
	}
}

func TestWidgetStatsEndpoint(t *testing.T) {
	dockerHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/containers/phaus-openhands_openhands_1/json" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"RestartCount": 3,
				"State": map[string]any{
					"Status":    "running",
					"StartedAt": time.Now().UTC().Add(-2 * time.Hour).Format(time.RFC3339Nano),
					"Health":    map[string]any{"Status": "healthy"},
				},
				"Config": map[string]any{},
			})
			return
		}
		http.NotFound(w, r)
	})

	srv, _, projDir := newTestServer(t, "http://openhands.internal:8000", "http://docker-proxy.internal:2375")
	srv.docker.httpClient.Transport = handlerRoundTripper{handler: dockerHandler}

	_ = os.Mkdir(filepath.Join(projDir, "alpha"), 0o755)
	_ = os.Mkdir(filepath.Join(projDir, "beta"), 0o755)
	_ = os.Mkdir(filepath.Join(projDir, ".hidden"), 0o755)
	_ = os.WriteFile(filepath.Join(projDir, "README.md"), []byte("ignore file"), 0o644)

	// Method guard
	badReq := httptest.NewRequest(http.MethodPost, "/config/widget/stats", nil)
	badRec := httptest.NewRecorder()
	srv.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST widget stats: got %d, want 405", badRec.Code)
	}

	// GET returns four-stats JSON with no secrets
	req := httptest.NewRequest(http.MethodGet, "/config/widget/stats", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET widget stats: got %d (%s)", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), srv.store.state.Config.Security.OHSecretKey) {
		t.Fatal("widget endpoint leaked OH_SECRET_KEY")
	}
	if strings.Contains(rec.Body.String(), srv.store.state.Config.Security.LocalBackendAPIKey) {
		t.Fatal("widget endpoint leaked LOCAL_BACKEND_API_KEY")
	}

	var resp UmbrelWidgetResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode widget JSON: %v", err)
	}
	if resp.Type != "four-stats" || len(resp.Items) != 4 {
		t.Fatalf("unexpected widget response: %+v", resp)
	}
	if resp.Items[0].Text != "Running" || resp.Items[0].Subtext != "healthy" {
		t.Fatalf("unexpected status item: %+v", resp.Items[0])
	}
	if resp.Items[1].Subtext != "3 restarts" {
		t.Fatalf("unexpected restarts subtext: %+v", resp.Items[1])
	}
	if resp.Items[3].Text != "2" || resp.Items[3].Subtext != "folders" {
		t.Fatalf("expected 2 non-hidden project folders, got %+v", resp.Items[3])
	}

	// HEAD returns 200 without body
	headReq := httptest.NewRequest(http.MethodHead, "/config/widget/stats", nil)
	headRec := httptest.NewRecorder()
	srv.ServeHTTP(headRec, headReq)
	if headRec.Code != http.StatusOK || headRec.Body.Len() != 0 {
		t.Fatalf("HEAD widget stats: got %d len=%d", headRec.Code, headRec.Body.Len())
	}
}
