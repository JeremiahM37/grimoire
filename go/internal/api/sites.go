package api

import (
	"bytes"
	"fmt"
	"html"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"

	"github.com/JeremiahM37/grimoire/go/internal/index"
	"github.com/JeremiahM37/grimoire/go/internal/markdown"
	"github.com/JeremiahM37/grimoire/go/internal/vault"
)

// Sites are trusted local applications, like console plugins: their scripts
// run as the viewer. Asset authors must be trusted by everyone who opens them.
// No upload or executable server-side handler is introduced here.
func siteName(name string) bool {
	return name != "" && !strings.HasPrefix(name, ".") && !strings.ContainsAny(name, "/\\\x00")
}

// siteRoot rejects links between sites as well as escapes from the vault.
// os.Root keeps opens confined even if paths are replaced during a request.
func (s *Server) siteRoot(name string) (*os.Root, error) {
	if !siteName(name) {
		return nil, fs.ErrNotExist
	}
	v, err := os.OpenRoot(s.Vault.Root)
	if err != nil {
		return nil, err
	}
	defer v.Close()
	for _, p := range []string{"sites", "sites/" + name} {
		st, err := v.Lstat(p)
		if err != nil {
			return nil, err
		}
		if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
			return nil, fs.ErrNotExist
		}
	}
	return v.OpenRoot("sites/" + name)
}

func safeSiteAsset(rel string) bool {
	if rel == "" || !fs.ValidPath(rel) || strings.Contains(rel, "\\") {
		return false
	}
	for _, part := range strings.Split(rel, "/") {
		if strings.HasPrefix(part, ".") {
			return false
		}
	}
	// Only web assets, never note sources, environment files or databases.
	switch strings.ToLower(path.Ext(rel)) {
	case ".html", ".htm", ".css", ".js", ".mjs", ".json", ".svg", ".png", ".jpg", ".jpeg", ".gif", ".webp", ".ico", ".woff", ".woff2", ".ttf", ".txt", ".wasm", ".webmanifest":
		return true
	}
	return false
}

func openSiteAsset(root *os.Root, rel string) (*os.File, error) {
	if !safeSiteAsset(rel) {
		return nil, fs.ErrNotExist
	}
	parts := strings.Split(rel, "/")
	for i := range parts {
		st, err := root.Lstat(strings.Join(parts[:i+1], "/"))
		if err != nil {
			return nil, err
		}
		if st.Mode()&os.ModeSymlink != 0 {
			return nil, fs.ErrNotExist
		}
	}
	f, err := root.Open(rel)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		f.Close()
		return nil, fs.ErrNotExist
	}
	return f, nil
}

// freshReadable also checks the on-disk ACL: copying a more restricted note
// into a vault must not leave an access window until the watcher catches up.
func (s *Server) freshReadable(r *http.Request, n *vault.Note) bool {
	acl := index.EncodeACL(strings.Split(n.Frontmatter.StringVal("readers"), ","))
	return s.canReadNote(r, n.Path, acl)
}

func (s *Server) requireSite(w http.ResponseWriter, r *http.Request, name string) (*os.Root, bool) {
	root, err := s.siteRoot(name)
	if err != nil {
		http.NotFound(w, r)
		return nil, false
	}
	if !s.siteReadable(r, name, root) {
		root.Close()
		http.NotFound(w, r)
		return nil, false
	}
	return root, true
}

func (s *Server) siteReadable(r *http.Request, name string, root *os.Root) bool {
	allowed := s.canRead(r, "sites/"+name+"/index.md")
	// index.md is an optional access-control note. Read it inside the same
	// root as assets, never via an escaping symlink.
	if raw, err := root.ReadFile("index.md"); err == nil {
		n := vault.NoteFromText("sites/"+name+"/index.md", string(raw), 0)
		allowed = allowed && !n.Encrypted && s.freshReadable(r, n)
	} else if !os.IsNotExist(err) {
		allowed = false
	}
	return allowed
}

func (s *Server) serveSite(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	name := r.PathValue("name")
	root, ok := s.requireSite(w, r, name)
	if !ok {
		return
	}
	defer root.Close()
	rel := r.PathValue("asset")
	if rel == "" {
		if !strings.HasSuffix(r.URL.Path, "/") {
			u := *r.URL
			u.Path += "/"
			http.Redirect(w, r, u.String(), http.StatusTemporaryRedirect)
			return
		}
		rel = "index.html"
	} else if strings.HasSuffix(rel, "/") {
		rel += "index.html"
	}
	if !s.requireRead(w, r, "sites/"+name+"/"+rel) {
		return
	}
	f, err := openSiteAsset(root, rel)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		writeErr(w, 500, "cannot stat site asset")
		return
	}
	// Vault-authored dashboards commonly use inline scripts. Scope that
	// allowance to sites; keep the console's CSP and block service workers.
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; font-src 'self'; connect-src 'self'; worker-src 'none'; object-src 'none'; base-uri 'none'; form-action 'self'")
	if ext := strings.ToLower(path.Ext(rel)); ext == ".html" || ext == ".htm" {
		// Bound HTML rewriting; large binary assets stream without buffering.
		if st.Size() > 8<<20 {
			writeErr(w, http.StatusRequestEntityTooLarge, "site HTML exceeds 8 MiB")
			return
		}
		body, err := io.ReadAll(io.LimitReader(f, (8<<20)+1))
		if err != nil {
			writeErr(w, 500, "cannot read site")
			return
		}
		if len(body) > 8<<20 {
			writeErr(w, http.StatusRequestEntityTooLarge, "site HTML exceeds 8 MiB")
			return
		}
		links, err := s.siteBacklinks(r, name)
		if err != nil {
			writeErr(w, 500, "cannot read backlinks")
			return
		}
		var bar strings.Builder
		bar.WriteString(`<footer id="grimoire-backlinks" aria-label="Linked notes"><a href="/">Grimoire</a> · Linked notes: `)
		if len(links) == 0 {
			bar.WriteString("none yet")
		}
		for i, n := range links {
			if i > 0 {
				bar.WriteString(" · ")
			}
			fmt.Fprintf(&bar, `<a href="/#%s">%s</a>`, html.EscapeString(url.PathEscape(n.Path)), html.EscapeString(n.Title))
		}
		bar.WriteString("</footer>")
		at := bytes.LastIndex(bytes.ToLower(body), []byte("</body>"))
		if at < 0 {
			at = len(body)
		}
		out := append(append(append([]byte{}, body[:at]...), bar.String()...), body[at:]...)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		// A reader-specific footer must never share a Last-Modified validator.
		w.Write(out)
		return
	}
	if ct := mime.TypeByExtension(path.Ext(rel)); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	http.ServeContent(w, r, rel, st.ModTime(), f)
}

// note data is read from files, so a synced edit is visible on the next fetch,
// even with the index watcher disabled. No copied snapshots or timer needed.
func (s *Server) liveSiteNotes(r *http.Request) ([]noteView, error) {
	paths, err := s.Vault.Walk()
	if err != nil {
		return nil, err
	}
	out := []noteView{}
	prefix, tag := r.URL.Query().Get("prefix"), r.URL.Query().Get("tag")
	for _, rel := range paths {
		if prefix != "" && !strings.HasPrefix(rel, prefix) {
			continue
		}
		n, err := s.Vault.Read(rel)
		if err != nil || !s.freshReadable(r, n) || n.Encrypted {
			continue
		}
		if tag != "" {
			found := false
			for _, t := range n.Tags {
				if t == tag {
					found = true
				}
			}
			if !found {
				continue
			}
		}
		out = append(out, viewOf(n))
	}
	return out, nil
}

type siteBacklink struct {
	Path  string `json:"path"`
	Title string `json:"title"`
	Type  string `json:"type"`
}

func siteTarget(raw string) string {
	if !markdown.SafeLinkURL(raw) {
		return ""
	}
	u, _ := url.Parse(raw)
	if u.IsAbs() {
		return ""
	}
	parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
	if len(parts) < 2 || parts[0] != "sites" || !siteName(parts[1]) {
		return ""
	}
	return parts[1]
}

func (s *Server) siteBacklinks(r *http.Request, name string) ([]siteBacklink, error) {
	// Prefix/tag filters apply to note queries, not a site's backlinks.
	q := r.Clone(r.Context())
	u := *r.URL
	u.RawQuery = ""
	q.URL = &u
	notes, err := s.liveSiteNotes(q)
	if err != nil {
		return nil, err
	}
	out := []siteBacklink{}
	for _, n := range notes {
		fm := markdown.NewFrontmatter()
		fm.Set("links", n.Frontmatter["links"])
		for _, link := range markdown.TypedLinks(fm) {
			if siteTarget(link.URL) == name {
				s.auditRead(r, n.Path, true)
				out = append(out, siteBacklink{n.Path, n.Title, link.Type})
			}
		}
	}
	return out, nil
}

func (s *Server) siteNotes(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	root, ok := s.requireSite(w, r, r.PathValue("name"))
	if !ok {
		return
	}
	root.Close()
	notes, err := s.liveSiteNotes(r)
	if err != nil {
		writeErr(w, 500, "cannot read notes")
		return
	}
	for _, n := range notes {
		s.auditRead(r, n.Path, true)
	}
	writeJSON(w, 200, map[string]any{"notes": notes})
}

func (s *Server) siteBacklinksAPI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	name := r.PathValue("name")
	root, ok := s.requireSite(w, r, name)
	if !ok {
		return
	}
	root.Close()
	links, err := s.siteBacklinks(r, name)
	if err != nil {
		writeErr(w, 500, "cannot read backlinks")
		return
	}
	writeJSON(w, 200, map[string]any{"backlinks": links})
}
