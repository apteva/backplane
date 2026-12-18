package main

import (
	"regexp"
	"testing"
)

// The browser providers added in 2026-12 load from the embedded catalog, keep
// every path parameter in their input schemas, and resolve each tool's host.
func TestBrowserProviderCatalog(t *testing.T) {
	catalog := loadEmbeddedCatalog(t)
	pathParam := regexp.MustCompile(`\{([^}]+)\}`)
	for _, tc := range []struct {
		slug  string
		tools int
		creds map[string]string
		hosts map[string]string
	}{
		{"browser-use-cloud", 62, map[string]string{"api_key": "k"}, map[string]string{
			"create_browser": "https://api.browser-use.com/api/v4",
			"get_account":    "https://api.browser-use.com/api/v2",
		}},
		{"kernel", 79, map[string]string{"api_key": "k"}, map[string]string{
			"create_browser": "https://api.onkernel.com",
		}},
		{"tinyfish", 55, map[string]string{"api_key": "k"}, map[string]string{
			"create_browser_session": "https://api.browser.tinyfish.ai",
			"fetch_pages":            "https://api.fetch.tinyfish.ai",
			"search_web":             "https://api.search.tinyfish.ai",
			"start_agent_run":        "https://agent.tinyfish.ai",
		}},
		{"cloudflare-browser-run", 28, map[string]string{"token": "t", "account_id": "acc1"}, map[string]string{
			"take_screenshot": "https://api.cloudflare.com/client/v4/accounts/acc1/browser-run",
		}},
	} {
		app := catalog.Get(tc.slug)
		if app == nil {
			t.Fatalf("%s missing from the embedded catalog", tc.slug)
		}
		if len(app.Tools) != tc.tools {
			t.Errorf("%s has %d tools, want %d", tc.slug, len(app.Tools), tc.tools)
		}
		creds := applyCredentialFieldDefaults(app, tc.creds)
		seen := map[string]bool{}
		for _, tool := range app.Tools {
			if seen[tool.Name] {
				t.Errorf("%s: duplicate tool %s", tc.slug, tool.Name)
			}
			seen[tool.Name] = true
			props, _ := tool.InputSchema["properties"].(map[string]any)
			for _, m := range pathParam.FindAllStringSubmatch(tool.Path, -1) {
				if _, ok := props[m[1]]; !ok {
					t.Errorf("%s.%s: path param %s not in input schema", tc.slug, tool.Name, m[1])
				}
			}
			base := app.BaseURL
			if tool.BaseURL != "" {
				base = tool.BaseURL
			}
			if want, ok := tc.hosts[tool.Name]; ok {
				if got := resolveTemplate(base, creds); got != want {
					t.Errorf("%s.%s goes to %s, want %s", tc.slug, tool.Name, got, want)
				}
			}
		}
	}
}
