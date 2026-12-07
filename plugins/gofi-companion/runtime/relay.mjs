// The relay: a private folder (the owner's iCloud Drive) that carries requests
// from the phone when the Mac cannot be reached directly. Off by default.
//
//   inbox/<request_id>.json     written by the phone
//   receipts/<request_id>.json  written here once the job-store receipt exists
//   results/<request_id>.json   written here when the job has ended, or when
//                               the request was rejected (status "rejected")
//   rejected/                   bad inbox files, each with a reason
//   host.json                   this Mac's stable host ID, for pairing
//
// A relay file can only ask for one download of an allow-listed music link.
// Any path, quality or command in it is ignored.
//
// Whoever can write to the folder can put anything there, so nothing in it is
// trusted: its four folders must be plain folders, only plain files are read
// or moved, and no name chosen by a sender is kept unless it is a request ID.
import { mkdir, rename, lstat, open as openFile, rm, readdir, writeFile } from 'node:fs/promises';
import { join, basename, sep } from 'node:path';
import { randomUUID } from 'node:crypto';
import { isUuid, iso, readJson, atomicJson, peekHostId, hostId, legacyHostId, sourceKind, normalizedSource } from './core.mjs';
import { QueueFull, requireCapabilities } from './jobs.mjs';

const MAX_BYTES = 4096;
const PER_PASS = 20;   // Requests accepted or rejected in one pass.
const SCAN_MAX = 200;  // Inbox entries looked at in one pass.
const SETTLE_MS = 60_000; // A file this young may still be arriving.
const ENDED = new Set(['verified', 'verified_existing', 'needs_review', 'failed', 'canceled']);
const FOLDERS = ['inbox', 'rejected', 'receipts', 'results'];
const open = c => join(c.state, 'relay-open');

// Something in the relay folder is not what it must be. The relay is left
// alone for this pass; everything else goes on.
class RelayProblem extends Error {}
const inside = (c, path) => typeof path === 'string' && path.startsWith(c.relay + sep);
// The relay folder, something in it, or a folder above it that could not be made.
const ofRelay = (c, path) => inside(c, path) || path === c.relay || (typeof path === 'string' && c.relay.startsWith(path + sep));
// A file-system fault of the relay folder. A fault of the job store, or any
// other error, is never taken for one.
const isRelayFault = (c, e) => e instanceof RelayProblem || (typeof e?.code === 'string' && (ofRelay(c, e.dest) || ofRelay(c, e.path)));
function problemText(c, e) {
  if (e instanceof RelayProblem) return e.message;
  const where = [e.dest, e.path].find(path => inside(c, path));
  return `The relay folder could not be used (${e.code}${where ? ` at ${where.slice(c.relay.length + 1)}` : ''}). Requests sent through it wait; direct requests are not affected`;
}
const absent = e => { if (e.code === 'ENOENT') return null; throw e; };
async function checkFolders(c) {
  for (const name of FOLDERS) {
    const info = await lstat(join(c.relay, name)).catch(absent);
    if (info && !info.isDirectory()) throw new RelayProblem(`The relay's "${name}" is ${info.isSymbolicLink() ? 'a link' : 'not a folder'}, so the relay is not used. Replace it with a plain folder`);
  }
}

// What the phone may see of a receipt: states and times, never a path.
function publicReceipt(receipt) {
  const out = { schema: 1, request_id: receipt.job_id, host_id: receipt.host_id, status: receipt.status, kind: receipt.kind, accepted_at: receipt.accepted_at };
  if (receipt.duplicate_of) out.duplicate_of = receipt.duplicate_of;
  if (receipt.status === 'retry_wait' && receipt.retry) out.retry = { attempt: receipt.retry.attempt, next_at: receipt.retry.next_at, reason: receipt.retry.reason };
  if (receipt.status === 'needs_auth' && receipt.needs_auth) out.needs_auth = { provider: receipt.needs_auth.provider, since: receipt.needs_auth.since };
  if (receipt.reason) out.reason = receipt.reason;
  return out;
}
function publicResult(receipt) {
  const files = (receipt.result?.files || []).filter(file => file && typeof file.path === 'string')
    .map(file => ({ name: basename(file.path), sha256: file.sha256, bytes: file.bytes, codec: file.codec }));
  const out = { schema: 1, request_id: receipt.job_id, host_id: receipt.host_id, status: receipt.status, kind: receipt.kind, finished_at: receipt.finished_at, files };
  if (receipt.duplicate_of) out.duplicate_of = receipt.duplicate_of;
  if (receipt.reason) out.reason = receipt.reason;
  if (receipt.result?.tracks) out.tracks = receipt.result.tracks;
  return out;
}
async function writeIfChanged(path, data, need) {
  const current = await readJson(path).catch(() => undefined);
  if (JSON.stringify(current) === JSON.stringify(data)) return;
  need();
  await mkdir(join(path, '..'), { recursive: true });
  await atomicJson(path, data);
}
const known = (view, id) => view(id).then(() => true, e => { if (e.message?.startsWith('Unknown job')) return false; throw e; });
// A job that came through the relay is mirrored until it has ended.
export async function reopen(c, id) {
  await mkdir(open(c), { recursive: true, mode: 0o700 });
  await writeFile(join(open(c), id), '', { mode: 0o600 });
}
// Copy the job-store receipt to the relay. It is read from the job store, so a
// mirrored receipt never exists without the durable one. The result file is
// there exactly while the job is at an end.
async function mirror(c, id, need, view) {
  const receipt = await view(id);
  const result = join(c.relay, 'results', `${id}.json`);
  const ended = ENDED.has(receipt.status);
  // Tried again after an end: the phone must not go on showing the old end.
  if (!ended && await lstat(result).catch(absent)) { need(); await rm(result, { force: true }); }
  await writeIfChanged(join(c.relay, 'receipts', `${id}.json`), publicReceipt(receipt), need);
  if (ended) await writeIfChanged(result, publicResult(receipt), need);
  return ended;
}
// Read no more of a file than a request may hold, and one byte to tell that there is more.
async function readSmall(path) {
  const handle = await openFile(path, 'r');
  try {
    const buffer = Buffer.alloc(MAX_BYTES + 1);
    let size = 0;
    while (size < buffer.length) {
      const { bytesRead } = await handle.read(buffer, size, buffer.length - size, size);
      if (!bytesRead) break;
      size += bytesRead;
    }
    return buffer.subarray(0, size);
  } finally { await handle.close(); }
}
// File a bad inbox file under rejected/. It keeps its name only when that is a
// request ID; any other name is replaced by one made here. The phone is told
// under the name it sent, unless a job already answers for that name.
async function reject(c, name, reason, own, deps, need, view) {
  need();
  const sent = name.endsWith('.json') ? name.slice(0, -5) : '';
  if (isUuid(sent.toLowerCase()) && !await known(view, sent.toLowerCase())) {
    await writeIfChanged(join(c.relay, 'results', `${sent}.json`), { schema: 1, request_id: sent, host_id: own, status: 'rejected', reason }, need);
  }
  const filed = isUuid(sent) ? name : `${randomUUID()}.rejected`;
  await mkdir(join(c.relay, 'rejected'), { recursive: true });
  await rename(join(c.relay, 'inbox', name), join(c.relay, 'rejected', filed));
  await atomicJson(join(c.relay, 'rejected', `${filed}.reason.json`), { reason, at: iso(deps.now()), ...(filed === name ? {} : { name: name.slice(0, 120) }) });
  return 'acted';
}

// Read the inbox and accept what is valid through the same idempotent entry
// every other request uses. One pass looks at no more than 200 entries and
// accepts or rejects no more than 20. A fault of the relay folder is reported,
// not thrown: it must never stop the queue.
export async function drainInbox(c, deps, need, accept, view) {
  const out = { accepted: 0, unread: 0, problem: undefined };
  const note = e => { if (!isRelayFault(c, e)) throw e; out.problem ||= problemText(c, e); };
  let own, names;
  try {
    await checkFolders(c);
    const host = await peekHostId(c);
    if (!host) { need(); await hostId(c); }
    own = host || await hostId(c);
    await writeIfChanged(join(c.relay, 'host.json'), { schema: 1, host_id: own }, need);
    names = (await readdir(join(c.relay, 'inbox')).catch(e => absent(e) || [])).filter(name => !name.startsWith('.')).sort();
  } catch (e) { note(e); return out; }
  out.unread = Math.max(0, names.length - SCAN_MAX);
  let acted = 0, ready = null, full = false;
  const one = async name => {
    const path = join(c.relay, 'inbox', name);
    // A folder or a link is never moved, read or followed.
    const seen = await lstat(path).catch(absent);
    if (!seen?.isFile()) return null;
    const id = name.endsWith('.json') ? name.slice(0, -5) : '';
    if (!isUuid(id)) return reject(c, name, isUuid(id.toLowerCase()) ? 'request_id_not_lowercase' : 'bad_name', own, deps, need, view);
    const bytes = await readSmall(path);
    if (bytes.length > MAX_BYTES) return reject(c, name, 'too_large', own, deps, need, view);
    let body;
    try { body = JSON.parse(bytes.toString('utf8')); if (!body || typeof body !== 'object' || Array.isArray(body)) throw new Error(); }
    catch {
      // Empty or cut short and young: probably still syncing. Try again next pass.
      if (bytes.length === 0 || Date.now() - seen.mtimeMs < SETTLE_MS) return null;
      return reject(c, name, 'broken_json', own, deps, need, view);
    }
    await deps.fault('relay_read');
    if (body.request_id !== id) return reject(c, name, 'name_does_not_match_request_id', own, deps, need, view);
    if (typeof body.expected_host_id !== 'string' || !/^[a-f0-9]{32}$/.test(body.expected_host_id)) return reject(c, name, 'missing_host', own, deps, need, view);
    if (![own, legacyHostId(c)].includes(body.expected_host_id)) return null; // For another Mac: leave it alone.
    let kind, url;
    try { kind = sourceKind(body.url); url = normalizedSource(body.url); }
    catch { return reject(c, name, 'unsupported_link', own, deps, need, view); }
    if (full) return null;
    if (ready === null) ready = await requireCapabilities(c).then(() => true, () => false);
    if (!ready) return 'stop'; // GoFi is not usable right now: keep every file; nothing is acknowledged.
    need();
    try {
      // Only the link is taken from the file. The folder is this Mac's default.
      await accept(id, kind, { url, output: kind === 'track' ? c.tracks : c.playlists, repo: c.repo, via: 'relay' });
    } catch (e) {
      if (e instanceof QueueFull) { full = true; return null; } // No receipt; the file waits for a later pass.
      if (/different download/.test(e.message)) return reject(c, name, 'request_id_already_used', own, deps, need, view);
      throw e;
    }
    await reopen(c, id);
    await deps.fault('before_mirror');
    await mirror(c, id, need, view);
    await rm(path, { force: true }); // Acknowledged: the request now lives in the job store.
    return 'accepted';
  };
  for (const name of names.slice(0, SCAN_MAX)) {
    if (acted >= PER_PASS) break;
    try {
      const step = await one(name);
      if (step === 'stop') break;
      if (step) acted++;
      if (step === 'accepted') out.accepted++;
    } catch (e) { note(e); } // One file that cannot be handled does not stop the others.
  }
  return out;
}

// Keep the mirrored receipts of relay jobs current; the result follows the end.
export async function mirrorOpen(c, deps, need, view) {
  const ids = (await readdir(open(c)).catch(() => [])).filter(isUuid);
  const out = { problem: undefined };
  const note = e => { if (!isRelayFault(c, e)) throw e; out.problem ||= problemText(c, e); };
  if (!ids.length) return out;
  try { await checkFolders(c); } catch (e) { note(e); return out; }
  for (const id of ids) {
    try {
      let ended;
      try { ended = await mirror(c, id, need, view); } catch (e) { if (e.message?.startsWith('Unknown job')) ended = true; else throw e; }
      if (ended) { need(); await rm(join(open(c), id), { force: true }); }
    } catch (e) { note(e); }
  }
  return out;
}
