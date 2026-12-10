package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/JeremiahM37/grimoire/go/internal/secrets"
)

func siteFile(t *testing.T, s *Server, rel, body string) {
	t.Helper()
	p := filepath.Join(s.Vault.Root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0644); err != nil {
		t.Fatal(err)
	}
}

func TestVaultSiteAssetsAndBacklinks(t *testing.T) {
	t.Parallel()
	s, h := testServer(t)
	siteFile(t, s, "sites/dashboard/index.html", `<!doctype html><html><body><h1>Live dashboard</h1><script src="app.js"></script></body></html>`)
	siteFile(t, s, "sites/dashboard/app.js", `document.title = 'Dashboard';`)
	siteFile(t, s, "ops.md", "---\ntitle: <Operations>\nlinks: {site: /sites/dashboard, pr: 'https://github.com/acme/repo/pull/1'}\n---\nReady")
	w := do(t, h, "GET", "/sites/dashboard", nil)
	if w.Code != 307 || w.Header().Get("Location") != "/sites/dashboard/" {
		t.Fatalf("redirect: %d %v", w.Code, w.Header())
	}
	w = do(t, h, "GET", "/sites/dashboard/", nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "&lt;Operations&gt;") || !strings.Contains(w.Body.String(), `href="/#ops.md"`) {
		t.Fatalf("page: %d %s", w.Code, w.Body)
	}
	if w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Header().Get("Content-Security-Policy"), "worker-src 'none'") {
		t.Fatal(w.Header())
	}
	w = do(t, h, "GET", "/sites/dashboard/app.js", nil)
	if w.Code != 200 || !strings.Contains(w.Header().Get("Content-Type"), "javascript") {
		t.Fatalf("JS %d %v", w.Code, w.Header())
	}
	if w := do(t, h, "HEAD", "/sites/dashboard/", nil); w.Code != 200 {
		t.Fatal(w.Code)
	}
	siteFile(t, s, "ops.md", "---\ntitle: Latest operations\nlinks:\n  site: /sites/dashboard/\n---\nEdited on disk")
	w = do(t, h, "GET", "/api/sites/dashboard/backlinks", nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Latest operations") || strings.Contains(w.Body.String(), "Operations>") {
		t.Fatalf("live backlinks %s", w.Body)
	}
}

func TestSiteNotesReadLivePropertiesWithoutReindex(t *testing.T) {
	t.Parallel()
	s, h := testServer(t)
	siteFile(t, s, "sites/dashboard/index.html", "<h1>Dashboard</h1>")
	siteFile(t, s, "ops/service.md", "---\nstatus: green\ntags: [ops]\nlinks: {site: /sites/dashboard/}\n---\ncurrent")
	siteFile(t, s, "other.md", "unrelated")
	u := "/api/sites/dashboard/notes?prefix=ops%2F&tag=ops"
	w := do(t, h, "GET", u, nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"status":"green"`) || strings.Contains(w.Body.String(), "unrelated") {
		t.Fatalf("notes: %d %s", w.Code, w.Body)
	}
	siteFile(t, s, "ops/service.md", "---\nstatus: red\ntags: [ops]\n---\nchanged")
	w = do(t, h, "GET", u, nil)
	if !strings.Contains(w.Body.String(), `"status":"red"`) || strings.Contains(w.Body.String(), "green") {
		t.Fatal(w.Body)
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal(w.Header())
	}
}

func TestSiteBoundariesAndAuth(t *testing.T) {
	t.Parallel()
	s, h := testServer(t)
	siteFile(t, s, "sites/dashboard/index.html", "dashboard")
	siteFile(t, s, "sites/dashboard/.env", "SECRET")
	siteFile(t, s, "sites/dashboard/data.db", "SECRET")
	siteFile(t, s, "sites/dashboard/note.md", "SECRET")
	siteFile(t, s, "sites/other/hidden.js", "SECRET")
	if err := os.Symlink("../other/hidden.js", filepath.Join(s.Vault.Root, "sites/dashboard/cross.js")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(s.Vault.Root, filepath.Join(s.Vault.Root, "sites/dashboard/escape")); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{".env", "data.db", "note.md", "cross.js", "escape/sites/other/hidden.js", "missing.html", "%2e%2e/other/hidden.js", "sub%5cfile.js"} {
		w := do(t, h, "GET", "/sites/dashboard/"+p, nil)
		if w.Code != 404 || strings.Contains(w.Body.String(), "SECRET") {
			t.Fatalf("%s: %d %s", p, w.Code, w.Body)
		}
	}
	s.AuthToken = "test-site-token"
	h = s.Routes()
	for _, p := range []string{"/sites/dashboard/", "/sites/dashboard/index.html", "/sites/dashboard/app.js", "/api/sites/dashboard/notes", "/api/sites/dashboard/backlinks"} {
		if w := do(t, h, "GET", p, nil); w.Code != 401 {
			t.Fatalf("token gate %s: %d", p, w.Code)
		}
	}
	if w := asKey(t, h, s.AuthToken, "GET", "/sites/dashboard/", nil); w.Code != 200 {
		t.Fatalf("authorized %d %s", w.Code, w.Body)
	}
}

func TestSiteAndNoteACLsAreIndependentAndFresh(t *testing.T) {
	t.Parallel()
	s, h := testServer(t)
	admin := makeUser(t, s, h, "", "alice", "admin")
	bob := makeUser(t, s, h, admin, "bob", "member")
	alice, _ := s.Auth.ByName("alice")
	siteFile(t, s, "sites/dashboard/index.html", "dashboard")
	siteFile(t, s, "sites/dashboard/app.js", "app")
	siteFile(t, s, "visible.md", "---\nlinks: {site: /sites/dashboard/}\n---\nvisible")
	siteFile(t, s, "restricted.md", "---\nreaders: "+alice.ID+"\nlinks: {site: /sites/dashboard/}\n---\nHIDDEN")
	siteFile(t, s, "users/alice/personal.md", "---\nlinks: {site: /sites/dashboard/}\n---\nHIDDEN")
	siteFile(t, s, "locked.md", "---\nlinks: {site: /sites/dashboard/}\n---\n"+"grimoire:enc:v1:HIDDEN")
	for _, p := range []string{"/api/sites/dashboard/notes", "/api/sites/dashboard/backlinks", "/sites/dashboard/"} {
		w := asKey(t, h, bob, "GET", p, nil)
		if w.Code != 200 || !strings.Contains(w.Body.String(), "visible") || strings.Contains(w.Body.String(), "HIDDEN") || strings.Contains(w.Body.String(), "restricted.md") || strings.Contains(w.Body.String(), "personal.md") || strings.Contains(w.Body.String(), "locked.md") {
			t.Fatalf("%s: %d %s", p, w.Code, w.Body)
		}
		if w := do(t, h, "GET", p, nil); w.Code != 404 {
			t.Fatalf("anonymous %s: %d", p, w.Code)
		}
	}
	// No index update: the next asset and data request must see the new ACL.
	siteFile(t, s, "sites/dashboard/index.md", "---\nreaders: "+alice.ID+"\n---\nSite access")
	for _, p := range []string{"/sites/dashboard/", "/sites/dashboard/app.js", "/api/sites/dashboard/notes", "/api/sites/dashboard/backlinks"} {
		if w := asKey(t, h, bob, "GET", p, nil); w.Code != 404 {
			t.Fatalf("restricted site %s: %d", p, w.Code)
		}
		if w := asKey(t, h, admin, "GET", p, nil); w.Code != 200 {
			t.Fatalf("admin site %s: %d %s", p, w.Code, w.Body)
		}
	}
	if w := asKey(t, h, bob, "GET", "/api/file/sites/dashboard/index.html", nil); w.Code != 404 {
		t.Fatalf("attachment bypass: %d %s", w.Code, w.Body)
	}
}

func TestTypedLinksAPIRoundTripEditAndDelete(t *testing.T) {
	t.Parallel()
	_, h := testServer(t)
	w := do(t, h, "POST", "/api/notes", map[string]any{"path": "links.md", "body": "text", "frontmatter": map[string]any{"links": map[string]any{"site": "/sites/one/", "pr": "https://example.com/?x=1&y=2"}}})
	if w.Code != 201 {
		t.Fatal(w.Body)
	}
	w = do(t, h, "GET", "/api/notes/links.md", nil)
	if !strings.Contains(w.Body.String(), `"typed_links":[`) || !strings.Contains(w.Body.String(), "/sites/one/") {
		t.Fatal(w.Body)
	}
	w = do(t, h, "PUT", "/api/notes/links.md", map[string]any{"body": "text", "frontmatter": map[string]any{"links": map[string]any{"site": "/sites/two/"}}})
	if w.Code != 200 {
		t.Fatal(w.Body)
	}
	w = do(t, h, "GET", "/api/notes/links.md", nil)
	if !strings.Contains(w.Body.String(), "/sites/two/") || strings.Contains(w.Body.String(), "/sites/one/") {
		t.Fatal(w.Body)
	}
	do(t, h, "PUT", "/api/notes/links.md", map[string]any{"body": "text", "frontmatter": map[string]any{}})
	w = do(t, h, "GET", "/api/notes/links.md", nil)
	if strings.Contains(w.Body.String(), "/sites/two/") {
		t.Fatal(w.Body)
	}
}

func TestDoctorTypedLinks(t *testing.T) {
	t.Parallel()
	s, h := testServer(t)
	siteFile(t, s, "sites/dashboard/index.html", "fine")
	siteFile(t, s, "links.md", "---\nlinks:\n  site: /sites/dashboard/\n  missing: /sites/gone/\n  pr: https://example.com/pull/1\n  unsafe: 'javascript:alert(1)'\n---\nNote")
	w := do(t, h, "GET", "/api/doctor", nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "links.missing: site missing or inaccessible") || !strings.Contains(w.Body.String(), "links.unsafe: invalid or unsafe URL") || !strings.Contains(w.Body.String(), "external URLs not checked") || strings.Contains(w.Body.String(), "links.site:") {
		t.Fatalf("doctor %s", w.Body)
	}
}

func TestRemoteLinkChecks(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Error("credentials forwarded")
		}
		switch r.URL.Path {
		case "/gone":
			w.WriteHeader(410)
		case "/login":
			w.WriteHeader(403)
		case "/nohead":
			if r.Method == "HEAD" {
				w.WriteHeader(405)
			}
		}
	}))
	defer srv.Close()
	for _, test := range []struct{ path, want string }{{"/ok", ""}, {"/gone", "broken: HTTP 410"}, {"/login", "not verified: HTTP 403"}, {"/nohead", ""}} {
		if got := checkRemoteLink(context.Background(), srv.Client(), srv.URL+test.path); got != test.want {
			t.Errorf("%s = %q", test.path, got)
		}
	}
	transport := secrets.GuardedTransport(false)
	defer transport.CloseIdleConnections()
	if got := checkRemoteLink(context.Background(), &http.Client{Transport: transport}, srv.URL); !strings.HasPrefix(got, "not verified:") {
		t.Fatal("private address was fetched", got)
	}
}
