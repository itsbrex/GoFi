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
// with { status, body } (or just the body), or with 'offline'.
export async function boot({ api, stored = {}, hash = '' }) {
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
  const localStorage = { getItem: key => (storage.has(key) ? storage.get(key) : null), setItem: (key, value) => { storage.set(key, String(value)); }, removeItem: key => { storage.delete(key); } };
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
    let answer = await api(call.method, call.path, call.body, call.headers);
    // The page tells a network failure by its type, so it must come from the page's own world.
    if (answer === 'offline') throw vm.runInContext('new TypeError("Failed to fetch")', context);
    if (answer === undefined || answer.status === undefined) answer = { status: 200, body: answer };
    const headers = { 'content-type': answer.body === undefined ? null : 'application/json', ...(answer.headers || {}) };
    return { status: answer.status, ok: answer.status >= 200 && answer.status < 300, headers: { get: name => headers[name.toLowerCase()] ?? null }, json: async () => answer.body };
  };
  vm.runInContext(source, context, { filename: 'app.js' });
  await settle();
  return {
    $, calls, timers, storage, document, window,
    // fire runs the page's listeners for an event, then lets the page finish.
    async fire(target, type, event = {}) { for (const fn of target.listeners[type] || []) fn({ type, target, preventDefault() {}, ...event }); await settle(); },
    // click presses a button inside the job list.
    async clickJob(action, id) {
      const button = { dataset: { jobAction: action, id }, disabled: false, closest: selector => (selector === '[data-job-action]' ? button : new Node()) };
      await this.fire($('jobs'), 'click', { target: button });
    },
    // runTimer fires the newest waiting timer with this delay, as the browser would later.
    async runTimer(ms) { const at = timers.findLastIndex(timer => timer.ms === ms); assert(at >= 0, `no timer of ${ms} ms is waiting`); const [timer] = timers.splice(at, 1); timer.fn(); await settle(); },
    sent: (method, path) => calls.filter(call => call.method === method && call.path === path),
  };
}

export function job(fields) {
  return { id: 'job', key: 'key-0000-0000-0000', status: 'queued', message: '', matched: 0, total: 1, files: [], created_at: '2026-12-06T12:00:00Z', updated_at: '2026-12-06T12:00:00Z',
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
