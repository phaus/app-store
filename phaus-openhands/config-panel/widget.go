package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

// UmbrelWidgetResponse matches the umbrelOS four-stats widget payload schema.
type UmbrelWidgetResponse struct {
	Type  string             `json:"type"`
	Link  string             `json:"link"`
	Items []UmbrelWidgetItem `json:"items"`
}

// UmbrelWidgetItem represents a single metric slot in a stats widget.
type UmbrelWidgetItem struct {
	Title   string `json:"title"`
	Text    string `json:"text"`
	Subtext string `json:"subtext"`
}

func (s *Server) handleWidgetStats(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()

	var cs ContainerStatus
	if s.docker != nil {
		cs = s.docker.Status(ctx)
	}
	view := s.store.View()
	runtimeMode := s.store.RuntimeMode()
	projectCount := countProjectFolders(s.projectsDir)

	payload := buildWidgetStats(cs, runtimeMode, view.RestartNeeded, projectCount, time.Now().UTC())
	if r.Method == http.MethodHead {
		setPanelSecurityHeaders(w, true)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		return
	}
	writeJSON(w, http.StatusOK, payload)
}

func buildWidgetStats(cs ContainerStatus, runtimeMode string, restartNeeded bool, projectCount int, now time.Time) UmbrelWidgetResponse {
	statusText, statusSub := formatContainerWidgetStatus(cs)
	uptimeText := "—"
	if cs.Found && cs.State == "running" && cs.StartedAt != "" {
		if started, err := time.Parse(time.RFC3339Nano, cs.StartedAt); err == nil && !started.After(now) {
			uptimeText = formatCompactDuration(now.Sub(started))
		}
	}

	restartSub := "no proxy"
	if cs.ProxyReachable {
		if cs.RestartCount == 1 {
			restartSub = "1 restart"
		} else {
			restartSub = fmt.Sprintf("%d restarts", cs.RestartCount)
		}
	}

	runtimeText := "Local"
	if strings.EqualFold(runtimeMode, "docker") {
		runtimeText = "Docker"
	}
	syncSub := "in sync"
	if restartNeeded {
		syncSub = "restart needed"
	}

	projectSub := "folders"
	if projectCount == 1 {
		projectSub = "folder"
	}

	return UmbrelWidgetResponse{
		Type: "four-stats",
		Link: "",
		Items: []UmbrelWidgetItem{
			{
				Title:   "Status",
				Text:    statusText,
				Subtext: statusSub,
			},
			{
				Title:   "Uptime",
				Text:    uptimeText,
				Subtext: restartSub,
			},
			{
				Title:   "Runtime",
				Text:    runtimeText,
				Subtext: syncSub,
			},
			{
				Title:   "Projects",
				Text:    strconv.Itoa(projectCount),
				Subtext: projectSub,
			},
		},
	}
}

func formatContainerWidgetStatus(cs ContainerStatus) (text string, subtext string) {
	if !cs.ProxyReachable {
		return "Unknown", "no proxy"
	}
	if !cs.Found || cs.State == "missing" {
		return "Missing", "not found"
	}
	label := cs.State
	if label == "" {
		return "Unknown", "—"
	}
	text = strings.ToUpper(label[:1]) + strings.ToLower(label[1:])
	if cs.Health != "" {
		return text, strings.ToLower(cs.Health)
	}
	if cs.State == "running" {
		return text, "active"
	}
	return text, "stopped"
}

func formatCompactDuration(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	totalSeconds := int64(d.Seconds())
	if totalSeconds < 60 {
		return fmt.Sprintf("%ds", totalSeconds)
	}
	totalMinutes := totalSeconds / 60
	if totalMinutes < 60 {
		return fmt.Sprintf("%dm", totalMinutes)
	}
	totalHours := totalMinutes / 60
	remMinutes := totalMinutes % 60
	if totalHours < 24 {
		if remMinutes == 0 {
			return fmt.Sprintf("%dh", totalHours)
		}
		return fmt.Sprintf("%dh %dm", totalHours, remMinutes)
	}
	days := totalHours / 24
	remHours := totalHours % 24
	if remHours == 0 {
		return fmt.Sprintf("%dd", days)
	}
	return fmt.Sprintf("%dd %dh", days, remHours)
}

func countProjectFolders(projectsDir string) int {
	if strings.TrimSpace(projectsDir) == "" {
		return 0
	}
	entries, err := os.ReadDir(projectsDir)
	if err != nil {
		return 0
	}
	count := 0
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		if entry.IsDir() {
			count++
		}
	}
	return count
}
