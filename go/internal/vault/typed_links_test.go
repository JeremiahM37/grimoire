package vault

import (
	"github.com/JeremiahM37/grimoire/go/internal/markdown"
	"strings"
	"testing"
)

func TestIndentedLinksEditableAndForeignMapsPreserved(t *testing.T) {
	raw := "links:\n  site: /sites/old/\nforeign:\n  x: [one, two]"
	fm, _ := markdown.ParseFrontmatter("---\n" + raw + "\n---\nbody")
	fm.Set("links", map[string]any{"site": "/sites/new/"})
	got := PatchFrontmatter(raw, fm)
	if !strings.Contains(got, "foreign:\n  x: [one, two]") || strings.Contains(got, "/sites/old/") {
		t.Fatal(got)
	}
	parsed, _ := markdown.ParseFrontmatter(got)
	if links := markdown.TypedLinks(parsed); len(links) != 1 || links[0].URL != "/sites/new/" {
		t.Fatal(links)
	}
	fm.Delete("links")
	if got := PatchFrontmatter(raw, fm); strings.Contains(got, "links:") {
		t.Fatal(got)
	}
}
