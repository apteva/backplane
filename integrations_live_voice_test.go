package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func embeddedVoiceApp(t *testing.T, slug string) *AppTemplate {
	t.Helper()
	raw, err := integrationsCatalogFS.ReadFile("integrations-catalog/" + slug + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var app AppTemplate
	if err = json.Unmarshal(raw, &app); err != nil {
		t.Fatal(err)
	}
	return &app
}
func TestLiveVoicePoolAndCredentialIsolation(t *testing.T) {
	s := runtimeTestServer(t)
	for _, slug := range []string{"rime", "livekit", "phonic", "aws-bedrock", "alibaba-model-studio"} {
		app := embeddedVoiceApp(t, slug)
		if !runtimeSupported(app.Runtime) {
			t.Fatalf("unsupported: %s", slug)
		}
		s.catalog.Register(app)
		fields := map[string]string{}
		for _, f := range app.Auth.CredentialFields {
			if f.Name != "session_token" {
				fields[f.Name] = "test-" + f.Name
			}
		}
		addConnection(t, s, slug, slug, "project-a", fields)
	}
	addConnection(t, s, "aws-bedrock", "other", "", map[string]string{"access_key_id": "other", "secret_access_key": "other-secret", "region": "other", "session_token": "other-token"})
	registerRuntimeApp(s, "text", "anthropic", map[string]string{"ANTHROPIC_API_KEY": "{{credentials.api_key}}"})
	addConnection(t, s, "text", "text", "project-a", map[string]string{"api_key": "test"})
	pool := s.GetProviderPool(1, "project-a")
	if len(pool) != 6 || pool[0].Type != "anthropic" {
		t.Fatalf("pool = %#v", pool)
	}
	env, err := s.runtimeEnvFromConnections(1, nil, "project-a")
	if err != nil || env["BEDROCK_SESSION_TOKEN"] != "" || env["BEDROCK_ACCESS_KEY_ID"] != "test-access_key_id" || env["LIVEKIT_API_SECRET"] != "test-api_secret" {
		t.Fatalf("credential selection failed: %v", err)
	}
	for _, info := range pool[1:] {
		if !isRealtimeProviderType(info.Type) || info.Realtime == nil || info.RealtimeVoice == "" {
			t.Fatalf("invalid voice info: %#v", info)
		}
		for _, choice := range info.Realtime.Models {
			key, model, err := resolveRealtimeSelection(pool, info.Type, choice.ID)
			if err != nil || key != info.Type || model != choice.ID {
				t.Fatalf("selection %s: %s %s %v", info.Type, key, model, err)
			}
		}
	}
}
func TestLiveVoiceRoomServiceGrant(t *testing.T) {
	app := embeddedVoiceApp(t, "livekit")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), ".")
		if len(parts) != 3 {
			t.Errorf("missing JWT")
			return
		}
		mac := hmac.New(sha256.New, []byte("test-secret"))
		mac.Write([]byte(parts[0] + "." + parts[1]))
		if base64.RawURLEncoding.EncodeToString(mac.Sum(nil)) != parts[2] {
			t.Error("wrong signature")
		}
		body, _ := base64.RawURLEncoding.DecodeString(parts[1])
		var claims struct {
			Iss   string
			Video map[string]any
		}
		if json.Unmarshal(body, &claims) != nil || claims.Iss != "test-key" || claims.Video["room"] != "test-room" || claims.Video["roomAdmin"] != true || len(claims.Video) != 2 {
			t.Errorf("invalid grant %s", body)
		}
		if r.URL.Path != "/twirp/livekit.RoomService/ListParticipants" {
			t.Errorf("path %q", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"participants":[]}`))
	}))
	defer server.Close()
	app.BaseURL = server.URL
	for _, tool := range app.Tools {
		if tool.Name == "list_participants" {
			result, err := executeIntegrationTool(app, &tool, map[string]string{"api_key": "test-key", "api_secret": "test-secret", "project": "test"}, map[string]any{"room": "test-room"}, "")
			if err != nil || !result.Success {
				t.Fatalf("room service: %v %v", result, err)
			}
			return
		}
	}
	t.Fatal("missing tool")
}
