'use strict';
const $ = id => document.getElementById(id);
const state = { preview: null, key: '', files: [], jobs: [], limit: 50, total: 0, more: false, libraryRequest: 0, tab: 'download', poll: null, authPoll: null, online: false, listed: false, flushing: false };
const escapeHTML = value => String(value ?? '').replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
const e = escapeHTML;
const icon = '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M12 3v12m-5-5 5 5 5-5M4 16v5h16v-5"/></svg>';
document.addEventListener('pointerdown', () => document.documentElement.dataset.input = 'pointer', { passive: true });
document.addEventListener('keydown', () => document.documentElement.dataset.input = 'keyboard');

// api asks the Mac. `held` is for an answer the caller keeps: it carries the tag of that answer, and the Mac may say "unchanged" (null) in place of sending it again.
async function api(path, body, timeout = 30000, held) {
  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), timeout);
  // away marks an error that is no answer from the Mac. An error without it is the Mac's own refusal.
  const away = text => Object.assign(new Error(text), { away: true });
  try {
    const options = { signal: controller.signal, cache: 'no-store', credentials: 'same-origin', headers: {} };
    if (body !== undefined) Object.assign(options, { method: 'POST', headers: { 'Content-Type': 'application/json', 'X-GoFi-Request': '1' }, body: JSON.stringify(body) });
    if (held?.tag) options.headers['If-None-Match'] = held.tag;
    const response = await fetch('/api' + path, options);
    if (held && response.status === 304) return null;
    if (!(response.headers.get('content-type') || '').includes('application/json')) throw away('Connection needs attention. Reload to sign in, or check that your Mac is awake.');
    const data = await response.json();
    if (!response.ok) {
      // The Mac may say when a wait is over.
      const until = Date.parse(data.retry_at);
      throw Object.assign(new Error((data.error || 'Could not complete this request.') + (until ? ` Try again after ${when(until)}.` : '')), { code: data.code });
    }
    if (held) held.tag = response.headers.get('etag') || '';
    return data;
  } catch (error) {
    if (error.name === 'AbortError') throw away('Your Mac is taking longer than expected. Check Activity before retrying.');
    if (error instanceof TypeError) throw away('Cannot reach your Mac. Keep it awake and connected, then retry.');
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
$('sourceURL').addEventListener('input', () => { state.preview = null; $('preview').hidden = true; $('keepLink').hidden = true; message('formMessage', ''); });
$('linkForm').addEventListener('submit', async event => {
  event.preventDefault(); const button = $('previewButton'); button.disabled = true; button.textContent = 'Finding music…'; message('formMessage', ''); $('preview').hidden = true; $('keepLink').hidden = true;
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
  } catch (err) {
    state.preview = null; message('formMessage', err.message);
    // The link could not be looked up now. Unless the Mac says that it never takes this link, the person may keep it for later.
    $('keepLink').hidden = err.code === 'rejected' || !submittedURL.startsWith('https://') || $('sourceURL').value.trim() !== submittedURL;
  }
  finally { button.disabled = false; button.innerHTML = 'Preview <span aria-hidden="true">↗</span>'; }
});
// A link that could not be looked up is kept as it is. It is previewed and sent when the Mac can take it.
$('keepLink').addEventListener('click', () => {
  const url = $('sourceURL').value.trim();
  if ($('keepLink').hidden || !url.startsWith('https://')) return;
  keep({ url, key: crypto.randomUUID(), title: url.slice(8).split(/[?#]/)[0].slice(0, 80), artist: 'Not previewed yet', cover: '', at: new Date().toISOString() });
  $('keepLink').hidden = true; $('sourceURL').value = '';
  message('formMessage', saved ? 'Saved on this device. It is previewed and sent when your Mac can take it.' : 'This browser could not save the link. Keep this page open: it is previewed and sent when your Mac can take it.', saved);
  renderJobs();
});
$('downloadButton').addEventListener('click', async () => {
  if (!state.preview) return;
  const button = $('downloadButton'); button.disabled = true; button.textContent = 'Adding to queue…';
  const { source, title, artist, cover } = state.preview;
  const item = { url: source.url, key: state.key, title, artist, cover, at: new Date().toISOString() };
  // Written down before it is sent: if the Mac does not take it now, this device still has the request.
  keep(item); renderJobs();
  const failed = await deliver(item);
  if (!failed) { button.textContent = 'Added to queue'; message('formMessage', 'Download queued on your Mac. Follow progress in Activity.', true); selectTab('activity'); }
  else if (failed.away) { button.textContent = 'Waiting for your Mac'; message('formMessage', saved ? 'Your Mac did not answer. This download is saved on this device and is sent when your Mac answers.' : 'Your Mac did not answer. This browser could not save the download: keep this page open, and it is sent when your Mac answers.'); }
  // The Mac never takes this request as it is. The person is here and reads why: nothing is kept.
  else if (failed.code === 'rejected') { unpend(each => each.key === item.key); renderJobs(); message('formMessage', failed.message); button.disabled = false; button.textContent = 'Save to iCloud'; }
  // The Mac could not take it now. It stays on this device and goes to the Mac again later.
  else { refuse(item, failed); button.textContent = 'Saved for later'; message('formMessage', `Your Mac did not take this download: ${failed.message} ` + (saved ? 'It is saved on this device and tried again later.' : 'This browser could not save it: keep this page open, and it is tried again later.')); }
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

// Downloads the Mac has not taken yet. They are kept on this device and sent again, with the same key, until the Mac has them.
// The browser keeps one list for every open page of this site. A page changes the list as the browser holds it at that moment, never its own older copy: so no page loses what another page kept.
let saved = true; // false when this browser could not keep the list
const gone = new Set(); // keys this page took off the list
const sending = new Set(); // keys on their way to the Mac
const waits = new Map(); // key → the wait of a download the Mac refused
// stored reads the browser's list. Only what a page wrote counts: a list of entries with a link and a request key. Anything else, or a browser that gives nothing, is an empty list.
function stored() {
  try { return JSON.parse(localStorage.getItem('gofi.pending') || '[]').filter(item => typeof item?.url === 'string' && item.url.startsWith('https://') && typeof item.key === 'string' && /^[A-Za-z0-9-]{16,80}$/.test(item.key)); }
  catch { return []; }
}
let pending = stored();
// current is the list as it is now: the browser's, with what this page could not write, and without what this page took off.
function current() {
  const held = stored();
  const list = saved ? held : held.concat(pending.filter(mine => !held.some(each => each.key === mine.key)));
  return list.filter(item => !gone.has(item.key));
}
// change makes one change to the list and keeps the result. A browser that keeps nothing leaves the list in this page only. The page then says so.
function change(make) {
  pending = make(current());
  try { localStorage.setItem('gofi.pending', JSON.stringify(pending)); saved = true; } catch { saved = false; }
}
// keep puts a download on the list.
function keep(item) { gone.delete(item.key); change(list => [...list, item]); }
// unpend reads the list again and takes the downloads for which `done` holds off it.
function unpend(done) {
  pending = current();
  const out = pending.filter(done);
  if (!out.length) return; // Nothing changes: nothing is written.
  for (const item of out) gone.add(item.key);
  change(rest => rest);
}
// Another open page changed the list: this page shows it at once.
window.addEventListener('storage', () => { pending = current(); renderJobs(); });
// send asks the Mac to queue one download. It returns nothing when the Mac has it, else the error.
async function send(item) {
  const request = { url: item.url, key: item.key };
  try {
    try { await api('/jobs', request); }
    catch (err) {
      if (err.code !== 'preview_required') throw err;
      // The Mac keeps a preview for half an hour. It looks the link up again, then gets the same request.
      await api('/preview', { url: item.url }, 100000);
      await api('/jobs', request);
    }
  } catch (err) { return err; }
}
// deliver sends one download and, once the Mac has it, takes it off this device's list. It returns nothing, or why the Mac does not have it.
async function deliver(item) {
  sending.add(item.key);
  const failed = await send(item);
  sending.delete(item.key);
  if (failed) return failed;
  unpend(each => each.key === item.key); renderJobs();
}
// refuse keeps a download that the Mac answered with a refusal. One that can pass is sent again after a wait: a minute, five minutes, then every half hour. One that the Mac never takes stays listed with the reason until the person removes it.
function refuse(item, failed) {
  const final = failed.code === 'rejected';
  if (!final) {
    const wait = waits.get(item.key) || { tries: 0 };
    waits.set(item.key, wait);
    wait.waiting = true;
    setTimeout(() => { wait.waiting = false; }, [60000, 300000][wait.tries++] || 1800000);
  }
  change(list => list.map(each => (each.key !== item.key ? each : final ? { ...each, error: failed.message, final } : { ...each, error: failed.message })));
  renderJobs();
}
// flush sends what waits on this device, oldest first. It runs when the Mac has just answered, one run at a time.
async function flush() {
  if (state.flushing) return;
  state.flushing = true;
  try {
    let sent = false;
    for (const item of [...pending]) {
      if (!pending.some(each => each.key === item.key) || item.final || sending.has(item.key) || waits.get(item.key)?.waiting) continue;
      const failed = await deliver(item);
      if (!failed) sent = true;
      else if (failed.away) break; // The Mac went away: the rest waits for it too.
      else refuse(item, failed);
    }
    // The list is read again while this run still has its turn, so that reading it sends nothing twice.
    if (sent) await loadJobs();
  } finally { state.flushing = false; }
}

const jobNames = { queued: 'Queued', running: 'Working', needs_auth: 'Sign-in needed', retry_wait: 'Waiting to retry', complete: 'Saved', needs_review: 'Review needed', failed: 'Failed', blocked: 'Folder access needed', canceled: 'Canceled', interrupted: 'Interrupted' };
// Still to be done: the job runs, waits its turn, or waits for a sign-in or for its next try. Your Mac continues it by itself.
const unfinished = job => ['queued', 'running', 'needs_auth', 'retry_wait'].includes(job.status);
const when = time => new Date(time).toLocaleString([], { month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit' });
function pendingCard(item) {
  const note = item.final ? `Your Mac cannot take this download: ${item.error}` : item.error ? `Your Mac did not take this download: ${item.error} It is tried again later.` : saved ? 'Saved on this device. It is sent when your Mac answers.' : 'This browser could not save this download. Keep this page open: it is sent when your Mac answers.';
  return `<article class="job"><div class="job-top"><img class="cover" src="${e(item.cover || '/icon.svg')}" referrerpolicy="no-referrer" alt=""><div class="job-heading"><h2>${e(item.title)}</h2><p class="job-date">${e(item.artist)} · ${e(when(item.at))}</p></div><span class="job-status ${item.error ? 'warning' : ''}">Pending</span></div><p class="job-message">${e(note)}</p><div class="job-footer"><small>Not on your Mac yet</small><button class="secondary" data-job-action="forget" data-id="${e(item.key)}">Remove</button></div></article>`;
}
// The saved files of a job are read when the person opens their list, and kept while the job stays as it is.
const opened = new Set(); // the jobs whose list of files is open
const filesOf = new Map(); // job ID → what was read for it: { at: the job's change time, files or error }
const read = job => { const kept = filesOf.get(job.id); return kept?.at === job.updated_at ? kept : {}; };
function filesList(job) {
  // An older Mac sends the files with the job list.
  const count = job.file_count ?? job.files?.length;
  if (!count) return '';
  const open = opened.has(job.id);
  const { files = job.files, error } = read(job);
  const inside = !open ? '' : files ? files.map(file => `<a href="${fileLink(file)}" download>${e(file.name)} ↓</a>`).join('') : `<p class="job-message">${e(error || 'Reading the list of files…')}</p>`;
  return `<details class="job-files"${open ? ' open' : ''}><summary data-job-action="files" data-id="${e(job.id)}">Saved files (${count})</summary>${inside}</details>`;
}
// showFiles reads the files of a job whose list is open.
async function showFiles(id) {
  const job = state.jobs.find(each => each.id === id);
  if (!job || job.files) return;
  // Files that are read, or on their way, are not asked for again. A read that failed is.
  const kept = read(job);
  if (kept.at && !kept.error) return;
  const reading = { at: job.updated_at };
  filesOf.set(id, reading);
  try { reading.files = (await api('/jobs/' + encodeURIComponent(id))).files; }
  catch (err) { reading.error = err.message; }
  renderJobs();
}
function renderJobs() {
  const jobs = state.jobs;
  const focused = document.activeElement?.closest('[data-job-action]');
  const focusKey = focused ? [focused.dataset.jobAction, focused.dataset.id] : null;
  $('queueDot').hidden = !pending.length && !jobs.some(unfinished);
  if (!jobs.length && !pending.length) {
    // Until the Mac's list has been read once, the page does not know that the queue is empty.
    if (state.listed) $('jobs').innerHTML = `<div class="empty-state">${icon}<h2>Nothing in the queue</h2><p>Add a link to get started. Your download history will be kept here.</p></div>`;
    else $('jobs').replaceChildren();
    return;
  }
  // Newest first, as the Mac lists its jobs. What waits on this device is newer than all of them.
  $('jobs').innerHTML = [...pending].reverse().map(pendingCard).join('') + jobs.map(job => {
    const active = unfinished(job);
    const warning = job.status === 'needs_auth' || (!active && job.status !== 'complete');
    const date = when(job.created_at);
    const note = job.status === 'retry_wait' && job.retry_at ? `${job.message} Next try ${new Date(job.retry_at).toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' })}.` : job.message;
    return `<article class="job"><div class="job-top"><img class="cover" src="${e(job.preview.cover || '/icon.svg')}" referrerpolicy="no-referrer" alt=""><div class="job-heading"><h2>${e(job.preview.title)}</h2><p class="job-date">${e(job.preview.artist)} · ${e(date)}</p></div><span class="job-status ${warning ? 'warning' : ''}">${e(jobNames[job.status] || job.status)}</span></div><p class="job-message">${e(note)}</p><div class="job-footer"><small>${job.matched} / ${job.total} verified · FLAC</small>${active ? `<button class="secondary" data-job-action="cancel" data-id="${e(job.id)}">Cancel</button>` : warning ? `<button class="secondary" data-job-action="retry" data-id="${e(job.id)}">Retry</button>` : ''}</div>${filesList(job)}</article>`;
  }).join('');
  if (focusKey) [...document.querySelectorAll('[data-job-action]')].find(node => node.dataset.jobAction === focusKey[0] && node.dataset.id === focusKey[1])?.focus();
}
const listTag = { tag: '' }; // names the job list the page holds
async function loadJobs() {
  try {
    const first = !state.listed;
    // An answer without a list: the Mac's list is still the one the page holds.
    const jobs = await api('/jobs', undefined, 15000, listTag) ?? state.jobs;
    if (!Array.isArray(jobs)) return;
    const before = JSON.stringify([state.jobs, pending]); state.jobs = jobs; state.listed = true;
    // What the Mac lists, it has: there is nothing more to send for it. Another page may have kept a download, or sent one: the list is read again here.
    unpend(item => jobs.some(job => job.key === item.key));
    if (first || before !== JSON.stringify([jobs, pending])) {
      renderJobs();
      // An open list of files follows its job.
      for (const id of opened) showFiles(id);
      if (jobs.some(j => j.status === 'complete')) loadLibrary();
    }
    flush();
  } catch (err) { if (!$('jobs').children.length) $('jobs').replaceChildren(Object.assign(document.createElement('p'), { className: 'message', textContent: err.message })); }
}
$('jobs').addEventListener('click', async event => {
  const button = event.target.closest('[data-job-action]'); if (!button) return;
  const action = button.dataset.jobAction;
  if (action === 'forget') { unpend(item => item.key === button.dataset.id); renderJobs(); return; }
  if (action === 'files') {
    // The page opens and closes the list itself, so that a list that is drawn again stays as the person left it.
    event.preventDefault();
    if (!opened.delete(button.dataset.id)) { opened.add(button.dataset.id); showFiles(button.dataset.id); }
    renderJobs(); return;
  }
  const job = state.jobs.find(j => j.id === button.dataset.id); if (!job) return;
  button.disabled = true;
  try {
    // Retry continues the same job on the Mac: what it has saved is not fetched again.
    await api('/jobs/' + encodeURIComponent(job.id) + (action === 'cancel' ? '/cancel' : '/retry'), {});
    await loadJobs();
  } catch (err) { const node = document.createElement('p'); node.className = 'message'; node.textContent = err.message; button.closest('.job').append(node); }
  finally { button.disabled = false; }
});
$('refreshJobs').addEventListener('click', loadJobs);
async function poll() { if (!document.hidden) await loadJobs(); state.poll = setTimeout(poll, state.jobs.some(j => ['queued', 'running'].includes(j.status)) ? 2500 : 15000); }
// Back in view or back on the network: look at the Mac again. A list that arrives sends what waits on this device.
const look = () => { status(); loadJobs(); };
document.addEventListener('visibilitychange', () => { if (!document.hidden) look(); });
window.addEventListener('online', look);
// What waits on this device is shown at once, before the Mac has answered.
renderJobs(); selectTab(location.hash.slice(1), false); status(); loadLibrary(); poll();
