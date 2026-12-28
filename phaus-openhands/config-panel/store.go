package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	stateFileName      = "state.json"
	envFileName        = "openhands.env"
	featuresFileName   = "features.json"
	configTOMLFileName = "config.toml"
	syncMarkerFileName = "sync-config-toml"
)

type persistedState struct {
	Config      AppConfig `json:"config"`
	AppliedHash string    `json:"appliedHash,omitempty"`
	AppliedAt   string    `json:"appliedAt,omitempty"`
}

// ConfigStore manages validated persistence and rendering of OpenHands config
// files under CONFIG_DIR.
type ConfigStore struct {
	mu        sync.Mutex
	dir       string
	sharedGID int
	state     persistedState
}

func NewConfigStore(dir string, sharedGID int) *ConfigStore {
	return &ConfigStore{
		dir:       dir,
		sharedGID: sharedGID,
	}
}

func (s *ConfigStore) Init() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := os.MkdirAll(s.dir, 0o750); err != nil {
		return fmt.Errorf("create config dir %s: %w", s.dir, err)
	}
	if s.sharedGID > 0 {
		// Best-effort so the openhands container group can traverse /config.
		_ = os.Chown(s.dir, -1, s.sharedGID)
	}

	statePath := filepath.Join(s.dir, stateFileName)
	raw, err := os.ReadFile(statePath)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("read state file: %w", err)
		}
		cfg, err := defaultConfig()
		if err != nil {
			return err
		}
		cfg.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		s.state = persistedState{Config: cfg}
		hash, err := s.writeArtifactsLocked(cfg)
		if err != nil {
			return err
		}
		// On initial creation, OpenHands has not started yet and will boot with this hash.
		s.state.AppliedHash = hash
		s.state.AppliedAt = cfg.UpdatedAt
		return s.writeStateLocked()
	}

	var loaded persistedState
	if err := json.Unmarshal(raw, &loaded); err != nil {
		return fmt.Errorf("parse %s: %w", statePath, err)
	}
	if err := validateConfig(&loaded.Config); err != nil {
		return fmt.Errorf("invalid persisted config: %w", err)
	}
	s.state = loaded
	if _, err := s.writeArtifactsLocked(s.state.Config); err != nil {
		return err
	}
	return nil
}

func (s *ConfigStore) View() ConfigView {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.viewLocked()
}

func (s *ConfigStore) viewLocked() ConfigView {
	cfg := s.state.Config
	maskedEnv, envCount, envSecrets := maskCustomEnv(cfg.Advanced.CustomEnv)
	currentHash := configHash(cfg)
	return ConfigView{
		LLM: LLMView{
			Preset:  cfg.LLM.Preset,
			Model:   cfg.LLM.Model,
			APIKey:  maskSecret(cfg.LLM.APIKey),
			BaseURL: cfg.LLM.BaseURL,
		},
		Runtime: cfg.Runtime,
		Security: SecurityView{
			LocalBackendAPIKey:  maskSecret(cfg.Security.LocalBackendAPIKey),
			OHSecretKey:         maskSecret(cfg.Security.OHSecretKey),
			AutomationKVSecret:  maskSecret(cfg.Security.AutomationKVSecret),
			AllowLANSessionKey:  cfg.Security.AllowLANSessionKey,
			DisableTelemetry:    cfg.Security.DisableTelemetry,
			LogLevel:            cfg.Security.LogLevel,
			AutomationLogLevel:  cfg.Security.AutomationLogLevel,
			EnableFeaturePolicy: cfg.Security.EnableFeaturePolicy,
			FeaturesJSON:        cfg.Security.FeaturesJSON,
		},
		Workspace: cfg.Workspace,
		Advanced: AdvancedView{
			CustomEnvMasked:  maskedEnv,
			CustomEnvCount:   envCount,
			CustomEnvSecrets: envSecrets,
			SyncConfigTOML:   cfg.Advanced.SyncConfigTOML,
			ConfigTOML:       cfg.Advanced.ConfigTOML,
		},
		Presets:        llmPresets,
		UpdatedAt:      cfg.UpdatedAt,
		RestartNeeded:  currentHash != s.state.AppliedHash,
		AppliedAt:      s.state.AppliedAt,
		ManagedEnvKeys: sortedManagedKeys(),
	}
}

// RawCustomEnv returns the unmasked custom.env text for explicit reveal requests.
func (s *ConfigStore) RawCustomEnv() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.Config.Advanced.CustomEnv
}

// LLMSettings returns the current LLM configuration for connection testing.
func (s *ConfigStore) LLMSettings() LLMConfig {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.Config.LLM
}

// RuntimeMode returns the current saved runtime mode ("local" or "docker").
func (s *ConfigStore) RuntimeMode() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.Config.Runtime.Mode
}

// ApplyUpdate merges a partial/secret-aware update into the stored config,
// validates it, and atomically writes all output artifacts.
func (s *ConfigStore) ApplyUpdate(req ConfigUpdateRequest) (ConfigView, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	next := s.state.Config

	// LLM
	next.LLM.Preset = req.LLM.Preset
	next.LLM.Model = req.LLM.Model
	next.LLM.BaseURL = req.LLM.BaseURL
	apiKey, err := applySecretAction(next.LLM.APIKey, req.LLM.APIKey, false, "LLM API key")
	if err != nil {
		return ConfigView{}, err
	}
	next.LLM.APIKey = apiKey

	// Runtime
	next.Runtime = req.Runtime

	// Security
	backendKey, err := applySecretAction(next.Security.LocalBackendAPIKey, req.Security.LocalBackendAPIKey, true, "LOCAL_BACKEND_API_KEY")
	if err != nil {
		return ConfigView{}, err
	}
	ohSecret, err := applySecretAction(next.Security.OHSecretKey, req.Security.OHSecretKey, true, "OH_SECRET_KEY")
	if err != nil {
		return ConfigView{}, err
	}
	autoSecret, err := applySecretAction(next.Security.AutomationKVSecret, req.Security.AutomationKVSecret, true, "AUTOMATION_KV_SECRET")
	if err != nil {
		return ConfigView{}, err
	}
	next.Security = SecurityConfig{
		LocalBackendAPIKey:  backendKey,
		OHSecretKey:         ohSecret,
		AutomationKVSecret:  autoSecret,
		AllowLANSessionKey:  req.Security.AllowLANSessionKey,
		DisableTelemetry:    req.Security.DisableTelemetry,
		LogLevel:            req.Security.LogLevel,
		AutomationLogLevel:  req.Security.AutomationLogLevel,
		EnableFeaturePolicy: req.Security.EnableFeaturePolicy,
		FeaturesJSON:        req.Security.FeaturesJSON,
	}

	// Workspace
	next.Workspace = req.Workspace

	// Advanced
	next.Advanced.SyncConfigTOML = req.Advanced.SyncConfigTOML
	next.Advanced.ConfigTOML = req.Advanced.ConfigTOML
	if req.Advanced.CustomEnvEdited {
		next.Advanced.CustomEnv = req.Advanced.CustomEnv
	}

	if err := validateConfig(&next); err != nil {
		return ConfigView{}, err
	}

	next.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	if _, err := s.writeArtifactsLocked(next); err != nil {
		return ConfigView{}, err
	}
	s.state.Config = next
	if err := s.writeStateLocked(); err != nil {
		return ConfigView{}, err
	}
	return s.viewLocked(), nil
}

// MarkApplied records that OpenHands was restarted with the current artifacts.
func (s *ConfigStore) MarkApplied() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state.AppliedHash = configHash(s.state.Config)
	s.state.AppliedAt = time.Now().UTC().Format(time.RFC3339)
	return s.writeStateLocked()
}

func applySecretAction(current string, act SecretAction, allowGenerate bool, fieldName string) (string, error) {
	switch act.Action {
	case "", "keep":
		return current, nil
	case "clear":
		return "", nil
	case "set":
		if act.Value == "" {
			return "", fmt.Errorf("%s cannot be empty when action is 'set' (use 'clear' to remove)", fieldName)
		}
		return act.Value, nil
	case "generate":
		if !allowGenerate {
			return "", fmt.Errorf("%s does not support random generation", fieldName)
		}
		return generateHexSecret(32)
	default:
		return "", fmt.Errorf("unknown secret action %q for %s", act.Action, fieldName)
	}
}

func configHash(cfg AppConfig) string {
	// Exclude UpdatedAt so unchanged saves don't falsely mark restart required.
	clone := cfg
	clone.UpdatedAt = ""
	raw, _ := json.Marshal(clone)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func (s *ConfigStore) writeStateLocked() error {
	raw, err := json.MarshalIndent(s.state, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	statePath := filepath.Join(s.dir, stateFileName)
	// Keep a single rollback backup of previous state.json.
	if existing, err := os.ReadFile(statePath); err == nil {
		_ = atomicWriteFile(statePath+".bak", existing, 0o600, 0)
	}
	return atomicWriteFile(statePath, raw, 0o600, 0)
}

func (s *ConfigStore) writeArtifactsLocked(cfg AppConfig) (string, error) {
	featuresContainerPath := ""
	if cfg.Security.EnableFeaturePolicy {
		compact, err := compactFeaturesJSON(cfg.Security.FeaturesJSON)
		if err != nil {
			return "", err
		}
		if err := atomicWriteFile(filepath.Join(s.dir, featuresFileName), []byte(compact+"\n"), 0o644, 0); err != nil {
			return "", err
		}
		featuresContainerPath = "/config/" + featuresFileName
	}

	envContent, err := renderEnvFile(cfg, featuresContainerPath)
	if err != nil {
		return "", err
	}
	// Readable by owner and SHARED_GID (openhands container group) — never world-readable.
	envMode := os.FileMode(0o640)
	gid := s.sharedGID
	if gid <= 0 {
		gid = 0
		envMode = 0o600
	}
	if err := atomicWriteFile(filepath.Join(s.dir, envFileName), []byte(envContent), envMode, gid); err != nil {
		return "", err
	}

	tomlPath := filepath.Join(s.dir, configTOMLFileName)
	markerPath := filepath.Join(s.dir, syncMarkerFileName)
	if cfg.Advanced.ConfigTOML != "" {
		content := cfg.Advanced.ConfigTOML
		if content[len(content)-1] != '\n' {
			content += "\n"
		}
		if err := atomicWriteFile(tomlPath, []byte(content), 0o640, gid); err != nil {
			return "", err
		}
	} else {
		_ = os.Remove(tomlPath)
	}

	if cfg.Advanced.SyncConfigTOML && cfg.Advanced.ConfigTOML != "" {
		if err := atomicWriteFile(markerPath, []byte("enabled\n"), 0o644, 0); err != nil {
			return "", err
		}
	} else {
		_ = os.Remove(markerPath)
	}

	return configHash(cfg), nil
}

func atomicWriteFile(target string, data []byte, mode os.FileMode, gid int) error {
	dir := filepath.Dir(target)
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return fmt.Errorf("create temp file in %s: %w", dir, err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write %s: %w", target, err)
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod %s: %w", target, err)
	}
	if gid > 0 {
		// Best-effort: fails unprivileged in local tests, succeeds as root in container.
		_ = tmp.Chown(-1, gid)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("fsync %s: %w", target, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close %s: %w", target, err)
	}
	if err := os.Rename(tmpPath, target); err != nil {
		return fmt.Errorf("rename %s: %w", target, err)
	}
	cleanup = false
	return nil
}
