package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"
)

// Every route must be classified, and adding one must FAIL until it is.
//
// This is the check that would have prevented the whole class of holes found
// over the last day. Sync, /read, the vault export, push, attach and plugin
// install were all written before the access model existed, kept working
// exactly as they always had, and each was discovered one at a time by somebody
// going and looking. Nothing in the build knew a route existed, let alone
// whether anyone had thought about who may call it.
//
// So the route table is read from the source and cross-checked against a
// declaration below. A new mux.HandleFunc with no entry here fails this test,
// which turns "did you remember to check authorization?" from a habit into a
// build error. It cannot verify that a handler's check is CORRECT — only a test
// of behaviour does that, and those live beside each feature — but it can
// guarantee that nobody classified it by forgetting.

// access is what a route is allowed to be.
type access int

const (
	// public: deliberately reachable by anyone, including anonymous callers on
	// a multi-user instance. Every entry needs a reason.
	public access = iota
	// authed: requires a principal (or a token that stands in for one).
	authed
	// scoped: returns note content and must filter by space and reader list.
	scoped
	// admin: administers the instance.
	admin
)

var routeAccess = map[string]access{
	"GET /sites/{name}":               scoped,
	"GET /sites/{name}/{asset...}":    scoped,
	"GET /api/sites/{name}/notes":     scoped,
	"GET /api/sites/{name}/backlinks": scoped,
	// --- public, on purpose ---
	"GET /api/admin/reads":           admin,  // who opened which restricted document
	"GET /api/admin/reads/anomalies": admin,  // bursts in that trail
	"GET /api/health":                public, // liveness; reveals counts, not content
	"GET /api/me":                    public, // the console asks this BEFORE signing in
	// Reports only what the caller already is — its own peer address, the
	// name it already sent, and which identity mechanisms are configured. It
	// deliberately returns no note content and no secret. Open because the
	// failure mode of identity configuration is silence, and the operator
	// debugging it has to be able to read this from the client that is
	// failing, which by definition is not being identified.
	"GET /api/identity":     public,
	"POST /api/auth/login":  public, // the sign-in route itself
	"POST /api/auth/logout": public,
	"POST /api/users":       public, // ONLY when no account exists; admin-gated after
	"GET /metrics":          public, // route classes and counts, never content
	// The published site. Public BY DESIGN and the only routes here that serve
	// note content to nobody in particular — which is why they exist only when
	// the operator turns publishing on, and serve only notes whose author
	// wrote publish: true. See publish.go.
	"GET /published":               public,
	"GET /published/{path...}":     public,
	"GET /api/published":           public,
	"GET /plugins/{name}/{rel...}": public, // static plugin assets, no note content

	// --- content: space + reader list ---
	// Memory banks: a bank is the folder banks/<bank>/, read and written
	// under that path's space and reader list. See banks.go.
	"GET /api/banks":                                             scoped, // only banks the caller can read
	"POST /api/banks":                                            scoped,
	"GET /api/banks/{bank}":                                      scoped,
	"PATCH /api/banks/{bank}":                                    scoped,
	"DELETE /api/banks/{bank}":                                   scoped,
	"POST /api/banks/{bank}/memories":                            scoped,
	"GET /api/banks/{bank}/memories":                             scoped,
	"GET /api/banks/{bank}/index":                                scoped,
	"GET /api/banks/{bank}/timeline":                             scoped,
	"GET /api/banks/{bank}/file-memory":                          scoped,
	"GET /api/banks/{bank}/duplicates":                           scoped,
	"POST /api/banks/{bank}/duplicates/merge":                    scoped,
	"GET /api/banks/{bank}/lookup":                               scoped,
	"GET /api/banks/{bank}/sessions":                             scoped,
	"POST /api/banks/{bank}/sessions/{session}/digest":           scoped,
	"GET /api/banks/{bank}/context":                              scoped, // session-start injection, read-only
	"POST /api/banks/{bank}/memories/recall":                     scoped, // a read that takes a body
	"GET /api/banks/{bank}/memories/{id}":                        scoped,
	"DELETE /api/banks/{bank}/memories/{id}":                     scoped,
	"GET /api/banks/{bank}/entities":                             scoped,
	"GET /api/banks/{bank}/entities/{id}":                        scoped,
	"GET /api/banks/{bank}/documents":                            scoped,
	"GET /api/banks/{bank}/documents/{id}":                       scoped,
	"DELETE /api/banks/{bank}/documents/{id}":                    scoped,
	"GET /api/banks/{bank}/chunks/{id}":                          scoped,
	"GET /api/banks/{bank}/stats":                                scoped,
	"POST /api/banks/{bank}/reflect":                             scoped,
	"GET /api/banks/{bank}/observations":                         scoped,
	"DELETE /api/banks/{bank}/observations":                      scoped,
	"GET /api/banks/{bank}/observations/{id}":                    scoped,
	"PATCH /api/banks/{bank}/observations/{id}":                  scoped,
	"DELETE /api/banks/{bank}/observations/{id}":                 scoped,
	"POST /api/banks/{bank}/consolidate":                         scoped,
	"GET /api/banks/{bank}/mental-models":                        scoped,
	"POST /api/banks/{bank}/mental-models":                       scoped,
	"GET /api/banks/{bank}/mental-models-tree":                   scoped,
	"GET /api/banks/{bank}/mental-models-export":                 scoped,
	"GET /api/banks/{bank}/mental-models/{id}":                   scoped,
	"PATCH /api/banks/{bank}/mental-models/{id}":                 scoped,
	"DELETE /api/banks/{bank}/mental-models/{id}":                scoped,
	"POST /api/banks/{bank}/mental-models/{id}/refresh":          scoped,
	"POST /api/banks/{bank}/mental-models/{id}/proposal/accept":  scoped,
	"POST /api/banks/{bank}/units/{id}/promote":                  admin, // a person clears untrusted content (bank_taint.go)
	"POST /api/banks/{bank}/mental-models/{id}/promote":          admin, // likewise for a model
	"POST /api/banks/{bank}/mental-models/{id}/proposal/reject":  scoped,
	"GET /api/banks/{bank}/mental-models/{id}/history":           scoped,
	"GET /api/banks/{bank}/mental-models/{id}/history/{version}": scoped,
	"GET /api/banks/{bank}/directives":                           scoped,
	"POST /api/banks/{bank}/directives":                          scoped,
	"PATCH /api/banks/{bank}/directives/{id}":                    scoped,
	"DELETE /api/banks/{bank}/directives/{id}":                   scoped,
	"GET /api/banks/{bank}/operations":                           scoped,
	"GET /api/banks/{bank}/operations/{id}":                      scoped,
	"DELETE /api/banks/{bank}/operations/{id}":                   scoped,
	"GET /api/banks/{bank}/webhooks":                             scoped,
	"POST /api/banks/{bank}/webhooks":                            scoped,
	"PATCH /api/banks/{bank}/webhooks/{id}":                      scoped,
	"DELETE /api/banks/{bank}/webhooks/{id}":                     scoped,
	"GET /api/banks/{bank}/webhooks/{id}/deliveries":             scoped,
	"GET /api/banks/{bank}/export":                               scoped,
	"POST /api/banks/{bank}/import":                              scoped,
	"GET /api/webhooks":                                          admin,
	"POST /api/webhooks":                                         admin,
	"PATCH /api/webhooks/{id}":                                   admin,
	"DELETE /api/webhooks/{id}":                                  admin,
	"GET /api/webhooks/{id}/deliveries":                          admin,
	"GET /api/bank-templates":                                    authed,
	"GET /api/bank-templates/{id}":                               authed,
	"GET /api/notes":                                             scoped,
	"GET /api/notes/random":                                      scoped,
	"GET /api/notes/{path...}":                                   scoped,
	"PUT /api/notes/{path...}":                                   scoped,
	"POST /api/notes/{path...}":                                  scoped,
	"DELETE /api/notes/{path...}":                                scoped,
	"POST /api/notes":                                            scoped,
	"GET /api/search":                                            scoped,
	"GET /api/retrieve":                                          scoped,
	"GET /api/context":                                           scoped,
	"GET /api/knowledge/graph":                                   scoped,
	"POST /api/knowledge/query":                                  scoped,
	"POST /api/knowledge/extract":                                scoped,
	"GET /api/knowledge/source":                                  scoped,
	"POST /api/documents/import":                                 scoped,
	"GET /api/documents":                                         scoped,
	"POST /api/documents/refresh":                                scoped,
	"GET /api/documents/original":                                scoped,
	"POST /api/ask":                                              scoped,
	"GET /api/graph":                                             scoped,
	"GET /api/tags":                                              scoped,
	"GET /api/tasks":                                             scoped,
	"GET /api/blocks":                                            scoped, // the lines inside notes
	"GET /api/bookmarks":                                         scoped, // resolves to notes the caller may read
	"GET /api/facts":                                             scoped,
	"GET /api/complete":                                          scoped,
	"GET /api/memory":                                            scoped,
	"GET /api/memory/context":                                    scoped,
	"GET /api/memory/cues":                                       scoped,
	"GET /api/memory/core":                                       scoped, // rules + topic pointers; the canonical dir only for admins
	"GET /api/memory/adherence":                                  scoped, // per-memory rates, filtered to readable memories
	"GET /api/memory/trace":                                      scoped, // per-memory trace card; 404 for memories the caller cannot read
	"GET /api/memory/trace/summary":                              admin,  // counts across every memory; checked in the handler
	"GET /api/memory/anchors":                                    admin,  // runs every stored probe; no fact text returned
	"GET /api/memory/refs":                                       admin,  // scans every note for dead references; paths only
	"GET /api/memory/anchors/history":                            admin,  // recorded probe verdicts and observed-value hashes; fact ids, no content
	"POST /api/memory/annotate":                                  admin,  // rewrites trailers of stored facts; local, non-remote callers only
	"POST /api/memory/procedure":                                 authed, // a write like remember; local, non-remote callers only (the handler refuses the rest)
	"GET /api/memory/check":                                      scoped, // checks and proposals, filtered to readable memories
	"GET /api/memory/rules":                                      admin,  // compiled checks with their evidence; checked in the handler
	"GET /api/memory/impact":                                     admin,  // reads agent transcripts on this host; checked in the handler
	"GET /api/memory/replay":                                     admin,  // corpus stats
	"GET /api/memory/agents/reliability":                         admin,  // per-agent correction counts and reliability
	"POST /api/memory/replay":                                    admin,  // replays a proposed change; answers quote past requests
	"POST /api/memory/replay/seed":                               admin,  // loads seed situations
	"GET /api/memory/export":                                     scoped, // every fact the caller may read
	"POST /api/memory/import":                                    authed, // each fact goes through the write path, which checks the note's write access
	"GET /api/memory/receipts":                                   scoped, // receipts are listed only for entries the caller may read
	"POST /api/memory/image":                                     authed, // a write; requires write access to the topic note
	"GET /api/memory/image/{sha}":                                scoped, // served only when a visible, non-private entry references it
	"GET /api/memory/image":                                      scoped, // similar_to: only pictures the caller can see are compared or returned
	"POST /api/memory/image/similar":                             scoped, // read-only probe over the same visible set; stores nothing
	"GET /api/memory/changes":                                    scoped, // fact text, so the same filter as recall
	"GET /api/memory/stream":                                     authed, // SSE of the changes feed; text per event passes canRead at emit time
	"GET /api/memory/profile":                                    scoped, // synthesized from facts the caller may read
	"GET /api/memory/prefix":                                     scoped, // durable facts the caller may read, as a cache-stable log
	"GET /api/memory/facets":                                     scoped, // scope names are drawn from facts
	"GET /api/memory/graph":                                      scoped, // entities and the facts behind them
	"POST /api/memory/search":                                    scoped, // recall, ranked by a supplied vector
	// Counts and configuration names, no note text — but it does describe the
	// deployment, so it is gated with the rest rather than public.
	"GET /api/doctor": scoped,
	// Token counts, costs and agent names — describes the deployment and who
	// used it, so it is gated with the rest rather than public.
	"GET /api/usage":        scoped,
	"GET /api/usage/agents": scoped,
	// Fact text on both sides of the disagreement, so the same filter as recall.
	"GET /api/memory/challenges": scoped,
	// Both sides of each dispute are fact text, so the same filter as recall.
	"GET /api/memory/disputes": scoped,
	// Both sides of each past supersession are fact text, so the same filter as recall.
	"GET /api/memory/supersessions": scoped,
	"GET /api/briefing":             scoped,
	"GET /api/inbox":                scoped, // owner only once accounts exist (ownerView)
	// Counts per origin, filtered per caller. It says how much of the corpus
	// came from where — never which notes, so it cannot be used to enumerate
	// content the caller could not already list.
	"GET /api/trust": scoped,
	// The review queue: note paths and titles, so the same filter as any
	// listing. Bodies are never included.
	"GET /api/stale":               scoped,
	"GET /api/file/{path...}":      scoped,
	"GET /read":                    scoped,
	"GET /notes/{path...}":         scoped, // the HTML export, served without /api
	"POST /api/query":              scoped, // a query block lists notes
	"POST /api/template/render":    scoped, // a template pulls in a note body
	"GET /read/{path...}":          scoped,
	"GET /api/sync/manifest":       scoped,
	"POST /api/sync/pull":          scoped,
	"POST /api/sync/push":          scoped,
	"GET /api/export/vault":        scoped,
	"GET /api/aliases":             scoped,
	"GET /api/daily":               scoped,
	"GET /api/daily/dates":         scoped,
	"GET /api/canvas":              scoped,
	"GET /api/canvas/{path...}":    scoped,
	"PUT /api/canvas/{path...}":    scoped,
	"DELETE /api/canvas/{path...}": scoped,
	"GET /api/trash":               scoped,
	"GET /api/templates":           scoped,

	// --- writes and actions that need an account ---
	"POST /api/memory": authed,
	// Cues steer which memories reach agents, so adding one is a write like
	// remember; cueTargetItem refuses targets the caller cannot read.
	"POST /api/memory/cues":           authed,
	"POST /api/memory/outcome":        authed, // the hook's report of what an agent did; no note content returned
	"POST /api/memory/check":          authed, // write access to the memory is checked in the handler
	"DELETE /api/memory/check":        authed,
	"POST /api/memory/check/accept":   authed,
	"POST /api/memory/check/propose":  admin, // spends decision-model calls
	"POST /api/memory/rules/compile":  admin, // calls the local model
	"POST /api/memory/rules/backtest": admin, // reads agent transcripts on this host and spends labelling calls
	"POST /api/memory/rules/enable":   admin, // changes what agents are asked or stopped from doing
	"POST /api/memory/rules/disable":  admin,
	"POST /api/memory/rules/label":    admin,
	// Vouching for a pulled note rewrites its frontmatter, so it takes the
	// note's own write check inside the handler as well.
	"POST /api/stale/verify": authed,
	"POST /api/trust/vouch":  authed,
	// The joined audit trail: read paths, agent memory, and -- when the
	// vault is unlocked -- secret names and brokered URLs. Strictly more
	// revealing than any one of its three sources, so it is never public.
	"GET /api/timeline": authed,
	// An agent asking for a credential it has no grant for. It issues nothing
	// — a pending request confers no access — so it cannot be admin-gated, or
	// no agent could ever ask.
	"POST /api/secrets/requests": authed,
	// The asker collecting its own answer. This is the one read that can
	// return a live grant token, and the handler checks the grantee: a caller
	// gets its OWN request or a 404, never somebody else's.
	"GET /api/secrets/requests/{id}": authed,
	"POST /api/bookmarks":            authed,
	"DELETE /api/bookmarks":          authed,
	"POST /api/memory/batch":         authed,
	// Settling a challenge supersedes a fact either way, so it is a write.
	"POST /api/memory/challenge": authed,
	// Settling a dispute writes a human-authority entry and supersedes the
	// facts it contests. The handler refuses agent callers outright.
	"POST /api/memory/disputes/resolve": authed,
	// Restoring un-supersedes a fact: a write, refused to agent callers.
	"POST /api/memory/supersessions/restore": authed,
	"POST /api/memory/feedback":              authed,
	"POST /api/memory/consolidate":           authed,
	// Prune is a dry run unless asked to apply, and an apply is a retraction
	// through the forget path, so it is a user write like consolidate.
	"POST /api/memory/prune":        authed,
	"PATCH /api/memory/entry":       authed,
	"DELETE /api/memory/entry":      authed,
	"POST /api/memory/forget":       authed, // a write; cascade reads are filtered by the caller's own rights
	"POST /api/facts":               authed,
	"POST /api/capture":             authed,
	"POST /api/attach":              authed,
	"POST /api/audio":               authed,
	"POST /api/actions":             authed,
	"POST /api/templates":           authed,
	"POST /api/templates/apply":     authed,
	"POST /api/canvas":              authed,
	"POST /api/import/vault":        authed, // writes notes from an uploaded archive
	"POST /api/trash/{tid}/restore": authed,
	"DELETE /api/trash/{tid}":       authed,
	"POST /api/tags/rename":         authed,
	"GET /api/web/search":           authed,
	"POST /api/embed":               authed, // vectors from the local model; no note content
	"POST /api/web/fetch":           authed,
	"GET /api/keys":                 authed,
	"POST /api/keys":                authed,
	"DELETE /api/keys/{id}":         authed,
	"POST /api/auth/password":       authed,
	"GET /api/spaces":               authed, // filtered to what the caller may read
	"GET /api/plugins":              authed,
	"GET /api/sync/status":          authed,
	"POST /api/sync/now":            admin, // a whole-vault transfer to the peer
	// Folder sync: hands the whole vault to a folder, lists directories on
	// this machine, restores notes.
	"GET /api/sync/folder":          admin,
	"POST /api/sync/folder":         admin,
	"DELETE /api/sync/folder":       admin,
	"POST /api/sync/folder/now":     admin,
	"PUT /api/sync/folder/options":  admin,
	"GET /api/sync/folder/probe":    admin,
	"GET /api/sync/folder/browse":   admin,
	"GET /api/sync/folder/deleted":  admin,
	"POST /api/sync/folder/restore": admin,
	"GET /api/crdt/doc/{path...}":   scoped,
	"POST /api/crdt/merge":          scoped,
	"GET /api/vault/status":         authed, // lock state only, never a name or value

	// --- instance administration ---
	"POST /api/vault/init":                    admin,
	"POST /api/vault/unlock":                  admin,
	"POST /api/vault/lock":                    admin,
	"POST /api/vault/change-passphrase":       admin,
	"GET /api/secrets":                        admin,
	"POST /api/secrets":                       admin,
	"DELETE /api/secrets/{name}":              admin,
	"POST /api/secrets/{name}/grant":          admin,
	"POST /api/secrets/{name}/unlink":         admin,
	"GET /api/secrets/providers":              admin,
	"POST /api/secrets/providers":             admin,
	"DELETE /api/secrets/providers/{name}":    admin,
	"POST /api/secrets/providers/{name}/test": admin,
	"POST /api/secrets/link":                  admin,
	// History and rollback read and write the vault, so they sit exactly where
	// the values do. The listing carries no values, but it does carry what an
	// attacker would most like to know about them — which are unused, which
	// expire when — so it is gated the same.
	"GET /api/secrets/details": admin,
	// The findings carry no values, but "there is an AWS key on line 40 of
	// ops.md" is still the sentence an attacker would most like to read.
	"GET /api/secrets/scan":                   admin,
	"GET /api/secrets/versions":               admin,
	"POST /api/secrets/restore":               admin,
	"POST /api/secrets/broker":                authed, // the grant token IS the capability
	"GET /api/secrets/requests":               admin,  // the human's approval queue
	"POST /api/secrets/requests/{id}/approve": admin,  // mints a grant
	"POST /api/secrets/requests/{id}/deny":    admin,
	"GET /api/grants":                         admin,
	"DELETE /api/grants":                      admin,
	"DELETE /api/grants/{token}":              admin,
	"GET /api/audit":                          admin,
	"POST /api/reindex":                       admin,
	// The code graph. Admin-only: a repository's symbol table has no owner and
	// no space, and indexing reads a directory the server names. See
	// code_routes.go.
	"POST /api/code/index":                       admin,
	"GET /api/code/symbol":                       admin,
	"GET /api/code/callers":                      admin,
	"GET /api/code/outline":                      admin,
	"POST /api/dream":                            admin,
	"GET /api/dream":                             admin,
	"GET /api/settings":                          admin,
	"PUT /api/settings":                          admin,
	"GET /api/users":                             admin,
	"PUT /api/users/{id}":                        admin,
	"DELETE /api/users/{id}":                     admin,
	"GET /api/identities":                        admin,
	"POST /api/identities":                       admin,
	"DELETE /api/identities/{source}/{external}": admin,
	"POST /api/spaces":                           admin,
	"DELETE /api/spaces/{id}":                    admin,
	"GET /api/spaces/{id}/members":               admin,
	"POST /api/spaces/{id}/members":              admin,
	"DELETE /api/spaces/{id}/members/{user}":     admin,
	"GET /api/connectors":                        admin,
	"GET /api/connectors/kinds":                  admin,
	"POST /api/connectors":                       admin,
	"PUT /api/connectors/{id}":                   admin,
	"DELETE /api/connectors/{id}":                admin,
	"POST /api/connectors/{id}/run":              admin,
	"GET /api/sources":                           admin,
	"POST /api/sources/{id}/search":              admin,
	"POST /api/sources/{id}/read":                admin,
	"POST /api/sources/{id}/act":                 admin, // queues; an admin approves
	"GET /api/sources/actions/{id}":              admin,
	"GET /api/source-actions":                    admin,
	"POST /api/source-actions/{id}/approve":      admin, // executes the stored action
	"POST /api/source-actions/{id}/deny":         admin,
	"GET /api/source-audit":                      admin,
	"POST /api/plugins/scaffold":                 admin,
	"POST /api/plugins/{name}/enable":            admin,
	// Intentions (prospect.go): a person's own reminders, read back through the
	// same readable-note filter as recall; the ack is a write to the note.
	"GET /api/memory/intentions":     scoped,
	"POST /api/memory/intention/ack": authed,
}

var handleFuncRE = regexp.MustCompile(`mux\.HandleFunc\("([^"]+)"`)

// registeredRoutes reads every route this package registers.
func registeredRoutes(t *testing.T) []string {
	t.Helper()
	var out []string
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		body, err := os.ReadFile(filepath.Join(".", e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range handleFuncRE.FindAllStringSubmatch(string(body), -1) {
			out = append(out, m[1])
		}
	}
	sort.Strings(out)
	return out
}

func TestEveryRouteIsClassified(t *testing.T) {
	t.Parallel()
	routes := registeredRoutes(t)
	if len(routes) < 50 {
		t.Fatalf("found only %d routes — did the registration form change?", len(routes))
	}
	seen := map[string]bool{}
	for _, r := range routes {
		seen[r] = true
		if _, ok := routeAccess[r]; !ok {
			t.Errorf("route %q has no access class.\n"+
				"Every route that returns or accepts content has to say who may call it. "+
				"Add it to routeAccess in this file — and if it is `public`, say why in a "+
				"comment, because that is the list an attacker reads first.", r)
		}
	}
	for r := range routeAccess {
		if !seen[r] {
			t.Errorf("routeAccess lists %q, which is no longer registered — stale entries "+
				"make this table lie about what is reachable", r)
		}
	}
}

// The public list is the one worth reading twice: everything on it is reachable
// by anyone who can open the port on a multi-user instance.
func TestThePublicSurfaceIsSmallAndDeliberate(t *testing.T) {
	t.Parallel()
	var pub []string
	for r, a := range routeAccess {
		if a == public {
			pub = append(pub, r)
		}
	}
	sort.Strings(pub)
	// Raised from 8 to 11 for the published site, deliberately: three routes
	// that serve note content to nobody in particular. What makes that
	// defensible is that they do not exist unless an operator turns publishing
	// on, and that they serve only notes whose author wrote publish: true —
	// both of which are tested in publish_test.go rather than asserted here.
	if len(pub) > 11 {
		t.Errorf("the anonymous surface has grown to %d routes: %v\n"+
			"Each one is reachable without an account; if that is intended, raise this "+
			"bound deliberately.", len(pub), pub)
	}
	for _, r := range pub {
		if strings.Contains(r, "/notes") || strings.Contains(r, "/search") ||
			strings.Contains(r, "/sync") || strings.Contains(r, "/read") ||
			strings.Contains(r, "/export") {
			t.Errorf("%q is classified public but looks like a content route", r)
		}
	}
}

// Every non-public route must actually REFUSE an anonymous caller.
//
// The table above records a decision; it cannot tell whether the code honours
// it. That gap is not hypothetical — it hid three holes in the trash surface
// for as long as the table existed. GET /api/trash was labelled `scoped` while
// its handler took the request as `_`, which is the bug in one character: a
// handler that never looks at who is asking cannot be filtering. It answered
// anyone with every deleted note's path and title, and restore and purge let
// anyone move a note back into a space they cannot write or destroy its last
// copy.
//
// So this drives the real mux. Accounts exist, nobody is signed in, and a
// success is a failure. It does not check that the FILTERING is right — that
// needs a second principal and lives beside each feature — but no route can
// ever again be reachable by an anonymous caller merely because someone wrote
// a label next to it.
func TestNonPublicRoutesRefuseAnonymousCallers(t *testing.T) {
	t.Parallel()
	s, h := testServer(t)
	adminKey := makeUser(t, s, h, "", "alice", "admin") // accounts exist ⇒ multi-user rules apply

	// The probe targets have to EXIST, or a route 404s on the way to the
	// branch worth testing and reports itself guarded. Removing the write
	// check from POST /api/facts did not fail this test until these were here.
	for _, p := range []string{"probe/note.md", "memory/probe.md", "templates/probe.md"} {
		if w := asKey(t, h, adminKey, "POST", "/api/notes", map[string]any{
			"path": p, "body": "# Probe\n\nbody"}); w.Code != http.StatusCreated {
			t.Fatalf("seeding %s = %d %s", p, w.Code, w.Body)
		}
	}

	for route, class := range routeAccess {
		if class == public {
			continue
		}
		method, pattern, ok := strings.Cut(route, " ")
		if !ok {
			t.Fatalf("route %q is not \"METHOD /path\"", route)
		}
		// A `scoped` READ may answer an anonymous caller — with nothing in it.
		// Notes and retrieval stay reachable on a trusted network by design;
		// what must not happen is content coming back, and that is checked by
		// the content sweeps in multiuser_test.go with a real second principal.
		// A scoped WRITE is a different matter: there is no such thing as an
		// anonymous write once accounts exist.
		if class == scoped && !writesContent(method, route) {
			continue
		}
		t.Run(route, func(t *testing.T) {
			code := statusAnonymously(t, h, method, fillWildcards(pattern), bodyFor(route))
			if code >= 200 && code < 300 {
				t.Errorf("%s answered an anonymous caller with %d.\n"+
					"It is classified %s, so it must refuse one. A label is not a check: "+
					"look at whether the handler ever reads the request's principal.",
					route, code, className(class))
			}
		})
	}
}

// writesContent reports whether a route changes the vault. POST is not a
// reliable signal on its own: /api/ask and /api/query are reads that take a
// body, so they are named here rather than guessed at.
func writesContent(method, route string) bool {
	switch route {
	case "POST /api/ask", "POST /api/query", "POST /api/banks/{bank}/memories/recall", "POST /api/banks/{bank}/reflect":
		return false
	}
	return method == "PUT" || method == "POST" || method == "DELETE" || method == "PATCH"
}

func className(a access) string {
	switch a {
	case authed:
		return "authed"
	case scoped:
		return "scoped"
	case admin:
		return "admin"
	}
	return "public"
}

// fillWildcards turns a mux pattern into a concrete path. The values only have
// to be well-formed: a refused request never reaches the thing they name.
func fillWildcards(pattern string) string {
	r := strings.NewReplacer(
		"{path...}", "probe/note.md",
		"{rel...}", "probe.js",
		"{name}", "probe",
		"{bank}", "probe",
		"{id}", "probe",
		"{tid}", "probe",
		"{version}", "1",
		"{key}", "probe",
		"{token}", "probe",
	)
	return r.Replace(pattern)
}

// statusAnonymously performs one request with no credentials, failing the test
// if the handler never returns — a route that hangs an anonymous caller is its
// own kind of unguarded.
// bodyFor supplies a request body good enough to get PAST validation.
//
// An empty {} is not a probe, it is a typo check: POST /api/facts and
// POST /api/memory/consolidate both answered 400 "field required" to an
// anonymous caller and so looked guarded, while the branch behind that
// validation wrote to any note in the vault. A probe that never reaches the
// dangerous branch tests nothing, and — worse — reports that it did.
func bodyFor(route string) string {
	switch route {
	case "POST /api/facts":
		return `{"note":"probe/note.md","key":"k","value":"v"}`
	case "POST /api/memory/consolidate":
		return `{"path":"memory/probe.md"}`
	case "POST /api/templates/apply":
		return `{"template":"templates/probe.md","title":"probe"}`
	case "POST /api/capture":
		return `{"text":"probe","title":"probe"}`
	case "POST /api/query":
		return `{"block":"tag: probe"}`
	case "POST /api/ask":
		return `{"q":"probe"}`
	case "POST /api/banks":
		return `{"bank_id":"probe"}`
	case "POST /api/banks/{bank}/memories":
		return `{"items":[{"content":"probe content for a bank"}]}`
	case "POST /api/vault/change-passphrase":
		return `{"old":"probe-old","new":"probe-new"}`
	}
	return "{}"
}

func statusAnonymously(t *testing.T, h http.Handler, method, path, body string) int {
	t.Helper()
	done := make(chan int, 1)
	go func() {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		done <- w.Code
	}()
	select {
	case code := <-done:
		return code
	case <-time.After(10 * time.Second):
		t.Fatalf("%s %s never answered an anonymous caller", method, path)
		return 0
	}
}
