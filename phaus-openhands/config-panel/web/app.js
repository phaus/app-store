(function () {
  "use strict";

  const state = {
    config: null,
    presets: [],
    status: null,
    customEnvRevealed: false,
    workspaceRelPath: "",
    logTimer: null,
    confirmCallback: null,
  };

  const $ = (id) => document.getElementById(id);

  function showToast(message, kind) {
    const el = document.createElement("div");
    el.className = "toast toast-" + (kind || "ok");
    el.textContent = message;
    $("toast-container").appendChild(el);
    window.setTimeout(() => {
      el.remove();
    }, 4500);
  }

  function escapeText(v) {
    return String(v == null ? "" : v);
  }

  async function apiFetch(path, options) {
    const opts = Object.assign({ headers: {} }, options || {});
    if (opts.body && typeof opts.body === "object") {
      opts.headers["Content-Type"] = "application/json";
      opts.body = JSON.stringify(opts.body);
    }
    const resp = await fetch(path, opts);
    let data = null;
    const ct = resp.headers.get("content-type") || "";
    if (ct.includes("application/json")) {
      data = await resp.json();
    } else {
      const txt = await resp.text();
      data = { message: txt };
    }
    if (!resp.ok) {
      const err = new Error((data && data.message) || ("HTTP " + resp.status));
      err.status = resp.status;
      throw err;
    }
    return data;
  }

  function formatDate(iso) {
    if (!iso) return "—";
    const d = new Date(iso);
    if (Number.isNaN(d.getTime()) || d.getUTCFullYear() < 2000) return "—";
    return d.toLocaleString();
  }

  function formatSize(bytes) {
    if (bytes < 1024) return bytes + " B";
    if (bytes < 1024 * 1024) return (bytes / 1024).toFixed(1) + " KB";
    return (bytes / (1024 * 1024)).toFixed(1) + " MB";
  }

  function setSecretBadge(elId, secretView) {
    const el = $(elId);
    if (secretView && secretView.configured) {
      el.textContent = "Configured " + (secretView.preview || "");
      el.className = "badge badge-ok";
    } else {
      el.textContent = "Not set";
      el.className = "badge badge-muted";
    }
  }

  function bindSecretSelect(actionId, inputId) {
    const action = $(actionId);
    const input = $(inputId);
    const sync = () => {
      const isSet = action.value === "set";
      input.disabled = !isSet;
      if (!isSet) input.value = "";
    };
    action.addEventListener("change", sync);
    sync();
  }

  function renderPresets(presets, selectedId) {
    const select = $("llm-preset");
    select.textContent = "";
    for (const p of presets) {
      const opt = document.createElement("option");
      opt.value = p.id;
      opt.textContent = p.label;
      select.appendChild(opt);
    }
    select.value = selectedId || "custom";
    updatePresetNotes();
  }

  function updatePresetNotes() {
    const p = state.presets.find((item) => item.id === $("llm-preset").value);
    $("llm-preset-notes").textContent = p ? p.notes : "";
  }

  function applyPresetSelection() {
    const p = state.presets.find((item) => item.id === $("llm-preset").value);
    updatePresetNotes();
    if (!p || p.id === "custom") return;
    $("llm-model").value = p.model;
    $("llm-base-url").value = p.baseUrl;
  }

  function syncFeatureCheckboxFromJSON() {
    try {
      const obj = JSON.parse($("features-json").value || "{}");
      const disabled = Array.isArray(obj.disabled) ? obj.disabled : [];
      $("feature-disable-backends-add").checked = disabled.includes("backends.add");
    } catch (_err) {
      // Leave checkbox as-is while user edits invalid JSON.
    }
  }

  function syncFeatureJSONFromCheckbox() {
    let obj;
    try {
      obj = JSON.parse($("features-json").value || '{"version":1,"disabled":[]}');
    } catch (_err) {
      obj = { version: 1, disabled: [] };
    }
    if (!obj || typeof obj !== "object") obj = { version: 1, disabled: [] };
    obj.version = 1;
    const set = new Set(Array.isArray(obj.disabled) ? obj.disabled : []);
    if ($("feature-disable-backends-add").checked) {
      set.add("backends.add");
    } else {
      set.delete("backends.add");
    }
    obj.disabled = Array.from(set);
    $("features-json").value = JSON.stringify(obj, null, 2);
  }

  function updateDockerRuntimeWarning() {
    const mode = $("runtime-mode").value;
    const container = state.status && state.status.container;
    const missingSocket = container && container.found && !container.hasDockerSocket && !container.hasDockerHostEnv;
    $("docker-runtime-warning").classList.toggle("hidden", !(mode === "docker" && (!container || missingSocket)));
  }

  function applyConfigToForm(cfg) {
    state.config = cfg;
    state.presets = cfg.presets || [];

    renderPresets(state.presets, cfg.llm.preset);
    $("llm-model").value = cfg.llm.model || "";
    $("llm-base-url").value = cfg.llm.baseUrl || "";
    setSecretBadge("llm-api-key-badge", cfg.llm.apiKey);
    $("llm-api-key-action").value = "keep";
    $("llm-api-key-value").value = "";
    $("llm-api-key-value").disabled = true;

    $("runtime-mode").value = cfg.runtime.mode || "local";
    $("runtime-selectable").checked = Boolean(cfg.runtime.selectable);
    $("runtime-image").value = cfg.runtime.image || "";
    $("runtime-memory").value = cfg.runtime.memory || "4g";
    $("runtime-cpus").value = cfg.runtime.cpus != null ? cfg.runtime.cpus : 2;
    $("runtime-pids").value = cfg.runtime.pidsLimit != null ? cfg.runtime.pidsLimit : 512;
    $("runtime-idle-ttl").value = cfg.runtime.idleTtlSeconds != null ? cfg.runtime.idleTtlSeconds : 1200;
    $("runtime-agent-version").value = cfg.runtime.agentServerVersion || "";

    setSecretBadge("backend-key-badge", cfg.security.localBackendApiKey);
    $("backend-key-action").value = "keep";
    $("backend-key-value").value = "";
    $("backend-key-value").disabled = true;

    setSecretBadge("oh-secret-badge", cfg.security.ohSecretKey);
    $("oh-secret-action").value = "keep";
    $("oh-secret-value").value = "";
    $("oh-secret-value").disabled = true;

    setSecretBadge("automation-secret-badge", cfg.security.automationKvSecret);
    $("automation-secret-action").value = "keep";
    $("automation-secret-value").value = "";
    $("automation-secret-value").disabled = true;

    $("log-level").value = cfg.security.logLevel || "WARNING";
    $("automation-log-level").value = cfg.security.automationLogLevel || "WARNING";
    $("disable-telemetry").checked = Boolean(cfg.security.disableTelemetry);
    $("allow-lan-session-key").checked = Boolean(cfg.security.allowLanSessionKey);
    $("enable-feature-policy").checked = Boolean(cfg.security.enableFeaturePolicy);
    $("features-json").value = cfg.security.featuresJson || '{\n  "version": 1,\n  "disabled": []\n}';
    syncFeatureCheckboxFromJSON();

    $("workspace-default-path").value = (cfg.workspace && cfg.workspace.containerDefaultPath) || "/projects";

    const count = cfg.advanced.customEnvCount || 0;
    const secrets = cfg.advanced.customEnvSecrets || 0;
    $("custom-env-badge").textContent = count + " var" + (count === 1 ? "" : "s") + (secrets > 0 ? " (" + secrets + " secret)" : "");
    if (!state.customEnvRevealed) {
      $("custom-env-editor").value = cfg.advanced.customEnvMasked || "";
      $("custom-env-editor").readOnly = true;
      $("toggle-reveal-env-btn").textContent = "Reveal & Edit";
    }

    $("sync-config-toml").checked = Boolean(cfg.advanced.syncConfigToml);
    $("config-toml-editor").value = cfg.advanced.configToml || "";

    $("restart-banner").classList.toggle("hidden", !cfg.restartNeeded);
    $("last-updated").textContent = cfg.updatedAt ? "Last saved: " + formatDate(cfg.updatedAt) : "Not saved yet";
    $("meta-sync").textContent = cfg.restartNeeded ? "Restart needed" : "In sync";
    updateDockerRuntimeWarning();
  }

  function applyStatus(status) {
    state.status = status;
    const c = status.container || {};
    const pill = $("status-pill");
    if (!c.proxyReachable) {
      pill.textContent = "Docker proxy offline";
      pill.className = "pill pill-warn";
    } else if (c.state === "running" && (!c.health || c.health === "healthy")) {
      pill.textContent = c.health ? "Running · healthy" : "Running";
      pill.className = "pill pill-ok";
    } else if (c.state === "running") {
      pill.textContent = "Running · " + c.health;
      pill.className = "pill pill-warn";
    } else {
      pill.textContent = escapeText(c.state || "Unknown");
      pill.className = "pill pill-err";
    }

    $("meta-container").textContent = c.containerName || "—";
    $("meta-state").textContent = c.state || "—";
    $("meta-health").textContent = c.health || "n/a";
    $("meta-restarts").textContent = c.restartCount != null ? String(c.restartCount) : "—";
    $("meta-started").textContent = formatDate(c.startedAt);
    $("meta-runtime").textContent = status.runtimeMode || "local";
    $("meta-image").textContent = c.image || "—";
    $("meta-socket").textContent = c.hasDockerSocket ? "Yes (/var/run/docker.sock)" : (c.hasDockerHostEnv ? "Via DOCKER_HOST" : "No");
    $("meta-sync").textContent = status.restartNeeded ? "Restart needed" : "In sync";
    $("restart-banner").classList.toggle("hidden", !status.restartNeeded);

    const wc = $("warnings-container");
    wc.textContent = "";
    for (const msg of status.warnings || []) {
      const box = document.createElement("div");
      box.className = "notice notice-warning";
      box.textContent = msg;
      wc.appendChild(box);
    }
    updateDockerRuntimeWarning();
  }

  function buildPayload(restart) {
    return {
      llm: {
        preset: $("llm-preset").value,
        model: $("llm-model").value.trim(),
        baseUrl: $("llm-base-url").value.trim(),
        apiKey: {
          action: $("llm-api-key-action").value,
          value: $("llm-api-key-value").value,
        },
      },
      runtime: {
        mode: $("runtime-mode").value,
        selectable: $("runtime-selectable").checked,
        image: $("runtime-image").value.trim(),
        memory: $("runtime-memory").value.trim(),
        cpus: Number($("runtime-cpus").value),
        pidsLimit: Math.round(Number($("runtime-pids").value)),
        idleTtlSeconds: Math.round(Number($("runtime-idle-ttl").value)),
        agentServerVersion: $("runtime-agent-version").value.trim(),
      },
      security: {
        localBackendApiKey: {
          action: $("backend-key-action").value,
          value: $("backend-key-value").value,
        },
        ohSecretKey: {
          action: $("oh-secret-action").value,
          value: $("oh-secret-value").value,
        },
        automationKvSecret: {
          action: $("automation-secret-action").value,
          value: $("automation-secret-value").value,
        },
        allowLanSessionKey: $("allow-lan-session-key").checked,
        disableTelemetry: $("disable-telemetry").checked,
        logLevel: $("log-level").value,
        automationLogLevel: $("automation-log-level").value,
        enableFeaturePolicy: $("enable-feature-policy").checked,
        featuresJson: $("features-json").value,
      },
      workspace: {
        containerDefaultPath: $("workspace-default-path").value.trim() || "/projects",
      },
      advanced: {
        customEnv: state.customEnvRevealed ? $("custom-env-editor").value : "",
        customEnvEdited: state.customEnvRevealed,
        syncConfigToml: $("sync-config-toml").checked,
        configToml: $("config-toml-editor").value,
      },
      restart: Boolean(restart),
    };
  }

  function openConfirm(title, body, onConfirm) {
    $("confirm-title").textContent = title;
    $("confirm-body").textContent = body;
    state.confirmCallback = onConfirm;
    $("confirm-modal").classList.remove("hidden");
  }

  function closeConfirm() {
    $("confirm-modal").classList.add("hidden");
    state.confirmCallback = null;
  }

  async function saveConfig(restart) {
    const ohAction = $("oh-secret-action").value;
    const perform = async () => {
      setBusy(true);
      try {
        const res = await apiFetch("/config/api/config", {
          method: "PUT",
          body: buildPayload(restart),
        });
        state.customEnvRevealed = false;
        applyConfigToForm(res.config);
        if (restart) {
          if (res.restarted) {
            showToast("Configuration saved and OpenHands restarted.", "ok");
          } else {
            showToast("Configuration saved, but restart failed: " + (res.restartError || "unknown error"), "warn");
          }
        } else {
          showToast(res.config.restartNeeded ? "Saved. Restart OpenHands to apply changes." : "Configuration saved.", "ok");
        }
        await loadStatus();
      } catch (err) {
        showToast("Save failed: " + err.message, "err");
      } finally {
        setBusy(false);
      }
    };

    if (ohAction === "generate" || ohAction === "set" || ohAction === "clear") {
      openConfirm(
        "Change OH_SECRET_KEY?",
        "Changing or clearing OH_SECRET_KEY will make previously encrypted API keys and credentials stored inside OpenHands conversations unrecoverable. Continue?",
        perform
      );
      return;
    }
    await perform();
  }

  function setBusy(busy) {
    $("save-btn").disabled = busy;
    $("save-restart-btn").disabled = busy;
    $("restart-only-btn").disabled = busy;
    $("banner-restart-btn").disabled = busy;
  }

  async function restartOnly() {
    setBusy(true);
    try {
      const res = await apiFetch("/config/api/restart", { method: "POST" });
      applyConfigToForm(res.config);
      showToast("OpenHands restart triggered.", "ok");
      await loadStatus();
      window.setTimeout(loadLogs, 1500);
    } catch (err) {
      showToast("Restart failed: " + err.message, "err");
    } finally {
      setBusy(false);
    }
  }

  async function loadConfig() {
    const cfg = await apiFetch("/config/api/config");
    applyConfigToForm(cfg);
  }

  async function loadStatus() {
    try {
      const status = await apiFetch("/config/api/status");
      applyStatus(status);
    } catch (err) {
      showToast("Status check failed: " + err.message, "warn");
    }
  }

  async function loadLogs() {
    const tail = $("log-tail").value || "150";
    try {
      const data = await apiFetch("/config/api/logs?tail=" + encodeURIComponent(tail));
      const box = $("logs-output");
      box.textContent = data.logs || "(No log output yet)";
      box.scrollTop = box.scrollHeight;
    } catch (err) {
      $("logs-output").textContent = "Unable to fetch logs: " + err.message;
    }
  }

  async function testLLM() {
    const result = $("llm-test-result");
    result.className = "notice";
    result.textContent = "Testing connection…";
    result.classList.remove("hidden");

    const action = $("llm-api-key-action").value;
    try {
      const data = await apiFetch("/config/api/test-llm", {
        method: "POST",
        body: {
          model: $("llm-model").value.trim(),
          baseUrl: $("llm-base-url").value.trim(),
          apiKey: action === "set" ? $("llm-api-key-value").value : "",
          useSavedKey: action !== "set" && action !== "clear",
        },
      });
      result.className = "notice " + (data.ok ? "notice-ok" : "notice-err");
      let text = data.message + " (" + data.endpoint + ", " + data.latencyMs + " ms)";
      if (Array.isArray(data.modelsSample) && data.modelsSample.length > 0) {
        text += " — Sample: " + data.modelsSample.join(", ");
      }
      result.textContent = text;
    } catch (err) {
      result.className = "notice notice-err";
      result.textContent = "Test failed: " + err.message;
    }
  }

  async function toggleRevealEnv() {
    if (state.customEnvRevealed) {
      state.customEnvRevealed = false;
      $("custom-env-editor").value = (state.config && state.config.advanced.customEnvMasked) || "";
      $("custom-env-editor").readOnly = true;
      $("toggle-reveal-env-btn").textContent = "Reveal & Edit";
      $("custom-env-hint").textContent = "Locked in masked view. Changes to custom env are skipped while locked.";
      return;
    }
    try {
      const data = await apiFetch("/config/api/raw-env");
      state.customEnvRevealed = true;
      $("custom-env-editor").value = data.customEnv || "";
      $("custom-env-editor").readOnly = false;
      $("toggle-reveal-env-btn").textContent = "Lock & Mask";
      $("custom-env-hint").textContent = "Unlocked — saving will persist your edits to custom environment variables.";
    } catch (err) {
      showToast("Failed to load raw custom env: " + err.message, "err");
    }
  }

  function generateTOMLFromLLM() {
    const model = $("llm-model").value.trim();
    const baseUrl = $("llm-base-url").value.trim();
    const lines = ["[llm]"];
    if (model) lines.push("model = " + JSON.stringify(model));
    if (baseUrl) lines.push("base_url = " + JSON.stringify(baseUrl));
    lines.push("# api_key is intentionally supplied via LLM_API_KEY env var rather than stored in config.toml");
    $("config-toml-editor").value = lines.join("\n") + "\n";
    showToast("Generated [llm] section in config.toml editor.", "ok");
  }

  async function loadWorkspace(relPath) {
    const target = relPath || "";
    try {
      const qs = target ? "?subpath=" + encodeURIComponent(target) : "";
      const data = await apiFetch("/config/api/workspace" + qs);
      state.workspaceRelPath = data.relPath === "." ? "" : (data.relPath || "");
      $("workspace-path-label").textContent = data.path || "/projects";
      $("workspace-up-btn").classList.toggle("hidden", !state.workspaceRelPath);

      const list = $("workspace-list");
      list.textContent = "";
      if (!data.exists) {
        const empty = document.createElement("div");
        empty.className = "workspace-empty";
        empty.textContent = "/projects does not exist yet. It is created automatically when OpenHands starts.";
        list.appendChild(empty);
        return;
      }
      if (!data.entries || data.entries.length === 0) {
        const empty = document.createElement("div");
        empty.className = "workspace-empty";
        empty.textContent = "Directory is empty.";
        list.appendChild(empty);
        return;
      }
      for (const entry of data.entries) {
        const row = document.createElement("div");
        row.className = "workspace-row";
        const left = document.createElement("div");
        if (entry.isDir) {
          const btn = document.createElement("button");
          btn.type = "button";
          btn.className = "workspace-name-btn";
          btn.textContent = "📁 " + entry.name;
          btn.addEventListener("click", () => {
            const nextRel = state.workspaceRelPath ? state.workspaceRelPath + "/" + entry.name : entry.name;
            loadWorkspace(nextRel);
          });
          left.appendChild(btn);
        } else {
          left.textContent = "📄 " + entry.name;
        }
        const right = document.createElement("div");
        right.className = "muted";
        if (entry.isDir) {
          const useBtn = document.createElement("button");
          useBtn.type = "button";
          useBtn.className = "btn btn-secondary btn-sm";
          useBtn.textContent = "Use as default";
          useBtn.addEventListener("click", () => {
            $("workspace-default-path").value = entry.path;
            showToast("Default workspace reference set to " + entry.path, "ok");
          });
          right.appendChild(useBtn);
        } else {
          right.textContent = formatSize(entry.size);
        }
        row.appendChild(left);
        row.appendChild(right);
        list.appendChild(row);
      }
      if (data.truncated) {
        const note = document.createElement("div");
        note.className = "workspace-empty";
        note.textContent = "Showing first 200 entries.";
        list.appendChild(note);
      }
    } catch (err) {
      $("workspace-list").textContent = "Unable to read /projects: " + err.message;
    }
  }

  function setupTabs() {
    const buttons = document.querySelectorAll(".tab");
    buttons.forEach((btn) => {
      btn.addEventListener("click", () => {
        const target = btn.dataset.tab;
        buttons.forEach((b) => {
          const active = b === btn;
          b.classList.toggle("active", active);
          b.setAttribute("aria-selected", active ? "true" : "false");
        });
        document.querySelectorAll(".tab-panel").forEach((panel) => {
          panel.classList.toggle("active", panel.id === "tab-" + target);
        });
        if (target === "advanced") {
          loadWorkspace(state.workspaceRelPath);
        }
        if (target === "overview") {
          loadStatus();
        }
      });
    });
  }

  function setupEvents() {
    setupTabs();
    bindSecretSelect("llm-api-key-action", "llm-api-key-value");
    bindSecretSelect("backend-key-action", "backend-key-value");
    bindSecretSelect("oh-secret-action", "oh-secret-value");
    bindSecretSelect("automation-secret-action", "automation-secret-value");

    $("llm-preset").addEventListener("change", applyPresetSelection);
    $("runtime-mode").addEventListener("change", updateDockerRuntimeWarning);
    $("feature-disable-backends-add").addEventListener("change", syncFeatureJSONFromCheckbox);
    $("features-json").addEventListener("blur", syncFeatureCheckboxFromJSON);

    $("refresh-status-btn").addEventListener("click", loadStatus);
    $("restart-only-btn").addEventListener("click", restartOnly);
    $("banner-restart-btn").addEventListener("click", restartOnly);

    $("refresh-logs-btn").addEventListener("click", loadLogs);
    $("log-tail").addEventListener("change", loadLogs);
    $("log-autorefresh").addEventListener("change", (ev) => {
      if (state.logTimer) {
        window.clearInterval(state.logTimer);
        state.logTimer = null;
      }
      if (ev.target.checked) {
        state.logTimer = window.setInterval(loadLogs, 5000);
      }
    });
    $("copy-logs-btn").addEventListener("click", async () => {
      try {
        await navigator.clipboard.writeText($("logs-output").textContent || "");
        showToast("Logs copied to clipboard.", "ok");
      } catch (_err) {
        showToast("Clipboard permission unavailable.", "warn");
      }
    });
    $("download-logs-btn").addEventListener("click", () => {
      const blob = new Blob([$("logs-output").textContent || ""], { type: "text/plain;charset=utf-8" });
      const url = URL.createObjectURL(blob);
      const a = document.createElement("a");
      a.href = url;
      a.download = "openhands-logs.txt";
      document.body.appendChild(a);
      a.click();
      a.remove();
      URL.revokeObjectURL(url);
    });

    $("test-llm-btn").addEventListener("click", testLLM);
    $("toggle-reveal-env-btn").addEventListener("click", toggleRevealEnv);
    $("generate-toml-btn").addEventListener("click", generateTOMLFromLLM);
    $("refresh-workspace-btn").addEventListener("click", () => loadWorkspace(state.workspaceRelPath));
    $("workspace-up-btn").addEventListener("click", () => {
      const parts = state.workspaceRelPath.split("/").filter(Boolean);
      parts.pop();
      loadWorkspace(parts.join("/"));
    });

    $("save-btn").addEventListener("click", () => saveConfig(false));
    $("save-restart-btn").addEventListener("click", () => saveConfig(true));

    $("confirm-cancel-btn").addEventListener("click", closeConfirm);
    $("confirm-ok-btn").addEventListener("click", () => {
      const cb = state.confirmCallback;
      closeConfirm();
      if (cb) cb();
    });
  }

  async function init() {
    setupEvents();
    try {
      await loadConfig();
    } catch (err) {
      showToast("Failed to load config: " + err.message, "err");
    }
    await Promise.all([loadStatus(), loadLogs()]);
    window.setInterval(loadStatus, 15000);
  }

  init();
})();
