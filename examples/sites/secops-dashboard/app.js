const site = location.pathname.split('/')[2];
async function refresh() {
  const status = document.querySelector('#status');
  const button = document.querySelector('#refresh');
  button.disabled = true;
  try {
    const response = await fetch(`/api/sites/${encodeURIComponent(site)}/notes?tag=secops`, {cache: 'no-store'});
    if (!response.ok) throw new Error(`Notes unavailable (${response.status}). Sign in to Grimoire and retry.`);
    const {notes} = await response.json();
    const cards = notes.map(note => {
      const card = document.createElement('article');
      const link = document.createElement('a');
      link.href = '/#' + encodeURIComponent(note.path);
      link.textContent = note.title;
      const state = document.createElement('p');
      state.textContent = String(note.frontmatter.status || 'No status');
      const body = document.createElement('pre');
      body.textContent = note.body;
      card.append(link, state, body);
      return card;
    });
    document.querySelector('#notes').replaceChildren(...cards);
    status.textContent = notes.length ? `${notes.length} notes · updated ${new Date().toLocaleTimeString()}` : 'Tag a note #secops to show it here.';
  } catch (error) {
    status.textContent = error.message;
  } finally {
    button.disabled = false;
  }
}
document.querySelector('#refresh').addEventListener('click', refresh);
window.addEventListener('focus', refresh);
refresh();
