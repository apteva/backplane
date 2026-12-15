package main

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

func TestExecuteIntegrationTool_ElasticMetalUserData(t *testing.T) {
	raw, err := os.ReadFile("integrations-catalog/scaleway.json")
	if err != nil {
		t.Fatal(err)
	}
	var app AppTemplate
	if err := json.Unmarshal(raw, &app); err != nil {
		t.Fatal(err)
	}
	var create *AppToolDef
	for i := range app.Tools {
		if app.Tools[i].Name == "elastic_metal_server_create" {
			create = &app.Tools[i]
			break
		}
	}
	if create == nil {
		t.Fatal("Elastic Metal create tool missing")
	}
	props := create.InputSchema["properties"].(map[string]any)
	if props["user_data"].(map[string]any)["type"] != "string" {
		t.Fatal("catalog must declare base64 string user_data")
	}
	const cloudInit = "#cloud-config\nssh_authorized_keys:\n  - ssh-ed25519 AAAA fixture\n"
	encoded := base64.StdEncoding.EncodeToString([]byte(cloudInit))
	for _, tc := range []struct {
		name     string
		userData any
		status   int
	}{
		{"base64 string", encoded, http.StatusCreated},
		{"legacy wrapper is forwarded unchanged and rejected", map[string]any{"value": encoded}, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var captured []byte
			var path, method, contentType string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				captured, _ = io.ReadAll(r.Body)
				path, method, contentType = r.URL.Path, r.Method, r.Header.Get("Content-Type")
				// Match Scaleway SDK CreateServerRequest's bytes JSON contract.
				var req struct {
					UserData []byte `json:"user_data"`
				}
				w.Header().Set("Content-Type", "application/json")
				if err := json.Unmarshal(captured, &req); err != nil {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"message":"invalid bytes value"}`))
					return
				}
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"id":"server-fixture"}`))
			}))
			defer srv.Close()
			app.BaseURL = srv.URL
			result, err := executeIntegrationTool(&app, create, map[string]string{"token": "test-token"}, map[string]any{
				"zone": "fr-par-1", "name": "metal-test", "description": "Managed by Apteva Instances",
				"offer_id": "offer-1", "project_id": "project-1", "user_data": tc.userData,
				"install": map[string]any{"os_id": "os-1", "hostname": "metal-test", "ssh_key_ids": []string{"key-1"}},
			}, "")
			if err != nil || result == nil || result.Status != tc.status || result.Success != (tc.status == http.StatusCreated) {
				t.Fatalf("result=%+v err=%v", result, err)
			}
			if path != "/baremetal/v1/zones/fr-par-1/servers" || method != "POST" || contentType != "application/json" {
				t.Fatalf("request = %s %s (%s)", method, path, contentType)
			}
			var body map[string]any
			if err := json.Unmarshal(captured, &body); err != nil {
				t.Fatal(err)
			}
			if _, exists := body["zone"]; exists {
				t.Fatal("zone leaked into JSON body")
			}
			if tc.status == http.StatusCreated {
				if body["user_data"] != encoded {
					t.Fatal("executor modified base64 string")
				}
			} else if body["user_data"].(map[string]any)["value"] != encoded {
				t.Fatal("executor modified legacy wrapper")
			}
		})
	}
}
