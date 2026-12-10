package cloudsync

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSiteAssetsSyncEditAndDelete(t *testing.T) {
	_, a, b := pair(t)
	files := map[string]string{"sites/dashboard/index.html": "<h1>Dashboard</h1>", "sites/dashboard/app.js": "fetch('/api/sites/dashboard/notes')", "sites/dashboard/app.css": "body {color:purple}", "sites/dashboard/index.md": "---\nreaders: alice\n---\nSite access"}
	for p, body := range files {
		a.write(p, body)
	}
	syncAll(a, b)
	for p, body := range files {
		b.mustHave(p, body)
	}
	b.write("sites/dashboard/app.js", "// changed")
	syncAll(a, b)
	a.mustHave("sites/dashboard/app.js", "// changed")
	if err := os.Remove(filepath.Join(a.root, "sites/dashboard/app.css")); err != nil {
		t.Fatal(err)
	}
	syncAll(a, b)
	b.mustLack("sites/dashboard/app.css")
	for _, p := range []string{"sites/dashboard/.env", "sites/.hidden/index.html", "sites/dashboard/../escape.js", "sites/dashboard/app.js.tmp"} {
		if Syncable(p) {
			t.Fatalf("syncable: %s", p)
		}
	}
}
