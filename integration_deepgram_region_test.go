package main

import "testing"

// Only listen follows the connection's region, and connections saved before
// the region existed keep using the global host.
func TestDeepgramRegion(t *testing.T) {
	app := loadEmbeddedCatalog(t).Get("deepgram")
	if app == nil {
		t.Fatal("deepgram missing from the embedded catalog")
	}
	for _, tc := range []struct{ saved, want string }{
		{"", "https://api.deepgram.com"},
		{"api.deepgram.com", "https://api.deepgram.com"},
		{"api.eu.deepgram.com", "https://api.eu.deepgram.com"},
	} {
		creds := map[string]string{"api_key": "k"}
		if tc.saved != "" {
			creds["api_host"] = tc.saved
		}
		creds = applyCredentialFieldDefaults(app, creds)
		for _, tool := range app.Tools {
			base, want := app.BaseURL, "https://api.deepgram.com"
			if tool.BaseURL != "" {
				base = tool.BaseURL
			}
			if tool.Name == "listen" {
				want = tc.want
			}
			if got := resolveTemplate(base, creds); got != want {
				t.Errorf("region %q: %s goes to %s, want %s", tc.saved, tool.Name, got, want)
			}
		}
	}
}
