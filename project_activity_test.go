package main

import (
	"encoding/json"
	sdk "github.com/apteva/app-sdk"
	"testing"
)

func TestProjectActivityGatewayReceipt(t *testing.T) {
	s, install := telemetryReadFixture(t)
	for _, receipt := range []string{`{"agent_id":99,"duplicate":true}`, `{"agent_id":42}`, `{"agent_id":99,"accepted":false}`, `{"agent_id":99,"execution_id":"job1"}`} {
		s.gatewayActivity("proj-1", &Agent{ID: 41, ProjectID: "proj-1"}, []byte(`{"method":"tools/call","params":{"name":"agents_send_event","arguments":{"message":"private"}}}`), []byte(`{"result":{"structuredContent":`+receipt+`}}`))
	}
	w := telemetryReadRequest(s, install, "/history?activity=true&events=agent.message")
	var page sdk.TelemetryPage
	if json.Unmarshal(w.Body.Bytes(), &page) != nil || len(page.Events) != 1 {
		t.Fatal(w.Body.String())
	}
	m, err := page.Events[0].ActivityMetadata()
	if err != nil || m.Native == nil || m.Native.ActorAgentID != 41 || page.Events[0].AgentID != 99 || m.TraceID != "job1" {
		t.Fatal(m, err)
	}
}
