// Tests for web/companion/app.js. The page script runs in a stand-in browser:
// enough DOM for the script, a scripted /api, a stored-values box and timers
// that only fire when a test says so. Started by page_test.go.
import { readFileSync } from 'node:fs';
import { randomUUID } from 'node:crypto';
import { test } from 'node:test';
import assert from 'node:assert/strict';
import vm from 'node:vm';

const source = readFileSync(new URL('../../../web/companion/app.js', import.meta.url), 'utf8');

class Node {
  constructor(id = '') {
    Object.assign(this, { id, dataset: {}, listeners: {}, kids: [], html: '', attrs: {}, hidden: false, value: '', textContent: '', disabled: false, open: false });
    const names = new Set();
    this.classList = { toggle: (name, on) => (on ? names.add(name) : names.delete(name)), contains: name => names.has(name) };
  }
  addEventListener(type, fn) { (this.listeners[type] ||= []).push(fn); }
  dispatchEvent(event) { for (const fn of this.listeners[event.type] || []) fn(event); return true; }
  replaceChildren(...kids) { this.kids = kids; this.html = ''; }
  append(...kids) { this.kids.push(...kids); }
  set innerHTML(value) { this.html = String(value); this.kids = []; }
  get innerHTML() { return this.html; }
  get children() { return { length: this.html ? 1 : this.kids.length }; }
  setAttribute(name, value) { this.attrs[name] = String(value); }
  removeAttribute(name) { delete this.attrs[name]; }
  hasAttribute(name) { return name in this.attrs; }
  getBoundingClientRect() { return { left: 0, right: 0, top: 0, bottom: 0 }; }
  showModal() { this.open = true; }
  close() { this.open = false; }
  focus() {}
  closest() { return null; }
}

const tick = () => new Promise(resolve => setImmediate(resolve));
export async function settle() { for (let i = 0; i < 20; i++) await tick(); }

// boot loads the page. `api(method, path, body, headers)` answers each call
// with { status, body } (or just the body), or with 'offline'. `stored` is what
// the browser kept from earlier visits; `storageFull` is a browser that keeps nothing.
export async function boot({ api, stored = {}, hash = '', storageFull = false }) {
  const nodes = new Map();
  const $ = id => { if (!nodes.has(id)) nodes.set(id, new Node(id)); return nodes.get(id); };
  for (const tab of ['download', 'library', 'activity']) $(tab + 'Tab').dataset.tab = tab;
  const document = Object.assign(new Node('document'), {
    getElementById: $, hidden: false, activeElement: null, documentElement: new Node('html'),
    createElement: () => new Node(), createTextNode: text => ({ text }),
    querySelectorAll: selector => (selector === '[data-tab]' ? ['download', 'library', 'activity'].map(tab => $(tab + 'Tab')) : []),
  });
  const window = Object.assign(new Node('window'), { scrollTo() {} });
  const storage = new Map(Object.entries(stored));
  const localStorage = { getItem: key => (storage.has(key) ? storage.get(key) : null), setItem: (key, value) => { if (storageFull) throw new Error('QuotaExceededError'); storage.set(key, String(value)); }, removeItem: key => { storage.delete(key); } };
  const timers = [];
  let timerID = 0;
  const calls = [];
  const context = vm.createContext({
    document, window, localStorage, console, AbortController, URLSearchParams,
    location: { hash }, history: { pushState() {} }, navigator: { onLine: true, clipboard: { readText: async () => '' } },
    crypto: { randomUUID }, HTMLImageElement: class {}, Event: class { constructor(type) { this.type = type; } },
    setTimeout: (fn, ms) => { timers.push({ id: ++timerID, fn, ms }); return timerID; },
    clearTimeout: id => { const at = timers.findIndex(timer => timer.id === id); if (at >= 0) timers.splice(at, 1); },
  });
  context.fetch = async (url, options = {}) => {
    const call = { method: options.method || 'GET', path: url.replace(/^\/api/, ''), body: options.body ? JSON.parse(options.body) : undefined, headers: options.headers || {} };
    calls.push(call);
    // The page gives up on a slow answer by aborting the request.
    const givenUp = new Promise((_, reject) => options.signal?.addEventListener('abort', () => reject(Object.assign(new Error('The request was aborted.'), { name: 'AbortError' }))));
    let answer = await Promise.race([api(call.method, call.path, call.body, call.headers), givenUp]);
    // The page tells a network failure by its type, so it must come from the page's own world.
    if (answer === 'offline') throw vm.runInContext('new TypeError("Failed to fetch")', context);
    // A job has a status of its own, a word: only a number makes an answer a { status, body }.
    if (answer === undefined || typeof answer.status !== 'number') answer = { status: 200, body: answer };
    const headers = { 'content-type': answer.body === undefined ? null : 'application/json', ...(answer.headers || {}) };
    return { status: answer.status, ok: answer.status >= 200 && answer.status < 300, headers: { get: name => headers[name.toLowerCase()] ?? null }, json: async () => answer.body };
  };
  vm.runInContext(source, context, { filename: 'app.js' });
  await settle();
  return {
    $, calls, timers, storage, document, window,
    // fire runs the page's listeners for an event, then lets the page finish.
    async fire(target, type, event = {}) { for (const fn of target.listeners[type] || []) fn({ type, target, preventDefault() {}, ...event }); await settle(); },
    // clickJob presses a button inside the job list. It says whether the page took the press for itself.
    async clickJob(action, id) {
      const button = { dataset: { jobAction: action, id }, disabled: false, closest: selector => (selector === '[data-job-action]' ? button : new Node()) };
      let taken = false;
      await this.fire($('jobs'), 'click', { target: button, preventDefault() { taken = true; } });
      return taken;
    },
    // runTimer fires the newest waiting timer with this delay, as the browser would later.
    async runTimer(ms) { const at = timers.findLastIndex(timer => timer.ms === ms); assert(at >= 0, `no timer of ${ms} ms is waiting`); const [timer] = timers.splice(at, 1); timer.fn(); await settle(); },
    sent: (method, path) => calls.filter(call => call.method === method && call.path === path),
  };
}

export function job(fields) {
  return { id: 'job', key: 'key-0000-0000-0000', status: 'queued', message: '', matched: 0, total: 1, file_count: 0, created_at: '2026-12-06T12:00:00Z', updated_at: '2026-12-06T12:00:00Z',
    preview: { title: 'Song', artist: 'Artist', cover: '', total: 1, source: { service: 'deezer', kind: 'track', id: '1', url: 'https://www.deezer.com/track/1' } }, ...fields };
}

// A Mac that is up, signed in, with this job list.
export function mac(jobs, more = () => undefined) {
  return (method, path, body, headers) => {
    const special = more(method, path, body, headers);
    if (special !== undefined) return special;
    if (path === '/health') return { online: true };
    if (path === '/status') return { online: true, checking: false, auth: { deezer: { status: 'authenticated', lossless: true }, spotify: { status: 'authenticated' } } };
    if (path.startsWith('/library')) return { files: [], total: 0, matches: 0, has_more: false };
    if (method === 'GET' && path === '/jobs') return typeof jobs === 'function' ? jobs() : jobs;
    return { status: 404, body: { error: 'Not found.' } };
  };
}

// card returns the part of the job list that shows one job.
export function card(page, title) {
  const found = page.$('jobs').innerHTML.split('<article').filter(part => part.includes(`<h2>${title}</h2>`));
  assert.equal(found.length, 1, `the list shows "${title}" ${found.length} times`);
  return found[0];
}

test('a job that waits for sign-in or for the next try says so and can be canceled', async () => {
  const waiting = [
    job({ id: 'a', status: 'needs_auth', message: 'Deezer sign-in needed.', retry_at: '2026-12-06T12:15:00Z', preview: { ...job().preview, title: 'Held' } }),
    job({ id: 'b', status: 'retry_wait', message: 'Deezer could not be reached.', retry_at: '2026-12-06T12:30:00Z', preview: { ...job().preview, title: 'Later' } }),
  ];
  const page = await boot({ api: mac(waiting) });
  // A sign-in needs the person, so it stands out. When the Mac looks again is not theirs to wait for.
  assert.match(card(page, 'Held'), /Sign-in needed/);
  assert.match(card(page, 'Held'), /job-status warning/);
  assert.doesNotMatch(card(page, 'Held'), /Next try/);
  // A wait for the next try needs nobody. It says when.
  assert.match(card(page, 'Later'), /Waiting to retry/);
  assert.doesNotMatch(card(page, 'Later'), /job-status warning/);
  assert.match(card(page, 'Later'), /Deezer could not be reached\. Next try /);
  for (const title of ['Held', 'Later']) {
    assert.match(card(page, title), /data-job-action="cancel"/);
    // The old Retry made a second job. A waiting job continues by itself.
    assert.doesNotMatch(card(page, title), /data-job-action="retry"/);
  }
  assert.equal(page.$('queueDot').hidden, false, 'the activity dot shows waiting work');
});

// A list from an older build may hold a wait without its time.
test('a wait whose next try is unknown shows its reason and no time', async () => {
  const page = await boot({ api: mac([job({ status: 'retry_wait', message: 'Deezer could not be reached.' })]) });
  assert.match(card(page, 'Song'), /<p class="job-message">Deezer could not be reached\.<\/p>/);
});

test('a blocked job is about folder access, and a finished list shows no waiting work', async () => {
  const done = [
    job({ id: 'a', status: 'blocked', message: 'Your Mac cannot open the iCloud music folder.', preview: { ...job().preview, title: 'Stuck' } }),
    job({ id: 'b', status: 'complete', message: 'Saved to iCloud.', preview: { ...job().preview, title: 'Done' } }),
  ];
  const page = await boot({ api: mac(done) });
  assert.match(card(page, 'Stuck'), /Folder access needed/);
  assert.match(card(page, 'Stuck'), /data-job-action="retry"/);
  assert.doesNotMatch(card(page, 'Done'), /data-job-action/);
  assert.equal(page.$('queueDot').hidden, true, 'nothing is waiting');
});

// Retry continues the same job. A download is kept on this device until the Mac has it.

const fresh = { source: { service: 'deezer', kind: 'track', id: '9', url: 'https://www.deezer.com/track/9' }, title: 'Fresh', artist: 'Artist', cover: 'https://cdn.example/fresh.jpg', total: 1, tracks: [{ id: '9', title: 'Fresh', artist: 'Artist', duration: 200 }] };
const keptKey = 'kept-0000-0000-0001';
const kept = fields => ({ url: fresh.source.url, key: keptKey, title: 'Fresh', artist: 'Artist', cover: '', at: '2026-12-06T12:00:00Z', ...fields });
const waitingOnThisDevice = (...items) => ({ 'gofi.pending': JSON.stringify(items) });
const pendingIn = page => JSON.parse(page.storage.get('gofi.pending') || '[]');
const freshJob = fields => job({ preview: { ...job().preview, title: 'Fresh' }, ...fields });
const posts = page => page.calls.filter(call => call.method === 'POST').map(call => [call.path, call.body]);

// save previews a link and presses Save to iCloud, as a person does.
async function save(page) {
  page.$('sourceURL').value = fresh.source.url;
  await page.fire(page.$('linkForm'), 'submit');
  await page.fire(page.$('downloadButton'), 'click');
}
// A Mac that previews the link and answers the download request with `answer`.
const taking = (jobs, answer) => mac(jobs, (method, path, body) => {
  if (method === 'POST' && path === '/preview') return fresh;
  if (method === 'POST' && path === '/jobs') return answer(body);
});
const accepted = body => ({ status: 202, body: freshJob({ key: body.key }) });
const full = () => ({ status: 429, body: { error: 'Queue is full. Wait for a download to finish.' } });

test('Retry continues the same job: no second preview and no new request', async () => {
  const stopped = [job({ status: 'interrupted', message: 'Download interrupted.' })];
  const page = await boot({ api: mac(stopped, (method, path) => (method === 'POST' && path === '/jobs/job/retry' ? { status: 200, body: job() } : undefined)) });
  const loads = page.sent('GET', '/jobs').length;
  await page.clickJob('retry', 'job');
  assert.deepEqual(posts(page), [['/jobs/job/retry', {}]]);
  assert.equal(page.sent('GET', '/jobs').length, loads + 1, 'the list is read again');
});

test('a download is written down on this device before it is sent', async () => {
  let written;
  const page = await boot({ api: taking([], body => { written = pendingIn(page); return accepted(body); }) });
  await save(page);
  const [sent] = page.sent('POST', '/jobs');
  // The Mac refuses anything but these two fields.
  assert.deepEqual(Object.keys(sent.body).sort(), ['key', 'url']);
  assert.deepEqual(written.map(item => [item.url, item.key, item.title]), [[fresh.source.url, sent.body.key, 'Fresh']]);
  assert.deepEqual(pendingIn(page), [], 'the Mac has it: nothing waits on this device');
  assert.match(page.$('formMessage').textContent, /queued on your Mac/);
});

test('when the Mac cannot be reached the download stays on this device and is shown as pending', async () => {
  const page = await boot({ api: taking([], () => 'offline') });
  await save(page);
  assert.deepEqual(pendingIn(page).map(item => item.title), ['Fresh']);
  assert.match(card(page, 'Fresh'), /Pending/);
  assert.match(card(page, 'Fresh'), /Saved on this device/);
  assert.match(card(page, 'Fresh'), /data-job-action="forget"/);
  assert.match(card(page, 'Fresh'), /Artist · /);
  assert.match(card(page, 'Fresh'), /src="https:\/\/cdn\.example\/fresh\.jpg"/);
  // Nothing went wrong on the Mac, and the card says when the person asked.
  assert.doesNotMatch(card(page, 'Fresh'), /job-status warning|Invalid Date/);
  assert.equal(page.$('queueDot').hidden, false, 'the activity dot shows it');
  assert.match(page.$('formMessage').textContent, /saved on this device/i);
  assert.equal(page.$('downloadButton').disabled, true, 'a second tap cannot make a second request');
});

test('a refusal while the person is watching is shown at once and nothing is kept', async () => {
  const page = await boot({ api: taking([], full) });
  await save(page);
  assert.equal(page.$('formMessage').textContent, 'Queue is full. Wait for a download to finish.');
  assert.deepEqual(pendingIn(page), []);
  assert.doesNotMatch(page.$('jobs').innerHTML, /Fresh/);
  assert.equal(page.$('downloadButton').disabled, false);
});

test('a pending download is sent again with the same key when the page opens', async () => {
  let jobs = [];
  const page = await boot({ stored: waitingOnThisDevice(kept()), api: taking(() => jobs, body => { jobs = [freshJob({ key: body.key })]; return { status: 202, body: jobs[0] }; }) });
  assert.deepEqual(posts(page), [['/jobs', { url: fresh.source.url, key: keptKey }]]);
  assert.deepEqual(pendingIn(page), []);
  // Shown once, as the Mac's own job.
  assert.match(card(page, 'Fresh'), /Queued/);
});

test('a pending download is shown while the Mac is away and sent when the device is back online', async () => {
  let up = false;
  const page = await boot({ stored: waitingOnThisDevice(kept()), api: (...call) => (up ? taking([], accepted)(...call) : 'offline') });
  assert.match(card(page, 'Fresh'), /Pending/);
  assert.equal(page.$('queueDot').hidden, false);
  assert.deepEqual(posts(page), [], 'nothing is sent to a Mac that does not answer');
  up = true;
  await page.fire(page.window, 'online');
  assert.deepEqual(posts(page), [['/jobs', { url: fresh.source.url, key: keptKey }]]);
  assert.deepEqual(pendingIn(page), []);
});

test('a pending download is sent when the Mac answers again, without any reload', async () => {
  let up = false;
  const page = await boot({ stored: waitingOnThisDevice(kept()), api: (...call) => (up ? taking([], accepted)(...call) : 'offline') });
  up = true;
  await page.runTimer(15000); // The page looks at the Mac's list again.
  assert.deepEqual(posts(page), [['/jobs', { url: fresh.source.url, key: keptKey }]]);
  assert.deepEqual(pendingIn(page), []);
});

test('when the Mac wants a fresh preview the page previews again and sends the same key', async () => {
  let previewed = false;
  const page = await boot({ stored: waitingOnThisDevice(kept()), api: mac([], (method, path, body) => {
    if (method === 'POST' && path === '/preview') { previewed = true; return fresh; }
    if (method === 'POST' && path === '/jobs') return previewed ? accepted(body) : { status: 422, body: { error: 'Preview this link again before downloading.', code: 'preview_required' } };
  }) });
  const request = { url: fresh.source.url, key: keptKey };
  assert.deepEqual(posts(page), [['/jobs', request], ['/preview', { url: fresh.source.url }], ['/jobs', request]]);
  assert.deepEqual(pendingIn(page), []);
});

test('a pending download the Mac already has is not sent again', async () => {
  const page = await boot({ stored: waitingOnThisDevice(kept()), api: taking([freshJob({ key: keptKey })], accepted) });
  assert.deepEqual(posts(page), []);
  assert.deepEqual(pendingIn(page), []);
  assert.match(card(page, 'Fresh'), /Queued/);
});

test('a re-send the Mac refuses stays listed with the reason, waits before its next try and can be removed', async () => {
  const page = await boot({ stored: waitingOnThisDevice(kept()), api: taking([], full) });
  assert.match(card(page, 'Fresh'), /Your Mac did not take this download: Queue is full\./);
  assert.match(card(page, 'Fresh'), /job-status warning/);
  assert.equal(pendingIn(page)[0].error, 'Queue is full. Wait for a download to finish.', 'the reason is kept with it');
  assert.equal(posts(page).length, 1);
  await page.runTimer(15000);
  assert.equal(posts(page).length, 1, 'the next look at the Mac does not send it again at once');
  // Each wait is longer than the one before: a minute, five minutes, then half an hour every time.
  for (const [wait, next, sent] of [[60000, 300000, 2], [300000, 1800000, 3], [1800000, 1800000, 4]]) {
    await page.runTimer(wait);
    await page.runTimer(15000);
    assert.equal(posts(page).length, sent);
    assert.equal(page.timers.filter(timer => timer.ms === next).length, 1, `after a wait of ${wait} ms the next one is ${next} ms`);
  }
  assert.deepEqual(pendingIn(page).map(item => item.key), [keptKey], 'it is still kept');
  await page.clickJob('forget', keptKey);
  assert.deepEqual(pendingIn(page), []);
  assert.doesNotMatch(page.$('jobs').innerHTML, /Fresh/);
});

test('a kept refusal still shows its reason when the page opens while the Mac is away', async () => {
  const page = await boot({ stored: waitingOnThisDevice(kept({ error: 'Queue is full.' })), api: () => 'offline' });
  assert.match(card(page, 'Fresh'), /Your Mac did not take this download: Queue is full\./);
});

const other = kept({ key: 'kept-0000-0000-0002', url: 'https://www.deezer.com/track/10', title: 'Other' });

test('pending downloads go oldest first, and wait behind a Mac that stopped answering', async () => {
  const third = kept({ key: 'kept-0000-0000-0003', url: 'https://www.deezer.com/track/11', title: 'Third' });
  let up = true;
  const page = await boot({ stored: waitingOnThisDevice(kept(), other, third), api: taking([job()], body => { if (!up) return 'offline'; up = false; return accepted(body); }) });
  // The second finds the Mac gone. Until the Mac answers again the third is not tried, and the second not a second time.
  assert.deepEqual(posts(page).map(([, body]) => body.key), [keptKey, other.key]);
  assert.deepEqual(pendingIn(page).map(item => item.key), [other.key, third.key]);
  assert.match(card(page, 'Other'), /Pending/);
  // Newest first, and what waits on this device above what the Mac has.
  const html = page.$('jobs').innerHTML;
  const place = title => html.indexOf(`<h2>${title}</h2>`);
  assert.ok(place('Third') >= 0 && place('Third') < place('Other') && place('Other') < place('Song'), 'the order is Third, Other, Song');
});

test('a pending download that is removed while another is on its way is not sent', async () => {
  let answer;
  const page = await boot({ stored: waitingOnThisDevice(kept(), other), api: taking([], body => new Promise(resolve => { answer = () => resolve(accepted(body)); })) });
  await page.clickJob('forget', other.key); // The first is still on its way.
  answer();
  await settle();
  assert.deepEqual(posts(page).map(([, body]) => body.key), [keptKey]);
  assert.deepEqual(pendingIn(page), []);
});

test('a pending download is sent when the person comes back to the page', async () => {
  let up = false;
  const page = await boot({ stored: waitingOnThisDevice(kept()), api: (...call) => (up ? taking([], accepted)(...call) : 'offline') });
  up = true;
  const loads = page.sent('GET', '/jobs').length;
  page.document.hidden = true;
  await page.fire(page.document, 'visibilitychange');
  assert.equal(page.sent('GET', '/jobs').length, loads, 'a page out of view asks nothing');
  page.document.hidden = false;
  await page.fire(page.document, 'visibilitychange');
  assert.deepEqual(posts(page), [['/jobs', { url: fresh.source.url, key: keptKey }]]);
});

test('a stored value that is no list is ignored', async () => {
  for (const stored of ['not json', '{"url":"x"}', '"text"', '7']) {
    const page = await boot({ stored: { 'gofi.pending': stored }, api: taking([], accepted) });
    assert.deepEqual(posts(page), [], stored);
    assert.match(page.$('jobs').innerHTML, /Nothing in the queue/, stored);
  }
});

test('stored entries the page did not write are skipped, and the rest is still sent', async () => {
  const link = fresh.source.url;
  const strange = [null, 'text', { url: 5, key: 'kept-0000-0000-0011' }, { url: [link], key: 'kept-0000-0000-0012' }, { url: 'javascript:alert(1)', key: 'kept-0000-0000-0013' }, { url: 'http://www.deezer.com/track/9', key: 'kept-0000-0000-0014' },
    { url: link }, { url: link, key: 1234567890123456 }, { url: link, key: 'k'.repeat(15) }, { url: link, key: 'k'.repeat(81) }, { url: link, key: 'kept_0000_0000_0015' }];
  const page = await boot({ stored: waitingOnThisDevice(...strange, kept()), api: taking([], accepted) });
  assert.deepEqual(posts(page), [['/jobs', { url: link, key: keptKey }]]);
});

test('what a pending download shows is text, never markup', async () => {
  const page = await boot({ stored: waitingOnThisDevice(kept({ title: '<img src=x onerror=alert(1)>', artist: '<b>x</b>', cover: '"><script>alert(1)</script>', error: '<i>no</i>' })), api: () => 'offline' });
  const html = page.$('jobs').innerHTML;
  assert.doesNotMatch(html, /<img src=x|<b>x<\/b>|<script>|<i>no<\/i>/);
  assert.match(html, /&lt;img src=x onerror=alert\(1\)&gt;/);
});

test('a browser that keeps nothing still sends the download when the Mac is back', async () => {
  let up = false;
  const page = await boot({ storageFull: true, api: (...call) => (up || call[1] === '/preview' || call[0] === 'GET' ? taking([], body => (up ? accepted(body) : 'offline'))(...call) : 'offline') });
  await save(page);
  assert.match(card(page, 'Fresh'), /Pending/);
  // The page says where the download really is: only in this open page.
  assert.match(card(page, 'Fresh'), /Keep this page open/);
  assert.doesNotMatch(card(page, 'Fresh'), /Saved on this device/);
  assert.match(page.$('formMessage').textContent, /keep this page open/i);
  assert.doesNotMatch(page.$('formMessage').textContent, /saved on this device/i);
  up = true;
  await page.fire(page.window, 'online');
  assert.equal(page.sent('POST', '/jobs').length, 2);
  assert.doesNotMatch(page.$('jobs').innerHTML, /Pending/);
});

test('a Mac that is too slow to answer keeps the download on this device', async () => {
  const page = await boot({ api: taking([], () => new Promise(() => {})) });
  await save(page);
  await page.runTimer(30000); // The page stops waiting for this answer.
  assert.deepEqual(pendingIn(page).map(item => item.title), ['Fresh']);
  assert.match(card(page, 'Fresh'), /Saved on this device/);
  assert.match(page.$('formMessage').textContent, /saved on this device/i);
});

// With an expired sign-in the network answers with its sign-in page, not with the Mac's answer.
test('a sign-in page in place of the Mac keeps the download on this device', async () => {
  const page = await boot({ api: taking([], () => ({ status: 200, body: undefined })) });
  await save(page);
  assert.deepEqual(pendingIn(page).map(item => item.title), ['Fresh']);
  assert.match(card(page, 'Fresh'), /Saved on this device/);
  assert.equal(page.timers.filter(timer => timer.ms === 60000).length, 0, 'this is no refusal: nothing waits a minute');
});

test('a download on its way to the Mac is not sent a second time by the next look at the Mac', async () => {
  let answer;
  const page = await boot({ api: taking([], body => new Promise(resolve => { answer = () => resolve(accepted(body)); })) });
  await save(page); // The Mac takes its time.
  await page.runTimer(15000); // Meanwhile the page looks at the Mac's list.
  assert.equal(page.sent('POST', '/jobs').length, 1);
  answer();
  await settle();
  assert.deepEqual(pendingIn(page), []);
  assert.match(page.$('formMessage').textContent, /queued on your Mac/);
});

test('removing the last pending download while the Mac is away does not say that the queue is empty', async () => {
  const page = await boot({ stored: waitingOnThisDevice(kept()), api: () => 'offline' });
  await page.clickJob('forget', keptKey);
  assert.deepEqual(pendingIn(page), []);
  assert.doesNotMatch(page.$('jobs').innerHTML, /Fresh|Nothing in the queue/);
  await page.runTimer(15000); // The next look at the Mac fails too, and the list says so.
  assert.equal(page.$('jobs').kids[0]?.textContent, 'Cannot reach your Mac. Keep it awake and connected, then retry.');
});

test('Cancel stops the job on the Mac', async () => {
  const page = await boot({ api: mac([job({ status: 'running' })], (method, path) => (method === 'POST' && path === '/jobs/job/cancel' ? { status: 200, body: job({ status: 'canceled' }) } : undefined)) });
  const loads = page.sent('GET', '/jobs').length;
  await page.clickJob('cancel', 'job');
  assert.deepEqual(posts(page), [['/jobs/job/cancel', {}]]);
  assert.equal(page.sent('GET', '/jobs').length, loads + 1, 'the list is read again');
});

// The job list is a short one. The Mac sends it again only when it changed, and the files of a job only when asked.

// A Mac that tags its job list. `now()` gives the list and its tag; a page that names that tag is told "unchanged".
const tagging = (now, more = () => undefined) => mac([], (method, path, body, headers) => {
  const special = more(method, path, body, headers);
  if (special !== undefined || method !== 'GET' || path !== '/jobs') return special;
  const { tag, jobs } = now();
  return headers['If-None-Match'] === tag ? { status: 304 } : { status: 200, body: jobs, headers: { etag: tag } };
});
const lists = page => page.sent('GET', '/jobs');
const named = call => call.headers['If-None-Match'];
const refresh = page => page.fire(page.$('refreshJobs'), 'click');
const reads = page => page.sent('GET', '/jobs/job').length;
const savedJob = fields => job({ status: 'complete', message: 'Saved to iCloud.', ...fields });
const one = { id: 'f1', name: 'Artist - One.flac' }, two = { id: 'f2', name: 'Artist - Two.flac' };
// A Mac that gives the files of the job "job" when asked for that job.
const filing = (jobs, whole) => mac(jobs, (method, path) => (method === 'GET' && path === '/jobs/job' ? whole() : undefined));

test('the page names the job list it holds, and an unchanged list is not sent again', async () => {
  let now = { tag: '"one"', jobs: [job()] };
  const page = await boot({ api: tagging(() => now) });
  assert.equal(named(lists(page)[0]), undefined, 'the first request names no list');
  await refresh(page);
  assert.equal(named(lists(page).at(-1)), '"one"');
  assert.match(card(page, 'Song'), /Queued/, 'the list the page holds is still shown');
  // A changed list comes in full, and its tag is the one named from then on.
  now = { tag: '"two"', jobs: [savedJob()] };
  await refresh(page);
  assert.match(card(page, 'Song'), /Saved/);
  await refresh(page);
  assert.equal(named(lists(page).at(-1)), '"two"');
  assert.ok(page.calls.filter(call => call.path !== '/jobs').every(call => named(call) === undefined), 'only the job list is asked for this way');
});

test('a list that did not change is not drawn again, and the library is not read again', async () => {
  const now = { tag: '"one"', jobs: [savedJob()] };
  const page = await boot({ api: tagging(() => now) });
  const library = () => page.calls.filter(call => call.path.startsWith('/library')).length;
  const before = library();
  page.$('jobs').innerHTML = 'drawn once';
  await refresh(page);
  await refresh(page);
  assert.equal(library(), before, 'the library is read when a download completes, not on every look at the Mac');
  assert.equal(page.$('jobs').innerHTML, 'drawn once');
});

test('an unchanged list is still an answer from the Mac: what waits on this device is sent', async () => {
  let up = false, now = { tag: '"one"', jobs: [] };
  const page = await boot({ api: tagging(() => now, (method, path, body) => {
    if (method === 'POST' && path === '/preview') return fresh;
    if (method !== 'POST' || path !== '/jobs') return undefined;
    if (!up) return 'offline';
    now = { tag: '"two"', jobs: [freshJob({ key: body.key })] };
    return { status: 202, body: now.jobs[0] };
  }) });
  await save(page);
  assert.deepEqual(pendingIn(page).map(item => item.title), ['Fresh']);
  up = true;
  await refresh(page);
  const tail = page.calls.slice(-3);
  assert.deepEqual(tail.map(call => `${call.method} ${call.path}`), ['GET /jobs', 'POST /jobs', 'GET /jobs']);
  assert.equal(named(tail[0]), '"one"', 'the Mac answered "unchanged"');
  assert.deepEqual(pendingIn(page), []);
  assert.match(card(page, 'Fresh'), /Queued/);
});

test('a tag the Mac no longer sends is forgotten', async () => {
  let tagged = true;
  const page = await boot({ api: mac([], (method, path) => (method === 'GET' && path === '/jobs' ? { status: 200, body: [job()], headers: tagged ? { etag: '"one"' } : {} } : undefined)) });
  tagged = false;
  await refresh(page);
  assert.equal(named(lists(page).at(-1)), '"one"');
  await refresh(page);
  assert.equal(named(lists(page).at(-1)), undefined);
});

test('the saved files of a job are read when the person opens their list', async () => {
  const jobs = [savedJob({ matched: 2, total: 2, file_count: 2 }), job({ id: 'none', preview: { ...job().preview, title: 'Empty' } })];
  const page = await boot({ api: filing(jobs, () => ({ ...jobs[0], files: [one, { id: 'f2', name: 'Artist - <Two>.flac' }] })) });
  // The heading of the list is what the person presses: the page finds the job by it.
  assert.match(card(page, 'Song'), /<details class="job-files"><summary data-job-action="files" data-id="job">Saved files \(2\)<\/summary><\/details>/);
  assert.doesNotMatch(card(page, 'Empty'), /job-files/, 'a job that saved nothing has no list');
  assert.equal(reads(page), 0, 'nothing is read before the person asks');
  assert.equal(await page.clickJob('files', 'job'), true, 'the page opens the list itself');
  assert.equal(reads(page), 1);
  assert.match(card(page, 'Song'), /<details class="job-files" open><summary[^>]*>Saved files \(2\)<\/summary><a href="\/api\/files\/f1" download>Artist - One\.flac ↓<\/a>/);
  assert.match(card(page, 'Song'), /Artist - &lt;Two&gt;\.flac/, 'a file name is text, never markup');
  // Closed, then opened again: nothing is read twice.
  await page.clickJob('files', 'job');
  assert.match(card(page, 'Song'), /<details class="job-files"><summary/);
  assert.doesNotMatch(card(page, 'Song'), /Artist - One/);
  await page.clickJob('files', 'job');
  assert.match(card(page, 'Song'), /Artist - One\.flac/);
  assert.equal(reads(page), 1);
});

test('an open list says that its files are on their way, and a read that failed is tried again when the list is opened again', async () => {
  const done = savedJob({ file_count: 1 });
  let answer;
  const page = await boot({ api: filing([done], () => new Promise(resolve => { answer = resolve; })) });
  await page.clickJob('files', 'job');
  assert.match(card(page, 'Song'), /<details class="job-files" open>.*Reading the list of files…/);
  await page.clickJob('files', 'job');
  await page.clickJob('files', 'job');
  assert.equal(reads(page), 1, 'a read that is on its way is not started twice');
  answer('offline');
  await settle();
  assert.match(card(page, 'Song'), /<details class="job-files" open>.*Cannot reach your Mac/);
  await page.clickJob('files', 'job');
  await page.clickJob('files', 'job');
  assert.equal(reads(page), 2);
  answer({ ...done, files: [one] });
  await settle();
  assert.match(card(page, 'Song'), /Artist - One\.flac/);
  assert.doesNotMatch(card(page, 'Song'), /Cannot reach your Mac/);
});

test('an open list stays open when the job list is drawn again, and the files of a job that changed are read again', async () => {
  const done = job({ status: 'needs_review', message: 'Verified 1 of 2 tracks.', file_count: 1 });
  let jobs = [done], files = [one];
  const page = await boot({ api: filing(() => jobs, () => ({ ...jobs.at(-1), files })) });
  await page.clickJob('files', 'job');
  // Another job arrives: the list is drawn again.
  jobs = [job({ id: 'new', preview: { ...job().preview, title: 'New' } }), done];
  await refresh(page);
  assert.match(card(page, 'New'), /Queued/);
  assert.match(card(page, 'Song'), /<details class="job-files" open>.*Artist - One\.flac/);
  assert.equal(reads(page), 1, 'the job did not change: its files are not read again');
  // A retry saved the second track.
  files = [one, two];
  jobs = [jobs[0], { ...done, status: 'complete', file_count: 2, updated_at: '2026-12-06T13:00:00Z' }];
  await refresh(page);
  assert.equal(reads(page), 2);
  assert.match(card(page, 'Song'), /Saved files \(2\).*Artist - Two\.flac/);
});

test('an open list whose job left the history asks for nothing', async () => {
  let jobs = [savedJob({ file_count: 1 })];
  const page = await boot({ api: filing(() => jobs, () => ({ ...jobs[0], files: [one] })) });
  await page.clickJob('files', 'job');
  jobs = [job({ id: 'new', preview: { ...job().preview, title: 'New' } })];
  await refresh(page);
  assert.match(card(page, 'New'), /Queued/);
  assert.equal(reads(page), 1);
});

test('a Mac that still sends the files with the list has them shown without another request', async () => {
  const page = await boot({ api: mac([savedJob({ file_count: undefined, files: [one] })]) });
  assert.match(card(page, 'Song'), /Saved files \(1\)/);
  assert.doesNotMatch(card(page, 'Song'), /Artist - One/, 'a closed list holds nothing');
  await page.clickJob('files', 'job');
  assert.match(card(page, 'Song'), /<a href="\/api\/files\/f1" download>Artist - One\.flac ↓<\/a>/);
  assert.equal(reads(page), 0);
  assert.deepEqual(posts(page), [], 'opening a list changes nothing on the Mac');
});

test('an error shown before the first list goes away when the Mac answers with an empty list', async () => {
  let up = false;
  const page = await boot({ api: (...call) => (up ? mac([])(...call) : 'offline') });
  assert.match(page.$('jobs').kids[0].textContent, /Cannot reach your Mac/);
  up = true;
  await refresh(page);
  assert.match(page.$('jobs').innerHTML, /Nothing in the queue/);
});
