package markdown

import (
	"fmt"
	"math"
	"net/url"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// TypedLink is an operator-defined relationship, separate from wiki-links.
type TypedLink struct {
	Type string `json:"type"`
	URL  string `json:"url"`
}

// parseLinkMap only extends the links field. The rest of the forgiving parser
// and its byte-preserving treatment of foreign frontmatter stay unchanged.
func parseLinkMap(block string, fm *Frontmatter) {
	if _, exists := fm.Get("links"); !exists {
		return
	}
	var doc yaml.Node
	if yaml.Unmarshal([]byte(block), &doc) != nil || len(doc.Content) != 1 {
		return
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return
	}
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value != "links" {
			continue
		}
		var value any
		if root.Content[i+1].Decode(&value) == nil {
			fm.Set("links", jsonLinkValue(value))
		}
	}
}

// YAML allows non-string mapping keys; JSON APIs do not. Keep malformed link
// properties inspectable instead of failing every response that includes them.
func jsonLinkValue(value any) any {
	switch v := value.(type) {
	case float64:
		if math.IsInf(v, 0) || math.IsNaN(v) {
			return fmt.Sprint(v)
		}
	case map[any]any:
		out := map[string]any{}
		for k, item := range v {
			out[fmt.Sprint(k)] = jsonLinkValue(item)
		}
		return out
	case map[string]any:
		for k, item := range v {
			v[k] = jsonLinkValue(item)
		}
	case []any:
		for i, item := range v {
			v[i] = jsonLinkValue(item)
		}
	}
	return value
}

// TypedLinks retains malformed entries as well: doctor must explain them,
// rather than silently hiding the reason a link bar is empty.
func TypedLinks(fm *Frontmatter) []TypedLink {
	out := []TypedLink{}
	if fm == nil {
		return out
	}
	v, ok := fm.Get("links")
	if !ok {
		return out
	}
	m, ok := v.(map[string]any)
	if !ok {
		out = append(out, TypedLink{Type: "links", URL: fmt.Sprint(v)})
		return out
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		s, ok := m[k].(string)
		if !ok {
			s = ""
		}
		out = append(out, TypedLink{Type: k, URL: s})
	}
	return out
}

// SafeLinkURL allows HTTP(S) and origin-relative links. Scheme-relative URLs,
// executable schemes, control characters and ambiguous paths are refused.
func SafeLinkURL(raw string) bool {
	if raw == "" || strings.TrimSpace(raw) != raw || strings.ContainsAny(raw, "\\\r\n\t") {
		return false
	}
	for _, c := range raw {
		if c < 32 || c == 127 {
			return false
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil {
		return false
	}
	if u.IsAbs() {
		return (u.Scheme == "https" || u.Scheme == "http") && u.Hostname() != ""
	}
	return strings.HasPrefix(raw, "/") && !strings.HasPrefix(raw, "//") && u.Host == ""
}
