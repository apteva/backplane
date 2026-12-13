package main

import (
	"encoding/json"

	sdk "github.com/apteva/app-sdk"
)

func (s *Server) activityAgent(project string, id int64) bool {
	if id == 0 {
		return true
	}
	if s.store == nil || id < 0 {
		return false
	}
	var ok int
	return s.store.dbQueryRow("SELECT 1 FROM agents WHERE id=? AND project_id=?", id, project).Scan(&ok) == nil
}

// A direct MCP message is visible only after a successful delivery receipt.
func (s *Server) gatewayActivity(project string, agent *Agent, request, response []byte) {
	if project == "" || agent == nil || agent.ProjectID != project || agent.ID <= 0 {
		return
	}
	var call struct {
		Method string `json:"method"`
		Params struct {
			Name string `json:"name"`
		} `json:"params"`
	}
	if json.Unmarshal(request, &call) != nil || call.Method != "tools/call" {
		return
	}
	if call.Params.Name != "agents_send_event" {
		return
	}
	var reply struct {
		Result json.RawMessage `json:"result"`
		Error  any             `json:"error"`
	}
	if json.Unmarshal(response, &reply) != nil || reply.Error != nil {
		return
	}
	result, err := unwrapMCPToolResult(reply.Result)
	if err != nil {
		return
	}
	fields, ok := result.(map[string]any)
	if !ok || fields["idempotent_replay"] == true || fields["created"] == false || fields["duplicate"] == true || fields["accepted"] == false {
		return
	}
	id, _ := parseIntArg(fields["agent_id"])
	if id <= 0 || !s.activityAgent(project, id) {
		return
	}
	correlation, _ := fields["execution_id"].(string)
	if !telemetryIdentifier(correlation) {
		correlation = generateID()
	}
	s.nativeActivity(project, "agent.message", id, 0, correlation, sdk.NativeActivity{ActorAgentID: agent.ID, Operation: call.Params.Name})
}
func (s *Server) deliveredActivity(agent *Agent, installID int64, thread string) {
	// A declared directional contract supersedes the generic transport receipt.
	if s.installedApps != nil {
		if a := s.installedApps.Get(installID); a != nil {
			for _, d := range a.Manifest.Provides.ActivityContracts() {
				if d.Contract == "conversation" || d.Contract == "collaboration" {
					return
				}
			}
		}
	}
	project := agent.ProjectID
	if project == "" && thread != "" {
		project, _ = s.store.AgentThreadProjectForUser(agent.UserID, agent.ID, thread)
	}
	s.nativeActivity(project, "agent.delivery", agent.ID, installID, "", sdk.NativeActivity{})
}
