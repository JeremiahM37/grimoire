package markdown

import (
	"encoding/json"
	"testing"
)

func TestTypedLinkMaps(t *testing.T) {
	for _, raw := range []string{
		"links: {site: /sites/dashboard/, pr: 'https://example.com/?x=1,y=2'}",
		"links:\n  site: /sites/dashboard/\n  pr: 'https://example.com/?x=1,y=2'",
	} {
		fm, body := ParseFrontmatter("---\n" + raw + "\ntitle: Note\n---\nBody")
		links := TypedLinks(fm)
		if len(links) != 2 || links[0].Type != "pr" || links[0].URL != "https://example.com/?x=1,y=2" || links[1].URL != "/sites/dashboard/" || fm.StringVal("title") != "Note" || body != "Body" {
			t.Fatalf("%q => %v %v %q", raw, links, fm, body)
		}
	}
	for _, raw := range []string{"javascript:alert(1)", "//evil.example", "/\\evil.example", "/\nevil.example", "https://user:pass@example.com", "data:text/html,x"} {
		if SafeLinkURL(raw) {
			t.Errorf("unsafe URL accepted: %q", raw)
		}
	}
}

func TestMalformedLinkMapsStayJSONReadable(t *testing.T) {
	for _, raw := range []string{"links: {1: /sites/dashboard/}", "links: {site: {1: broken}}", "links: [{1: broken}]", "links: {site: .inf}", "links: {site: .nan}"} {
		fm, _ := ParseFrontmatter("---\n" + raw + "\n---\nBody")
		value, _ := fm.Get("links")
		if _, err := json.Marshal(value); err != nil {
			t.Fatalf("%q: %v", raw, err)
		}
		if len(TypedLinks(fm)) == 0 {
			t.Fatalf("malformed links silently hidden: %q", raw)
		}
	}
}
