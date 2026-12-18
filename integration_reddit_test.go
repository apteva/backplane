package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

// Reddit only accepts form-encoded writes, wants api_type=json for JSON
// errors, and needs a descriptive User-Agent on every call.
func TestRedditCatalogRequests(t *testing.T) {
	embedded := loadEmbeddedCatalog(t).Get("reddit")
	if embedded == nil {
		t.Fatal("reddit missing from the embedded catalog")
	}
	if o := embedded.Auth.OAuth2; o == nil || o.TokenURL != "https://www.reddit.com/api/v1/access_token" || !o.TokenAuthBasicOnly || o.ExtraAuthorizeParams["duration"] != "permanent" {
		t.Fatalf("oauth2 = %#v", embedded.Auth.OAuth2)
	}
	for _, tool := range embedded.Tools {
		if tool.Name == "vote" {
			t.Fatal("vote must not be offered: Reddit's policy bans automated voting")
		}
	}

	var got *http.Request
	var body string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got, body = r, string(b)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"json":{"errors":[]}}`))
	}))
	defer upstream.Close()
	app := *embedded
	app.BaseURL = upstream.URL
	tool := func(name string) *AppToolDef {
		for i := range app.Tools {
			if app.Tools[i].Name == name {
				return &app.Tools[i]
			}
		}
		t.Fatalf("missing tool %s", name)
		return nil
	}
	creds := applyCredentialFieldDefaults(&app, map[string]string{"token": "tok"})

	if _, err := executeIntegrationTool(&app, tool("submit_post"), creds, map[string]any{
		"sr": "test", "kind": "self", "title": "Hello & bye", "text": "body", "nsfw": true,
	}, "", context.Background()); err != nil {
		t.Fatal(err)
	}
	if got.URL.Path != "/api/submit" || got.URL.Query().Get("api_type") != "json" {
		t.Fatalf("submit went to %s", got.URL)
	}
	if ct := got.Header.Get("Content-Type"); ct != "application/x-www-form-urlencoded" {
		t.Fatalf("submit content type %q", ct)
	}
	form, err := url.ParseQuery(body)
	if err != nil || form.Get("title") != "Hello & bye" || form.Get("kind") != "self" || form.Get("nsfw") != "true" {
		t.Fatalf("submit body %q", body)
	}
	if got.Header.Get("Authorization") != "Bearer tok" || got.Header.Get("User-Agent") != "server:ai.apteva.reddit:v1.0" {
		t.Fatalf("headers %v", got.Header)
	}

	if _, err := executeIntegrationTool(&app, tool("get_subreddit_posts"), creds, map[string]any{
		"subreddit": "golang", "sort": "top", "t": "week", "after": "t3_abc", "limit": float64(50),
	}, "", context.Background()); err != nil {
		t.Fatal(err)
	}
	q := got.URL.Query()
	if got.URL.Path != "/r/golang/top" || q.Get("raw_json") != "1" || q.Get("t") != "week" || q.Get("after") != "t3_abc" || q.Get("limit") != "50" {
		t.Fatalf("listing went to %s", got.URL)
	}
}
