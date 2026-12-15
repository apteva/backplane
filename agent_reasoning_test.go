package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAgentReasoningMCPRoundTrip(t *testing.T) {
	installTestCodexCatalog(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"models":[{"slug":"gpt-6.1-terra","visibility":"list","priority":1,"supported_reasoning_levels":[{"effort":"low"}]},{"slug":"gpt-6.3-astra","visibility":"list","priority":2,"default_reasoning_level":"medium","supported_reasoning_levels":[{"effort":"low"},{"effort":"medium"},{"effort":"high"},{"effort":"max"},{"effort":"ultra"},{"effort":"persistent"}]}]}`)
	}))
	s := runtimeTestServer(t)
	codexConnection(t, s, 0)
	if _, err := s.store.db.Exec(`INSERT INTO projects(id,user_id,name,description) VALUES('p1',1,'p1','')`); err != nil {
		t.Fatal(err)
	}
	ts := newGatewayAgentAPITestServer(s)
	t.Cleanup(ts.Close)
	client := gatewayAPIClient{baseURL: ts.URL + "/api", userID: 1, instanceSecret: s.instanceSecret}
	call := func(tool string, args map[string]any) map[string]any {
		t.Helper()
		out, err := handleGatewayAgentTool(tool, args, "p1", client, s.store, "")
		if err != nil {
			t.Fatalf("%s: %v", tool, err)
		}
		return out.(map[string]any)
	}
	listed, _ := json.Marshal(call("agents_models", map[string]any{}))
	if !strings.Contains(string(listed), `"effort":"persistent"`) {
		t.Fatalf("missing model efforts: %s", listed)
	}
	args := map[string]any{"name": "Reasoning test", "directive": "Help.", "provider": "openai-codex", "model": "gpt-6.3-astra", "reasoning": "medium", "start": false}
	created := call("agents_create", args)
	id, _ := parseIntArg(created["id"])
	read := func(want string) {
		t.Helper()
		result := call("agents_get", map[string]any{"id": id})
		if result["model"] != "gpt-6.3-astra" || result["reasoning"] != want {
			t.Fatalf("saved model=%v effort=%v want %s", result["model"], result["reasoning"], want)
		}
	}
	read("medium")
	fresh, err := s.store.GetAgentByID(id)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a restart without access to the live catalog. The connection
	// only has capabilities for its own shared models.
	pool := []ProviderInfo{{Type: "openai-codex", ModelLarge: "terra", ModelMedium: "terra", ModelSmall: "terra"}}
	restored := buildAgentCoreProviderConfigs(pool, realtimeConfigFromDisk(fresh.Config, nil))
	if len(restored) == 0 || len(runtimeModelCapabilities(restored[0])["gpt-6.3-astra"].SupportedReasoningLevels) == 0 {
		t.Fatal("missing saved Astra levels on restart")
	}
	for _, bad := range []any{"invalid", "xhigh", true} {
		if _, err := handleGatewayAgentTool("agents_update", map[string]any{"id": id, "reasoning": bad}, "p1", client, s.store, ""); err == nil {
			t.Fatalf("accepted %v", bad)
		}
	}
	read("medium")
	call("agents_update", map[string]any{"id": id, "reasoning": "persistent"})
	call("agents_update", map[string]any{"id": id, "directive": "Help carefully."})
	read("persistent")
	raw, err := os.ReadFile(filepath.Join(s.agents.instanceDir(id), "config.json"))
	if err != nil || configuredReasoning(string(raw)) != "persistent" {
		t.Fatalf("stopped config: %v", err)
	}
	call("agents_update", map[string]any{"id": id, "reasoning": "auto"})
	read("auto")
}

func TestAgentReasoningOverrideOutsideSharedTiers(t *testing.T) {
	const model = "gpt-6.3-astra"
	info := ProviderInfo{Type: "openai-codex", ModelLarge: "terra", reasoningCatalog: func(context.Context) ([]ModelInfo, error) {
		return []ModelInfo{{ID: model, Capabilities: ProviderModelCapabilities{SupportedReasoningLevels: []ModelReasoningLevel{{Effort: "medium"}}}}}, nil
	}}
	pool := []ProviderInfo{info}
	providers := []map[string]any{{"name": "openai-codex"}}
	if err := applyAgentReasoning(context.Background(), pool, providers, info.Type, model, "medium"); err != nil {
		t.Fatal(err)
	}
	caps := providers[0]["model_capabilities"].(map[string]ProviderModelCapabilities)
	if len(caps[model].SupportedReasoningLevels) != 1 || pool[0].ModelCapabilities != nil {
		t.Fatal("capabilities not isolated")
	}
	if err := applyAgentReasoning(context.Background(), pool, providers, info.Type, model, "high"); err == nil {
		t.Fatal("accepted unsupported effort")
	}
}

func TestAgentReasoningLiveCore(t *testing.T) {
	for _, supported := range []bool{false, true} {
		t.Run(fmt.Sprint(supported), func(t *testing.T) {
			received := make(chan string, 1)
			core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.Method == http.MethodGet {
					if supported {
						fmt.Fprint(w, `{"reasoning":"auto"}`)
					} else {
						fmt.Fprint(w, "{}")
					}
					return
				}
				var body struct {
					Reasoning string `json:"reasoning"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				received <- body.Reasoning
				fmt.Fprint(w, `{"status":"updated"}`)
			}))
			defer core.Close()
			s := newTestServer(t)
			registerAndLogin(t, s)
			s.secret = testSecret()
			createProviderSelectionFixture(t, s, 2, "OpenAI", "project-a", map[string]any{"OPENAI_API_KEY": "test", "model_large": "gpt-5.5", "model_medium": "gpt-5.5", "model_small": "gpt-5.5"})
			agent, err := s.store.CreateAgent(1, "Live", "Help.", "autonomous", `{"default_provider":"openai"}`, "project-a")
			if err != nil {
				t.Fatal(err)
			}
			s.agents.mu.Lock()
			s.agents.processes[agent.ID] = &runningAgent{port: core.Listener.Addr().(*net.TCPAddr).Port, pid: os.Getpid(), coreAPIKey: "test", reattached: true}
			s.agents.mu.Unlock()
			defer func() { s.agents.mu.Lock(); delete(s.agents.processes, agent.ID); s.agents.mu.Unlock() }()
			rec := httptest.NewRecorder()
			s.handleUpdateConfig(rec, authedRequest(t, http.MethodPut, fmt.Sprintf("/instances/%d/config", agent.ID), "", map[string]any{"reasoning": "medium"}))
			saved, err := s.store.GetAgentByID(agent.ID)
			if err != nil {
				t.Fatal(err)
			}
			if !supported {
				if rec.Code != 409 || len(received) != 0 || configuredReasoning(saved.Config) != "auto" {
					t.Fatalf("legacy Core should not accept pin: %d", rec.Code)
				}
			} else if rec.Code != 200 || len(received) != 1 || <-received != "medium" || configuredReasoning(saved.Config) != "medium" {
				t.Fatalf("live update failed: %d %s", rec.Code, rec.Body.String())
			}
		})
	}
}
