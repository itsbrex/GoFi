'use strict';
const $ = id => document.getElementById(id);
const state = { preview: null, key: '', files: [], jobs: [], limit: 50, total: 0, more: false, libraryRequest: 0, tab: 'download', poll: null, authPoll: null, online: false };
const escapeHTML = value => String(value ?? '').replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
const e = escapeHTML;
const icon = '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M12 3v12m-5-5 5 5 5-5M4 16v5h16v-5"/></svg>';
document.addEventListener('pointerdown', () => document.documentElement.dataset.input = 'pointer', { passive: true });
document.addEventListener('keydown', () => document.documentElement.dataset.input = 'keyboard');

async function api(path, body, timeout = 30000) {
  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), timeout);
  try {
    const options = { signal: controller.signal, cache: 'no-store', credentials: 'same-origin', headers: {} };
    if (body !== undefined) Object.assign(options, { method: 'POST', headers: { 'Content-Type': 'application/json', 'X-GoFi-Request': '1' }, body: JSON.stringify(body) });
    const response = await fetch('/api' + path, options);
    if (!(response.headers.get('content-type') || '').includes('application/json')) throw new Error('Connection needs attention. Reload to sign in, or check that your Mac is awake.');
    const data = await response.json();
    if (!response.ok) throw new Error(data.error || 'Could not complete this request.');
    return data;
  } catch (error) {
    if (error.name === 'AbortError') throw new Error('Your Mac is taking longer than expected. Check Activity before retrying.');
    if (error instanceof TypeError) throw new Error('Cannot reach your Mac. Keep it awake and connected, then retry.');
    throw error;
  } finally { clearTimeout(timer); }
}

function message(id, text, success = false) {
  const node = $(id); node.textContent = text; node.hidden = !text; node.classList.toggle('success', success);
}
function setOnline(value) {
  state.online = value;
  $('hostStatus').classList.toggle('online', value);
  $('hostStatus').replaceChildren(Object.assign(document.createElement('i'), {}), document.createTextNode(value ? 'Mac connected' : 'Mac unavailable'));
  if (value) $('connectionBanner').hidden = true;
  else message('connectionBanner', 'Your Mac is unavailable. Keep it awake and online. Queued work stays on your Mac.');
}
const authNames = { checking: 'Checking session', authenticated: 'Connected', not_requested: 'Not checked', reauth_required: 'Sign in needed', invalid: 'Session expired', missing: 'Not connected', transport_error: 'Connection issue', capability_required: 'Access needed', rate_limited: 'Try later', provider_error: 'Provider issue', configuration_error: 'Setup needed', unknown: 'Not checked' };
function renderAuth(auth) {
  for (const name of ['deezer', 'spotify']) {
    const a = auth?.[name] || { status: 'unknown' };
    const ready = a.status === 'authenticated';
    const label = authNames[a.status] || 'Check connection';
    $(name + 'State').textContent = ready && name === 'deezer' ? (a.lossless ? 'Connected · FLAC ready' : 'Check FLAC access') : label;
    $(name + 'Badge').textContent = label;
    $(name + 'Chip').classList.toggle('connected', ready);
    $(name + 'Detail').textContent = ready ? (name === 'deezer' ? (a.lossless ? 'Session verified. Lossless available.' : 'Session verified. FLAC access unconfirmed.') : 'Saved connection verified on your Mac.') : (a.status === 'transport_error' ? 'Network check failed. Your token may still be valid.' : 'Check your saved session on this Mac.');
  }
}
function renderAuthCheck(result) {
  renderAuth(result.auth || { deezer: {status: 'checking'}, spotify: {status: 'checking'} });
  $('checkAccounts').disabled = result.checking;
  $('checkAccounts').textContent = result.checking ? 'Checking…' : 'Check connections';
  clearTimeout(state.authPoll);
  if (result.checking) state.authPoll = setTimeout(status, 2000);
  else if ($('accountMessage').dataset.checking === 'true') { message('accountMessage', 'Connection check finished. Account status shown above.', true); delete $('accountMessage').dataset.checking; }
}
async function status() {
  try { await api('/health', undefined, 10000); setOnline(true); }
  catch (err) { setOnline(false); message('accountMessage', err.message); $('checkAccounts').disabled = false; $('checkAccounts').textContent = 'Check connections'; return; }
  try { renderAuthCheck(await api('/status', undefined, 10000)); }
  catch (err) { message('accountMessage', err.message); $('checkAccounts').disabled = false; $('checkAccounts').textContent = 'Check connections'; }
}
function openConnections() { if (!$('connections').open) $('connections').showModal(); }
for (const id of ['connectionsButton', 'deezerChip', 'spotifyChip']) $(id).addEventListener('click', openConnections);
$('connections').addEventListener('click', event => { if (event.target === $('connections')) { const r = $('connections').getBoundingClientRect(); if (event.clientX < r.left || event.clientX > r.right || event.clientY < r.top || event.clientY > r.bottom) $('connections').close(); } });
$('connections').addEventListener('close', () => { $('arlToken').value = ''; });
$('checkAccounts').addEventListener('click', async () => {
  const button = $('checkAccounts'); button.disabled = true; button.textContent = 'Checking…'; message('accountMessage', 'Validating sessions. A saved browser session can be recovered when available.');
  $('accountMessage').dataset.checking = 'true';
  try { renderAuthCheck(await api('/auth/check', {}, 10000)); setOnline(true); }
  catch (err) { message('accountMessage', err.message); delete $('accountMessage').dataset.checking; button.disabled = false; button.textContent = 'Check connections'; }
});
$('openDeezer').addEventListener('click', async () => {
  try { const result = await api('/auth/open-deezer', {}); message('accountMessage', result.message, true); }
  catch (err) { message('accountMessage', err.message); }
});
$('tokenForm').addEventListener('submit', async event => {
  event.preventDefault(); const button = $('saveToken'); button.disabled = true; message('accountMessage', 'Checking this session with Deezer…');
  try {
    const result = await api('/auth/deezer', { token: $('arlToken').value.trim() });
    $('arlToken').value = '';
    if (result.status !== 'authenticated') throw new Error('Deezer did not authenticate this token. Check the full token and try again.');
    message('accountMessage', 'Deezer connected. Session saved privately on your Mac.', true); await status();
  } catch (err) { message('accountMessage', err.message); }
  finally { $('arlToken').value = ''; button.disabled = false; }
});

function selectTab(tab, updateHash = true) {
  if (!['download', 'library', 'activity'].includes(tab)) tab = 'download';
  state.tab = tab;
  for (const name of ['download', 'library', 'activity']) { $(name + 'Panel').hidden = name !== tab; $(name + 'Tab').setAttribute('aria-selected', String(name === tab)); $(name + 'Tab').tabIndex = name === tab ? 0 : -1; }
  if (updateHash && location.hash !== '#' + tab) history.pushState(null, '', '#' + tab);
  window.scrollTo({ top: 0, behavior: 'instant' });
  if (tab === 'library') loadLibrary();
  if (tab === 'activity') loadJobs();
}
document.querySelectorAll('[data-tab]').forEach(button => {
  button.addEventListener('click', () => selectTab(button.dataset.tab));
  button.addEventListener('keydown', event => { const names = ['download', 'library', 'activity']; let i = names.indexOf(button.dataset.tab); if (event.key === 'ArrowRight') i = (i + 1) % 3; else if (event.key === 'ArrowLeft') i = (i + 2) % 3; else return; event.preventDefault(); selectTab(names[i]); $(names[i] + 'Tab').focus(); });
});
window.addEventListener('popstate', () => selectTab(location.hash.slice(1), false));
window.addEventListener('hashchange', () => selectTab(location.hash.slice(1), false));
$('viewLibrary').addEventListener('click', () => selectTab('library'));

$('pasteButton').addEventListener('click', async () => {
  try { $('sourceURL').value = await navigator.clipboard.readText(); $('sourceURL').dispatchEvent(new Event('input')); $('sourceURL').focus(); }
  catch { message('formMessage', 'Tap the link field, then use your device’s Paste command.'); $('sourceURL').focus(); }
});
$('sourceURL').addEventListener('input', () => { state.preview = null; $('preview').hidden = true; message('formMessage', ''); });
$('linkForm').addEventListener('submit', async event => {
  event.preventDefault(); const button = $('previewButton'); button.disabled = true; button.textContent = 'Finding music…'; message('formMessage', ''); $('preview').hidden = true;
  const submittedURL = $('sourceURL').value.trim();
  try {
    const result = await api('/preview', { url: submittedURL }, 100000);
    if ($('sourceURL').value.trim() !== submittedURL) return;
    state.preview = result; state.key = crypto.randomUUID();
    $('previewArt').src = result.cover || '/icon.svg'; $('previewTitle').textContent = result.title; $('previewArtist').textContent = result.artist;
    $('previewKind').textContent = `${result.source.service} ${result.source.kind}`.toUpperCase();
    const seconds = result.tracks.reduce((total, track) => total + track.duration, 0);
    $('previewMeta').textContent = `${result.total} ${result.total === 1 ? 'track' : 'tracks'} · ${Math.max(1, Math.round(seconds / 60))} min · FLAC quality 9`;
    $('previewTracks').replaceChildren(...result.tracks.map(track => { const item = document.createElement('li'); item.textContent = `${track.title} — ${track.artist}`; return item; }));
    $('previewTrackList').hidden = result.total === 1; $('previewTrackList').open = false;
    $('downloadButton').disabled = false; $('downloadButton').innerHTML = 'Save to iCloud <span aria-hidden="true">↓</span>';
    $('preview').hidden = false; setOnline(true);
  } catch (err) { state.preview = null; message('formMessage', err.message); }
  finally { button.disabled = false; button.innerHTML = 'Preview <span aria-hidden="true">↗</span>'; }
});
$('downloadButton').addEventListener('click', async () => {
  if (!state.preview) return;
  const button = $('downloadButton'); button.disabled = true; button.textContent = 'Adding to queue…';
  try { await api('/jobs', { url: state.preview.source.url, key: state.key }); button.textContent = 'Added to queue'; message('formMessage', 'Download queued on your Mac. Follow progress in Activity.', true); selectTab('activity'); }
  catch (err) { message('formMessage', err.message); button.disabled = false; button.textContent = 'Save to iCloud'; }
});

const fileArt = file => '/api/art/' + encodeURIComponent(file.id);
const fileLink = file => '/api/files/' + encodeURIComponent(file.id);
function fileRow(file) { return `<div class="file-row"><img class="cover" src="${fileArt(file)}" alt="" loading="lazy" data-fallback><div class="file-text"><strong>${e(file.title)}</strong><p>${e(file.artist || 'FLAC audio')}</p></div><span class="file-size">${(file.size / 1048576).toFixed(1)} MB</span><a class="file-download" href="${fileLink(file)}" download aria-label="Save ${e(file.title)} to this device">↓</a></div>`; }
function renderLibrary() {
  const query = $('librarySearch').value.trim().toLocaleLowerCase();
  const matching = state.files.filter(file => `${file.title} ${file.artist} ${file.name}`.toLocaleLowerCase().includes(query));
  $('libraryCount').textContent = `${state.total.toLocaleString()} saved FLAC ${state.total === 1 ? 'file' : 'files'}`;
  $('libraryFiles').innerHTML = matching.length ? matching.slice(0, state.limit).map(fileRow).join('') : `<div class="empty-state">${icon}<h2>${query ? 'No matching tracks' : 'A home for your music'}</h2><p>${query ? 'Try another title or artist.' : 'Add a Spotify or Deezer link to save your first track.'}</p></div>`;
  $('loadMore').hidden = !state.more || state.limit >= 10000;
  if (!query) $('recentFiles').innerHTML = state.files.length ? state.files.slice(0, 3).map(file => `<a class="music-tile" href="${fileLink(file)}" download aria-label="Save ${e(file.title)} to this device"><img class="cover" src="${fileArt(file)}" alt="" loading="lazy" data-fallback><div><strong>${e(file.title)}</strong><p>${e(file.artist || 'FLAC audio')}</p></div></a>`).join('') : '<div class="empty-inline">Your saved music will appear here.</div>';
}
document.addEventListener('error', event => { if (event.target instanceof HTMLImageElement && event.target.hasAttribute('data-fallback')) { event.target.removeAttribute('data-fallback'); event.target.src = '/icon.svg'; } }, true);
async function loadLibrary() {
  const request = ++state.libraryRequest;
  try { const data = await api('/library?' + new URLSearchParams({limit: state.limit, q: $('librarySearch').value})); if (request !== state.libraryRequest) return; if (!Array.isArray(data.files)) throw new Error('Library is unavailable.'); state.files = data.files; state.total = data.total; state.more = data.has_more; renderLibrary(); }
  catch (err) { if (request !== state.libraryRequest) return; for (const id of ['libraryFiles','recentFiles']) $(id).replaceChildren(Object.assign(document.createElement('p'), { className: 'message', textContent: err.message })); $('libraryCount').textContent = 'Waiting for access to your iCloud music folder.'; $('loadMore').hidden = true; }
}
let searchTimer;
$('librarySearch').addEventListener('input', () => { state.limit = 50; clearTimeout(searchTimer); searchTimer = setTimeout(loadLibrary, 200); });
$('loadMore').addEventListener('click', () => { state.limit += 50; loadLibrary(); });
$('refreshLibrary').addEventListener('click', loadLibrary);

const jobNames = { queued: 'Queued', running: 'Working', needs_auth: 'Sign-in needed', retry_wait: 'Waiting to retry', complete: 'Saved', needs_review: 'Review needed', failed: 'Failed', blocked: 'Folder access needed', canceled: 'Canceled', interrupted: 'Interrupted' };
// Still to be done: the job runs, waits its turn, or waits for a sign-in or for its next try. Your Mac continues it by itself.
const unfinished = job => ['queued', 'running', 'needs_auth', 'retry_wait'].includes(job.status);
function renderJobs(jobs) {
  const focused = document.activeElement?.closest('[data-job-action]');
  const focusKey = focused ? [focused.dataset.jobAction, focused.dataset.id] : null;
  $('queueDot').hidden = !jobs.some(unfinished);
  if (!jobs.length) { $('jobs').innerHTML = `<div class="empty-state">${icon}<h2>Nothing in the queue</h2><p>Add a link to get started. Your download history will be kept here.</p></div>`; return; }
  $('jobs').innerHTML = jobs.map(job => {
    const active = unfinished(job);
    const warning = job.status === 'needs_auth' || (!active && job.status !== 'complete');
    const date = new Date(job.created_at).toLocaleString([], { month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit' });
    const note = job.status === 'retry_wait' && job.retry_at ? `${job.message} Next try ${new Date(job.retry_at).toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' })}.` : job.message;
    return `<article class="job"><div class="job-top"><img class="cover" src="${e(job.preview.cover || '/icon.svg')}" referrerpolicy="no-referrer" alt=""><div class="job-heading"><h2>${e(job.preview.title)}</h2><p class="job-date">${e(job.preview.artist)} · ${e(date)}</p></div><span class="job-status ${warning ? 'warning' : ''}">${e(jobNames[job.status] || job.status)}</span></div><p class="job-message">${e(note)}</p><div class="job-footer"><small>${job.matched} / ${job.total} verified · FLAC</small>${active ? `<button class="secondary" data-job-action="cancel" data-id="${e(job.id)}">Cancel</button>` : warning ? `<button class="secondary" data-job-action="retry" data-id="${e(job.id)}">Retry</button>` : ''}</div>${job.files?.length ? `<details class="job-files"><summary>Saved files (${job.files.length})</summary>${job.files.map(file => `<a href="${fileLink(file)}" download>${e(file.name)} ↓</a>`).join('')}</details>` : ''}</article>`;
  }).join('');
  if (focusKey) [...document.querySelectorAll('[data-job-action]')].find(node => node.dataset.jobAction === focusKey[0] && node.dataset.id === focusKey[1])?.focus();
}
async function loadJobs() {
  try {
    const jobs = await api('/jobs', undefined, 15000);
    if (!Array.isArray(jobs)) return;
    const before = JSON.stringify(state.jobs); state.jobs = jobs;
    if (before !== JSON.stringify(jobs) || !$('jobs').children.length) { renderJobs(jobs); if (jobs.some(j => j.status === 'complete')) loadLibrary(); }
  } catch (err) { if (!$('jobs').children.length) $('jobs').replaceChildren(Object.assign(document.createElement('p'), { className: 'message', textContent: err.message })); }
}
$('jobs').addEventListener('click', async event => {
  const button = event.target.closest('[data-job-action]'); if (!button) return;
  const job = state.jobs.find(j => j.id === button.dataset.id); if (!job) return;
  button.disabled = true;
  try {
    if (button.dataset.jobAction === 'cancel') await api('/jobs/' + encodeURIComponent(job.id) + '/cancel', {});
    else { await api('/preview', { url: job.preview.source.url }, 100000); await api('/jobs', { url: job.preview.source.url, key: crypto.randomUUID() }); }
    await loadJobs();
  } catch (err) { const node = document.createElement('p'); node.className = 'message'; node.textContent = err.message; button.closest('.job').append(node); }
  finally { button.disabled = false; }
});
$('refreshJobs').addEventListener('click', loadJobs);
async function poll() { if (!document.hidden) await loadJobs(); state.poll = setTimeout(poll, state.jobs.some(j => ['queued', 'running'].includes(j.status)) ? 2500 : 15000); }
document.addEventListener('visibilitychange', () => { if (!document.hidden) { status(); loadJobs(); } });
selectTab(location.hash.slice(1), false); status(); loadLibrary(); poll();
