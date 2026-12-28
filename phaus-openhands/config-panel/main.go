package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"
)

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func main() {
	healthcheck := flag.Bool("healthcheck", false, "run HTTP healthcheck against local listener and exit")
	flag.Parse()

	listenAddr := envOr("LISTEN_ADDR", ":8080")
	if *healthcheck {
		client := &http.Client{Timeout: 3 * time.Second}
		url := "http://127.0.0.1" + listenAddr + "/config/healthz"
		if listenAddr[0] != ':' {
			url = "http://" + listenAddr + "/config/healthz"
		}
		resp, err := client.Get(url)
		if err != nil {
			log.Fatalf("healthcheck failed: %v", err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			log.Fatalf("healthcheck unexpected status: %d", resp.StatusCode)
		}
		return
	}

	configDir := envOr("CONFIG_DIR", "/config")
	projectsDir := envOr("PROJECTS_DIR", "/projects")
	upstreamURL := envOr("OPENHANDS_UPSTREAM", "http://phaus-openhands_openhands_1:8000")
	dockerProxyURL := envOr("DOCKER_PROXY_URL", "http://phaus-openhands_docker-proxy_1:2375")
	targetContainer := envOr("TARGET_CONTAINER", "phaus-openhands_openhands_1")
	trustProxyHeaders := os.Getenv("TRUST_PROXY_HEADERS") == "true"

	sharedGID := 1000
	if raw := os.Getenv("SHARED_GID"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 0 {
			log.Fatalf("invalid SHARED_GID %q", raw)
		}
		sharedGID = parsed
	}

	store := NewConfigStore(configDir, sharedGID)
	if err := store.Init(); err != nil {
		log.Fatalf("failed to initialize config store: %v", err)
	}

	docker := NewDockerClient(dockerProxyURL, targetContainer)
	srv, err := NewServer(ServerOptions{
		Store:             store,
		Docker:            docker,
		UpstreamURL:       upstreamURL,
		ProjectsDir:       projectsDir,
		TrustProxyHeaders: trustProxyHeaders,
	})
	if err != nil {
		log.Fatalf("failed to initialize server: %v", err)
	}

	httpServer := &http.Server{
		Addr:              listenAddr,
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
		// Omit ReadTimeout/WriteTimeout so WebSockets and SSE streams stay alive.
		IdleTimeout: 120 * time.Second,
	}

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		log.Printf("openhands-config listening on %s (upstream=%s, target=%s)", listenAddr, upstreamURL, targetContainer)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("server failed: %v", err)
		}
	}()

	<-stop
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(ctx); err != nil {
		log.Printf("graceful shutdown error: %v", err)
	}
}
