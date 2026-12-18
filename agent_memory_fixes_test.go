package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMemoryLevelCoresSurviveARestart(t *testing.T) {
	saved := ""
	identity := "core-a"
	var first memoryLevelCores
	first.restore("", func() string { return identity }, func(encoded string) { saved = encoded })
	first.observe("1.2.0", true)
	first.observe("dev", true)
	if saved == "" {
		t.Fatal("an observed Core was not saved")
	}

	// A new server process starts from what the last one saw.
	var second memoryLevelCores
	second.restore(saved, func() string { return identity }, nil)
	if !second.supports("1.2.0") || !second.supports("dev") {
		t.Fatalf("support lost over a restart: %s", saved)
	}
	// A swapped development binary does not inherit the old one's answer.
	identity = "core-b"
	if second.supports("dev") {
		t.Fatal("a different dev binary counted as supporting levels")
	}
	if !second.supports("1.2.0") {
		t.Fatal("a released version must not depend on the binary identity")
	}
}

func createStoppedAgent(t *testing.T, s *Server, body map[string]any) (*httptest.ResponseRecorder, int64) {
	t.Helper()
	body["start"] = false
	w := httptest.NewRecorder()
	s.handleCreateInstance(w, authedRequest(t, http.MethodPost, "/instances", "", body))
	var out struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w, out.ID
}

func TestCreateWritesTheOlderLearnerSwitchForCore(t *testing.T) {
	s := newTestServer(t)
	registerAndLogin(t, s)
	// No Core with levels has been seen: the older switch is all there is, and
	// Core reads it from config.json only.
	w, id := createStoppedAgent(t, s, map[string]any{"name": "old-switch", "directive": "d", "unconscious": true})
	if w.Code >= 300 {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	cfg := readAgentConfig(t, s, id)
	if cfg["unconscious"] != true {
		t.Fatalf("config.json unconscious=%v, want true", cfg["unconscious"])
	}
	if _, has := cfg["memory"]; has {
		t.Fatalf("a memory block was written for a Core without levels: %v", cfg["memory"])
	}
	inst, _ := s.store.GetAgentByID(id)
	if !s.backgroundMemoryEnabled(inst) {
		t.Fatal("the learner is on in config.json but reported off")
	}
}

func TestCreateAppliesTheDefaultLevelOnACoreWithLevels(t *testing.T) {
	s := newTestServer(t)
	registerAndLogin(t, s)
	s.agents.memoryLevelCores.observe(CoreVersion, true)

	w, id := createStoppedAgent(t, s, map[string]any{"name": "plain", "directive": "d"})
	if w.Code >= 300 {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	cfg := readAgentConfig(t, s, id)
	if block := savedMemory(cfg); block == nil || block.Level != defaultMemoryLevel {
		t.Fatalf("config.json memory=%v, want level %s", cfg["memory"], defaultMemoryLevel)
	}
	if cfg["unconscious"] != false {
		t.Fatalf("the default level started a learner: unconscious=%v", cfg["unconscious"])
	}
	// The agent row holds the same block, for preset export.
	inst, _ := s.store.GetAgentByID(id)
	var row map[string]any
	_ = json.Unmarshal([]byte(inst.Config), &row)
	if block := savedMemory(row); block == nil || block.Level != defaultMemoryLevel {
		t.Fatalf("agent row memory=%v", row["memory"])
	}

	// The older switch still means "run the learner" when it is the only thing sent.
	w, id = createStoppedAgent(t, s, map[string]any{"name": "learner", "directive": "d", "unconscious": true})
	if w.Code >= 300 {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	cfg = readAgentConfig(t, s, id)
	if block := savedMemory(cfg); block == nil || block.Level != defaultMemoryLevel || !memoryLearnerEnabled(cfg) {
		t.Fatalf("unconscious=true with no level: %v", cfg)
	}

	if w, _ := createStoppedAgent(t, s, map[string]any{"name": "both", "directive": "d", "memory_level": "notes", "memory": map[string]any{"level": "off"}}); w.Code != http.StatusBadRequest {
		t.Fatalf("memory and memory_level together: %d %s", w.Code, w.Body.String())
	}
}

func TestConfigRouteGuardsMemoryLikeMemorySettings(t *testing.T) {
	s := newTestServer(t)
	registerAndLogin(t, s)
	// A config patch resolves the agent's provider, so the project has one.
	createProviderSelectionFixture(t, s, 15, "OpenAI Codex", "project-a", map[string]any{
		"credentials": map[string]any{"access_token": "test"}, "model_capabilities": map[string]any{},
		"model_large": "gpt-6.1-sol", "model_medium": "gpt-6.1-sol", "model_small": "gpt-6.1-sol",
	})
	agent, err := s.store.CreateAgent(1, "guards", "directive", "autonomous", `{}`, "project-a")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.writeStoppedConfigAtomic(agent.ID, func(cfg map[string]any) error {
		setMemoryConfig(cfg, &coreMemorySettings{Level: "notes"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	put := func(body map[string]any) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		s.handleUpdateConfig(w, authedRequest(t, http.MethodPut, "/instances/1/config", "", body))
		return w
	}

	// Stopped: memory settings inside the advanced config object reach
	// config.json, where Core reads them, and not only the agent row.
	if w := put(map[string]any{"config": `{"memory":{"level":"retrieval"}}`}); w.Code >= 300 {
		t.Fatalf("config.memory on a stopped agent: %d %s", w.Code, w.Body.String())
	}
	if block := savedMemory(readAgentConfig(t, s, agent.ID)); block == nil || block.Level != "retrieval" {
		t.Fatalf("config.memory did not reach config.json: %#v", block)
	}
	if w := put(map[string]any{"config": `{"unconscious":true}`}); w.Code >= 300 {
		t.Fatalf("config.unconscious on a stopped agent: %d %s", w.Code, w.Body.String())
	}
	if cfg := readAgentConfig(t, s, agent.ID); cfg["unconscious"] != true || !memoryLearnerEnabled(cfg) {
		t.Fatalf("config.unconscious did not reach config.json: %v", cfg)
	}
	if w := put(map[string]any{"config": `{"memory":{"level":"max"}}`}); w.Code != http.StatusBadRequest {
		t.Fatalf("invalid level inside config: %d %s", w.Code, w.Body.String())
	}
	// Stopped: a reset Core would have to do is not reported as done.
	if w := put(map[string]any{"reset": map[string]any{"memory": true}}); w.Code != http.StatusConflict {
		t.Fatalf("reset.memory on a stopped agent: %d %s", w.Code, w.Body.String())
	}
	// Stopped: a top-level block is written to disk and to the agent row.
	if w := put(map[string]any{"memory": map[string]any{"level": "off"}}); w.Code >= 300 {
		t.Fatalf("top-level memory on a stopped agent: %d %s", w.Code, w.Body.String())
	}
	if block := savedMemory(readAgentConfig(t, s, agent.ID)); block == nil || block.Level != "off" {
		t.Fatalf("config.json after a stopped change: %#v", block)
	}
	inst, _ := s.store.GetAgentByID(agent.ID)
	var row map[string]any
	_ = json.Unmarshal([]byte(inst.Config), &row)
	if block := savedMemory(row); block == nil || block.Level != "off" {
		t.Fatalf("agent row after a stopped change: %v", row["memory"])
	}

	// Running: the older switch and a removed block both need a restart.
	c := attachMemoryCore(t, s, agent.ID, true)
	if w := put(map[string]any{"unconscious": true}); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "restart_required") {
		t.Fatalf("unconscious on a running agent: %d %s", w.Code, w.Body.String())
	}
	if w := put(map[string]any{"config": `{"memory":{"level":"notes"}}`}); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "memory-settings") {
		t.Fatalf("config.memory on a running agent: %d %s", w.Code, w.Body.String())
	}
	if w := put(map[string]any{"memory": nil}); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "restart_required") {
		t.Fatalf("memory:null on a running agent: %d %s", w.Code, w.Body.String())
	}
	if len(c.puts) != 0 {
		t.Fatalf("a refused change reached Core: %v", c.puts)
	}
}

func TestConfigRouteRefusesMemoryOnACoreWithoutLevels(t *testing.T) {
	s := newTestServer(t)
	registerAndLogin(t, s)
	agent, err := s.store.CreateAgent(1, "old-core", "directive", "autonomous", `{}`, "")
	if err != nil {
		t.Fatal(err)
	}
	c := attachMemoryCore(t, s, agent.ID, false)
	w := httptest.NewRecorder()
	s.handleUpdateConfig(w, authedRequest(t, http.MethodPut, "/instances/1/config", "", map[string]any{"memory": map[string]any{"level": "notes"}}))
	if w.Code != http.StatusConflict || len(c.puts) != 0 {
		t.Fatalf("memory on a Core without levels: %d %s puts=%d", w.Code, w.Body.String(), len(c.puts))
	}
}

func TestLiveMemoryChangeUpdatesTheAgentRow(t *testing.T) {
	s := newTestServer(t)
	registerAndLogin(t, s)
	agent, err := s.store.CreateAgent(1, "row", "directive", "autonomous", `{}`, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.writeStoppedConfigAtomic(agent.ID, func(cfg map[string]any) error {
		setMemoryConfig(cfg, &coreMemorySettings{Level: "notes"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	c := attachMemoryCore(t, s, agent.ID, true)
	w := httptest.NewRecorder()
	s.handleAgentMemorySettings(w, authedRequest(t, http.MethodPut, "/instances/1/memory-settings", "", map[string]any{"memory": map[string]any{"level": "retrieval"}}))
	if w.Code != http.StatusOK || len(c.puts) != 1 {
		t.Fatalf("live change: %d %s", w.Code, w.Body.String())
	}
	// Core is sent the block as saved: the learner switch pinned.
	sent, _ := c.puts[0]["memory"].(map[string]any)
	write, _ := sent["write"].(map[string]any)
	if sent["level"] != "retrieval" || write["learner"] != false {
		t.Fatalf("sent to Core: %v", c.puts[0])
	}
	inst, _ := s.store.GetAgentByID(agent.ID)
	var row map[string]any
	_ = json.Unmarshal([]byte(inst.Config), &row)
	if block := savedMemory(row); block == nil || block.Level != "retrieval" {
		t.Fatalf("agent row after a live change: %v", row["memory"])
	}
}
