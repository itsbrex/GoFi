// The relay: a private folder (the owner's iCloud Drive) that carries requests
// from the phone when the Mac cannot be reached directly. Off by default.
//
//   inbox/<request_id>.json     written by the phone
//   receipts/<request_id>.json  written here once the job-store receipt exists
//   results/<request_id>.json   written here when the job has ended
//   rejected/                   bad inbox files, each with a reason
//   host.json                   this Mac's stable host ID, for pairing
//
// A relay file can only ask for one download of an allow-listed music link.
// Any path, quality or command in it is ignored.
import { readFile, mkdir, rename, stat, rm, readdir, writeFile } from 'node:fs/promises';
import { join, basename } from 'node:path';
import { isUuid, iso, readJson, atomicJson, peekHostId, hostId, legacyHostId, sourceKind, normalizedSource } from './core.mjs';
import { QueueFull, requireCapabilities } from './jobs.mjs';

const MAX_BYTES = 4096;
const PER_PASS = 20;
const SETTLE_MS = 60_000; // A file this young may still be arriving.
const ENDED = new Set(['verified', 'verified_existing', 'needs_review', 'failed', 'canceled']);
const open = c => join(c.state, 'relay-open');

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
// Copy the job-store receipt to the relay. It is read from the job store, so a
// mirrored receipt never exists without the durable one.
async function mirror(c, id, need, view) {
  const receipt = await view(id);
  await writeIfChanged(join(c.relay, 'receipts', `${id}.json`), publicReceipt(receipt), need);
  if (!ENDED.has(receipt.status)) return false;
  if (!await readJson(join(c.relay, 'results', `${id}.json`)).catch(() => undefined)) await writeIfChanged(join(c.relay, 'results', `${id}.json`), publicResult(receipt), need);
  return true;
}
async function reject(c, name, reason, deps, need) {
  need();
  await mkdir(join(c.relay, 'rejected'), { recursive: true });
  await rename(join(c.relay, 'inbox', name), join(c.relay, 'rejected', name));
  await writeFile(join(c.relay, 'rejected', `${name}.reason.json`), JSON.stringify({ reason, at: iso(deps.now()) }) + '\n');
}

// Read the inbox and accept what is valid through the same idempotent entry
// every other request uses. At most 20 files are acted on per pass.
export async function drainInbox(c, deps, need, accept, view) {
  const host = await peekHostId(c);
  if (!host) { need(); await hostId(c); }
  const own = host || await hostId(c);
  await writeIfChanged(join(c.relay, 'host.json'), { schema: 1, host_id: own }, need);
  const names = (await readdir(join(c.relay, 'inbox')).catch(() => [])).filter(name => !name.startsWith('.')).sort();
  let acted = 0, accepted = 0, ready = null, full = false;
  for (const name of names) {
    if (acted >= PER_PASS) break;
    const path = join(c.relay, 'inbox', name);
    const id = name.replace(/\.json$/, '');
    if (!name.endsWith('.json') || !isUuid(id)) { acted++; await reject(c, name, 'bad_name', deps, need); continue; }
    const info = await stat(path).catch(() => null);
    if (!info?.isFile()) continue;
    if (info.size > MAX_BYTES) { acted++; await reject(c, name, 'too_large', deps, need); continue; }
    let body;
    try { body = JSON.parse(await readFile(path, 'utf8')); if (!body || typeof body !== 'object' || Array.isArray(body)) throw new Error(); }
    catch {
      // Empty or cut short and young: probably still syncing. Try again next pass.
      if (info.size === 0 || Date.now() - info.mtimeMs < SETTLE_MS) continue;
      acted++; await reject(c, name, 'broken_json', deps, need); continue;
    }
    await deps.fault('relay_read');
    if (body.request_id !== id) { acted++; await reject(c, name, 'name_does_not_match_request_id', deps, need); continue; }
    if (typeof body.expected_host_id !== 'string' || !/^[a-f0-9]{32}$/.test(body.expected_host_id)) { acted++; await reject(c, name, 'missing_host', deps, need); continue; }
    if (![own, legacyHostId(c)].includes(body.expected_host_id)) continue; // For another Mac: leave it alone.
    let kind, url;
    try { kind = sourceKind(body.url); url = normalizedSource(body.url); }
    catch { acted++; await reject(c, name, 'unsupported_link', deps, need); continue; }
    if (full) continue;
    if (ready === null) ready = await requireCapabilities(c).then(() => true, () => false);
    if (!ready) break; // GoFi is not usable right now: keep every file; nothing is acknowledged.
    need();
    acted++;
    try {
      // Only the link is taken from the file. The folder is this Mac's default.
      await accept(id, kind, { url, output: kind === 'track' ? c.tracks : c.playlists, repo: c.repo, via: 'relay' });
    } catch (e) {
      if (e instanceof QueueFull) { full = true; continue; } // No receipt; the file waits for a later pass.
      if (/different download/.test(e.message)) { await reject(c, name, 'request_id_already_used', deps, need); continue; }
      throw e;
    }
    await mkdir(open(c), { recursive: true, mode: 0o700 });
    await writeFile(join(open(c), id), '', { mode: 0o600 });
    await deps.fault('before_mirror');
    await mirror(c, id, need, view);
    await rm(path, { force: true }); // Acknowledged: the request now lives in the job store.
    accepted++;
  }
  return accepted;
}

// Keep the mirrored receipts of relay jobs current; write the result once at the end.
export async function mirrorOpen(c, deps, need, view) {
  for (const id of (await readdir(open(c)).catch(() => [])).filter(isUuid)) {
    let ended;
    try { ended = await mirror(c, id, need, view); } catch (e) { if (e.message?.startsWith('Unknown job')) ended = true; else throw e; }
    if (ended) { need(); await rm(join(open(c), id), { force: true }); }
  }
}
