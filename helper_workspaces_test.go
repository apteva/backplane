package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	sdk "github.com/apteva/app-sdk"
	"github.com/apteva/app-sdk/testkit"
)

// APTEVA_TEST_WORKSPACES_DIR points to the Workspaces Go module. This test
// needs Python 3 and a supported local sandbox. It runs only on loopback.
func TestHelperDiscoveryWorkspacesSidecar(t *testing.T) {
	dir := os.Getenv("APTEVA_TEST_WORKSPACES_DIR")
	if dir == "" {
		t.Skip("set APTEVA_TEST_WORKSPACES_DIR to run the Workspaces sidecar")
	}
	f := helperBrokerProject(t, false)
	raw, err := os.ReadFile(filepath.Join(dir, "apteva.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := sdk.ParseManifest(raw)
	if err != nil {
		t.Fatal(err)
	}
	id := seedAppWithTools(t, f.s, manifest.Name, f.project, nil)
	if _, err = f.s.store.db.Exec("UPDATE app_installs SET manifest_json=? WHERE id=?", runtimeJSON(manifest), id); err != nil {
		t.Fatal(err)
	}
	gateway := httptest.NewServer(http.NotFoundHandler())
	defer gateway.Close()
	token, err := f.s.runtimeControlToken(id)
	if err != nil {
		t.Fatal(err)
	}
	sc := testkit.SpawnSidecar(t, dir, testkit.WithProjectID(f.project),
		testkit.WithEnv("APTEVA_APP_TOKEN", token),
		testkit.WithEnv("APTEVA_INSTALL_ID", itoa64(id)),
		testkit.WithEnv("APTEVA_GATEWAY_URL", gateway.URL),
		testkit.WithEnv("APTEVA_DATA_DIR", t.TempDir()),
		testkit.WithEnv("APTEVA_BIND_HOST", "127.0.0.1"))
	f.s.installedApps.Add(&InstalledApp{
		InstallID: id, AppName: manifest.Name, ProjectID: f.project,
		SidecarURL: sc.URL(), Token: token, Manifest: *manifest,
	})
	if err = f.s.registerAppMCP(id); err != nil {
		t.Fatal(err)
	}

	call := func(name string, args map[string]any) map[string]any {
		t.Helper()
		out := f.searchWith(t, map[string]any{"app": manifest.Name, "query": name, "tools": []string{name}})
		if len(out.Tools) != 1 || out.Tools[0].Name != name || out.Discovery != nil {
			t.Fatalf("%s discovery failed: %v", name, out.Discovery)
		}
		result := f.request(t, "app_tool_call", map[string]any{"reference": out.Tools[0].Reference, "arguments": args})
		if result["isError"] == true {
			t.Fatalf("%s: %s", name, helperCallErrorText(t, result))
		}
		var payload map[string]any
		if err := json.Unmarshal([]byte(result["content"].([]any)[0].(map[string]any)["text"].(string)), &payload); err != nil {
			t.Fatal(err)
		}
		return payload
	}
	created := call("workspaces_create", map[string]any{"driver": "local", "name": "HTML preview"})
	workspace := created["workspace"].(map[string]any)["id"].(string)
	const html = "<!doctype html><title>Preview check</title><button>Play</button>"
	call("workspace_file_write", map[string]any{"workspace_id": workspace, "path": "index.html", "content": html})
	port := unusedTCPPort(t)
	target := map[string]any{"workspace_id": workspace}
	call("workspace_preview_start", map[string]any{"workspace_id": workspace, "port": port, "argv": []string{"python3", "-m", "http.server", strconv.Itoa(port), "--bind", "127.0.0.1"}})
	defer call("workspace_preview_stop", target)
	deadline := time.Now().Add(15 * time.Second)
	for {
		p := call("workspace_preview_get", target)["preview"].(map[string]any)
		if p["status"] == "live" {
			path := p["url"].(string)
			i := strings.Index(path, "/p/")
			if i < 0 {
				t.Fatal("preview route missing")
			}
			resp, err := http.Get(sc.URL() + path[i:])
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			data, err := io.ReadAll(resp.Body)
			if err != nil || resp.StatusCode != 200 || string(data) != html {
				t.Fatalf("preview status %d, expected HTML missing", resp.StatusCode)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("preview status %v", p["status"])
		}
		time.Sleep(300 * time.Millisecond)
	}
}
