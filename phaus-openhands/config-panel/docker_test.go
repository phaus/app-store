package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type handlerRoundTripper struct {
	handler http.Handler
}

func (rt handlerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	rt.handler.ServeHTTP(rec, req)
	resp := rec.Result()
	if resp.Body == nil {
		resp.Body = io.NopCloser(bytes.NewReader(nil))
	}
	return resp, nil
}

func makeDockerFrame(stream byte, msg string) []byte {
	hdr := make([]byte, 8)
	hdr[0] = stream
	binary.BigEndian.PutUint32(hdr[4:8], uint32(len(msg)))
	return append(hdr, []byte(msg)...)
}

func TestDemuxDockerStream(t *testing.T) {
	var raw bytes.Buffer
	raw.Write(makeDockerFrame(1, "hello stdout\n"))
	raw.Write(makeDockerFrame(2, "boom stderr\n"))
	got := demuxDockerStream(raw.Bytes())
	want := "hello stdout\n[stderr] boom stderr\n"
	if got != want {
		t.Fatalf("demux got %q, want %q", got, want)
	}

	plain := "plain tty output\n"
	if got := demuxDockerStream([]byte(plain)); got != plain {
		t.Fatalf("plain fallback got %q, want %q", got, plain)
	}
	if got := demuxDockerStream(nil); got != "" {
		t.Fatalf("empty got %q", got)
	}
}

func TestDockerClientRestrictedToTarget(t *testing.T) {
	const target = "phaus-openhands_openhands_1"
	var seenPaths []string
	var restarted bool

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		seenPaths = append(seenPaths, r.Method+" "+r.URL.Path)
		switch r.URL.Path {
		case "/containers/" + target + "/json":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Image":        "sha256:abc",
				"RestartCount": 2,
				"State": map[string]any{
					"Status":    "running",
					"StartedAt": "2026-12-28T10:00:00Z",
					"Health":    map[string]any{"Status": "healthy"},
				},
				"Config": map[string]any{
					"Image": "ghcr.io/openhands/agent-canvas:1.60.0",
					"Tty":   false,
					"Env":   []string{"PORT=8000", "DOCKER_HOST=tcp://dind:2375"},
				},
				"Mounts": []map[string]string{
					{"Source": "/var/run/docker.sock", "Destination": "/var/run/docker.sock"},
				},
			})
		case "/containers/" + target + "/logs":
			var buf bytes.Buffer
			buf.Write(makeDockerFrame(1, "server ready\n"))
			_, _ = w.Write(buf.Bytes())
		case "/containers/" + target + "/restart":
			if r.Method != http.MethodPost {
				t.Errorf("expected POST for restart, got %s", r.Method)
			}
			restarted = true
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	})
	client := NewDockerClient("http://docker-proxy.internal:2375", target)
	client.httpClient.Transport = handlerRoundTripper{handler: mux}
	st := client.Status(context.Background())
	if !st.ProxyReachable || !st.Found || st.State != "running" || st.Health != "healthy" {
		t.Fatalf("unexpected status: %+v", st)
	}
	if !st.HasDockerSocket || !st.HasDockerHostEnv || st.RestartCount != 2 {
		t.Fatalf("expected docker socket/host detected and restartCount=2, got %+v", st)
	}

	logs, err := client.Logs(context.Background(), 50)
	if err != nil {
		t.Fatalf("Logs: %v", err)
	}
	if !strings.Contains(logs, "server ready") {
		t.Fatalf("unexpected logs: %q", logs)
	}

	if err := client.Restart(context.Background()); err != nil {
		t.Fatalf("Restart: %v", err)
	}
	if !restarted {
		t.Fatal("expected restart endpoint to be called")
	}

	for _, p := range seenPaths {
		if !strings.Contains(p, "/containers/"+target+"/") {
			t.Fatalf("unexpected docker API path called: %s", p)
		}
	}
}
