package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestHelperDiscoveryMiss(t *testing.T) {
	f := helperBrokerProject(t, false)
	// An unrelated install in another project must not affect discovery.
	other, err := f.s.store.CreateProject(1, "Other", "", "")
	if err != nil {
		t.Fatal(err)
	}
	existing := seedAppWithTools(t, f.s, "workspaces", other.ID, []string{"workspace_file_write"})
	addPrivateInstall(t, f.s, existing, f.project, "private")
	for _, query := range []string{"Можешь сделать HTML-игру?", "Build a website", "Organise mes tâches", "CRM", "workspaces"} {
		out := f.searchWith(t, map[string]any{"query": query})
		if out.Discovery["scope"] != "installed_apps" || out.Discovery["reason"] != "no_match" || out.Discovery["next_tool"] != "apps_marketplace" || len(out.Apps)+len(out.Tools)+len(out.Unavailable)+len(out.Others) != 0 {
			t.Fatalf("search %q: %s", query, out.text)
		}
	}
	f.agent.Config = `{"platform_mcp_tools":["apps_list"]}`
	if err := f.s.store.UpdateAgent(f.agent); err != nil {
		t.Fatal(err)
	}
	restricted := f.searchWith(t, map[string]any{"query": "workspaces"})
	if restricted.Discovery["reason"] != "marketplace_restricted" || restricted.Discovery["next_tool"] != nil {
		t.Fatal(restricted.text)
	}
	f.operator = false
	if result := f.request(t, "app_tool_search", map[string]any{"query": "workspaces"}); result["isError"] != true || strings.Contains(fmt.Sprint(result), "apps_marketplace") {
		t.Fatal(result)
	}
}

func TestHelperDiscoveryBlockers(t *testing.T) {
	for _, tc := range []struct {
		name, reason, next string
		status             int
	}{
		{"stopped", "unavailable", "apps_get", 0},
		{"disabled", "no_enabled_tools", "", 0},
		{"denied", "permission_denied", "", 403},
		{"broken", "unavailable", "apps_get", 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newHelperBrokerFixture(t)
			switch tc.name {
			case "stopped":
				if _, err := f.s.store.db.Exec("UPDATE app_installs SET status='stopped' WHERE id=?", f.install); err != nil {
					t.Fatal(err)
				}
			case "disabled":
				if _, err := f.s.store.db.Exec("UPDATE mcp_servers SET allowed_tools='[]' WHERE upstream_id=?", appMCPUpstreamID(f.install)); err != nil {
					t.Fatal(err)
				}
			default:
				sidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "private details", tc.status) }))
				defer sidecar.Close()
				entry := *f.s.installedApps.Get(f.install)
				entry.SidecarURL = sidecar.URL
				f.s.installedApps.Add(&entry)
			}
			out := f.searchWith(t, map[string]any{"query": "tickets"})
			next, _ := out.Discovery["next_tool"].(string)
			if out.Discovery["reason"] != tc.reason || next != tc.next || len(out.Tools) > 0 || len(out.Unavailable) != 1 || strings.Contains(out.text, "private details") || strings.Contains(out.text, "apps_marketplace") {
				t.Fatal(out.text)
			}
			if next == "apps_get" {
				args, _ := out.Discovery["arguments"].(map[string]any)
				if args["install_id"] != float64(f.install) || args["view"] != "readiness" {
					t.Fatal(out.text)
				}
			}
			if tc.name == "disabled" && strings.Contains(out.text, "tickets_list") {
				t.Fatal("disabled tool leaked")
			}
		})
	}
}

// Exercise the operator broker, scoped gateway, real Marketplace search, install
// notification and post-install tool calls. The registry, installer and workspace
// process are fixtures. No network outside loopback or model key is needed.
func TestHelperDiscoveryToPreview(t *testing.T) {
	f := helperBrokerProject(t, false)
	s := f.s
	s.appBus = NewAppEventBus()
	const manifest = "https://example.test/workspaces/apteva.yaml"
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"schema": "apteva-app-registry/v1", "apps": []RegistryEntry{{Name: "workspaces", DisplayName: "Workspaces", Description: "Development environments with HTTP previews", ManifestURL: manifest}}})
	}))
	defer registry.Close()
	var workspace *helperWideApp
	var op runtimeOperation
	s.platformGatewayExec = func(_ context.Context, user int64, project string, body []byte) ([]byte, error) {
		var rpc struct {
			Params struct {
				Name      string
				Arguments map[string]any
			}
		}
		if err := json.Unmarshal(body, &rpc); err != nil {
			return nil, err
		}
		args := rpc.Params.Arguments
		if user != f.agent.UserID || project != f.project || args["project_id"] != project || args["registry_url"] != nil {
			t.Fatalf("untrusted request %s", body)
		}
		switch rpc.Params.Name {
		case "apps_marketplace":
			r := httptest.NewRequest("GET", "/api/apps/marketplace", nil)
			q := r.URL.Query()
			q.Set("q", args["query"].(string))
			q.Set("project_id", project)
			q.Set("registry_url", registry.URL)
			r.URL.RawQuery = q.Encode()
			rec := httptest.NewRecorder()
			s.handleMarketplace(rec, r)
			if rec.Code != 200 {
				t.Fatal(rec.Body.String())
			}
			return json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "result": map[string]any{"content": []any{map[string]any{"type": "text", "text": rec.Body.String()}}}})
		case "apps_install":
			if workspace != nil || args["global"] != false || args["manifest_url"] != manifest {
				t.Fatalf("duplicate or unscoped install %s", body)
			}
			workspace = addHelperWideApp(t, f)
			op = seedInstallOperation(t, s, workspace.install, "running")
			return installRPCReceipt(appReadiness{InstallID: workspace.install, Name: "workspaces", ProjectID: project, OperationID: op.ID, State: "prepare"}), nil
		}
		return nil, fmt.Errorf("unexpected call %s", rpc.Params.Name)
	}
	miss := f.searchWith(t, map[string]any{"query": "Можешь сделать HTML-игру?"})
	if miss.Discovery["next_tool"] != "apps_marketplace" {
		t.Fatal(miss.text)
	}
	search := f.request(t, "apps_marketplace", map[string]any{"query": "development", "project_id": "wrong", "registry_url": "https://example.invalid"})
	var listing struct {
		Apps []struct {
			RegistryEntry
			Installed bool
		}
	}
	if json.Unmarshal([]byte(search["content"].([]any)[0].(map[string]any)["text"].(string)), &listing) != nil || len(listing.Apps) != 1 || listing.Apps[0].Installed || listing.Apps[0].ManifestURL != manifest {
		t.Fatal(search)
	}
	install := f.request(t, "apps_install", map[string]any{"manifest_url": listing.Apps[0].ManifestURL, "global": true, "project_id": "wrong"})
	if !strings.Contains(fmt.Sprint(install), `"will_notify":true`) {
		t.Fatal(install)
	}
	op.Status = "succeeded"
	if err := s.appRuntimeManager().saveOperation(op); err != nil {
		t.Fatal(err)
	}
	subs, err := s.store.ListAllAppEventSubscriptions()
	if err != nil || len(subs) != 1 || subs[0].ThreadID != f.thread || subs[0].AgentID != f.agent.ID || subs[0].SourceInstallID != workspace.install {
		t.Fatalf("wrong continuation: %v %v", subs, err)
	}
	var pending int
	if err := s.store.db.QueryRow("SELECT count(*) FROM app_subscription_outbox WHERE status='pending'").Scan(&pending); err != nil || pending != 1 {
		t.Fatalf("pending=%d err=%v", pending, err)
	}
	tools := []string{"workspaces_create", "workspace_file_write", "workspace_preview_start", "workspace_preview_get"}
	for _, name := range tools {
		out := f.searchWith(t, map[string]any{"app": "workspaces", "query": name, "tools": []string{name}})
		if out.Discovery != nil || len(out.Tools) != 1 || out.Tools[0].Name != name || out.Tools[0].Reference == "" {
			t.Fatal(out.text)
		}
		reply := f.request(t, "app_tool_call", map[string]any{"reference": out.Tools[0].Reference, "arguments": map[string]any{"name": "demo"}})
		if reply["isError"] == true {
			t.Fatal(reply)
		}
	}
	if strings.Join(workspace.called, ",") != strings.Join(tools, ",") {
		t.Fatal(workspace.called)
	}
}

// Set APTEVA_TEST_CORE_BIN to exercise the application gateway through a real
// Core. The local recording provider captures the first model request only.
func TestHelperDiscoveryAgainstRealCore(t *testing.T) {
	bin := os.Getenv("APTEVA_TEST_CORE_BIN")
	if bin == "" {
		t.Skip("set APTEVA_TEST_CORE_BIN to run the Core wire test")
	}
	f := helperBrokerProject(t, false)
	f.s.platformGatewayExec = func(_ context.Context, _ int64, _ string, body []byte) ([]byte, error) {
		var rpc struct {
			ID     any
			Method string
		}
		if err := json.Unmarshal(body, &rpc); err != nil {
			return nil, err
		}
		var result any
		switch rpc.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": "2024-11-05", "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]string{"name": "apteva-gateway", "version": "1.0.0"}}
		case "tools/list":
			result = map[string]any{"tools": gatewayToolDefinitions()}
		case "notifications/initialized":
			return nil, nil
		default:
			return nil, fmt.Errorf("unexpected method %s", rpc.Method)
		}
		return json.Marshal(map[string]any{"jsonrpc": "2.0", "id": rpc.ID, "result": result})
	}
	gateway := httptest.NewServer(http.HandlerFunc(f.s.handlePlatformMCP))
	defer gateway.Close()
	f.s.port = strconv.Itoa(testHTTPServerPort(t, gateway.URL))
	cfg := map[string]any{
		"directive": platformHelperSystemPrompt,
		"providers": []any{map[string]any{
			"name": "apteva-models", "default": true,
			"models": map[string]string{"large": "apteva-fast", "medium": "apteva-fast", "small": "apteva-fast"},
		}},
		"mcp_servers": []any{managementGatewayConfig(f.agent, "", f.s.port)},
	}
	if err := f.s.authorizeAgentMCPConfig(f.agent, cfg); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(runtimeJSON(cfg)), 0600); err != nil {
		t.Fatal(err)
	}
	logFile, err := os.Create(filepath.Join(dir, "core.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer logFile.Close()
	llm := newRecordingLLM(t)
	port := unusedTCPPort(t)
	core := &realCore{bin: bin, dir: dir, port: port, log: logFile, env: []string{
		"HOME=" + dir, "PATH=" + os.Getenv("PATH"), "API_PORT=" + strconv.Itoa(port), "APTEVA_API_KEY=core-key",
		"AGENT_ID=" + itoa64(f.agent.ID), "APTEVA_MODELS_BASE_URL=" + llm.URL, "APTEVA_MODELS_API_KEY=test",
	}}
	core.start(t)
	defer core.stop()
	const prompt = "Можешь сделать HTML-игру? Назови её Орбита."
	payload := runtimeJSON(map[string]any{"mcp": []string{platformMCPName}, "directive_suffix": " Handle this conversation.", "events": []any{map[string]string{"id": "chat:1", "message": prompt}}})
	req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/threads/%s", port, f.thread), strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer core-key")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("HTTP %d: %s", resp.StatusCode, core.logTail())
	}
	deadline := time.Now().Add(10 * time.Second)
	for llm.fromThread(f.thread, prompt) == 0 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	llm.mu.Lock()
	defer llm.mu.Unlock()
	for _, request := range llm.requests {
		if !strings.Contains(request.raw, prompt) || !strings.Contains(request.system, `(id="`+f.thread+`")`) {
			continue
		}
		var body struct {
			Tools []struct{ Function struct{ Name string } }
		}
		if err := json.Unmarshal([]byte(request.raw), &body); err != nil {
			t.Fatal(err)
		}
		visible := map[string]bool{}
		for _, tool := range body.Tools {
			visible[tool.Function.Name] = true
		}
		for _, name := range []string{"apps_list", "apps_marketplace", "apps_install", "app_tool_search", "app_tool_call"} {
			if !visible[platformMCPName+"_"+name] {
				t.Errorf("missing %s in %v", name, visible)
			}
		}
		if visible[platformMCPName+"_apps_get"] || !strings.Contains(request.system, platformMCPName+"_apps_get") || !strings.Contains(request.system, "resume the original request") || !strings.Contains(request.system, "Workspaces") {
			t.Errorf("missing Helper instructions or incorrect deferred tool directory")
		}
		return
	}
	t.Fatalf("no conversation request: %s", core.logTail())
}
