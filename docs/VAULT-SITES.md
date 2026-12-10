# Sites in the vault

Put a static application in `sites/<name>/` in your vault. `grimoire serve`
serves it at `/sites/<name>/` alongside the notes app, using the same listener,
shared-token gate, account session and space permissions. No separate web server
or port forward is needed. `/sites/<name>` redirects to the trailing slash so
relative scripts, styles and images work. Every directory needs an `index.html`;
directory listings and SPA fallbacks are disabled.

## Try the dashboard

Copy `examples/sites/secops-dashboard/` from this repository into your vault's
`sites/` directory, then open `http://127.0.0.1:9111/sites/secops-dashboard/`
(or the corresponding URL on your Grimoire host). Create a note like this:

```yaml
---
title: Gateway certificate
tags: [secops]
status: healthy
links:
  site: /sites/secops-dashboard/
  pr: https://github.com/example/project/pull/42
  slack: https://example.slack.com/archives/CHANNEL/THREAD
---
Certificate renewed; next review is Friday.
```

Inline YAML also works: `links: {site: /sites/secops-dashboard/}`. Link names are
your own types, not a fixed enum. The note shows a link bar in editing and reading
views; each served HTML page gets a **Linked notes** footer. Site backlinks also
have a JSON endpoint, `GET /api/sites/<name>/backlinks`, returning
`{"backlinks":[{"path":"ops.md","title":"Operations","type":"site"}]}`.
Use origin-relative site URLs so they work on every synced machine.

The Properties dialog exposes `links` as a JSON object. Editing another property
keeps that object intact; changing or removing it updates the YAML. Other nested
frontmatter continues to be preserved verbatim.

## Read live notes

A site uses the viewer's existing browser session; never embed a token in HTML
or JavaScript. If the instance requires a token or account login, sign in at `/`
first. The same-origin API is available to your scripts:

```js
const response = await fetch('/api/sites/secops-dashboard/notes?tag=secops', {
  cache: 'no-store'
});
if (!response.ok) throw new Error(`Notes unavailable: ${response.status}`);
const {notes} = await response.json();
// Each note has path, title, body, frontmatter, tags, hash and typed_links.
```

`prefix=Operations/` filters paths, `tag=secops` filters tags, and both can be
combined. The endpoint reads the current vault files on every fetch, so direct
file edits and arriving sync changes are visible without waiting for indexing.
Refresh when the page gains focus or after a user action, as the example does.
No background exporter or additional collector runs. Encrypted notes are omitted.
Ordinary notes marked `private` remain readable to people allowed by their space
and reader list, just as in the notes app; `private` excludes AI retrieval and
is not an access-control list.

For a single note, the existing `GET /api/notes/<path>.md` returns its current
body and frontmatter, plus `typed_links` separately from its wiki-links. Use
`textContent` when displaying note text or property values; they are data.

## Permissions and trusted code

An optional `sites/<name>/index.md` is the access-control note for the entire
site. Its space and `readers: account-id, other-id` list apply to every asset,
the note query and backlinks endpoints. The reader list is read from disk on
each request; restricting it takes effect before the index watcher runs.
Without an `index.md`, the site's space decides access. A site in a restricted
space is hidden from nonmembers. Backlinks and note queries separately filter
each source note by that viewer's space and on-disk reader list. Denied sites
return 404. Site access never grants additional access to notes.

Site scripts run on Grimoire's origin, with the permissions of the person
viewing them, like console plugins. Only install code you trust. Everyone with
filesystem or sync-write access to `sites/` is a site author; sharing a sync
folder shares that trust. The CSP permits same-origin and inline scripts/styles,
blocks off-origin fetches and service workers, and leaves the console's CSP
unchanged. Only web asset extensions are served; Markdown sources, hidden files,
databases, directory listings and symlink assets are refused. The attachment
endpoint refuses `sites/` paths so it cannot bypass site permissions.

## Sync

The encrypted cloud-folder sync includes `sites/<name>/` files, with the same
edit/delete propagation and conflict copies as other binary attachments. An
external vault sync such as Syncthing also carries them as normal files.
Configure that sync on each machine; serving a folder does not distribute it by
itself. The legacy note-only HTTP peer sync remains note-only: use folder sync
or your existing vault sync to carry site assets. Hidden and temporary files
are excluded by cloud-folder sync.

## Check links

`grimoire doctor` checks typed link syntax, local site assets and local note
targets (`/#note.md`, `/notes/note.md`, `/api/notes/note.md`). It names the note
and link type for missing or unsafe targets. It does not change or delete links.

`grimoire doctor --check-urls` also checks external HTTP(S) URLs, using HEAD
with a GET fallback for servers that reject HEAD. Checks send no credentials,
reject private/metadata addresses at connection time (including redirect hops),
and have a ten-second total budget, two seconds per request and at most 100
distinct URLs. HTTP 404/410 means broken; login, rate limiting, timeout and
blocked-address responses mean **not verified**. A successful redirect to a
login page cannot prove that an authenticated PR or Slack thread still exists.
The equivalent API is `GET /api/doctor?check_urls=1`; default diagnostics make
no outbound requests for links.
