package api

import (
	"strings"
	"testing"
)

func TestEditingEncryptedNoteStaysSealedAndLockedWritesAreRefused(t *testing.T) {
	t.Parallel()
	s, h := testServer(t)
	if err := s.Secrets.Initialize("test-only-passphrase"); err != nil {
		t.Fatal(err)
	}
	do(t, h, "POST", "/api/notes", map[string]any{"path": "sealed-edit.md", "body": "initial"})
	if w := do(t, h, "POST", "/api/notes/sealed-edit.md/encrypt", nil); w.Code != 200 {
		t.Fatal(w.Body)
	}
	if w := do(t, h, "PUT", "/api/notes/sealed-edit.md", map[string]any{"body": "edited confidential marker", "frontmatter": map[string]any{}}); w.Code != 200 {
		t.Fatal(w.Body)
	}
	var got map[string]any
	decode(t, do(t, h, "GET", "/api/notes/sealed-edit.md", nil), &got)
	if got["encrypted"] != true || got["private"] != true || got["body"] != "edited confidential marker" {
		t.Fatal(got)
	}
	note, err := s.Vault.Read("sealed-edit.md")
	if err != nil {
		t.Fatal(err)
	}
	if !note.Encrypted || strings.Contains(note.Raw, "edited confidential marker") {
		t.Fatal("plaintext saved to disk")
	}
	s.Secrets.Lock()
	if w := do(t, h, "PUT", "/api/notes/sealed-edit.md", map[string]any{"body": "overwritten"}); w.Code != 423 {
		t.Fatalf("locked write %d: %s", w.Code, w.Body)
	}
	after, err := s.Vault.Read("sealed-edit.md")
	if err != nil || note.Hash != after.Hash {
		t.Fatal("locked write changed encrypted data", err)
	}
}
