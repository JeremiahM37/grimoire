"""A vault dashboard reads live notes and links back to the editor."""

import json

import conftest
from playwright.sync_api import expect


def test_site_live_notes_link_bar_and_properties(page, server):
    site = conftest.VAULT / 'sites' / 'e2e-dashboard'
    site.mkdir(parents=True)
    (site / 'index.html').write_text('''<!doctype html><html><body>
      <h1>Operations dashboard</h1><button id="refresh">Refresh notes</button><pre id="notes"></pre>
      <script src="app.js"></script></body></html>''')
    (site / 'app.js').write_text('''async function refresh() {
      const r = await fetch('/api/sites/e2e-dashboard/notes?prefix=site-e2e/');
      const data = await r.json(); document.querySelector('#notes').textContent =
        data.notes.map(n => n.frontmatter.status + ': ' + n.body.trim()).join('\\n');
    } document.querySelector('#refresh').onclick = refresh; refresh();''')
    payload = {'path': 'site-e2e/ops.md', 'body': 'Running normally', 'frontmatter': {
        'title': 'Site E2E operations', 'status': 'green',
        'links': {'site': '/sites/e2e-dashboard/', 'pr': 'https://example.com/pull/1'}}}
    assert page.request.post(server + '/api/notes', data=payload).ok

    page.goto(server + '/#site-e2e/ops.md')
    expect(page.get_by_role('navigation', name='Note links').get_by_role('link', name='site')).to_have_attribute('href', '/sites/e2e-dashboard/')
    page.goto(server + '/sites/e2e-dashboard')
    expect(page.get_by_role('heading', name='Operations dashboard')).to_be_visible()
    expect(page.locator('#notes')).to_have_text('green: Running normally')
    expect(page.locator('#grimoire-backlinks').get_by_role('link', name='Site E2E operations')).to_be_visible()

    # Bypass the API and watcher: no scheduled export or snapshot can satisfy this.
    (conftest.VAULT / 'site-e2e' / 'ops.md').write_text('''---
title: Site E2E operations
status: red
links: {site: /sites/e2e-dashboard/}
---
Needs attention''')
    page.locator('#refresh').click()
    expect(page.locator('#notes')).to_have_text('red: Needs attention')
    page.locator('#grimoire-backlinks').get_by_role('link', name='Site E2E operations').click()
    expect(page.locator('#title')).to_have_value('Site E2E operations')
    page.locator('#note-more').click()
    page.locator('#props-btn').click()
    row = page.locator('.pr-crow').filter(has=page.locator('input.pr-ck[value="links"]'))
    row.locator('.pr-cv').fill(json.dumps({'site': '/sites/e2e-dashboard/', 'slack': 'https://example.com/channel'}))
    page.locator('#pr-save').click()
    expect(page.locator('#props-modal')).not_to_be_visible()
    expect(page.get_by_role('navigation', name='Note links').get_by_role('link', name='slack')).to_be_visible()
    result = page.request.get(server + '/api/notes/site-e2e/ops.md').json()
    assert result['frontmatter']['links']['slack'] == 'https://example.com/channel'
