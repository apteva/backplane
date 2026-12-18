package main

import "testing"

// Properties and sitemap URLs are passed as shown in Search Console and
// encoded once on the way out.
func TestGoogleSearchConsoleSiteTools(t *testing.T) {
	app := loadEmbeddedCatalog(t).Get("google-search-console")
	if app == nil {
		t.Fatal("google-search-console missing from the embedded catalog")
	}
	tools := map[string]AppToolDef{}
	for _, tool := range app.Tools {
		tools[tool.Name] = tool
	}
	for _, tc := range []struct {
		tool, method, want string
		input              map[string]any
	}{
		{"add_site", "PUT", "/webmasters/v3/sites/sc-domain:example.com", map[string]any{"siteUrl": "sc-domain:example.com"}},
		{"delete_site", "DELETE", "/webmasters/v3/sites/https:%2F%2Fwww.example.com%2F", map[string]any{"siteUrl": "https://www.example.com/"}},
		{"submit_sitemap", "PUT", "/webmasters/v3/sites/https:%2F%2Fwww.example.com%2F/sitemaps/https:%2F%2Fwww.example.com%2Fsitemap.xml",
			map[string]any{"siteUrl": "https://www.example.com/", "feedpath": "https://www.example.com/sitemap.xml"}},
	} {
		tool, ok := tools[tc.tool]
		if !ok {
			t.Fatalf("%s missing", tc.tool)
		}
		if tool.Method != tc.method {
			t.Errorf("%s method %s, want %s", tc.tool, tool.Method, tc.method)
		}
		if got := buildURL("", tool.Path, tc.input); got != tc.want {
			t.Errorf("%s path %s, want %s", tc.tool, got, tc.want)
		}
	}
	if !tools["add_site"].BodyNone || !tools["submit_sitemap"].BodyNone {
		t.Error("PUT tools must send no body")
	}
}
