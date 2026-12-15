package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

func loadESIMProviderTool(t *testing.T, slug, name string) (*AppTemplate, *AppToolDef) {
	t.Helper()
	var app AppTemplate
	raw, err := integrationsCatalogFS.ReadFile("integrations-catalog/" + slug + ".json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &app); err != nil {
		t.Fatal(err)
	}
	for i := range app.Tools {
		if app.Tools[i].Name == name {
			return &app, &app.Tools[i]
		}
	}
	t.Fatalf("embedded catalog is missing %s.%s", slug, name)
	return nil, nil
}

func TestEmbeddedESIMProviderProvisioning(t *testing.T) {
	for _, tc := range []struct {
		slug, tool, upstream, path, authHeader, authValue, key string
		credentials                                            map[string]string
		input, body                                            map[string]any
		response                                               string
	}{
		{"esim-access", "order_esims", "https://api.esimaccess.com", "/api/v1/open/esim/order", "RT-AccessCode", "secret", "",
			map[string]string{"api_key": "secret"},
			map[string]any{"transactionId": "order-1", "packageInfoList": []any{map[string]any{"packageCode": "plan-a", "count": 1}}},
			map[string]any{"transactionId": "order-1", "packageInfoList": []any{map[string]any{"packageCode": "plan-a", "count": float64(1)}}},
			`{"success":true,"errorCode":null,"obj":{"orderNo":"provider-order"}}`},
		{"fully-signal", "order_phone_number", "https://fullysignal.com", "/api/v1/numbers", "Authorization", "Bearer secret", "number-order",
			map[string]string{"api_key": "secret"},
			map[string]any{"location": "location-a", "plan": "plan-a", "idempotency_key": "number-order"},
			map[string]any{"location": "location-a", "plan": "plan-a"}, `{"status":"active"}`},
		{"gigs-telecom", "create_subscription", "https://api.gigs.com", "/projects/project-a/subscriptions", "Authorization", "Bearer secret", "sub-order",
			map[string]string{"api_key": "secret", "project_id": "project-a"},
			map[string]any{"plan": "plan-a", "user": "user-a", "sim": "auto", "idempotency_key": "sub-order"},
			map[string]any{"plan": "plan-a", "user": "user-a", "sim": "auto"}, `{"status":"pending"}`},
		{"megaesim", "order_esim", "https://api.megaesim.us", "/api/v1/orders", "Authorization", "Bearer secret", "",
			map[string]string{"api_key": "secret"},
			map[string]any{"planId": 24, "idempotencyKey": "mega-order"},
			map[string]any{"planId": float64(24), "idempotencyKey": "mega-order"}, `{"fulfillmentStatus":"delivered"}`},
		{"esimerge", "order_esim", "https://portal.esimerge.com", "/api/public/v1/orders", "Authorization", "Bearer secret", "esimerge-order",
			map[string]string{"api_key": "secret"},
			map[string]any{"plan_id": "plan-a", "idempotency_key": "esimerge-order"},
			map[string]any{"plan_id": "plan-a"}, `{"status":"issued"}`},
		{"telnyx", "purchase_esims", "https://api.telnyx.com", "/v2/actions/purchase/esims", "Authorization", "Bearer secret", "",
			map[string]string{"token": "secret"},
			map[string]any{"amount": 2, "status": "standby"},
			map[string]any{"amount": float64(2), "status": "standby"}, `{"data":[{"id":"sim-a"}]}`},
	} {
		t.Run(tc.slug, func(t *testing.T) {
			app, tool := loadESIMProviderTool(t, tc.slug, tc.tool)
			if !strings.HasPrefix(app.BaseURL, tc.upstream+"/") {
				t.Fatalf("base URL = %q, want origin %q", app.BaseURL, tc.upstream)
			}
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != tc.path || r.URL.RawQuery != "" {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
				}
				if r.Header.Get(tc.authHeader) != tc.authValue || r.Header.Get("Idempotency-Key") != tc.key {
					t.Error("auth or idempotency header did not match")
				}
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !reflect.DeepEqual(body, tc.body) {
					t.Errorf("body = %#v, want %#v, decode error = %v", body, tc.body, err)
				}
				w.Header().Set("Content-Type", "application/json")
				if tc.slug == "telnyx" {
					w.WriteHeader(http.StatusAccepted)
				}
				fmt.Fprint(w, tc.response)
			}))
			defer upstream.Close()
			app.BaseURL = upstream.URL + strings.TrimPrefix(app.BaseURL, tc.upstream)
			result, err := executeIntegrationTool(app, tool, tc.credentials, tc.input, "")
			if err != nil || !result.Success {
				t.Fatalf("provisioning result = %+v, error = %v", result, err)
			}
		})
	}
}

func TestEmbeddedAiraloExchangesAndReusesAccessToken(t *testing.T) {
	app, tool := loadESIMProviderTool(t, "airalo", "order_esims")
	if app.BaseURL != "https://partners-api.airalo.com/v2" || app.Auth.TokenExchange == nil || app.Auth.TokenExchange.URL != app.BaseURL+"/token" {
		t.Fatal("unexpected Airalo API or token URL")
	}
	var tokenRequests, orders atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v2/token":
			tokenRequests.Add(1)
			if err := r.ParseForm(); err != nil || r.Form.Get("grant_type") != "client_credentials" || r.Form.Get("client_id") != "client-a" || r.Form.Get("client_secret") != "test-secret" {
				t.Error("unexpected token request")
			}
			fmt.Fprint(w, `{"data":{"access_token":"token-a","expires_in":86400}}`)
		case "/v2/orders":
			orders.Add(1)
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				t.Errorf("parse multipart body: %v", err)
				http.Error(w, "invalid test request", http.StatusBadRequest)
				return
			}
			if r.Header.Get("Authorization") != "Bearer token-a" || r.Form.Get("quantity") != "2" || r.Form.Get("package_id") != "plan-a" || !reflect.DeepEqual(r.Form["copy_address[]"], []string{"first@example.com", "second@example.com"}) {
				t.Error("unexpected Airalo order request")
			}
			fmt.Fprint(w, `{"data":{"id":"order-a"}}`)
		default:
			t.Errorf("unexpected Airalo request: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	app.BaseURL = upstream.URL + "/v2"
	app.Auth.TokenExchange.URL = app.BaseURL + "/token"
	credentials := map[string]string{"client_id": "client-a", "client_secret": "test-secret"}
	for range 2 {
		input := map[string]any{"quantity": 2, "package_id": "plan-a", "copy_address[]": []any{"first@example.com", "second@example.com"}}
		result, err := executeIntegrationToolWithRefresh(app, tool, credentials, input, "", nil)
		if err != nil || !result.Success {
			t.Fatalf("Airalo order result = %+v, error = %v", result, err)
		}
	}
	if tokenRequests.Load() != 1 || orders.Load() != 2 {
		t.Fatalf("token calls = %d, order calls = %d, want 1 and 2", tokenRequests.Load(), orders.Load())
	}
}
