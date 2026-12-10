// Package api serves the HTTP surface: the JSON API plus the web console.
//
// Port of server/app.py and server/routers/*. The console in web/ is unchanged
// JavaScript, so this has to match the routes and payload shapes it already
// calls — the existing Playwright suite is the acceptance gate and it does not
// know which implementation is answering.
package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/JeremiahM37/grimoire/go/internal/codegraph"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/JeremiahM37/grimoire/go/internal/adherence"
	"github.com/JeremiahM37/grimoire/go/internal/build"
	"github.com/JeremiahM37/grimoire/go/internal/cues"
	"github.com/JeremiahM37/grimoire/go/internal/rulecheck"
	"github.com/JeremiahM37/grimoire/go/internal/utilization"

	"github.com/JeremiahM37/grimoire/go/internal/ai"
	"github.com/JeremiahM37/grimoire/go/internal/auth"
	"github.com/JeremiahM37/grimoire/go/internal/bank"
	"github.com/JeremiahM37/grimoire/go/internal/cloudsync"
	"github.com/JeremiahM37/grimoire/go/internal/connectors"
	"github.com/JeremiahM37/grimoire/go/internal/crdtstore"
	"github.com/JeremiahM37/grimoire/go/internal/documents"
	"github.com/JeremiahM37/grimoire/go/internal/dream"
	"github.com/JeremiahM37/grimoire/go/internal/history"
	"github.com/JeremiahM37/grimoire/go/internal/identity"
	"github.com/JeremiahM37/grimoire/go/internal/index"
	"github.com/JeremiahM37/grimoire/go/internal/knowledge"
	"github.com/JeremiahM37/grimoire/go/internal/markdown"
	"github.com/JeremiahM37/grimoire/go/internal/readlog"
	"github.com/JeremiahM37/grimoire/go/internal/secrets"
	"github.com/JeremiahM37/grimoire/go/internal/settings"
	gsync "github.com/JeremiahM37/grimoire/go/internal/sync"
	"github.com/JeremiahM37/grimoire/go/internal/vault"
	"github.com/JeremiahM37/grimoire/go/internal/websearch"
)

// Server holds everything the handlers need.
type Server struct {
	Index     *index.Index
	Vault     *vault.Vault
	Settings  *settings.Store
	History   *history.Store
	Secrets   *secrets.Vault
	Broker    *secrets.Broker
	CRDT      *crdtstore.Store
	AI        *ai.Client
	Auth      *auth.Store
	Knowledge *knowledge.Store
	Documents *documents.Store
	// Banks is the memory-bank engine; built in Routes when nil.
	Banks *bank.Engine
	// Code is the code-graph store; built in Routes over the index when nil.
	Code *codegraph.Store
	// CodeRoots are directories, besides the vault, that the code graph may
	// index. Set from GRIMOIRE_CODE_ROOTS; see code_routes.go.
	CodeRoots []string
	// Identity resolves callers that are not on this machine. Nil or empty
	// means no resolution, which is the default and preserves the historical
	// behaviour exactly.
	Identity     *identity.Resolver
	Reads        *readlog.Log
	Connectors   *connectors.Store
	Runner       *connectors.Runner
	Web          *websearch.Client
	Sync         *gsync.Client
	Cloud        *cloudsync.Engine
	SyncPeer     string
	SyncToken    string
	SyncInterval int
	WebDir       string
	AuthToken    string
	// AdminToken gates the administrative surface separately from reading, so
	// a deployment can leave notes and retrieval open while closing the levers.
	AdminToken   string
	FrameOptions string
	PluginDir    string
	DailyDir     string
	InboxDir     string

	// snapshot of the space table for the indexer; see SpaceOf.
	gateLocal    gateLocalState
	spaceMu      sync.Mutex
	spaceAt      time.Time
	spaceEnabled bool
	spaceList    []auth.Space

	// dreams: one at a time, and the last report for GET /api/dream.
	dreamMu sync.Mutex
	// titles caches note names for explicit search (search_rerank.go).
	titles    titleCache
	dreamLast *dream.Report

	// the store's learned change rates; see memory_fresh.go.
	fresh freshCache
	// anchors caches the probe verdicts recall uses (memory_anchors.go).
	anchors anchorCache

	cueOnce  sync.Once
	cueStore *cues.Store
	recent   recentQueries

	adhOnce sync.Once
	// Estimator turns the holdout's decision records into a causal effect
	// (docs/MEMORY_TRACE.md); nil means none is installed.
	Estimator utilization.Estimator
	holdRand  func() float64 // test hook: replaces the holdout's random draw
	holdMu    sync.Mutex
	holdProt  map[string]bool
	holdAt    time.Time
	adhStore  *adherence.Store
	// denyOnce remembers which compiled checks already denied, per session
	// (memory_denyonce.go). Its zero value is ready to use.
	denyOnce denyLedger
	fpDF     fpCache

	replay replayState

	// Open memory streams, and the signal that ends them; see memory_stream.go.
	streamState
	// Synthesized profiles, keyed by the memory cursor; see memory_profile.go.
	profileMemo
}

// Routes builds the mux. Specific paths are registered before the catch-all
// note routes: Go's ServeMux prefers the longest pattern, but keeping the
// ordering explicit documents the same hazard the Python side has, where a
// greedy /notes/{path} would otherwise swallow /notes/random.
func (s *Server) Routes() http.Handler {
	if s.Cloud != nil && s.Cloud.Filter == nil {
		s.Cloud.Filter = s.tombstoneFilter
	}
	if s.Knowledge == nil && s.Index != nil && s.Vault != nil {
		s.Knowledge = knowledge.New(s.Index, s.Vault)
	}
	if s.Documents == nil && s.Index != nil && s.Vault != nil {
		s.Documents = documents.New(s.Vault, s.Index)
	}
	if s.Banks == nil && s.Index != nil && s.Vault != nil {
		var hist bank.Snapshotter
		if s.History != nil {
			hist = s.History
		}
		s.Banks = bank.New(s.Index, s.Vault, s.AI, hist)
	}
	if s.Banks != nil && s.Banks.Reranker == nil && s.Vault != nil {
		s.Banks.Reranker = newSettingsReranker(s, filepath.Join(s.Vault.Root, ".grimoire"))
	}
	if s.Banks != nil && s.Banks.AllowPrivateWebhooks == nil {
		s.Banks.AllowPrivateWebhooks = func() bool {
			if s.Settings == nil {
				return false
			}
			switch strings.ToLower(strings.TrimSpace(s.Settings.Get("webhook_allow_private"))) {
			case "1", "true", "yes", "on":
				return true
			}
			return false
		}
	}
	// The index keeps the bank caches in step with banks/ on every write,
	// watcher event and rebuild.
	if s.Banks != nil && s.Index != nil {
		s.Index.Banks = s.Banks
	}
	// Attach the provenance gate here rather than at every construction site.
	// It is a security control, so the safe state is on-by-default: a caller
	// that forgets to wire it would silently get the weaker broker, and the
	// difference is invisible until an injection uses it. An explicitly-set
	// checker is left alone so a test or an embedder can still override.
	if s.Broker != nil && s.Broker.Provenance == nil && s.Index != nil && s.Index.DB != nil &&
		!strings.EqualFold(os.Getenv("GRIMOIRE_PROVENANCE_GATE"), "off") {
		s.Broker.Provenance = notesProvenance{db: s.Index.DB}
	}
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/health", s.health)
	mux.HandleFunc("GET /api/admin/reads", s.readAudit)
	mux.HandleFunc("GET /api/admin/reads/anomalies", s.readAnomalies)
	s.authRoutes(mux)
	s.connectorRoutes(mux)
	s.codeRoutes(mux)
	s.sourceRoutes(mux)
	s.webRoutes(mux)
	s.metricsRoutes(mux)
	s.bankRoutes(mux)
	mux.HandleFunc("POST /api/reindex", s.adminOnly(s.reindex))
	// Dreaming: a sweep over agent memory. Admin-only because the report is
	// a map of where the vault's credentials and weak points are.
	mux.HandleFunc("POST /api/dream", s.adminOnly(s.dreamNow))
	mux.HandleFunc("GET /api/dream", s.adminOnly(s.dreamReport))
	mux.HandleFunc("GET /api/aliases", s.aliases)
	mux.HandleFunc("GET /api/notes", s.listNotes)
	mux.HandleFunc("GET /sites/{name}", s.serveSite)
	mux.HandleFunc("GET /sites/{name}/{asset...}", s.serveSite)
	mux.HandleFunc("GET /api/sites/{name}/notes", s.siteNotes)
	mux.HandleFunc("GET /api/sites/{name}/backlinks", s.siteBacklinksAPI)
	mux.HandleFunc("POST /api/notes", s.createNote)
	mux.HandleFunc("GET /api/notes/random", s.randomNote)
	mux.HandleFunc("GET /api/notes/{path...}", s.noteGet)
	mux.HandleFunc("POST /api/notes/{path...}", s.notePost)
	mux.HandleFunc("PUT /api/notes/{path...}", s.updateNote)
	mux.HandleFunc("DELETE /api/notes/{path...}", s.deleteNote)
	mux.HandleFunc("GET /api/search", s.search)
	mux.HandleFunc("GET /api/retrieve", s.retrieve)
	mux.HandleFunc("GET /api/context", s.contextEndpoint)
	mux.HandleFunc("GET /api/knowledge/graph", s.knowledgeGraph)
	mux.HandleFunc("POST /api/knowledge/query", s.knowledgeQuery)
	mux.HandleFunc("POST /api/knowledge/extract", s.userOnly(s.knowledgeExtract))
	mux.HandleFunc("GET /api/knowledge/source", s.knowledgeSource)
	mux.HandleFunc("POST /api/documents/import", s.userOnly(s.importDocument))
	mux.HandleFunc("GET /api/documents", s.listDocuments)
	mux.HandleFunc("POST /api/documents/refresh", s.userOnly(s.refreshDocument))
	mux.HandleFunc("GET /api/documents/original", s.serveDocumentOriginal)
	mux.HandleFunc("GET /api/tags", s.tags)
	mux.HandleFunc("GET /api/templates", s.listTemplates)
	mux.HandleFunc("POST /api/templates/apply", s.applyTemplate)
	mux.HandleFunc("GET /api/settings", s.adminOnly(s.getSettings))
	mux.HandleFunc("PUT /api/settings", s.adminOnly(s.putSettings))
	mux.HandleFunc("GET /api/daily", s.daily)
	mux.HandleFunc("GET /api/daily/dates", s.dailyDates)
	mux.HandleFunc("POST /api/capture", s.userOnly(s.capture))
	mux.HandleFunc("GET /api/facts", s.facts)
	mux.HandleFunc("POST /api/tags/rename", s.userOnly(s.renameTag))
	mux.HandleFunc("GET /api/graph", s.graph)
	mux.HandleFunc("GET /api/tasks", s.tasks)
	mux.HandleFunc("GET /api/blocks", s.blocks)
	mux.HandleFunc("GET /api/bookmarks", s.listBookmarks)
	mux.HandleFunc("POST /api/bookmarks", s.addBookmark)
	mux.HandleFunc("DELETE /api/bookmarks", s.removeBookmark)
	mux.HandleFunc("GET /api/complete", s.complete)
	mux.HandleFunc("POST /api/memory", s.remember)
	mux.HandleFunc("GET /api/memory", s.recall)
	mux.HandleFunc("GET /api/memory/anchors", s.adminOnly(s.memoryAnchors))
	mux.HandleFunc("GET /api/memory/refs", s.adminOnly(s.memoryRefs))
	mux.HandleFunc("GET /api/memory/anchors/history", s.adminOnly(s.memoryAnchorHistory))
	mux.HandleFunc("POST /api/memory/annotate", s.adminOnly(s.memoryAnnotate))
	mux.HandleFunc("POST /api/memory/procedure", s.userOnly(s.writeProcedure))
	mux.HandleFunc("GET /api/memory/context", s.memoryContext)
	mux.HandleFunc("GET /api/memory/intentions", s.intentionList)
	mux.HandleFunc("POST /api/memory/intention/ack", s.intentionAck)
	mux.HandleFunc("GET /api/memory/cues", s.listCues)
	mux.HandleFunc("GET /api/memory/core", s.memoryCore)
	mux.HandleFunc("GET /api/memory/impact", s.memoryImpact)
	mux.HandleFunc("GET /api/memory/replay", s.adminOnly(s.replayInfo))
	mux.HandleFunc("POST /api/memory/replay", s.adminOnly(s.replayRun))
	mux.HandleFunc("POST /api/memory/replay/seed", s.adminOnly(s.replaySeed))
	mux.HandleFunc("POST /api/memory/cues", s.addCues)
	mux.HandleFunc("GET /api/memory/export", s.exportMemory)
	mux.HandleFunc("POST /api/memory/import", s.userOnly(s.importMemory))
	mux.HandleFunc("GET /api/memory/changes", s.memoryChanges)
	mux.HandleFunc("GET /api/memory/stream", s.userOnly(s.memoryStream))
	mux.HandleFunc("GET /api/memory/profile", s.memoryProfile)
	mux.HandleFunc("GET /api/memory/prefix", s.memoryPrefix)
	mux.HandleFunc("GET /api/memory/facets", s.memoryFacets)
	mux.HandleFunc("GET /api/memory/graph", s.memoryGraph)
	mux.HandleFunc("POST /api/memory/search", s.searchMemoryByVector)
	mux.HandleFunc("POST /api/embed", s.embedText)
	mux.HandleFunc("POST /api/memory/batch", s.userOnly(s.rememberBatch))
	mux.HandleFunc("POST /api/memory/feedback", s.feedback)
	mux.HandleFunc("POST /api/memory/prune", s.userOnly(s.pruneMemory))
	mux.HandleFunc("POST /api/memory/outcome", s.memoryOutcome)
	mux.HandleFunc("GET /api/memory/adherence", s.adherenceReport)
	mux.HandleFunc("GET /api/memory/trace", s.traceCard)
	mux.HandleFunc("GET /api/memory/agents/reliability", s.adminOnly(s.agentReliability))
	mux.HandleFunc("GET /api/memory/trace/summary", s.traceSummary)
	mux.HandleFunc("GET /api/memory/check", s.listChecks)
	mux.HandleFunc("POST /api/memory/check", s.setCheck)
	mux.HandleFunc("DELETE /api/memory/check", s.deleteCheck)
	mux.HandleFunc("POST /api/memory/check/propose", s.proposeChecks)
	mux.HandleFunc("POST /api/memory/check/accept", s.acceptCheck)
	mux.HandleFunc("GET /api/memory/rules", s.rulesList)
	mux.HandleFunc("POST /api/memory/rules/compile", s.rulesCompile)
	mux.HandleFunc("POST /api/memory/rules/backtest", s.rulesBacktest)
	mux.HandleFunc("POST /api/memory/rules/enable", s.rulesSet(func(enforce bool) string {
		if enforce {
			return rulecheck.UserEnforce
		}
		return rulecheck.UserEnable
	}))
	mux.HandleFunc("POST /api/memory/rules/disable", s.rulesSet(func(bool) string { return rulecheck.UserOff }))
	mux.HandleFunc("POST /api/memory/rules/label", s.rulesLabel)
	mux.HandleFunc("GET /api/doctor", s.doctor)
	mux.HandleFunc("GET /api/usage", s.modelUsage)
	mux.HandleFunc("GET /api/usage/agents", s.agentActivity)
	mux.HandleFunc("GET /api/memory/challenges", s.challenges)
	mux.HandleFunc("POST /api/memory/challenge", s.resolveChallenge)
	mux.HandleFunc("GET /api/memory/disputes", s.listDisputes)
	mux.HandleFunc("POST /api/memory/disputes/resolve", s.resolveDispute)
	mux.HandleFunc("GET /api/memory/supersessions", s.listSupersessions)
	mux.HandleFunc("POST /api/memory/supersessions/restore", s.restoreSupersession)
	mux.HandleFunc("PATCH /api/memory/entry", s.patchEntry)
	mux.HandleFunc("DELETE /api/memory/entry", s.forgetEntry)
	mux.HandleFunc("POST /api/memory/forget", s.forgetPost)
	mux.HandleFunc("POST /api/memory/image", s.postImage)
	mux.HandleFunc("GET /api/memory/image/{sha}", s.getImage)
	mux.HandleFunc("GET /api/memory/image", s.getSimilarImages)
	mux.HandleFunc("POST /api/memory/image/similar", s.postSimilarImage)
	mux.HandleFunc("GET /api/memory/receipts", s.listReceiptsHandler)
	mux.HandleFunc("GET /api/briefing", s.briefing)
	mux.HandleFunc("GET /api/inbox", s.inbox)
	mux.HandleFunc("GET /api/trust", s.trustOverview)
	mux.HandleFunc("GET /api/stale", s.staleNotes)
	mux.HandleFunc("POST /api/stale/verify", s.userOnly(s.verifyNote))
	mux.HandleFunc("POST /api/trust/vouch", s.userOnly(s.trustVouch))
	mux.HandleFunc("GET /api/timeline", s.userOnly(s.timeline))
	// The credential vault is instance-wide, so managing it is an
	// administrator's job: one shared store of secrets, and a grant issued
	// from it acts with the instance's authority rather than the caller's.
	// Brokering is deliberately NOT admin-gated — the grant token is itself
	// the capability, which is the whole point of handing one to an agent.
	// Deliberately NOT adminOnly: the console shows the padlock as an
	// indicator on every load, and gating it behind the admin token gives a
	// lock that reports an error instead of a state (see adminSurface). It
	// still needs a principal, so an anonymous caller on a multi-user instance
	// learns nothing — and a single-user deployment, where everyone is
	// unrestricted, is unaffected.
	// Open, like /api/whoami: it reports only what the caller already is, and
	// an operator debugging why identity is not taking effect must be able to
	// read it from the client that is failing.
	mux.HandleFunc("GET /api/identity", s.identityWhoami)
	mux.HandleFunc("GET /api/vault/status", s.userOnly(s.vaultStatus))
	mux.HandleFunc("POST /api/vault/init", s.adminOnly(s.vaultInit))
	mux.HandleFunc("POST /api/vault/unlock", s.adminOnly(s.vaultUnlock))
	mux.HandleFunc("POST /api/vault/lock", s.adminOnly(s.vaultLock))
	mux.HandleFunc("GET /api/secrets", s.adminOnly(s.listSecrets))
	mux.HandleFunc("POST /api/secrets", s.adminOnly(s.addSecret))
	mux.HandleFunc("DELETE /api/secrets/{name}", s.adminOnly(s.deleteSecret))
	mux.HandleFunc("GET /api/secrets/providers", s.adminOnly(s.listProviders))
	mux.HandleFunc("POST /api/secrets/providers", s.adminOnly(s.addProvider))
	mux.HandleFunc("DELETE /api/secrets/providers/{name}", s.adminOnly(s.removeProvider))
	mux.HandleFunc("POST /api/secrets/providers/{name}/test", s.adminOnly(s.testProvider))
	mux.HandleFunc("POST /api/secrets/link", s.adminOnly(s.linkSecret))
	mux.HandleFunc("POST /api/secrets/{name}/unlink", s.adminOnly(s.unlinkSecret))
	mux.HandleFunc("GET /api/secrets/details", s.adminOnly(s.secretDetails))
	mux.HandleFunc("GET /api/secrets/scan", s.adminOnly(s.scanSecrets))
	// Named by literal rather than as /secrets/{name}/versions: that shape is
	// ambiguous against /secrets/requests/{id} — "requests" is a legal secret
	// name — and Go's mux is right to refuse to guess.
	mux.HandleFunc("GET /api/secrets/versions", s.adminOnly(s.secretVersions))
	mux.HandleFunc("POST /api/secrets/restore", s.adminOnly(s.restoreSecret))
	mux.HandleFunc("POST /api/secrets/{name}/grant", s.adminOnly(s.makeGrant))
	mux.HandleFunc("POST /api/secrets/broker", s.brokerUse)
	mux.HandleFunc("POST /api/secrets/requests", s.userOnly(s.requestGrant))
	mux.HandleFunc("GET /api/secrets/requests", s.adminOnly(s.listGrantRequests))
	mux.HandleFunc("GET /api/secrets/requests/{id}", s.userOnly(s.pollGrantRequest))
	mux.HandleFunc("POST /api/secrets/requests/{id}/approve", s.adminOnly(s.approveGrantRequest))
	mux.HandleFunc("POST /api/secrets/requests/{id}/deny", s.adminOnly(s.denyGrantRequest))
	mux.HandleFunc("GET /api/grants", s.adminOnly(s.listGrants))
	mux.HandleFunc("DELETE /api/grants", s.adminOnly(s.revokeAllGrants))
	mux.HandleFunc("DELETE /api/grants/{token}", s.adminOnly(s.revokeGrant))
	mux.HandleFunc("GET /api/audit", s.adminOnly(s.auditLog))
	mux.HandleFunc("POST /api/attach", s.attach)
	mux.HandleFunc("GET /api/file/{path...}", s.serveFile)
	mux.HandleFunc("GET /api/canvas", s.userOnly(s.listCanvases))
	mux.HandleFunc("POST /api/canvas", s.userOnly(s.createCanvas))
	mux.HandleFunc("GET /api/canvas/{path...}", s.getCanvas)
	mux.HandleFunc("PUT /api/canvas/{path...}", s.putCanvas)
	mux.HandleFunc("DELETE /api/canvas/{path...}", s.deleteCanvas)
	mux.HandleFunc("GET /api/crdt/doc/{path...}", s.getCRDTDoc)
	mux.HandleFunc("POST /api/crdt/merge", s.mergeCRDT)
	mux.HandleFunc("GET /api/sync/status", s.userOnly(s.syncStatus))
	mux.HandleFunc("GET /api/sync/manifest", s.syncManifest)
	mux.HandleFunc("GET /api/export/vault", s.exportVault)
	mux.HandleFunc("POST /api/import/vault", s.importVault)
	// Listing is a read; INSTALLING is not. A plugin is an ES module imported
	// into the console with full page privileges — same origin, the viewer's
	// session, every API they can reach — and it runs in EVERY user's browser.
	// Scaffolding one writes JavaScript into the vault that everyone will then
	// execute, so on a multi-user instance an ungated scaffold is a member
	// running code as the administrator.
	mux.HandleFunc("GET /api/plugins", s.userOnly(s.listPlugins))
	mux.HandleFunc("POST /api/plugins/scaffold", s.adminOnly(s.scaffoldPlugin))
	mux.HandleFunc("POST /api/plugins/{name}/enable", s.adminOnly(s.enablePlugin))
	mux.HandleFunc("GET /plugins/{name}/{rel...}", s.servePluginAsset)
	mux.HandleFunc("POST /api/query", s.runQuery)
	mux.HandleFunc("POST /api/template/render", s.renderTemplate)
	mux.HandleFunc("GET /api/trash", s.listTrash)
	mux.HandleFunc("POST /api/trash/{tid}/restore", s.restoreTrash)
	mux.HandleFunc("DELETE /api/trash/{tid}", s.userOnly(s.purgeTrash))
	mux.HandleFunc("POST /api/templates", s.saveTemplate)
	mux.HandleFunc("POST /api/ask", s.ask)
	mux.HandleFunc("POST /api/actions", s.userOnly(s.actions))
	// A manual sync pushes this vault to the configured peer and pulls its
	// notes back. That is a whole-vault transfer, so it is a lever rather than
	// a read: adminOnly, like the other levers. It answered anyone until now,
	// and the anonymous probe could not see it because a server with no peer
	// configured refuses on that ground first.
	mux.HandleFunc("POST /api/sync/now", s.adminOnly(s.syncNow))
	// Sync through a cloud-drive folder; see cloudsync.go.
	mux.HandleFunc("GET /api/sync/folder", s.adminOnly(s.getCloudSync))
	mux.HandleFunc("POST /api/sync/folder", s.adminOnly(s.setupCloudSync))
	mux.HandleFunc("DELETE /api/sync/folder", s.adminOnly(s.disableCloudSync))
	mux.HandleFunc("POST /api/sync/folder/now", s.adminOnly(s.cloudSyncNow))
	mux.HandleFunc("PUT /api/sync/folder/options", s.adminOnly(s.cloudSyncOptions))
	mux.HandleFunc("GET /api/sync/folder/probe", s.adminOnly(s.probeCloudFolder))
	mux.HandleFunc("GET /api/sync/folder/browse", s.adminOnly(s.browseCloudFolder))
	mux.HandleFunc("GET /api/sync/folder/deleted", s.adminOnly(s.cloudDeleted))
	mux.HandleFunc("POST /api/sync/folder/restore", s.adminOnly(s.cloudRestore))
	mux.HandleFunc("POST /api/sync/pull", s.syncPull)
	mux.HandleFunc("POST /api/sync/push", s.syncPush)
	mux.HandleFunc("POST /api/facts", s.setFact)
	mux.HandleFunc("POST /api/memory/consolidate", s.userOnly(s.consolidateMemory))
	mux.HandleFunc("POST /api/audio", s.audioMemo)
	// adminOnly like every other vault lever. It re-seals every encrypted note
	// in the vault, so it was the one /api/vault route relying solely on the
	// admin TOKEN — which a deployment that uses accounts instead never sets.
	mux.HandleFunc("POST /api/vault/change-passphrase", s.adminOnly(s.changePassphrase))
	mux.HandleFunc("GET /notes/{path...}", s.noteGet)
	mux.HandleFunc("GET /published", s.publishedIndex)
	mux.HandleFunc("GET /published/{path...}", s.publishedNotePage)
	mux.HandleFunc("GET /api/published", s.publishedAPI)
	mux.HandleFunc("GET /read", s.readIndex)
	mux.HandleFunc("GET /read/{path...}", s.readNote)

	if s.WebDir != "" {
		mux.Handle("/", s.staticHandler())
	}
	// Order matters: bodies are capped before anything reads them, the rate
	// limit is applied before work is done, and the principal is resolved
	// before a handler can ask who is calling.
	return securityHeaders(s.FrameOptions,
		instrument(limitBodies(s.throttle(s.requireAuth(
			s.withPrincipal(s.requireAdminToken(mux)))))))
}

// securityHeaders applies the same defence-in-depth headers as the Python app.
// The strict CSP is why first-party plugins work while remote scripts don't:
// everything is served same-origin.
func securityHeaders(frameOptions string, next http.Handler) http.Handler {
	const csp = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
		"img-src 'self' data: blob:; font-src 'self'; connect-src 'self'; " +
		"base-uri 'none'; form-action 'self'"
	// SECURITY.md documents both of these; neither was actually being sent.
	// Framing control matters here because the console is same-origin with the
	// secrets routes, so a clickjacked frame acts with the user's session.
	if frameOptions == "" {
		frameOptions = "SAMEORIGIN"
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", frameOptions)
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) staticHandler() http.Handler {
	// The console is a Vite build.  Keep WebDir as the source of static assets
	// (manifest, icons and a safe fallback for development), while making the
	// independently-built React artifact the application shell.  This avoids a
	// second server or a runtime dependency on the retired imperative modules.
	root := s.WebDir
	if candidate := filepath.Clean(filepath.Join(s.WebDir, "..", "frontend", "dist")); fileExists(filepath.Join(candidate, "index.html")) {
		root = candidate
	}
	fs := http.FileServer(http.Dir(root))
	vendor := http.FileServer(http.Dir(s.WebDir))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Without an explicit directive browsers fall back to heuristic caching
		// (~10% of the file's age), so a shell asset that had sat unchanged for
		// days kept being served from disk cache for hours after a deploy — the
		// console would keep running stale CSS/JS. "no-cache" means revalidate,
		// not "don't cache": ServeFile still answers 304 from Last-Modified.
		w.Header().Set("Cache-Control", "no-cache")
		// Vite content-hashes everything under /assets/, so those never change
		// under the same URL: a repeat visit costs no request at all.
		if strings.HasPrefix(r.URL.Path, "/assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		}
		// serve index.html for the app shell, files otherwise
		if strings.HasPrefix(r.URL.Path, "/vendor/") {
			if !serveCompressed(w, r, s.WebDir) {
				vendor.ServeHTTP(w, r)
			}
			return
		}
		if serveCompressed(w, r, root) {
			return
		}
		if r.URL.Path == "/" {
			http.ServeFile(w, r, filepath.Join(root, "index.html"))
			return
		}
		fs.ServeHTTP(w, r)
	})
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// ---------------------------------------------------------------- helpers

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		// the status line is already sent; log-and-continue is all that's left
		fmt.Fprintf(os.Stderr, "encoding response: %v\n", err)
	}
}

func writeErr(w http.ResponseWriter, status int, detail string) {
	writeJSON(w, status, map[string]string{"detail": detail})
}

// normPath applies the same normalization the Python side does: strip a leading
// slash and ensure the .md suffix. It also cleans the path lexically, the way
// the vault will when it opens the file, so an access check and the read it
// guards always see the same name; a path that still climbs out of the vault
// after cleaning is returned empty. Without the clean, "public/../private/x"
// is checked against the wrong space and then read as "private/x".
func normPath(p string) string {
	p = strings.TrimPrefix(strings.TrimSpace(p), "/")
	if p == "" {
		return ""
	}
	p = path.Clean(p)
	if p == "." || p == ".." || strings.HasPrefix(p, "../") {
		return ""
	}
	if !strings.HasSuffix(p, ".md") {
		p += ".md"
	}
	return p
}

type noteView struct {
	Path        string               `json:"path"`
	Title       string               `json:"title"`
	Body        string               `json:"body"`
	Private     bool                 `json:"private"`
	MTime       float64              `json:"mtime"`
	Hash        string               `json:"hash"`
	Created     string               `json:"created"`
	Updated     string               `json:"updated"`
	Frontmatter map[string]any       `json:"frontmatter"`
	Tags        []string             `json:"tags"`
	Encrypted   bool                 `json:"encrypted"`
	Locked      bool                 `json:"locked"`
	TypedLinks  []markdown.TypedLink `json:"typed_links"`
	// Provenance, so the console can badge a pulled note without re-deriving
	// the rule from frontmatter in JavaScript — two implementations of a trust
	// decision is one more than there should be.
	Origin string `json:"origin,omitempty"`
	Trust  string `json:"trust"`
}

// viewOf presents a note for the console. An encrypted note is decrypted when
// the vault is unlocked and BLANKED with locked=true when it is not — the UI
// must never receive ciphertext, both because it is useless and because a
// locked vault should not hand out the sealed bytes.
func (s *Server) viewOf(n *vault.Note) noteView {
	v := viewOf(n)
	if !n.Encrypted {
		return v
	}
	if s.Secrets != nil && s.Secrets.IsUnlocked() {
		if plain, err := s.Secrets.UnsealText(n.Body); err == nil {
			v.Body = plain
			v.Locked = false
			return v
		}
	}
	v.Body = ""
	v.Locked = true
	return v
}

func viewOf(n *vault.Note) noteView {
	fm := map[string]any{}
	for _, k := range n.Frontmatter.Keys() {
		v, _ := n.Frontmatter.Get(k)
		fm[k] = v
	}
	tags := n.Tags
	if tags == nil {
		tags = []string{}
	}
	return noteView{
		Path: n.Path, Title: n.Title, Body: n.Body, Private: n.Private,
		MTime: n.MTime, Hash: n.Hash,
		Created:     n.Frontmatter.StringVal("created"),
		Updated:     n.Frontmatter.StringVal("updated"),
		Frontmatter: fm, Tags: tags, Encrypted: n.Encrypted, Locked: false,
		Origin: n.Origin, Trust: n.Trust.String(),
		TypedLinks: markdown.TypedLinks(n.Frontmatter),
	}
}

// ---------------------------------------------------------------- handlers

func (s *Server) health(w http.ResponseWriter, _ *http.Request) {
	notes, _ := s.Index.DB.Count("SELECT COUNT(*) FROM notes")
	tags, _ := s.Index.DB.Count("SELECT COUNT(DISTINCT tag) FROM tags")
	unresolved, _ := s.Index.DB.Count("SELECT COUNT(*) FROM links WHERE resolved=0")
	var latest string
	_ = s.Index.DB.QueryRow("SELECT COALESCE(MAX(updated),'') FROM notes").Scan(&latest)
	// The server itself is fine when a connector is not, so ok stays true.
	// degraded and problems say what needs the owner.
	connectorState, problems := s.connectorState()
	problemLines := []string{}
	for _, p := range problems {
		problemLines = append(problemLines, p.Title+" "+p.Detail)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"degraded":         len(problems) > 0,
		"problems":         problemLines,
		"connectors":       connectorState,
		"version":          build.String(),
		"build":            build.Current(),
		"vault":            s.Vault.Root,
		"notes":            notes,
		"tags":             tags,
		"unresolved_links": unresolved,
		// which embedding backend the semantic leg actually got. The chain
		// falls back silently by design — a missing model must degrade
		// retrieval, not prevent startup — so without this an operator cannot
		// tell a semantic index from the hashing floor, and neither can a
		// test that means to gate the shipped configuration.
		"embedder": s.Index.Emb.Signature(),
		// cheap change signature the open console polls to notice edits made
		// outside it (device sync, MCP, another editor)
		"rev": fmt.Sprintf("%d:%s", notes, latest),
	})
}

func (s *Server) reindex(w http.ResponseWriter, _ *http.Request) {
	// Forgotten facts that came back by copy are removed before the index is
	// rebuilt from the files, so they never reach the index at all.
	s.suppressAllTombstoned()
	n, err := s.Index.Reindex()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"indexed": n})
}

// aliases maps every alias this caller may follow to its note.
//
// It took the request as `_`, which is the same one-character tell the trash
// listing had: a handler that never looks at who is asking cannot be
// filtering. An alias is usually the note's human title, so the map handed
// anyone a readable index of every restricted document in the vault, path
// included.
func (s *Server) aliases(w http.ResponseWriter, r *http.Request) {
	where, args := s.whereReadable(r, "space", "acl", "")
	rows, err := s.Index.DB.Query(
		"SELECT path, frontmatter_json FROM notes"+where, args...)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var path, fm string
		if err := rows.Scan(&path, &fm); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		for _, a := range index.AliasesOf(fm) {
			if _, taken := out[strings.ToLower(a)]; !taken {
				out[strings.ToLower(a)] = path
			}
		}
	}
	if err := rows.Err(); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, out)
}

type listItem struct {
	Path    string `json:"path"`
	Title   string `json:"title"`
	Updated string `json:"updated"`
	Private bool   `json:"private"`
	Pinned  bool   `json:"pinned"`
	// Untrusted lets the console badge a pulled note in the list, where a
	// person scanning their vault sees it before they open it.
	Untrusted bool `json:"untrusted,omitempty"`
	// Author is empty for a note a person wrote, otherwise the agent (or
	// "agent") that did, so the console can keep the two apart.
	Author string `json:"author,omitempty"`
}

// agentFolders hold notes that agents write; anything under them is an
// agent's even without an `agent:` field.
var agentFolders = []string{"Agent Memory/", "memory/", "checkpoints/", "claude.ai memory/", "Dreams/", "banks/"}

// noteAuthor says who wrote a note: "" for a person, else the agent. An
// explicit `author:` wins (author: me marks a note as yours), then `agent:`,
// then the signs agents leave: a memory note, an MCP capture, an agent folder.
func noteAuthor(path, fmJSON string) string {
	var m map[string]any
	_ = json.Unmarshal([]byte(fmJSON), &m)
	str := func(k string) string { v, _ := m[k].(string); return strings.TrimSpace(v) }
	if a := strings.ToLower(str("author")); a != "" {
		switch a {
		case "me", "you", "human", "person", "self":
			return ""
		}
		return str("author")
	}
	if a := str("agent"); a != "" {
		return a
	}
	if b, _ := m["memory"].(bool); b {
		return "agent"
	}
	if strings.EqualFold(str("source"), "mcp") {
		return "agent"
	}
	for _, f := range agentFolders {
		if strings.HasPrefix(path, f) {
			return "agent"
		}
	}
	return ""
}

// pulledLast orders what a connector pulled in after everything written here.
// One mailbox sync lands a thousand "just updated" items, and a list capped by
// recency would then show nothing but mail: the notes a person or an agent
// wrote must not be the ones the cap drops.
func pulledLast(column string) string {
	return "(" + column + " LIKE 'connectors/%')"
}

func (s *Server) listNotes(w http.ResponseWriter, r *http.Request) {
	limit := 1000
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
		}
	}
	tag := r.URL.Query().Get("tag")

	// Restricted in SQL rather than after the fact: filtering the result of a
	// LIMIT would silently return fewer notes than asked for, and the shortfall
	// would be exactly the notes the caller cannot see.
	where, spaceArgs := s.whereSpace(r, "space", "")
	query := "SELECT path, title, updated, private, frontmatter_json, acl, " +
		"COALESCE(untrusted,0) FROM notes" +
		where + " ORDER BY " + pulledLast("path") + ", updated DESC, path LIMIT ?"
	args := append(append([]any{}, spaceArgs...), limit)
	if tag != "" {
		nWhere, nSpaceArgs := s.whereSpace(r, "n.space", " WHERE t.tag=?")
		query = "SELECT n.path, n.title, n.updated, n.private, n.frontmatter_json, n.acl, " +
			"COALESCE(n.untrusted,0) FROM notes n " +
			"JOIN tags t ON t.note=n.path" + nWhere + " ORDER BY " + pulledLast("n.path") + ", n.updated DESC, n.path LIMIT ?"
		args = append(append([]any{tag}, nSpaceArgs...), limit)
	}
	rows, err := s.Index.DB.Query(query, args...)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()

	items := []listItem{}
	for rows.Next() {
		var it listItem
		var private, untrusted int
		var fmJSON, acl string
		if err := rows.Scan(&it.Path, &it.Title, &it.Updated, &private, &fmJSON, &acl,
			&untrusted); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		it.Untrusted = untrusted != 0
		// The reader list is selected with the row rather than looked up: a
		// query inside an open cursor waits for the connection the cursor
		// holds, which on one connection is a deadlock.
		if !s.canReadNote(r, it.Path, acl) {
			continue
		}
		it.Private = private != 0
		it.Pinned = pinnedFlag(fmJSON)
		it.Author = noteAuthor(it.Path, fmJSON)
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	// pinned notes float to the top, stable within each group
	sort.SliceStable(items, func(i, j int) bool { return items[i].Pinned && !items[j].Pinned })
	writeJSON(w, http.StatusOK, items)
}

func pinnedFlag(fmJSON string) bool {
	var m map[string]any
	if json.Unmarshal([]byte(fmJSON), &m) != nil {
		return false
	}
	switch v := m["pinned"].(type) {
	case bool:
		return v
	case string:
		return v != ""
	}
	return false
}

type noteIn struct {
	Path        string         `json:"path"`
	Title       string         `json:"title"`
	Body        string         `json:"body"`
	Tags        []string       `json:"tags"`
	Frontmatter map[string]any `json:"frontmatter"`
}

func (s *Server) createNote(w http.ResponseWriter, r *http.Request) {
	var in noteIn
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	if in.Path == "" && in.Title == "" {
		writeErr(w, http.StatusBadRequest, "path or title required")
		return
	}
	var rel string
	if in.Path != "" {
		rel = normPath(in.Path)
		p, err := s.Vault.SafePath(rel)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		if _, err := os.Stat(p); err == nil {
			// an explicit path collision is an error the caller should see
			writeErr(w, http.StatusConflict, "note already exists")
			return
		}
	} else {
		// a title-derived slug collision auto-suffixes (Meeting → meeting-2)
		var err error
		rel, err = s.uniquePath(vault.Slugify(in.Title) + ".md")
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	}

	if !s.requireWrite(w, r, rel) {
		return
	}

	fm := markdown.NewFrontmatter()
	for k, v := range in.Frontmatter {
		fm.Set(k, v)
	}
	if in.Title != "" {
		if _, ok := fm.Get("title"); !ok {
			fm.Set("title", in.Title)
		}
	}
	// An agent's note says so, so the console can tell it from yours.
	if agent := agentFor(r); agent != "" {
		_, hasAgent := fm.Get("agent")
		_, hasAuthor := fm.Get("author")
		if !hasAgent && !hasAuthor {
			fm.Set("agent", agent)
		}
	}
	if len(in.Tags) > 0 {
		vals := make([]markdown.Value, len(in.Tags))
		for i, t := range in.Tags {
			vals[i] = t
		}
		fm.Set("tags", vals)
	}
	if _, err := s.Vault.Write(rel, in.Body, fm); err != nil {
		writeErr(w, statusForVaultErr(err), err.Error())
		return
	}
	// A fact that was forgotten must not return through a plain note write.
	s.suppressTombstoned(rel)
	note, err := s.Index.Upsert(rel)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, s.viewOf(note))
}

func (s *Server) uniquePath(base string) (string, error) {
	rel := base
	for i := 2; ; i++ {
		p, err := s.Vault.SafePath(rel)
		if err != nil {
			return "", err
		}
		if _, err := os.Stat(p); os.IsNotExist(err) {
			return rel, nil
		}
		rel = fmt.Sprintf("%s-%d.md", strings.TrimSuffix(base, ".md"), i)
		if i > 9999 {
			return "", errors.New("could not find a free path")
		}
	}
}

func (s *Server) getNote(w http.ResponseWriter, r *http.Request) {
	rel := normPath(r.PathValue("path"))
	note, err := s.Vault.Read(rel)
	if err != nil {
		writeErr(w, http.StatusNotFound, "no such note")
		return
	}
	out, err := s.noteDetail(rel, note)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// noteDetail is the note as GET /api/notes/{path} returns it. The conflict
// response reuses it, so a client can rebase onto the current version without
// a second request.
func (s *Server) noteDetail(rel string, note *vault.Note) (map[string]any, error) {
	out := map[string]any{}
	b, _ := json.Marshal(s.viewOf(note))
	_ = json.Unmarshal(b, &out)

	backlinks, err := s.backlinks(rel)
	if err != nil {
		return nil, err
	}
	out["backlinks"] = backlinks
	links, err := s.outgoingLinks(rel)
	if err != nil {
		return nil, err
	}
	out["links"] = links
	return out, nil
}

// outgoingLinks returns this note's links WITH their resolution state, which is
// what distinguishes a working link from a dangling one in the console.
func (s *Server) outgoingLinks(rel string) ([]map[string]any, error) {
	rows, err := s.Index.DB.Query(
		"SELECT target, COALESCE(dst,''), alias, resolved FROM links WHERE src=? ORDER BY rowid", rel)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var target, dst, alias string
		var resolved int
		if err := rows.Scan(&target, &dst, &alias, &resolved); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{
			"target": target, "dst": dst, "alias": alias, "resolved": resolved,
		})
	}
	return out, rows.Err()
}

func (s *Server) backlinks(rel string) ([]map[string]any, error) {
	// DISTINCT + a deterministic order: a note may link to another more than
	// once, and ordering by title alone leaves ties unspecified, so the
	// rendered "Linked from" line could reorder between identical requests.
	rows, err := s.Index.DB.Query(
		"SELECT DISTINCT l.src, n.title, l.alias FROM links l "+
			"JOIN notes n ON n.path=l.src WHERE l.dst=? ORDER BY n.title, l.src", rel)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var src, title, alias string
		if err := rows.Scan(&src, &title, &alias); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{"path": src, "title": title, "alias": alias})
	}
	return out, rows.Err()
}

type noteUpdate struct {
	Body        string          `json:"body"`
	Frontmatter *map[string]any `json:"frontmatter"`
	// BaseHash is the hash of the version the client edited. Optional: without
	// it the write is unconditional, as it has always been.
	BaseHash *string `json:"base_hash"`
}

// noteBase returns the version a write is based on: the If-Match header
// (ETag quoting stripped) or else the base_hash field. "" means the client
// did not say, and "*" in If-Match means "any version", so both are
// unconditional.
func noteBase(r *http.Request, bodyBase *string) string {
	if m := strings.TrimSpace(r.Header.Get("If-Match")); m != "" {
		if m == "*" {
			return ""
		}
		return strings.Trim(strings.TrimPrefix(m, "W/"), `"`)
	}
	if bodyBase != nil {
		return strings.TrimSpace(*bodyBase)
	}
	return ""
}

// staleBase reports whether a write based on version base would overwrite
// something the client has not seen. A missing note is stale too. Saving
// content identical to the current note is never a conflict, because it
// changes nothing; a frontmatter mismatch is treated as a conflict, the safe
// direction.
func (s *Server) staleBase(base string, existing *vault.Note, readErr error, u noteUpdate) bool {
	if readErr != nil {
		return true
	}
	if existing.Hash == base {
		return false
	}
	// compare the decrypted body: an encrypted note's stored body is a sealed blob
	view := s.viewOf(existing)
	if strings.TrimRight(view.Body, "\n") != strings.TrimRight(u.Body, "\n") {
		return true
	}
	if u.Frontmatter == nil {
		return false
	}
	want, _ := json.Marshal(*u.Frontmatter)
	have, _ := json.Marshal(view.Frontmatter)
	return !bytes.Equal(want, have)
}

func (s *Server) updateNote(w http.ResponseWriter, r *http.Request) {
	rel := normPath(r.PathValue("path"))
	if !s.requireWrite(w, r, rel) {
		return
	}
	var u noteUpdate
	if err := json.NewDecoder(r.Body).Decode(&u); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	existing, readErr := s.Vault.Read(rel)
	if readErr == nil && existing.Encrypted && (s.Secrets == nil || !s.Secrets.IsUnlocked()) {
		writeErr(w, http.StatusLocked, "unlock the secret vault before editing an encrypted note")
		return
	}
	if base := noteBase(r, u.BaseHash); base != "" && s.staleBase(base, existing, readErr, u) {
		// Nothing is written. The client gets the current version to rebase on.
		var current any
		if readErr == nil {
			detail, err := s.noteDetail(rel, existing)
			if err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			current = detail
		}
		writeJSON(w, http.StatusConflict, map[string]any{"error": "conflict", "current": current})
		return
	}
	if readErr == nil && strings.TrimRight(existing.Body, "\n") != strings.TrimRight(u.Body, "\n") {
		// compare modulo the trailing newline the serializer guarantees, or
		// every save of unchanged content would count as a new version
		s.History.Snapshot(rel, existing.Body)
	}

	fm := markdown.NewFrontmatter()
	switch {
	case u.Frontmatter != nil:
		for k, v := range *u.Frontmatter {
			fm.Set(k, v)
		}
	case readErr == nil:
		fm = existing.Frontmatter.Clone()
	}
	body := u.Body
	if readErr == nil && existing.Encrypted {
		sealed, err := s.Secrets.SealText(body)
		if err != nil {
			writeErr(w, http.StatusLocked, "cannot seal the edited note")
			return
		}
		body = sealed
		fm.Set("encrypted", true)
		fm.Set("private", true)
	}
	if _, err := s.Vault.Write(rel, body, fm); err != nil {
		writeErr(w, statusForVaultErr(err), err.Error())
		return
	}
	// A fact that was forgotten must not return through a plain note write.
	s.suppressTombstoned(rel)
	note, err := s.Index.Upsert(rel)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.viewOf(note))
}

// deleteNote moves the note to the trash rather than unlinking it, so the
// console's delete is undoable. Permanent removal is an explicit purge.
func (s *Server) deleteNote(w http.ResponseWriter, r *http.Request) {
	rel := normPath(r.PathValue("path"))
	if !s.requireWrite(w, r, rel) {
		return
	}
	title := rel
	if note, err := s.Vault.Read(rel); err == nil {
		title = note.Title
	}
	tid, err := s.TrashNote(rel, title)
	if err != nil {
		writeErr(w, statusForVaultErr(err), err.Error())
		return
	}
	if err := s.Index.Remove(rel); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if s.CRDT != nil {
		_ = s.CRDT.DeleteDoc(rel)
	}
	writeJSON(w, http.StatusOK, map[string]any{"trashed": tid, "path": rel})
}

func (s *Server) randomNote(w http.ResponseWriter, r *http.Request) {
	randWhere, randArgs := s.whereSpace(r, "space", " WHERE acl=''")
	var path string
	err := s.Index.DB.QueryRow(
		"SELECT path FROM notes"+randWhere+" ORDER BY RANDOM() LIMIT 1", randArgs...).Scan(&path)
	if err != nil {
		writeErr(w, http.StatusNotFound, "no notes")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"path": path})
}

// retrieve ranks passages for a query.
//
// `smart=1` runs the SAME multi-hop path `/api/ask` uses: decompose the
// question into sub-questions, retrieve for each, and rerank the pool. That
// path has always existed and has never been reachable on its own, which had
// two consequences worth fixing together. The console's "what would the agent
// see" showed the plain ranking while the agent answering the same question
// saw a different one — an inspection surface that inspects something else is
// worse than none. And every published benchmark number was measured on plain
// retrieval, so the shipped answering path had never been measured at all.
//
// With no LLM configured `Decompose` returns the question unchanged and this
// is exactly the plain path, which is why it is safe as a parameter rather
// than a mode.
func (s *Server) retrieve(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	k := 8
	if v := r.URL.Query().Get("k"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			k = n
		}
	}
	var hits []index.Hit
	var err error
	if truthy(r.URL.Query().Get("smart")) {
		hits, err = s.smartRetrieve(r, q, k, false, true)
	} else {
		hits, err = s.Index.RetrieveFor(q, k, filterFor(r, false))
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if hits == nil {
		hits = []index.Hit{}
	}
	if !rerankOff(r.URL.Query().Get("rerank")) {
		hits = s.rerankHits(r, q, hits)
	}
	writeJSON(w, http.StatusOK, hits)
}

// rerankHits applies the explicit-search order (search_rerank.go) to chunk
// hits: documents move as a block, keeping each one's chunks in their order,
// and a note the query names but retrieval missed is added in front.
func (s *Server) rerankHits(r *http.Request, q string, hits []index.Hit) []index.Hit {
	byPath := map[string][]index.Hit{}
	var docs []rankedDoc
	for _, h := range hits {
		if _, ok := byPath[h.Path]; !ok {
			docs = append(docs, rankedDoc{path: h.Path, untrusted: h.Trust == "untrusted"})
		}
		byPath[h.Path] = append(byPath[h.Path], h)
	}
	out := make([]index.Hit, 0, len(hits)+1)
	for _, p := range s.rerankDocs(q, docs) {
		if hs, ok := byPath[p]; ok {
			out = append(out, hs...)
			continue
		}
		if n, err := s.Vault.Read(p); err == nil && !n.Encrypted && s.canRead(r, p) {
			out = append(out, index.Hit{Path: p, Title: n.Title, Chunk: clip(n.Body, 600), Trust: "trusted"})
		}
	}
	return out
}

func (s *Server) tags(w http.ResponseWriter, r *http.Request) {
	// Tag counts are computed over readable notes only: a count that includes
	// notes the caller cannot open tells them those notes exist.
	where, args := s.whereReadable(r, "n.space", "n.acl", "")
	rows, err := s.Index.DB.Query(
		"SELECT t.tag, COUNT(*) c FROM tags t JOIN notes n ON n.path=t.note"+where+
			" GROUP BY t.tag ORDER BY c DESC, t.tag", args...)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var tag string
		var c int
		if err := rows.Scan(&tag, &c); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		// field name is "c", the raw SQL alias — the console reads that, and
		// renaming it here would silently empty the tag list
		out = append(out, map[string]any{"tag": tag, "c": c})
	}
	if err := rows.Err(); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// linkMap resolves wiki-link targets for the public read surface. Titles,
// full paths and bare stems all resolve, so [[Folder/Note]] works.
func (s *Server) linkMap() (map[string]string, error) {
	rows, err := s.Index.DB.Query("SELECT path, title FROM notes WHERE private=0")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var path, title string
		if err := rows.Scan(&path, &title); err != nil {
			return nil, err
		}
		out[strings.ToLower(title)] = path
		out[strings.ToLower(path)] = path
		out[strings.ToLower(strings.TrimSuffix(path, ".md"))] = path
		stem := path
		if i := strings.LastIndex(stem, "/"); i >= 0 {
			stem = stem[i+1:]
		}
		out[strings.ToLower(strings.TrimSuffix(stem, ".md"))] = path
	}
	return out, rows.Err()
}

func htmlEscape(s string) string {
	s = strings.ReplaceAll(s, "&", "&amp;")
	s = strings.ReplaceAll(s, "<", "&lt;")
	s = strings.ReplaceAll(s, ">", "&gt;")
	s = strings.ReplaceAll(s, `"`, "&quot;")
	return strings.ReplaceAll(s, "'", "&#x27;")
}

func statusForVaultErr(err error) int {
	if errors.Is(err, vault.ErrVault) {
		return http.StatusBadRequest
	}
	return http.StatusInternalServerError
}
