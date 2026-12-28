package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

const (
	MaxCustomEnvBytes   = 64 * 1024
	MaxConfigTOMLBytes  = 64 * 1024
	MaxFeaturesJSONByte = 16 * 1024
	MaxSecretLength     = 4096
	MaxModelLength      = 256
	MaxImageLength      = 512
	MaxVersionLength    = 128
	MaxURLLength        = 1024
	MaxPathLength       = 512
)

var (
	envKeyRegex   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	memoryRegex   = regexp.MustCompile(`^[1-9][0-9]*(b|k|kb|m|mb|g|gb)?$`)
	secretKeyHint = regexp.MustCompile(`(?i)(KEY|SECRET|TOKEN|PASSWORD|PASS|CREDENTIAL|AUTH)`)
)

// dangerousEnvKeys are always refused in openhands.env and custom.env to prevent
// runtime hijacking or breaking container startup.
var dangerousEnvKeys = map[string]bool{
	"PATH":            true,
	"HOME":            true,
	"USER":            true,
	"SHELL":           true,
	"PWD":             true,
	"IFS":             true,
	"ENV":             true,
	"BASH_ENV":        true,
	"LD_PRELOAD":      true,
	"LD_LIBRARY_PATH": true,
	"LD_AUDIT":        true,
	"PYTHONPATH":      true,
	"PYTHONSTARTUP":   true,
	"NODE_OPTIONS":    true,
	"PORT":            true,
}

// managedEnvKeys are owned by the structured form fields; custom.env must not
// silently shadow them.
var managedEnvKeys = map[string]bool{
	"LLM_MODEL":                         true,
	"LLM_API_KEY":                       true,
	"LLM_BASE_URL":                      true,
	"OH_CONVERSATION_RUNTIME":           true,
	"OH_CONVERSATION_RUNTIME_SELECTABLE": true,
	"OH_CONVERSATION_IMAGE":             true,
	"OH_CONVERSATION_CONTAINER_MEMORY":  true,
	"OH_CONVERSATION_CONTAINER_CPUS":    true,
	"OH_CONVERSATION_CONTAINER_PIDS_LIMIT": true,
	"OH_CONVERSATION_IDLE_TTL_SECONDS":  true,
	"LOCAL_BACKEND_API_KEY":             true,
	"OH_SECRET_KEY":                     true,
	"AUTOMATION_KV_SECRET":              true,
	"AGENT_CANVAS_ALLOW_LAN_SESSION_KEY": true,
	"AGENT_CANVAS_DISABLE_TELEMETRY":    true,
	"AGENT_CANVAS_FEATURES":             true,
	"AGENT_CANVAS_FEATURES_FILE":        true,
	"LOG_LEVEL":                         true,
	"AUTOMATION_LOG_LEVEL":              true,
	"OH_AGENT_SERVER_VERSION":           true,
}

var allowedLogLevels = map[string]bool{
	"DEBUG":    true,
	"INFO":     true,
	"WARNING":  true,
	"ERROR":    true,
	"CRITICAL": true,
}

// LLMPreset defines a quick-fill option exposed to the UI.
type LLMPreset struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Model       string `json:"model"`
	BaseURL     string `json:"baseUrl"`
	RequiresKey bool   `json:"requiresKey"`
	Notes       string `json:"notes"`
}

var llmPresets = []LLMPreset{
	{
		ID:          "anthropic",
		Label:       "Anthropic (Claude)",
		Model:       "anthropic/claude-sonnet-4-5-20250929",
		BaseURL:     "",
		RequiresKey: true,
		Notes:       "Uses Anthropic's API via LiteLLM. Provide an Anthropic API key.",
	},
	{
		ID:          "openai",
		Label:       "OpenAI",
		Model:       "openai/gpt-5",
		BaseURL:     "",
		RequiresKey: true,
		Notes:       "Uses OpenAI's API via LiteLLM. Provide an OpenAI API key.",
	},
	{
		ID:          "deepseek",
		Label:       "DeepSeek",
		Model:       "deepseek/deepseek-chat",
		BaseURL:     "https://api.deepseek.com",
		RequiresKey: true,
		Notes:       "Uses DeepSeek's OpenAI-compatible API endpoint.",
	},
	{
		ID:          "gemini",
		Label:       "Google Gemini",
		Model:       "gemini/gemini-2.5-pro",
		BaseURL:     "",
		RequiresKey: true,
		Notes:       "Uses Google Gemini API via LiteLLM.",
	},
	{
		ID:          "openrouter",
		Label:       "OpenRouter",
		Model:       "openrouter/anthropic/claude-sonnet-4.5",
		BaseURL:     "https://openrouter.ai/api/v1",
		RequiresKey: true,
		Notes:       "Route across multiple providers through one OpenRouter key.",
	},
	{
		ID:          "ollama",
		Label:       "Ollama (Host / LAN)",
		Model:       "ollama/qwen2.5-coder:32b",
		BaseURL:     "http://host.docker.internal:11434",
		RequiresKey: false,
		Notes:       "Connects to Ollama on the Umbrel host or change to http://<lan-ip>:11434.",
	},
	{
		ID:          "lmstudio",
		Label:       "LM Studio / Local OpenAI",
		Model:       "openai/local-model",
		BaseURL:     "http://host.docker.internal:1234/v1",
		RequiresKey: false,
		Notes:       "OpenAI-compatible local inference server.",
	},
	{
		ID:          "custom",
		Label:       "Custom LiteLLM / Gateway",
		Model:       "",
		BaseURL:     "",
		RequiresKey: false,
		Notes:       "Enter any LiteLLM model identifier and optional custom base URL.",
	},
}

// AppConfig is the persisted structured configuration (saved in state.json).
type AppConfig struct {
	LLM       LLMConfig       `json:"llm"`
	Runtime   RuntimeConfig   `json:"runtime"`
	Security  SecurityConfig  `json:"security"`
	Workspace WorkspaceConfig `json:"workspace"`
	Advanced  AdvancedConfig  `json:"advanced"`
	UpdatedAt string          `json:"updatedAt,omitempty"`
}

type LLMConfig struct {
	Preset  string `json:"preset"`
	Model   string `json:"model"`
	APIKey  string `json:"apiKey"`
	BaseURL string `json:"baseUrl"`
}

type RuntimeConfig struct {
	Mode               string  `json:"mode"` // "local" or "docker"
	Selectable         bool    `json:"selectable"`
	Image              string  `json:"image"`
	Memory             string  `json:"memory"`
	CPUs               float64 `json:"cpus"`
	PidsLimit          int     `json:"pidsLimit"`
	IdleTTLSeconds     int     `json:"idleTtlSeconds"`
	AgentServerVersion string  `json:"agentServerVersion"`
}

type SecurityConfig struct {
	LocalBackendAPIKey  string `json:"localBackendApiKey"`
	OHSecretKey         string `json:"ohSecretKey"`
	AutomationKVSecret  string `json:"automationKvSecret"`
	AllowLANSessionKey  bool   `json:"allowLanSessionKey"`
	DisableTelemetry    bool   `json:"disableTelemetry"`
	LogLevel            string `json:"logLevel"`
	AutomationLogLevel  string `json:"automationLogLevel"`
	EnableFeaturePolicy bool   `json:"enableFeaturePolicy"`
	FeaturesJSON        string `json:"featuresJson"`
}

type WorkspaceConfig struct {
	// ContainerDefaultPath is informational/UI metadata showing which subpath
	// under /projects users intend as the default workspace in Agent Canvas.
	ContainerDefaultPath string `json:"containerDefaultPath"`
}

type AdvancedConfig struct {
	CustomEnv      string `json:"customEnv"`
	SyncConfigTOML bool   `json:"syncConfigToml"`
	ConfigTOML     string `json:"configToml"`
}

type FeaturesPolicy struct {
	Version  int      `json:"version"`
	Disabled []string `json:"disabled"`
}

// SecretAction describes how a PUT request updates a secret field.
type SecretAction struct {
	Action string `json:"action"` // "keep" (default), "set", "clear", "generate"
	Value  string `json:"value,omitempty"`
}

// ConfigUpdateRequest is the API payload accepted by PUT /config/api/config.
type ConfigUpdateRequest struct {
	LLM       LLMUpdate       `json:"llm"`
	Runtime   RuntimeConfig   `json:"runtime"`
	Security  SecurityUpdate  `json:"security"`
	Workspace WorkspaceConfig `json:"workspace"`
	Advanced  AdvancedUpdate  `json:"advanced"`
	Restart   bool            `json:"restart"`
}

type LLMUpdate struct {
	Preset  string       `json:"preset"`
	Model   string       `json:"model"`
	APIKey  SecretAction `json:"apiKey"`
	BaseURL string       `json:"baseUrl"`
}

type SecurityUpdate struct {
	LocalBackendAPIKey  SecretAction `json:"localBackendApiKey"`
	OHSecretKey         SecretAction `json:"ohSecretKey"`
	AutomationKVSecret  SecretAction `json:"automationKvSecret"`
	AllowLANSessionKey  bool         `json:"allowLanSessionKey"`
	DisableTelemetry    bool         `json:"disableTelemetry"`
	LogLevel            string       `json:"logLevel"`
	AutomationLogLevel  string       `json:"automationLogLevel"`
	EnableFeaturePolicy bool         `json:"enableFeaturePolicy"`
	FeaturesJSON        string       `json:"featuresJson"`
}

type AdvancedUpdate struct {
	CustomEnv       string `json:"customEnv"`
	CustomEnvEdited bool   `json:"customEnvEdited"`
	SyncConfigTOML  bool   `json:"syncConfigToml"`
	ConfigTOML      string `json:"configToml"`
}

// SecretView exposes only safe metadata about a stored secret.
type SecretView struct {
	Configured bool   `json:"configured"`
	Preview    string `json:"preview"`
}

// ConfigView is the safe API response returned by GET /config/api/config.
type ConfigView struct {
	LLM            LLMView         `json:"llm"`
	Runtime        RuntimeConfig   `json:"runtime"`
	Security       SecurityView    `json:"security"`
	Workspace      WorkspaceConfig `json:"workspace"`
	Advanced       AdvancedView    `json:"advanced"`
	Presets        []LLMPreset     `json:"presets"`
	UpdatedAt      string          `json:"updatedAt,omitempty"`
	RestartNeeded  bool            `json:"restartNeeded"`
	AppliedAt      string          `json:"appliedAt,omitempty"`
	ManagedEnvKeys []string        `json:"managedEnvKeys"`
}

type LLMView struct {
	Preset  string     `json:"preset"`
	Model   string     `json:"model"`
	APIKey  SecretView `json:"apiKey"`
	BaseURL string     `json:"baseUrl"`
}

type SecurityView struct {
	LocalBackendAPIKey  SecretView `json:"localBackendApiKey"`
	OHSecretKey         SecretView `json:"ohSecretKey"`
	AutomationKVSecret  SecretView `json:"automationKvSecret"`
	AllowLANSessionKey  bool       `json:"allowLanSessionKey"`
	DisableTelemetry    bool       `json:"disableTelemetry"`
	LogLevel            string     `json:"logLevel"`
	AutomationLogLevel  string     `json:"automationLogLevel"`
	EnableFeaturePolicy bool       `json:"enableFeaturePolicy"`
	FeaturesJSON        string     `json:"featuresJson"`
}

type AdvancedView struct {
	CustomEnvMasked  string `json:"customEnvMasked"`
	CustomEnvCount   int    `json:"customEnvCount"`
	CustomEnvSecrets int    `json:"customEnvSecrets"`
	SyncConfigTOML   bool   `json:"syncConfigToml"`
	ConfigTOML       string `json:"configToml"`
}

type EnvPair struct {
	Key   string
	Value string
}

func defaultConfig() (AppConfig, error) {
	ohSecret, err := generateHexSecret(32)
	if err != nil {
		return AppConfig{}, err
	}
	backendKey, err := generateHexSecret(32)
	if err != nil {
		return AppConfig{}, err
	}
	automationSecret, err := generateHexSecret(32)
	if err != nil {
		return AppConfig{}, err
	}

	return AppConfig{
		LLM: LLMConfig{
			Preset:  "anthropic",
			Model:   "",
			APIKey:  "",
			BaseURL: "",
		},
		Runtime: RuntimeConfig{
			Mode:               "local",
			Selectable:         false,
			Image:              "ghcr.io/openhands/agent-server:latest-python",
			Memory:             "4g",
			CPUs:               2.0,
			PidsLimit:          512,
			IdleTTLSeconds:     1200,
			AgentServerVersion: "",
		},
		Security: SecurityConfig{
			LocalBackendAPIKey:  backendKey,
			OHSecretKey:         ohSecret,
			AutomationKVSecret:  automationSecret,
			AllowLANSessionKey:  false,
			DisableTelemetry:    true,
			LogLevel:            "WARNING",
			AutomationLogLevel:  "WARNING",
			EnableFeaturePolicy: false,
			FeaturesJSON:        "{\n  \"version\": 1,\n  \"disabled\": []\n}",
		},
		Workspace: WorkspaceConfig{
			ContainerDefaultPath: "/projects",
		},
		Advanced: AdvancedConfig{
			CustomEnv:      "",
			SyncConfigTOML: false,
			ConfigTOML:     "",
		},
	}, nil
}

func generateHexSecret(numBytes int) (string, error) {
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate random secret: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

func maskSecret(v string) SecretView {
	if v == "" {
		return SecretView{Configured: false, Preview: ""}
	}
	if len(v) < 8 {
		return SecretView{Configured: true, Preview: "••••••••"}
	}
	return SecretView{Configured: true, Preview: "••••••••" + v[len(v)-4:]}
}

func sortedManagedKeys() []string {
	keys := make([]string, 0, len(managedEnvKeys))
	for k := range managedEnvKeys {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func validateHTTPURL(raw string, fieldName string) error {
	if raw == "" {
		return nil
	}
	if len(raw) > MaxURLLength {
		return fmt.Errorf("%s exceeds max length %d", fieldName, MaxURLLength)
	}
	if strings.ContainsAny(raw, "\r\n") {
		return fmt.Errorf("%s must not contain newlines", fieldName)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%s is not a valid URL: %w", fieldName, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("%s must use http:// or https://", fieldName)
	}
	if u.Host == "" {
		return fmt.Errorf("%s must include a host", fieldName)
	}
	if u.User != nil {
		return fmt.Errorf("%s must not embed credentials in URL", fieldName)
	}
	return nil
}

func validateSingleLine(val, fieldName string, maxLen int) error {
	if len(val) > maxLen {
		return fmt.Errorf("%s exceeds max length %d", fieldName, maxLen)
	}
	if strings.ContainsAny(val, "\r\n\x00") {
		return fmt.Errorf("%s must be a single line without NUL characters", fieldName)
	}
	return nil
}

func validateFeaturesJSON(raw string) (string, error) {
	if len(raw) > MaxFeaturesJSONByte {
		return "", fmt.Errorf("features JSON exceeds max size %d bytes", MaxFeaturesJSONByte)
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("features JSON cannot be empty when feature policy is enabled")
	}
	var policy FeaturesPolicy
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&policy); err != nil {
		return "", fmt.Errorf("invalid features JSON (expected {\"version\": 1, \"disabled\": [...]}): %w", err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return "", errors.New("features JSON must contain a single JSON object")
	}
	if policy.Version != 1 {
		return "", fmt.Errorf("features JSON version must be 1, got %d", policy.Version)
	}
	if policy.Disabled == nil {
		policy.Disabled = []string{}
	}
	seen := make(map[string]bool, len(policy.Disabled))
	clean := make([]string, 0, len(policy.Disabled))
	for _, item := range policy.Disabled {
		s := strings.TrimSpace(item)
		if s == "" {
			return "", errors.New("features JSON disabled list must not contain empty strings")
		}
		if len(s) > 128 || strings.ContainsAny(s, "\r\n\x00") {
			return "", fmt.Errorf("invalid feature identifier %q", item)
		}
		if !seen[s] {
			seen[s] = true
			clean = append(clean, s)
		}
	}
	policy.Disabled = clean
	pretty, err := json.MarshalIndent(policy, "", "  ")
	if err != nil {
		return "", err
	}
	return string(pretty), nil
}

func compactFeaturesJSON(raw string) (string, error) {
	pretty, err := validateFeaturesJSON(raw)
	if err != nil {
		return "", err
	}
	var policy FeaturesPolicy
	if err := json.Unmarshal([]byte(pretty), &policy); err != nil {
		return "", err
	}
	compact, err := json.Marshal(policy)
	if err != nil {
		return "", err
	}
	return string(compact), nil
}

// validateTOML performs lightweight structural checks suitable for stdlib-only
// validation (section headers, key=value lines, balanced basic quotes, no NUL).
func validateTOML(raw string) error {
	if len(raw) > MaxConfigTOMLBytes {
		return fmt.Errorf("config.toml exceeds max size %d bytes", MaxConfigTOMLBytes)
	}
	if strings.ContainsRune(raw, '\x00') {
		return errors.New("config.toml must not contain NUL bytes")
	}
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	inMultilineBasic := false
	inMultilineLiteral := false
	for idx, line := range lines {
		lineNo := idx + 1
		if inMultilineBasic {
			if strings.Contains(line, `"""`) {
				inMultilineBasic = false
			}
			continue
		}
		if inMultilineLiteral {
			if strings.Contains(line, `'''`) {
				inMultilineLiteral = false
			}
			continue
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.HasPrefix(trimmed, "[") {
			if strings.HasPrefix(trimmed, "[[") {
				if !strings.Contains(trimmed[2:], "]]") {
					return fmt.Errorf("config.toml line %d: unclosed array-of-tables header", lineNo)
				}
				continue
			}
			if !strings.Contains(trimmed[1:], "]") {
				return fmt.Errorf("config.toml line %d: unclosed table header", lineNo)
			}
			continue
		}
		eq := strings.IndexByte(trimmed, '=')
		if eq <= 0 {
			return fmt.Errorf("config.toml line %d: expected key = value or [section]", lineNo)
		}
		key := strings.TrimSpace(trimmed[:eq])
		val := strings.TrimSpace(trimmed[eq+1:])
		if key == "" {
			return fmt.Errorf("config.toml line %d: empty key", lineNo)
		}
		if strings.HasPrefix(val, `"""`) {
			rest := val[3:]
			if !strings.Contains(rest, `"""`) {
				inMultilineBasic = true
			}
		} else if strings.HasPrefix(val, `'''`) {
			rest := val[3:]
			if !strings.Contains(rest, `'''`) {
				inMultilineLiteral = true
			}
		}
	}
	if inMultilineBasic || inMultilineLiteral {
		return errors.New("config.toml has an unclosed multiline string")
	}
	return nil
}

// parseCustomEnv strictly parses KEY=VALUE lines for custom.env, enforcing
// safe key names and rejecting managed or dangerous overrides.
func parseCustomEnv(raw string) ([]EnvPair, error) {
	if len(raw) > MaxCustomEnvBytes {
		return nil, fmt.Errorf("custom env exceeds max size %d bytes", MaxCustomEnvBytes)
	}
	if strings.ContainsRune(raw, '\x00') {
		return nil, errors.New("custom env must not contain NUL bytes")
	}
	var pairs []EnvPair
	seen := make(map[string]int)
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	for idx, rawLine := range lines {
		lineNo := idx + 1
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			return nil, fmt.Errorf("custom env line %d: expected KEY=VALUE", lineNo)
		}
		key := strings.TrimSpace(line[:eq])
		val := line[eq+1:]
		if !envKeyRegex.MatchString(key) {
			return nil, fmt.Errorf("custom env line %d: invalid variable name %q", lineNo, key)
		}
		if dangerousEnvKeys[key] {
			return nil, fmt.Errorf("custom env line %d: variable %q is protected and cannot be overridden", lineNo, key)
		}
		if managedEnvKeys[key] {
			return nil, fmt.Errorf("custom env line %d: variable %q is managed by the structured form above", lineNo, key)
		}
		if strings.Contains(val, "••••••••") {
			return nil, fmt.Errorf("custom env line %d: masked placeholder found for %q; reveal values before editing or keep the field untouched", lineNo, key)
		}
		if existingIdx, ok := seen[key]; ok {
			pairs[existingIdx].Value = val
			continue
		}
		seen[key] = len(pairs)
		pairs = append(pairs, EnvPair{Key: key, Value: val})
	}
	return pairs, nil
}

func maskCustomEnv(raw string) (masked string, total int, secretCount int) {
	pairs, err := parseCustomEnv(raw)
	if err != nil {
		return "", 0, 0
	}
	if len(pairs) == 0 {
		return "", 0, 0
	}
	out := make([]string, 0, len(pairs))
	for _, p := range pairs {
		total++
		if secretKeyHint.MatchString(p.Key) && p.Value != "" {
			secretCount++
			out = append(out, fmt.Sprintf("%s=%s", p.Key, maskSecret(p.Value).Preview))
		} else {
			out = append(out, fmt.Sprintf("%s=%s", p.Key, p.Value))
		}
	}
	return strings.Join(out, "\n"), total, secretCount
}

func validateWorkspacePath(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "/projects", nil
	}
	if err := validateSingleLine(s, "workspace path", MaxPathLength); err != nil {
		return "", err
	}
	cleaned := path.Clean(s)
	if !strings.HasPrefix(cleaned, "/projects") {
		return "", errors.New("workspace path must stay under /projects")
	}
	if cleaned != "/projects" && !strings.HasPrefix(cleaned, "/projects/") {
		return "", errors.New("workspace path must stay under /projects")
	}
	return cleaned, nil
}

func validateConfig(cfg *AppConfig) error {
	// LLM settings
	cfg.LLM.Preset = strings.TrimSpace(cfg.LLM.Preset)
	cfg.LLM.Model = strings.TrimSpace(cfg.LLM.Model)
	cfg.LLM.BaseURL = strings.TrimSpace(cfg.LLM.BaseURL)
	if err := validateSingleLine(cfg.LLM.Model, "LLM model", MaxModelLength); err != nil {
		return err
	}
	if err := validateSingleLine(cfg.LLM.APIKey, "LLM API key", MaxSecretLength); err != nil {
		return err
	}
	if err := validateHTTPURL(cfg.LLM.BaseURL, "LLM base URL"); err != nil {
		return err
	}

	// Runtime settings
	cfg.Runtime.Mode = strings.ToLower(strings.TrimSpace(cfg.Runtime.Mode))
	if cfg.Runtime.Mode == "" {
		cfg.Runtime.Mode = "local"
	}
	if cfg.Runtime.Mode != "local" && cfg.Runtime.Mode != "docker" {
		return fmt.Errorf("runtime mode must be 'local' or 'docker', got %q", cfg.Runtime.Mode)
	}
	cfg.Runtime.Image = strings.TrimSpace(cfg.Runtime.Image)
	if err := validateSingleLine(cfg.Runtime.Image, "conversation image", MaxImageLength); err != nil {
		return err
	}
	if cfg.Runtime.Mode == "docker" && cfg.Runtime.Image == "" {
		return errors.New("conversation image is required when runtime mode is 'docker'")
	}
	cfg.Runtime.Memory = strings.ToLower(strings.TrimSpace(cfg.Runtime.Memory))
	if cfg.Runtime.Memory == "" {
		cfg.Runtime.Memory = "4g"
	}
	if !memoryRegex.MatchString(cfg.Runtime.Memory) {
		return fmt.Errorf("container memory %q must look like 512m, 2g, or 4g", cfg.Runtime.Memory)
	}
	if cfg.Runtime.CPUs < 0.25 || cfg.Runtime.CPUs > 128 {
		return fmt.Errorf("container CPUs must be between 0.25 and 128, got %v", cfg.Runtime.CPUs)
	}
	if cfg.Runtime.PidsLimit < 64 || cfg.Runtime.PidsLimit > 65536 {
		return fmt.Errorf("container PIDs limit must be between 64 and 65536, got %d", cfg.Runtime.PidsLimit)
	}
	if cfg.Runtime.IdleTTLSeconds < 60 || cfg.Runtime.IdleTTLSeconds > 604800 {
		return fmt.Errorf("idle TTL must be between 60 and 604800 seconds, got %d", cfg.Runtime.IdleTTLSeconds)
	}
	cfg.Runtime.AgentServerVersion = strings.TrimSpace(cfg.Runtime.AgentServerVersion)
	if err := validateSingleLine(cfg.Runtime.AgentServerVersion, "agent server version", MaxVersionLength); err != nil {
		return err
	}

	// Security settings
	if err := validateSingleLine(cfg.Security.LocalBackendAPIKey, "LOCAL_BACKEND_API_KEY", MaxSecretLength); err != nil {
		return err
	}
	if err := validateSingleLine(cfg.Security.OHSecretKey, "OH_SECRET_KEY", MaxSecretLength); err != nil {
		return err
	}
	if err := validateSingleLine(cfg.Security.AutomationKVSecret, "AUTOMATION_KV_SECRET", MaxSecretLength); err != nil {
		return err
	}
	cfg.Security.LogLevel = strings.ToUpper(strings.TrimSpace(cfg.Security.LogLevel))
	if cfg.Security.LogLevel == "" {
		cfg.Security.LogLevel = "WARNING"
	}
	if !allowedLogLevels[cfg.Security.LogLevel] {
		return fmt.Errorf("invalid log level %q", cfg.Security.LogLevel)
	}
	cfg.Security.AutomationLogLevel = strings.ToUpper(strings.TrimSpace(cfg.Security.AutomationLogLevel))
	if cfg.Security.AutomationLogLevel == "" {
		cfg.Security.AutomationLogLevel = "WARNING"
	}
	if !allowedLogLevels[cfg.Security.AutomationLogLevel] {
		return fmt.Errorf("invalid automation log level %q", cfg.Security.AutomationLogLevel)
	}
	if cfg.Security.EnableFeaturePolicy {
		pretty, err := validateFeaturesJSON(cfg.Security.FeaturesJSON)
		if err != nil {
			return err
		}
		cfg.Security.FeaturesJSON = pretty
	} else if strings.TrimSpace(cfg.Security.FeaturesJSON) != "" {
		// Validate even when disabled so invalid JSON isn't silently stored.
		pretty, err := validateFeaturesJSON(cfg.Security.FeaturesJSON)
		if err != nil {
			return err
		}
		cfg.Security.FeaturesJSON = pretty
	}

	// Workspace settings
	cleanedPath, err := validateWorkspacePath(cfg.Workspace.ContainerDefaultPath)
	if err != nil {
		return err
	}
	cfg.Workspace.ContainerDefaultPath = cleanedPath

	// Advanced settings
	pairs, err := parseCustomEnv(cfg.Advanced.CustomEnv)
	if err != nil {
		return err
	}
	normalized := make([]string, 0, len(pairs))
	for _, p := range pairs {
		normalized = append(normalized, p.Key+"="+p.Value)
	}
	cfg.Advanced.CustomEnv = strings.Join(normalized, "\n")

	if err := validateTOML(cfg.Advanced.ConfigTOML); err != nil {
		return err
	}
	return nil
}

// renderEnvFile builds the KEY=VALUE lines read by openhands's POSIX sh loader.
// No quotes are added; every value is validated single-line and exported with
// double-quoted "$key=$val" in sh so shell metacharacters are never executed.
func renderEnvFile(cfg AppConfig, featuresFilePath string) (string, error) {
	var pairs []EnvPair
	add := func(k, v string) {
		if v == "" {
			return
		}
		pairs = append(pairs, EnvPair{Key: k, Value: v})
	}

	// LLM
	add("LLM_MODEL", cfg.LLM.Model)
	add("LLM_API_KEY", cfg.LLM.APIKey)
	add("LLM_BASE_URL", cfg.LLM.BaseURL)

	// Runtime
	add("OH_CONVERSATION_RUNTIME", cfg.Runtime.Mode)
	if cfg.Runtime.Selectable {
		add("OH_CONVERSATION_RUNTIME_SELECTABLE", "1")
	}
	if cfg.Runtime.Mode == "docker" || cfg.Runtime.Selectable {
		add("OH_CONVERSATION_IMAGE", cfg.Runtime.Image)
		add("OH_CONVERSATION_CONTAINER_MEMORY", cfg.Runtime.Memory)
		add("OH_CONVERSATION_CONTAINER_CPUS", strconv.FormatFloat(cfg.Runtime.CPUs, 'f', -1, 64))
		add("OH_CONVERSATION_CONTAINER_PIDS_LIMIT", strconv.Itoa(cfg.Runtime.PidsLimit))
		add("OH_CONVERSATION_IDLE_TTL_SECONDS", strconv.Itoa(cfg.Runtime.IdleTTLSeconds))
	}
	add("OH_AGENT_SERVER_VERSION", cfg.Runtime.AgentServerVersion)

	// Security & Canvas
	add("LOCAL_BACKEND_API_KEY", cfg.Security.LocalBackendAPIKey)
	add("OH_SECRET_KEY", cfg.Security.OHSecretKey)
	add("AUTOMATION_KV_SECRET", cfg.Security.AutomationKVSecret)
	if cfg.Security.AllowLANSessionKey {
		add("AGENT_CANVAS_ALLOW_LAN_SESSION_KEY", "true")
	}
	if cfg.Security.DisableTelemetry {
		add("AGENT_CANVAS_DISABLE_TELEMETRY", "true")
	}
	add("LOG_LEVEL", cfg.Security.LogLevel)
	add("AUTOMATION_LOG_LEVEL", cfg.Security.AutomationLogLevel)
	if cfg.Security.EnableFeaturePolicy && featuresFilePath != "" {
		add("AGENT_CANVAS_FEATURES_FILE", featuresFilePath)
	}

	// Custom overrides (already validated against dangerous & managed keys)
	customPairs, err := parseCustomEnv(cfg.Advanced.CustomEnv)
	if err != nil {
		return "", err
	}
	pairs = append(pairs, customPairs...)

	var b strings.Builder
	b.WriteString("# Generated by phaus-openhands config panel. Edit via /config.\n")
	for _, p := range pairs {
		if !envKeyRegex.MatchString(p.Key) || dangerousEnvKeys[p.Key] {
			return "", fmt.Errorf("refusing to emit unsafe env var %q", p.Key)
		}
		if strings.ContainsAny(p.Value, "\r\n\x00") {
			return "", fmt.Errorf("refusing to emit multiline value for %q", p.Key)
		}
		b.WriteString(p.Key)
		b.WriteByte('=')
		b.WriteString(p.Value)
		b.WriteByte('\n')
	}
	return b.String(), nil
}
