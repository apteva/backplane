package main

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	sdk "github.com/apteva/app-sdk"
)

func activityPublisher(t *testing.T, s *Server, id int64, yaml string) func(string) int {
	t.Helper()
	manifest, err := sdk.ParseManifest([]byte("schema: apteva-app/v1\nname: streamer\nversion: 1.0.0\nprovides:\n" + yaml))
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.store.dbExec("UPDATE app_installs SET manifest_json=? WHERE id=?", string(b), id); err != nil {
		t.Fatal(err)
	}
	s.appBus = NewAppEventBus()
	s.installedApps = NewInstalledAppsRegistry()
	s.installedApps.Add(&InstalledApp{InstallID: id, AppName: "streamer", ProjectID: "proj-1", Manifest: *manifest})
	return func(raw string) int {
		r := httptest.NewRequest("POST", "/app-events/internal/emit", strings.NewReader(raw))
		r.Header.Set("X-Apteva-App-Install-ID", itoa(id))
		w := httptest.NewRecorder()
		s.handleAppEventEmit(w, r)
		if w.Code >= 500 {
			t.Errorf("AppBus rejected event: %s", w.Body)
		}
		return w.Code
	}
}

func TestActivityAppBusScopeAndHistory(t *testing.T) {
	s, id := telemetryReadFixture(t)
	post := activityPublisher(t, s, id, `
  publishes:
    - name: job.created
      activity:
        contract: collaboration
        version: 1
        action: handoff
        fields: {sender_agent_id: from, recipient_agent_id: to, correlation_id: job}
`)
	r := httptest.NewRequest("POST", "/apps/callback/telemetry/activity", strings.NewReader("{}"))
	r.Header.Set("X-Apteva-App-Install-ID", itoa(id))
	w0 := httptest.NewRecorder()
	s.handleAppCallback(w0, r)
	if w0.Code != 405 {
		t.Fatal("activity must be read only", w0.Code)
	}
	valid := `{"event_id":"private-key","topic":"job.created","data":{"from":41,"to":99,"job":"j1","message":"secret","source":"server","install_id":20}}`
	ch, _, unsub := s.appBus.Subscribe("streamer", "proj-1", 0)
	defer unsub()
	for range 2 {
		if post(valid) != 200 {
			t.Fatal("publish")
		}
	}
	if post(strings.Replace(valid, "j1", "other", 1)) != 409 {
		t.Fatal("changed retry")
	}
	if len(ch) != 1 || !strings.Contains(string((<-ch).Data), "secret") {
		t.Fatal("business event lost or duplicated")
	}
	for _, bad := range []string{strings.Replace(valid, "99", "42", 1), strings.Replace(valid, "job.created", "other", 1), strings.Replace(valid, "j1", "bad value", 1)} {
		if post(strings.Replace(bad, "private-key", generateID(), 1)) != 200 {
			t.Fatal("projection blocked event")
		}
	}
	if len(ch) != 3 {
		t.Fatal("invalid projections interrupted business delivery")
	}
	replay, _, _, _ := s.activityBroadcaster().replayTelemetry("", 0)
	var mapped int
	for _, item := range replay {
		if item.Type == "collaboration.handoff" {
			mapped++
			if strings.Contains(string(item.Data), "secret") || strings.Contains(string(item.Data), "private-key") {
				t.Fatal("private fields leaked")
			}
		}
	}
	if mapped != 1 {
		t.Fatalf("expected one projection, got %d", mapped)
	}
	s.nativeActivity("proj-2", "agent.created", 41, 0, "", sdk.NativeActivity{})
	s.nativeActivity("proj-1", "agent.created", 99, 0, "", sdk.NativeActivity{})
	w := telemetryReadRequest(s, id, "/history?activity=true&agent_id=99&events=collaboration")
	var page sdk.TelemetryPage
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &page) != nil || len(page.Events) != 1 {
		t.Fatal(w.Code, w.Body.String())
	}
	ev := page.Events[0]
	m, err := ev.ActivityMetadata()
	if err != nil || m.Source != "app" || m.InstallID != id || ev.AgentID != 41 || ev.ProjectID != "proj-1" || ev.Type != "collaboration.handoff" {
		t.Fatal(ev, m, err)
	}
	if w := telemetryReadRequest(s, id, "/activity"); w.Code != 200 || !strings.Contains(w.Body.String(), "collaboration") {
		t.Fatal(w.Code, w.Body.String())
	}
	for _, path := range []string{"/history?activity=true&project_id=proj-2", "/history?activity=true&projection=content", "/stream?activity=true&events=agent"} {
		if w := telemetryReadRequest(s, id, path); w.Code != 403 {
			t.Fatal(path, w.Code)
		}
	}
	if w := telemetryReadRequest(s, id, "/history"); strings.Contains(w.Body.String(), "handoff") {
		t.Fatal("legacy leak")
	}
	if _, err := s.store.WipeTelemetry(); err != nil {
		t.Fatal(err)
	}
	if w := telemetryReadRequest(s, id, "/history?activity=true"); strings.Contains(w.Body.String(), "handoff") {
		t.Fatal("wipe failed")
	}
}

func TestActivityDeliveryWithoutAgent(t *testing.T) {
	s, _ := telemetryReadFixture(t)
	s.activityWriter = s.startActivityWriter()
	defer s.activityWriter.close()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("X-User-ID", "1")
		if r.URL.Path == "/api/telemetry" {
			s.handleQueryTelemetry(w, r)
			return
		}
		s.handleTelemetryRead(w, r, 0, "/stream")
	}))
	defer ts.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, err := sdk.NewTelemetryClient(ts.URL, "test")
	if err != nil {
		t.Fatal(err)
	}
	q := sdk.TelemetryQuery{Activity: true, ProjectID: "proj-1", Events: []string{"app"}}
	stream, err := client.WatchTelemetry(ctx, sdk.TelemetryWatch{Query: q, LiveOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	s.nativeActivity("proj-2", "app.call.failed", 0, 10, "", sdk.NativeActivity{})
	done := s.beginActivity("proj-1", "app.call", 0, 10, "t1", sdk.NativeActivity{TargetInstallID: 20, Operation: "lookup"})
	done(false)
	var seen []string
	for d := range stream {
		if d.Event == nil {
			continue
		}
		m, e := d.Event.ActivityMetadata()
		if e != nil || m.Native == nil || m.Native.TargetInstallID != 20 || m.InstallID != 10 || m.TraceID != "t1" || d.Event.ProjectID != "proj-1" {
			t.Fatal(d, m, e)
		}
		seen = append(seen, d.Event.Type)
		if len(seen) == 2 {
			break
		}
	}
	if strings.Join(seen, ",") != "app.call.started,app.call.failed" {
		t.Fatal(seen)
	}
	page, err := client.QueryTelemetry(ctx, q)
	if err != nil || len(page.Events) != 2 || page.Events[0].Type != "app.call.failed" {
		t.Fatal(err, page)
	}
}

func TestActivityAgentChangeAndDelivery(t *testing.T) {
	s, id := telemetryReadFixture(t)
	s.instanceSecret = "test-secret"
	req := httptest.NewRequest(http.MethodPut, "/instances/99", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Agent-Secret", s.instanceSecret)
	req.Header.Set(internalCallerAgentHeader, "41")
	req.Header.Set("X-User-ID", "1")
	a := &Agent{ID: 99, ProjectID: "proj-1"}
	s.agentActivity(req, a, "updated", "config", 0)
	req.Header.Del("X-Agent-Secret")
	s.agentActivity(req, a, "updated", "config", 0)
	w := telemetryReadRequest(s, id, "/history?activity=true&events=agent&agent_id=41")
	var page sdk.TelemetryPage
	if json.Unmarshal(w.Body.Bytes(), &page) != nil || len(page.Events) != 1 {
		t.Fatal(w.Body.String())
	}
	m, err := page.Events[0].ActivityMetadata()
	if err != nil || m.Native == nil || m.Native.ActorAgentID != 41 || page.Events[0].AgentID != 99 {
		t.Fatal(m, err)
	}
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusBadGateway) }))
	defer target.Close()
	ev := AppEvent{App: "publisher", ProjectID: "proj-1", InstallID: 30, Seq: 1, Time: time.Now(), Topic: "order.updated", Data: json.RawMessage(`{"customer":"confidential"}`)}
	s.eventActivity(ev, "published", 0)
	s.deliverAppEvent(&InstalledApp{InstallID: 31, SidecarURL: target.URL}, ev)
	w = telemetryReadRequest(s, id, "/history?activity=true&events=event")
	if json.Unmarshal(w.Body.Bytes(), &page) != nil || len(page.Events) != 2 || strings.Contains(w.Body.String(), "confidential") {
		t.Fatal(w.Body.String())
	}
	first, _ := page.Events[0].ActivityMetadata()
	second, _ := page.Events[1].ActivityMetadata()
	if first.TraceID == "" || first.TraceID != second.TraceID || first.Native == nil || first.Native.TargetInstallID != 31 || page.Events[0].Type != "event.delivery_failed" {
		t.Fatal(w.Body.String())
	}
}

func TestActivitySnapshotHistoryAndIsolation(t *testing.T) {
	s, id := telemetryReadFixture(t)
	post := activityPublisher(t, s, id, `
  activity_view: pipeline
  publishes:
    - name: step.changed
      activity:
        contract: workflow
        version: 1
        action_field: state
        actions: {completed: step_completed}
        fields: {workflow_id: workflow, run_id: run, step_id: step, agent_id: executor.agent_id}
        snapshot: {revision: revision, title: title, completed: done, total: 3}
    - name: run.cleared
      activity:
        contract: snapshot
        version: 1
        snapshot: {revision: revision, clear: clear}
`)
	valid := `{"topic":"step.changed","event_id":"step-2","data":{"state":"completed","workflow":"w","run":"r","step":"2","executor":{"agent_id":41},"revision":2,"title":"Review","done":2}}`
	if post(valid) != 200 || post(valid) != 200 || post(strings.Replace(valid, `"revision":2`, `"revision":8`, 1)) != 409 || post(strings.Replace(strings.Replace(valid, "step-2", "step-1", 1), `"revision":2`, `"revision":1`, 1)) != 200 {
		t.Fatal("valid event rejected or conflict missed")
	}
	// Exercise projection storage failure after the activity insert. A savepoint
	// must roll both writes back, while leaving journal and delivery intact.
	if _, err := s.store.dbExec("CREATE TRIGGER broken_view BEFORE INSERT ON project_activity_snapshots BEGIN SELECT RAISE(ABORT, 'snapshot unavailable'); END;"); err != nil {
		t.Fatal(err)
	}
	if post(strings.Replace(valid, "step-2", "step-failed", 1)) != 200 {
		t.Fatal("business event lost")
	}
	var n int
	if err := s.store.dbQueryRow("SELECT count(*) FROM project_activity WHERE type='workflow.step_completed'").Scan(&n); err != nil || n != 2 {
		t.Fatal(err, n)
	}
	if _, err := s.store.dbExec("DROP TRIGGER broken_view"); err != nil {
		t.Fatal(err)
	}
	// Discard the live ring. A fresh reader must recover from the durable view.
	s.activityBus = NewTelemetryBroadcaster()
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("X-User-ID", "1")
		s.handleTelemetryRead(w, r, 0, strings.TrimPrefix(r.URL.Path, "/api/telemetry"))
	}))
	defer h.Close()
	reader, err := sdk.NewActivityReader(h.URL, "test", "proj-1")
	if err != nil {
		t.Fatal(err)
	}
	read := func(revision int64, clear bool) {
		out, err := reader.Snapshots(context.Background())
		if err != nil || len(out) != 1 || out[0].ProjectID != "proj-1" || out[0].InstallID != id || out[0].Snapshot.Revision != revision || out[0].Snapshot.Clear != clear {
			t.Fatalf("views %+v err %v", out, err)
		}
	}
	read(2, false)
	if w := telemetryReadRequest(s, id, "/activity/snapshots?project_id=proj-2"); w.Code == 200 {
		t.Fatal("cross-project read")
	}
	if w := telemetryReadRequest(s, 0, "/activity/snapshots?project_id=proj-2"); w.Code != 200 || strings.Contains(w.Body.String(), "Review") {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := telemetryReadRequest(s, 0, "/activity/snapshots?all=1"); w.Code != 200 || !strings.Contains(w.Body.String(), "Review") {
		t.Fatal(w.Code, w.Body.String())
	}
	if _, err = s.store.dbExec("DELETE FROM project_activity"); err != nil {
		t.Fatal(err)
	}
	read(2, false)
	if post(`{"topic":"run.cleared","event_id":"clear","data":{"revision":3,"clear":true}}`) != 200 {
		t.Fatal("clear")
	}
	if post(strings.Replace(valid, "step-2", "late", 1)) != 200 {
		t.Fatal("stale")
	}
	read(3, true)
	bus := s.activityBroadcaster()
	_, epoch, _, _ := bus.replayTelemetry("", 0)
	cursor := bus.nextSeq
	before := time.Now().UTC()
	if _, err = s.wipeTelemetry(); err != nil {
		t.Fatal(err)
	}
	if err = s.saveNativeActivity(context.Background(), before, "proj-1", "agent.created", 41, 0, sdk.ActivityMetadata{Source: "server"}); err != nil {
		t.Fatal(err)
	}
	if replay, _, _, reason := bus.replayTelemetry(epoch, cursor); len(replay) != 0 || reason == "" {
		t.Fatalf("pre-wipe replay survived: %v %q", replay, reason)
	}
	if rows, err := reader.Snapshots(context.Background()); err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
}

func TestActivityFleetFiltersProjects(t *testing.T) {
	s, _ := telemetryReadFixture(t)
	if _, err := s.store.dbExec("INSERT OR IGNORE INTO project_members(project_id,user_id,role) VALUES('proj-1',2,'viewer')"); err != nil {
		t.Fatal(err)
	}
	s.nativeActivity("proj-2", "app.call.failed", 0, 10, "", sdk.NativeActivity{})
	s.nativeActivity("proj-1", "app.call.started", 0, 11, "", sdk.NativeActivity{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("X-User-ID", "2")
		s.handleTelemetryRead(w, r, 0, "/stream")
	}))
	defer ts.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/stream?all=1&activity=true&format=delivery&events=app", nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var seen []string
	scan := bufio.NewScanner(res.Body)
	for scan.Scan() {
		line, ok := strings.CutPrefix(scan.Text(), "data: ")
		if !ok {
			continue
		}
		var d sdk.TelemetryDelivery
		if err := json.Unmarshal([]byte(line), &d); err != nil {
			t.Fatal(err)
		}
		if d.Event != nil {
			seen = append(seen, d.Event.ProjectID)
		}
		if d.Kind == "checkpoint" {
			if strings.Join(seen, ",") != "proj-1" {
				t.Fatalf("unexpected fleet activity %v", seen)
			}
			return
		}
	}
	t.Fatalf("no checkpoint, status %v, error %v", res.Status, scan.Err())
}

func TestActivityReadOnlyRoutes(t *testing.T) {
	for _, path := range []string{"/telemetry/activity", "/telemetry/activity/snapshots"} {
		if !readOnlyAPIRequestAllowed(httptest.NewRequest("GET", path+"?project_id=proj-1", nil)) ||
			readOnlyAPIRequestAllowed(httptest.NewRequest("POST", path, nil)) ||
			readOnlyAPIRequestAllowed(httptest.NewRequest("GET", path+"/unknown", nil)) {
			t.Fatalf("unexpected read-only policy for %s", path)
		}
	}
}

func TestActivitySingleEventFansOut(t *testing.T) {
	s, source, target := setupEventTargets(t)
	registerTarget(t, s, source, target, 1, true)
	m, err := sdk.ParseManifest([]byte(`schema: apteva-app/v1
name: signup
version: 1.0.0
provides:
  activity_view: progress
  publishes:
    - name: customer.signed_up
      notification:
        id: signed-up
        name: Signup
        audience: project
        title: New signup
        defaults: {in_app: true}
      activity:
        contract: custom.signup.registration
        version: 1
        action: accepted
        fields: {object_id: id}
        snapshot: {title: public_title, revision: revision, completed: count, total: 10}
`))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(m)
	if _, err := s.store.dbExec("INSERT OR IGNORE INTO project_members(project_id,user_id,role) VALUES('project-a',1,'owner')"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.dbExec("UPDATE app_installs SET manifest_json=? WHERE id=?", string(b), source); err != nil {
		t.Fatal(err)
	}
	emit := func(raw string) {
		t.Helper()
		r := httptest.NewRequest("POST", "/app-events/internal/emit", strings.NewReader(raw))
		r.Header.Set("X-Apteva-App-Install-ID", itoa(source))
		w := httptest.NewRecorder()
		s.handleAppEventEmit(w, r)
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	raw := `{"event_id":"signup-1","topic":"customer.signed_up","data":{"id":"customer-1","public_title":"Registrations","revision":1,"count":3}}`
	emit(raw)
	emit(raw)
	// The same declared event also drives notifications and an app subscription.
	// An invalid visual count on the next event must not break either one.
	emit(strings.Replace(strings.Replace(raw, "signup-1", "signup-2", 1), `"count":3`, `"count":11`, 1))
	for query, want := range map[string]int{
		"SELECT COUNT(*) FROM app_event_target_outbox":                                           2,
		"SELECT COUNT(*) FROM app_async_event_journal":                                           2,
		"SELECT COUNT(*) FROM user_notifications WHERE type='signed-up'":                         2,
		"SELECT COUNT(*) FROM project_activity WHERE type='custom.signup.registration.accepted'": 1,
		"SELECT COUNT(*) FROM project_activity_snapshots WHERE revision=1":                       1,
	} {
		var n int
		if err := s.store.dbQueryRow(query).Scan(&n); err != nil || n != want {
			t.Errorf("%s: got %d want %d err %v", query, n, want, err)
		}
	}
}

func TestActivityGlobalPublisher(t *testing.T) {
	s, id := telemetryReadFixture(t)
	post := activityPublisher(t, s, id, `
  activity_view: progress
  publishes:
    - name: state.changed
      activity:
        contract: snapshot
        version: 1
        snapshot: {revision: revision, title: title}
`)
	if _, err := s.store.dbExec("UPDATE app_installs SET project_id='' WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	for _, project := range []string{"proj-1", "proj-2", ""} {
		if post(`{"project_id":"`+project+`","topic":"state.changed","data":{"revision":1,"title":"Project `+project+`"}}`) != 200 {
			t.Fatal("global event")
		}
	}
	var count int
	if err := s.store.dbQueryRow("SELECT COUNT(*) FROM project_activity_snapshots").Scan(&count); err != nil || count != 2 {
		t.Fatal(count, err)
	}
	if _, err := s.store.dbExec("INSERT OR IGNORE INTO project_members(project_id,user_id,role) VALUES('proj-1',2,'viewer')"); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "/telemetry/activity/snapshots?all=1", nil)
	r.Header.Set("X-User-ID", "2")
	w := httptest.NewRecorder()
	s.handleActivitySnapshots(w, r, 0)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Project proj-1") || strings.Contains(w.Body.String(), "proj-2") {
		t.Fatal(w.Code, w.Body.String())
	}
}

func TestActivityToolTraceJoinsPublishedEvent(t *testing.T) {
	s, id := telemetryReadFixture(t)
	activityPublisher(t, s, id, `
  publishes:
    - name: job.created
      activity:
        contract: task
        version: 1
        action: created
        fields: {task_id: job, agent_id: agent, trace_id: origin}
`)
	for _, tc := range []struct{ header, payload, expected string }{
		{"invoke-1", "mapped", "invoke-1"},
		{"", "durable", "durable"},
		{"bad value", "", ""},
	} {
		body := `{"topic":"job.created","data":{"job":"j1","agent":41`
		if tc.payload != "" {
			body += `,"origin":"` + tc.payload + `"`
		}
		r := httptest.NewRequest("POST", "/app-events/internal/emit", strings.NewReader(body+"}}"))
		r.Header.Set("X-Apteva-App-Install-ID", itoa(id))
		r.Header.Set(sdk.HeaderActivityTrace, tc.header)
		w := httptest.NewRecorder()
		s.handleAppEventEmit(w, r)
		if w.Code != 200 {
			t.Fatal(w.Code)
		}
		events, _, _, _ := s.activityBroadcaster().replayTelemetry("", 0)
		if len(events) < 2 {
			t.Fatal("missing projection", events)
		}
		var app, bus sdk.ActivityMetadata
		if json.Unmarshal(events[len(events)-2].Data, &app) != nil || json.Unmarshal(events[len(events)-1].Data, &bus) != nil {
			t.Fatal("invalid event")
		}
		want := tc.expected
		if want == "" {
			want = app.EventID
		}
		if want == "" || app.TraceID != want || bus.TraceID != want || app.Source != "app" || bus.Source != "server" {
			t.Fatalf("expected %s, got %+v and %+v", want, app, bus)
		}
	}
}

func TestActivitySignedToolInvocationTrace(t *testing.T) {
	s, id := telemetryReadFixture(t)
	s.instanceSecret = "invocation-fixture"
	s.installedApps = NewInstalledAppsRegistry()
	seen := make(chan http.Header, 2)
	sidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r.Header.Clone()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"content":[]}}`))
	}))
	defer sidecar.Close()
	s.installedApps.Add(&InstalledApp{InstallID: id, AppName: "streamer", ProjectID: "proj-1", SidecarURL: sidecar.URL, Token: "fixture"})
	path := "/apps/streamer/mcp"
	signed := fileCallerSignature(s.instanceSecret, 41, "/api"+path, itoa(id))
	var previous string
	for i := 0; i < 2; i++ {
		r := httptest.NewRequest(http.MethodPost, path+"?file_agent=41&project_id=proj-1&install_id="+itoa(id)+"&file_auth="+signed, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"send","arguments":{"_apteva_caller_thread":"chat-room-a","_apteva_tool_call_id":"reused"}}}`))
		r.Header.Set("X-User-ID", "1")
		r.Header.Set(sdk.HeaderActivityTrace, "client-supplied")
		w := httptest.NewRecorder()
		s.handleAppProxy(w, r)
		if w.Code != http.StatusOK || len(seen) != 1 {
			t.Fatalf("proxy %d %s", w.Code, w.Body.String())
		}
		headers := <-seen
		trace := headers.Get(sdk.HeaderActivityTrace)
		if trace == "" || trace == previous || trace == "client-supplied" || headers.Get("X-Apteva-Tool-Call-ID") != "reused" {
			t.Fatalf("unexpected invocation trace %q", trace)
		}
		previous = trace
		events, _, _, _ := s.activityBroadcaster().replayTelemetry("", 0)
		if len(events) < 2 {
			t.Fatal("missing tool events")
		}
		for j, kind := range []string{"tool.call.started", "tool.call.completed"} {
			e := events[len(events)-2+j]
			var data sdk.ActivityMetadata
			if e.Type != kind || json.Unmarshal(e.Data, &data) != nil || data.TraceID != trace {
				t.Fatalf("expected %s with trace %s, got %s %s", kind, trace, e.Type, e.Data)
			}
		}
	}
}
