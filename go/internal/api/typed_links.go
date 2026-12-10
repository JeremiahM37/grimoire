package api

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/JeremiahM37/grimoire/go/internal/markdown"
	"github.com/JeremiahM37/grimoire/go/internal/secrets"
)

func (s *Server) checkLocalLink(r *http.Request, raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "invalid URL"
	}
	if name := siteTarget(raw); name != "" {
		root, err := s.siteRoot(name)
		if err != nil {
			return "site missing or inaccessible"
		}
		defer root.Close()
		if !s.siteReadable(r, name, root) {
			return "site missing or inaccessible"
		}
		rel := strings.TrimPrefix(u.Path, "/sites/"+name)
		if rel == "" || rel == "/" {
			rel = "/index.html"
		}
		if strings.HasSuffix(rel, "/") {
			rel += "index.html"
		}
		f, err := openSiteAsset(root, strings.TrimPrefix(rel, "/"))
		if err != nil {
			return "site asset missing or unsafe"
		}
		f.Close()
		return ""
	}
	rel := ""
	switch {
	case u.Path == "/" && u.Fragment != "":
		rel = u.Fragment
	case strings.HasPrefix(u.Path, "/notes/"):
		rel = strings.TrimPrefix(u.Path, "/notes/")
	case strings.HasPrefix(u.Path, "/api/notes/"):
		rel = strings.TrimPrefix(u.Path, "/api/notes/")
	default:
		return "unrecognised local target (use /sites/name/ or /#note.md)"
	}
	n, err := s.Vault.Read(normPath(rel))
	if err != nil || !s.freshReadable(r, n) {
		return "note missing or inaccessible"
	}
	return ""
}

// URL checks never send credentials and use the broker's DNS-rebinding guard.
// A forbidden/login/rate-limit response is unknown, never labelled broken.
func checkRemoteLink(ctx context.Context, client *http.Client, raw string) string {
	for _, method := range []string{http.MethodHead, http.MethodGet} {
		req, err := http.NewRequestWithContext(ctx, method, raw, nil)
		if err != nil {
			return "invalid URL"
		}
		req.Header.Set("User-Agent", "grimoire-doctor")
		if method == http.MethodGet {
			req.Header.Set("Range", "bytes=0-0")
		}
		resp, err := client.Do(req)
		if err != nil {
			return "not verified: request failed or address blocked"
		}
		resp.Body.Close()
		if resp.StatusCode == 405 && method == http.MethodHead {
			continue
		}
		if resp.StatusCode == 404 || resp.StatusCode == 410 {
			return fmt.Sprintf("broken: HTTP %d", resp.StatusCode)
		}
		if resp.StatusCode >= 400 {
			return fmt.Sprintf("not verified: HTTP %d", resp.StatusCode)
		}
		return ""
	}
	return "not verified"
}

func (s *Server) checkTypedLinks(r *http.Request, remote bool) Check {
	c := Check{Name: "typed links", Status: StatusOK}
	notes, err := s.liveSiteNotes(r)
	if err != nil {
		c.Status, c.Detail = StatusWarn, "cannot read notes"
		return c
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	transport := secrets.GuardedTransport(false)
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 2 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 || !markdown.SafeLinkURL(req.URL.String()) {
				return fmt.Errorf("unsafe redirect")
			}
			return nil
		},
	}
	checked := map[string]string{}
	var problems []string
	total, skipped := 0, 0
	for _, n := range notes {
		fm := markdown.NewFrontmatter()
		fm.Set("links", n.Frontmatter["links"])
		if _, ok := n.Frontmatter["links"]; !ok {
			continue
		}
		for _, link := range markdown.TypedLinks(fm) {
			total++
			problem := ""
			if !markdown.SafeLinkURL(link.URL) {
				problem = "invalid or unsafe URL"
			} else {
				u, _ := url.Parse(link.URL)
				if !u.IsAbs() {
					problem = s.checkLocalLink(r, link.URL)
				} else if remote {
					var seen bool
					problem, seen = checked[link.URL]
					if !seen {
						if ctx.Err() != nil || len(checked) >= 100 {
							problem = "not verified: URL check budget reached"
						} else {
							problem = checkRemoteLink(ctx, client, link.URL)
						}
						checked[link.URL] = problem
					}
				} else {
					skipped++
				}
			}
			if problem != "" {
				problems = append(problems, fmt.Sprintf("%s links.%s: %s", n.Path, link.Type, problem))
			}
		}
	}
	c.Detail = fmt.Sprintf("%d typed links", total)
	if len(problems) > 0 {
		c.Status = StatusWarn
		c.Detail += "; " + strings.Join(problems, "; ")
		c.Fix = "edit the links property in the named notes"
	}
	if skipped > 0 {
		c.Detail += fmt.Sprintf("; %d external URLs not checked (grimoire doctor --check-urls)", skipped)
	}
	return c
}
