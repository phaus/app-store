package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateFeaturesJSON(t *testing.T) {
	got, err := validateFeaturesJSON(`{"version":1,"disabled":["backends.add","backends.add","foo.bar"]}`)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(got, `"backends.add"`) || strings.Count(got, `"backends.add"`) != 1 {
		t.Fatalf("expected deduplicated disabled list, got %s", got)
	}

	cases := []struct {
		name string
		raw  string
	}{
		{"empty", ""},
		{"bad version", `{"version":2,"disabled":[]}`},
		{"unknown field", `{"version":1,"disabled":[],"extra":true}`},
		{"trailing json", `{"version":1,"disabled":[]}{}`},
		{"empty item", `{"version":1,"disabled":[""]}`},
		{"malformed", `{not json`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := validateFeaturesJSON(tc.raw); err == nil {
				t.Fatalf("expected error for %q, got nil", tc.raw)
			}
		})
	}
}

func TestValidateTOML(t *testing.T) {
	valid := `
# comment
[llm]
model = "anthropic/claude-sonnet-4-5-20250929"
notes = """
multi
line
"""

[[servers]]
name = "local"
`
	if err := validateTOML(valid); err != nil {
		t.Fatalf("unexpected error for valid TOML: %v", err)
	}

	invalid := []string{
		"[llm\nmodel = \"x\"",
		"[[servers]\nname = \"x\"",
		"not a key value line",
		"key = \"\"\"\nunclosed",
		"key = \"ok\"\x00",
	}
	for _, raw := range invalid {
		if err := validateTOML(raw); err == nil {
			t.Fatalf("expected error for TOML %q, got nil", raw)
		}
	}
}

func TestParseAndMaskCustomEnv(t *testing.T) {
	raw := "# comment\r\nFOO=bar\r\nMY_API_KEY=supersecret1234\r\nFOO=baz\r\n"
	pairs, err := parseCustomEnv(raw)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(pairs) != 2 {
		t.Fatalf("expected 2 deduplicated pairs, got %d: %+v", len(pairs), pairs)
	}
	if pairs[0].Key != "FOO" || pairs[0].Value != "baz" {
		t.Fatalf("expected FOO=baz, got %+v", pairs[0])
	}

	masked, total, secretCount := maskCustomEnv(raw)
	if total != 2 || secretCount != 1 {
		t.Fatalf("expected total=2 secretCount=1, got %d %d", total, secretCount)
	}
	if strings.Contains(masked, "supersecret1234") {
		t.Fatalf("expected secret value to be masked, got %q", masked)
	}
	if !strings.Contains(masked, "FOO=baz") {
		t.Fatalf("expected non-secret value visible, got %q", masked)
	}

	badInputs := []string{
		"1INVALID=val",
		"LD_PRELOAD=/tmp/evil.so",
		"PATH=/tmp",
		"HOME=/tmp",
		"PORT=9999",
		"LLM_MODEL=override",
		"OH_SECRET_KEY=override",
		"MY_TOKEN=••••••••1234",
		"NO_EQUALS_SIGN",
	}
	for _, in := range badInputs {
		if _, err := parseCustomEnv(in); err == nil {
			t.Fatalf("expected error for %q, got nil", in)
		}
	}
}

func TestValidateConfigAndRenderEnv(t *testing.T) {
	cfg, err := defaultConfig()
	if err != nil {
		t.Fatalf("defaultConfig: %v", err)
	}
	cfg.LLM.Model = "ollama/qwen2.5-coder:32b"
	cfg.LLM.BaseURL = "http://host.docker.internal:11434"
	cfg.Runtime.Mode = "docker"
	cfg.Security.EnableFeaturePolicy = true
	cfg.Security.FeaturesJSON = `{"version":1,"disabled":["backends.add"]}`
	cfg.Workspace.ContainerDefaultPath = "/projects/my-app/../other"

	if err := validateConfig(&cfg); err != nil {
		t.Fatalf("validateConfig: %v", err)
	}
	if cfg.Workspace.ContainerDefaultPath != "/projects/other" {
		t.Fatalf("expected cleaned path /projects/other, got %q", cfg.Workspace.ContainerDefaultPath)
	}

	rendered, err := renderEnvFile(cfg, "/config/features.json")
	if err != nil {
		t.Fatalf("renderEnvFile: %v", err)
	}
	for _, want := range []string{
		"LLM_MODEL=ollama/qwen2.5-coder:32b",
		"LLM_BASE_URL=http://host.docker.internal:11434",
		"OH_CONVERSATION_RUNTIME=docker",
		"OH_CONVERSATION_IMAGE=ghcr.io/openhands/agent-server:latest-python",
		"AGENT_CANVAS_FEATURES_FILE=/config/features.json",
		"AGENT_CANVAS_DISABLE_TELEMETRY=true",
	} {
		if !strings.Contains(rendered, want+"\n") {
			t.Fatalf("expected %q in rendered env:\n%s", want, rendered)
		}
	}
	if strings.Contains(rendered, "AGENT_CANVAS_FEATURES=") {
		t.Fatalf("must not emit AGENT_CANVAS_FEATURES alongside AGENT_CANVAS_FEATURES_FILE")
	}

	// Reject workspace escape and unsafe URLs.
	bad := cfg
	bad.Workspace.ContainerDefaultPath = "/etc/passwd"
	if err := validateConfig(&bad); err == nil {
		t.Fatal("expected error for escaping workspace path")
	}
	bad = cfg
	bad.LLM.BaseURL = "http://user:pass@example.com"
	if err := validateConfig(&bad); err == nil {
		t.Fatal("expected error for URL with embedded credentials")
	}
	bad = cfg
	bad.LLM.BaseURL = "file:///etc/passwd"
	if err := validateConfig(&bad); err == nil {
		t.Fatal("expected error for non-http URL scheme")
	}
}

func TestShellLoaderPreventsInjection(t *testing.T) {
	dir := t.TempDir()
	sentinel := filepath.Join(dir, "pwned")
	envPath := filepath.Join(dir, "openhands.env")
	outPath := filepath.Join(dir, "out.txt")

	payload := "$(touch " + sentinel + ") `touch " + sentinel + "` 'quoted' \"double\" ; true"
	envContent := "SAFE_VAL=" + payload + "\n" +
		"LD_PRELOAD=/tmp/evil.so\n" +
		"BAD-KEY=nope\n" +
		"NOEQUALS\n" +
		"# comment\n"
	if err := os.WriteFile(envPath, []byte(envContent), 0o600); err != nil {
		t.Fatalf("write env: %v", err)
	}

	// Mirrors the POSIX sh loader embedded in phaus-openhands/docker-compose.yml.
	script := `
set -eu
cr=$(printf '\r')
if [ -f "$ENV_FILE" ]; then
  while IFS= read -r line || [ -n "$line" ]; do
    line=${line%"$cr"}
    case "$line" in
      ''|\#*) continue ;;
      *=*) ;;
      *) continue ;;
    esac
    key=${line%%=*}
    val=${line#*=}
    case "$key" in
      ''|[0-9]*|*[!A-Za-z0-9_]*) continue ;;
      PATH|HOME|USER|SHELL|PWD|IFS|ENV|BASH_ENV|LD_PRELOAD|LD_LIBRARY_PATH|LD_AUDIT|PYTHONPATH|PYTHONSTARTUP|NODE_OPTIONS) continue ;;
    esac
    export "$key=$val"
  done < "$ENV_FILE"
fi
printf '%s\n%s\n' "$SAFE_VAL" "${LD_PRELOAD:-UNSET}" > "$OUT_FILE"
`
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Env = []string{"ENV_FILE=" + envPath, "OUT_FILE=" + outPath, "PATH=/usr/bin:/bin"}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("sh loader failed: %v (%s)", err, string(out))
	}
	if _, err := os.Stat(sentinel); err == nil {
		t.Fatal("command injection occurred: sentinel file was created")
	}
	gotBytes, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read out: %v", err)
	}
	lines := strings.Split(strings.TrimSuffix(string(gotBytes), "\n"), "\n")
	if len(lines) != 2 || lines[0] != payload || lines[1] != "UNSET" {
		t.Fatalf("unexpected loader output: %#v (want %q, UNSET)", lines, payload)
	}
}
