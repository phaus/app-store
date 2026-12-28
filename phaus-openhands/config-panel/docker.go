package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const maxDockerBodyBytes = 4 * 1024 * 1024

// DockerClient talks to a scoped docker-socket-proxy and restricts every
// operation to a single configured target container.
type DockerClient struct {
	baseURL         string
	targetContainer string
	httpClient      *http.Client
}

type ContainerStatus struct {
	ProxyReachable    bool   `json:"proxyReachable"`
	ProxyError        string `json:"proxyError,omitempty"`
	ContainerName     string `json:"containerName"`
	Found             bool   `json:"found"`
	State             string `json:"state"`
	Health            string `json:"health,omitempty"`
	Image             string `json:"image,omitempty"`
	StartedAt         string `json:"startedAt,omitempty"`
	RestartCount      int    `json:"restartCount"`
	HasDockerSocket   bool   `json:"hasDockerSocket"`
	HasDockerHostEnv  bool   `json:"hasDockerHostEnv"`
}

func NewDockerClient(baseURL, targetContainer string) *DockerClient {
	return &DockerClient{
		baseURL:         strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		targetContainer: strings.TrimSpace(targetContainer),
		httpClient: &http.Client{
			Timeout: 20 * time.Second,
		},
	}
}

func (c *DockerClient) Enabled() bool {
	return c.baseURL != "" && c.targetContainer != ""
}

func (c *DockerClient) containerPath(suffix string) string {
	return c.baseURL + "/containers/" + url.PathEscape(c.targetContainer) + suffix
}

func (c *DockerClient) Status(ctx context.Context) ContainerStatus {
	out := ContainerStatus{
		ContainerName: c.targetContainer,
	}
	if !c.Enabled() {
		out.ProxyError = "Docker socket proxy is not configured."
		return out
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.containerPath("/json"), nil)
	if err != nil {
		out.ProxyError = err.Error()
		return out
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		out.ProxyError = fmt.Sprintf("docker-proxy unreachable: %v", err)
		return out
	}
	defer resp.Body.Close()
	out.ProxyReachable = true

	if resp.StatusCode == http.StatusNotFound {
		out.State = "missing"
		return out
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		out.ProxyError = fmt.Sprintf("docker-proxy returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
		return out
	}

	var inspect struct {
		Image        string `json:"Image"`
		RestartCount int    `json:"RestartCount"`
		State        struct {
			Status    string `json:"Status"`
			StartedAt string `json:"StartedAt"`
			Health    *struct {
				Status string `json:"Status"`
			} `json:"Health"`
		} `json:"State"`
		Config struct {
			Image string   `json:"Image"`
			Env   []string `json:"Env"`
		} `json:"Config"`
		Mounts []struct {
			Source      string `json:"Source"`
			Destination string `json:"Destination"`
		} `json:"Mounts"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxDockerBodyBytes)).Decode(&inspect); err != nil {
		out.ProxyError = fmt.Sprintf("failed to decode container inspect: %v", err)
		return out
	}

	out.Found = true
	out.State = inspect.State.Status
	out.StartedAt = inspect.State.StartedAt
	out.RestartCount = inspect.RestartCount
	out.Image = inspect.Config.Image
	if out.Image == "" {
		out.Image = inspect.Image
	}
	if inspect.State.Health != nil {
		out.Health = inspect.State.Health.Status
	}
	for _, m := range inspect.Mounts {
		if strings.HasSuffix(m.Destination, "docker.sock") || strings.HasSuffix(m.Source, "docker.sock") {
			out.HasDockerSocket = true
			break
		}
	}
	for _, kv := range inspect.Config.Env {
		if strings.HasPrefix(kv, "DOCKER_HOST=") && len(kv) > len("DOCKER_HOST=") {
			out.HasDockerHostEnv = true
			break
		}
	}
	return out
}

func (c *DockerClient) Logs(ctx context.Context, tail int) (string, error) {
	if !c.Enabled() {
		return "", fmt.Errorf("docker socket proxy is not configured")
	}
	if tail < 1 {
		tail = 150
	}
	if tail > 1000 {
		tail = 1000
	}

	isTTY, err := c.isTTY(ctx)
	if err != nil {
		return "", err
	}

	q := url.Values{}
	q.Set("stdout", "1")
	q.Set("stderr", "1")
	q.Set("timestamps", "1")
	q.Set("tail", strconv.Itoa(tail))

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.containerPath("/logs")+"?"+q.Encode(), nil)
	if err != nil {
		return "", err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return "", fmt.Errorf("docker logs HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxDockerBodyBytes))
	if err != nil {
		return "", err
	}
	if isTTY {
		return string(raw), nil
	}
	return demuxDockerStream(raw), nil
}

func (c *DockerClient) isTTY(ctx context.Context) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.containerPath("/json"), nil)
	if err != nil {
		return false, err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("container inspect HTTP %d", resp.StatusCode)
	}
	var inspect struct {
		Config struct {
			Tty bool `json:"Tty"`
		} `json:"Config"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxDockerBodyBytes)).Decode(&inspect); err != nil {
		return false, err
	}
	return inspect.Config.Tty, nil
}

func (c *DockerClient) Restart(ctx context.Context) error {
	if !c.Enabled() {
		return fmt.Errorf("docker socket proxy is not configured")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.containerPath("/restart")+"?t=15", nil)
	if err != nil {
		return err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("container restart HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

// demuxDockerStream parses Docker's 8-byte multiplexed stdout/stderr frame format:
// [stream_type(1), 0, 0, 0, uint32be(payload_size)]. Falls back to raw text if the
// stream doesn't match the frame header convention.
func demuxDockerStream(data []byte) string {
	if len(data) == 0 {
		return ""
	}
	var out bytes.Buffer
	pos := 0
	frames := 0
	for pos+8 <= len(data) {
		streamType := data[pos]
		if (streamType != 1 && streamType != 2 && streamType != 0) ||
			data[pos+1] != 0 || data[pos+2] != 0 || data[pos+3] != 0 {
			if frames == 0 {
				return string(data)
			}
			out.Write(data[pos:])
			break
		}
		size := int(binary.BigEndian.Uint32(data[pos+4 : pos+8]))
		pos += 8
		if size < 0 || pos+size > len(data) {
			if frames == 0 {
				return string(data)
			}
			out.Write(data[pos:])
			break
		}
		if streamType == 2 {
			out.WriteString("[stderr] ")
		}
		out.Write(data[pos : pos+size])
		pos += size
		frames++
	}
	if frames == 0 {
		return string(data)
	}
	return out.String()
}
