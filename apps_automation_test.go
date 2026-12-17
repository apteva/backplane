package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	sdk "github.com/apteva/app-sdk"
)

const automationProvides = `
  activity_view: automation
  http_routes:
    - prefix: /exports/
  exports:
    - id: overview
      contract: apteva.summary/v1
      label: Enabled rules
      endpoint: /exports/overview
      changes_on: [rule.updated, run.finished]
  publishes:
    - name: rule.updated
    - name: step.started
      activity:
        contract: workflow
        version: 1
        action: step_started
        fields: {workflow_id: rule, run_id: run, step_id: step}
    - name: run.finished
      activity:
        contract: workflow
        version: 1
        action_field: result
        actions: {ok: completed, error: failed, cancelled: cancelled}
        fields: {workflow_id: rule, run_id: run}
`

const automationSummary = `{"contract":"apteva.summary/v1","sections":[],"automation":{"enabled":2,"rows":[{"id":"42","name":"Reminders","trigger":"event","steps":[{"id":"send","app":"messaging"}],"running":true,"run_id":"187","current_step":"send"}]}}`

func TestAutomationDiscoveryAndAppBus(t *testing.T) {
	s, id := telemetryReadFixture(t)
	post := activityPublisher(t, s, id, automationProvides)
	privateID := addPrivateInstall(t, s, id, "proj-1", "hidden")
	if _, err := s.store.dbExec(`INSERT INTO project_activity_snapshots(project_id,install_id,revision,updated_at,snapshot)
		VALUES('proj-1',?,1,'2026-01-01T00:00:00Z','{"revision":1,"title":"Hidden inventory"}')`, privateID); err != nil {
		t.Fatal(err)
	}
	if w := telemetryReadRequest(s, id, "/activity/snapshots"); w.Code != 200 || strings.Contains(w.Body.String(), "Hidden inventory") {
		t.Fatal(w.Code, w.Body.String())
	}
	for _, project := range []string{"proj-1", "proj-2"} {
		w := httptest.NewRecorder()
		s.handleListApps(w, authedRequest(t, "GET", "/apps?project_id="+project, "", nil))
		var apps []AppRow
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &apps) != nil {
			t.Fatal(w.Code, w.Body.String())
		}
		found := false
		for _, a := range apps {
			if a.InstallID == privateID {
				t.Fatal("private app visible")
			}
			if a.InstallID == id {
				found = true
				if a.ActivityView != "automation" || len(a.Exports) != 1 || a.Exports[0].Endpoint != "/exports/overview" || len(a.Exports[0].ChangesOn) != 2 {
					t.Fatalf("bad discovery: %+v", a)
				}
			}
		}
		if found != (project == "proj-1") {
			t.Fatalf("app visibility for %s: %v", project, found)
		}
	}

	w := telemetryReadRequest(s, id, "/activity")
	var providers []sdk.ActivityProvider
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &providers) != nil {
		t.Fatal(w.Body.String())
	}
	count := 0
	for _, p := range providers {
		if p.InstallID == privateID {
			t.Fatal("private activity provider visible")
		}
		if p.InstallID == id && p.ActivityView == "automation" && p.Contract == "workflow" && p.Version == 1 {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("providers: %+v", providers)
	}

	step := `{"topic":"step.started","event_id":"step-1","data":{"rule":42,"run":187,"step":"send","input":"private-data"}}`
	if post(step) != 200 || post(step) != 200 || post(`{"topic":"run.finished","data":{"rule":42,"run":187,"result":"ok"}}`) != 200 {
		t.Fatal("AppBus rejected automation event")
	}
	w = telemetryReadRequest(s, id, "/history?activity=true&events=workflow")
	var page sdk.TelemetryPage
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &page) != nil || len(page.Events) != 2 || strings.Contains(w.Body.String(), "private-data") {
		t.Fatal(w.Body.String())
	}
	actions := map[string]string{}
	for _, e := range page.Events {
		m, err := e.ActivityMetadata()
		if err != nil || m.InstallID != id || m.Workflow == nil || m.Workflow.WorkflowID != "42" || m.Workflow.RunID != "187" {
			t.Fatalf("bad correlation: %v %+v", err, m)
		}
		actions[m.Workflow.Action] = m.Workflow.StepID
	}
	if step, ok := actions["completed"]; !ok || step != "" || actions["step_started"] != "send" {
		t.Fatal(actions)
	}
}

func TestAutomationOverviewProxy(t *testing.T) {
	s, userID, project := newAppProxyProjectUser(t, ProjectViewer)
	manifest, err := sdk.ParseManifest([]byte("schema: apteva-app/v1\nname: rules\nversion: 1.0.0\nprovides:\n" + automationProvides))
	if err != nil {
		t.Fatal(err)
	}
	sidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" || r.Header.Get("X-Apteva-Project-ID") != project {
			t.Error("missing scoped proxy identity")
		}
		switch r.URL.Query().Get("case") {
		case "denied":
			w.WriteHeader(403)
		case "malformed":
			io.WriteString(w, strings.Replace(automationSummary, `"app":`, `"input":"private-data","app":`, 1))
		case "oversized":
			io.WriteString(w, automationSummary+strings.Repeat(" ", sdk.AppExportMaxBytes))
		case "unrelated":
			io.WriteString(w, "ordinary route")
		default:
			io.WriteString(w, automationSummary)
		}
	}))
	defer sidecar.Close()
	s.installedApps.Add(&InstalledApp{InstallID: 901, AppName: "rules", ProjectID: project, SidecarURL: sidecar.URL, Token: "test-token", Manifest: *manifest})
	for test, want := range map[string]int{"ok": 200, "malformed": 502, "oversized": 502, "denied": 403, "unrelated": 200} {
		path := "/exports/overview"
		if test == "unrelated" {
			path = "/other"
		}
		r := httptest.NewRequest("GET", "/apps/rules/_install/901"+path+"?project_id="+project+"&case="+test, nil)
		r.Header.Set("X-User-ID", itoa64(userID))
		r.Header.Set("Accept-Encoding", "gzip")
		w := httptest.NewRecorder()
		s.handleAppProxy(w, r)
		if w.Code != want || strings.Contains(w.Body.String(), "private-data") {
			t.Fatalf("%s: %d want %d", test, w.Code, want)
		}
		if test == "ok" && (w.Body.String() != automationSummary || w.Header().Get("Cache-Control") != "no-store") {
			t.Fatal(w.Body.String())
		}
		if test == "unrelated" && w.Body.String() != "ordinary route" {
			t.Fatal("unrelated response changed")
		}
	}
}

func TestAutomationContributionRead(t *testing.T) {
	f := newContributionsFixture(t)
	target := f.s.installedApps.Get(f.crmID)
	target.Manifest.Provides.ActivityView = sdk.ActivityViewAutomation
	read := func(id int64) *httptest.ResponseRecorder {
		return f.call(http.MethodPost, "/apps/callback/contributions/exports/read", `{"project_id":"proj-1","app_install_id":`+itoa(id)+`,"export_id":"overview"}`)
	}
	if w := read(f.crmID); w.Code != 502 {
		t.Fatalf("missing inventory accepted: %d", w.Code)
	}
	sidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, automationSummary)
	}))
	defer sidecar.Close()
	target.SidecarURL = sidecar.URL
	if w := read(f.crmID); w.Code != 200 || w.Body.String() != automationSummary {
		t.Fatal(w.Code, w.Body.String())
	}

	// Even a summary without extra producer permissions stays private.
	privateID := addPrivateInstall(t, f.s, f.crmID, "proj-1", "hidden")
	manifest, err := sdk.ParseManifest([]byte(crmContributionsManifest))
	if err != nil {
		t.Fatal(err)
	}
	manifest.Provides.ActivityView = sdk.ActivityViewAutomation
	manifest.Provides.Exports[0].Permissions = nil
	f.s.installedApps.Add(&InstalledApp{InstallID: privateID, AppName: "crm", ProjectID: "proj-1",
		Manifest: *manifest, SidecarURL: sidecar.URL, Token: "private-token", Private: true})
	if w := read(privateID); w.Code != 404 {
		t.Fatalf("private export visible to unlisted caller: %d", w.Code)
	}
	if _, _, err := f.s.setPrivateInstallCallers(privateID, []int64{f.worldsID}); err != nil {
		t.Fatal(err)
	}
	if w := read(privateID); w.Code != 200 || w.Body.String() != automationSummary {
		t.Fatal(w.Code, w.Body.String())
	}
}
