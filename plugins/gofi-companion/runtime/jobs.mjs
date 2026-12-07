// The job store: receipts, one worker at a time, a queue, retries and gates.
//
// Files under the state folder:
//   jobs/<id>/request.json   what was asked (written before the receipt)
//   jobs/<id>/result.json    the receipt: the one record of a job's state
//   jobs/<id>/heartbeat.json touched by the live worker every 15 s
//   active/<id>              marker for a job that is not finished or kept
//   download.lock            the job the one worker is running
//   state.lock               short lock around every change to the files above
//   gates.json               per provider: a retry time or a needs-auth latch
import { execFile, spawn } from 'node:child_process';
import { promisify } from 'node:util';
import { readFile, writeFile, mkdir, rename, stat, open, rm, readdir, link, utimes } from 'node:fs/promises';
import { join } from 'node:path';
import { randomUUID } from 'node:crypto';
import { setTimeout as delay } from 'node:timers/promises';
import { root, isUuid, iso, exists, privateEnv, hostId, legacyHostId, readJson, atomicJson,
  sourceKind, normalizedSource, providersOf, allowedOutput } from './core.mjs';
import { drainInbox, mirrorOpen, reopen } from './relay.mjs';

const exec = promisify(execFile);
export const QUEUE_CAP = 10;
export const HEARTBEAT_MS = 15_000;
const STALE_MS = 90_000;            // A worker silent this long is asked to report.
const NUDGE = 'SIGWINCH';           // Ignored unless handled: it cannot hurt a process that is not ours.
const STEPS = [30_000, 120_000, 600_000];
const SLOW_STEP = 1_800_000;        // Then at most one try per 30 minutes ...
const WINDOW = 24 * 3_600_000;      // ... for 24 hours.
const SLEEP_MAX = 600_000;          // Longer waits free the worker; pump resumes them.
const PROBE_MS = 15 * 60_000;       // Needs-auth: re-probe at most every 15 minutes.
const RETRY_GAP_MS = 60_000;        // job_retry: at most one per job per minute.
export const BUDGET_SECONDS = 7200; // Owned by the Python helper.
const BACKSTOP_SECONDS = 1800;      // Node only steps in this long after the budget.
const KEPT = new Set(['interrupted']);
const DONE = new Set(['verified', 'verified_existing', 'needs_review', 'failed', 'canceled']);
const WAITING = new Set(['queued', 'retry_wait', 'needs_auth']);
const STORE_ERRORS = new Set(['ENOSPC', 'EDQUOT', 'EACCES', 'EPERM', 'EROFS', 'EIO', 'ENOTDIR']);
const inlineRunning = new Set();

export const realDeps = {
  inline: false, now: () => Date.now(), random: Math.random, sleep: ms => delay(ms), patience: HEARTBEAT_MS + 5_000,
  fault: async () => {}, attempt: (c, id, request) => runAttempt(c, id, request),
};
class NeedsWrite extends Error {}
export class QueueFull extends Error {}
const paths = c => ({
  jobs: join(c.state, 'jobs'), active: join(c.state, 'active'), lock: join(c.state, 'download.lock'),
  gates: join(c.state, 'gates.json'), verdict: join(c.state, 'auth-verdict.json'),
  job: id => join(c.state, 'jobs', id), receipt: id => join(c.state, 'jobs', id, 'result.json'),
  request: id => join(c.state, 'jobs', id, 'request.json'), beat: id => join(c.state, 'jobs', id, 'heartbeat.json'),
});
export const readReceipt = (c, id) => readJson(paths(c).receipt(id));
const writeReceipt = (c, receipt) => atomicJson(paths(c).receipt(receipt.job_id), receipt);
const readGates = async c => (await readJson(paths(c).gates)) || {};

// Wait before try number `attempt` + 1: 30 s, 2 min, 10 min (each ±20 %), then
// 30 min. The slow step is only ever lengthened, so it stays "at most one per 30 min".
export function schedule(attempt, random) {
  if (attempt <= STEPS.length) return Math.round(STEPS[attempt - 1] * (0.8 + 0.4 * random));
  return Math.round(SLOW_STEP * (1 + 0.2 * Math.max(0, random * 2 - 1)));
}

function pidAlive(pid) {
  try { process.kill(pid, 0); return true; } catch (e) { return e.code === 'EPERM'; }
}
// Short mutual exclusion for every change to the job store. A lock whose
// owner died, or that is older than 30 s, is taken over.
export async function withStateLock(c, fn) {
  const path = join(c.state, 'state.lock');
  const token = `${process.pid} ${randomUUID()}`;
  await mkdir(c.state, { recursive: true, mode: 0o700 });
  for (let tries = 0; ; tries++) {
    try {
      const handle = await open(path, 'wx', 0o600);
      await handle.writeFile(token);
      await handle.close();
      break;
    } catch (e) {
      if (e.code !== 'EEXIST') throw e;
      const text = await readFile(path, 'utf8').catch(() => null);
      const age = Date.now() - await stat(path).then(s => s.mtimeMs, () => Date.now());
      const owner = parseInt(text, 10);
      if (text !== null && ((owner > 0 && owner !== process.pid && !pidAlive(owner)) || age > 30_000)) {
        // Move the stale lock aside; if a live one was grabbed by mistake, put it back.
        const aside = `${path}.${randomUUID()}.stale`;
        if (await rename(path, aside).then(() => true, () => false)) {
          if ((await readFile(aside, 'utf8').catch(() => null)) !== text) await link(aside, path).catch(() => {});
          await rm(aside, { force: true });
        }
        continue;
      }
      if (tries > 1500) throw new Error('GoFi Companion state is busy; nothing was changed. Try again');
      await delay(5 + Math.random() * 15);
    }
  }
  // A lock that was taken over belongs to someone else now: remove only our own.
  try { return await fn(); } finally { if (await readFile(path, 'utf8').catch(() => null) === token) await rm(path, { force: true }); }
}

async function processTable() {
  try {
    const { stdout } = await exec('ps', ['-ax', '-o', 'pid=,pgid=,command='], { timeout: 5000, maxBuffer: 8 * 1024 * 1024 });
    return stdout.split('\n').map(line => line.match(/^\s*(\d+)\s+(\d+)\s+(.*)$/)).filter(Boolean)
      .map(m => ({ pid: Number(m[1]), pgid: Number(m[2]), command: m[3] }));
  } catch { return null; } // No process table (other platforms): fall back to the PID check alone.
}
// What the worker that owns the download lock is doing: alive, gone, or
// "silent" (its process is there but has not reported for too long).
async function ownerState(c, id) {
  if (inlineRunning.has(id)) return { alive: true };
  const p = paths(c);
  const [receipt, beat, lockAge] = await Promise.all([
    readReceipt(c, id).catch(() => undefined), readJson(p.beat(id)).catch(() => undefined),
    stat(p.lock).then(s => Date.now() - s.mtimeMs, () => Infinity)]);
  const pid = receipt?.worker_pid || beat?.pid;
  if (!pid) return { alive: lockAge < 10_000 }; // The worker was started a moment ago and has not reported yet.
  if (!pidAlive(pid)) return { alive: false };
  const table = await processTable();
  if (table && !table.some(row => row.pid === pid && row.command.includes(id))) return { alive: false }; // PID reused.
  const seen = await stat(p.beat(id)).then(s => s.mtimeMs, () => Date.parse(receipt?.worker_started_at) || 0);
  if (Date.now() - seen <= STALE_MS) return { alive: true };
  return { alive: false, silent: { pid, seen, ours: Boolean(table) } };
}
// A worker that looks silent may be stuck, or the Mac may only have slept: the
// clock moved on while nothing ran. So it is asked to report, and a healthy
// worker answers at once. One that still says nothing counts as gone, and is
// stopped only if the process list shows it is ours. Runs outside the state lock.
async function confirmSilent(c, deps) {
  const p = paths(c);
  const id = await readFile(p.lock, 'utf8').catch(() => null);
  if (!isUuid(id) || await stat(p.beat(id)).then(s => Date.now() - s.mtimeMs <= STALE_MS, () => false)) return null;
  const { silent } = await ownerState(c, id);
  if (!silent) return null;
  try { process.kill(silent.pid, NUDGE); } catch { /* gone, or not ours to signal */ }
  for (let waited = 0; waited < (deps.patience ?? 0); waited += 50) {
    await delay(50);
    if (await stat(p.beat(id)).then(s => s.mtimeMs > silent.seen, () => false)) return null;
  }
  if (silent.ours) { try { process.kill(-silent.pid, 'SIGKILL'); } catch { /* already gone */ } }
  return { id, seen: silent.seen };
}
// A dead worker may leave its helper and GoFi running. Stop that process group,
// after checking it really belongs to this job.
async function stopOrphans(c, id) {
  const beat = await readJson(paths(c).beat(id)).catch(() => undefined);
  if (!beat?.child_pid) return;
  const table = await processTable();
  if (!table?.some(row => row.pgid === beat.child_pid && row.command.includes(id))) return;
  try { process.kill(-beat.child_pid, 'SIGKILL'); } catch { /* already gone */ }
}

const mark = async (c, id) => { await mkdir(paths(c).active, { recursive: true, mode: 0o700 }); await writeFile(join(paths(c).active, id), '', { mode: 0o600 }); };
const unmark = (c, id) => rm(join(paths(c).active, id), { force: true });
async function loadActive(c) {
  const names = (await readdir(paths(c).active).catch(() => [])).filter(isUuid);
  const jobs = await Promise.all(names.map(async id => {
    const [receipt, request] = await Promise.all([readReceipt(c, id).catch(() => undefined), readJson(paths(c).request(id)).catch(() => undefined)]);
    return { id, receipt, request };
  }));
  return jobs.sort((a, b) => (a.receipt?.accepted_at || '').localeCompare(b.receipt?.accepted_at || '') || (a.receipt?.seq || 0) - (b.receipt?.seq || 0) || a.id.localeCompare(b.id));
}

// What a caller sees: the receipt plus where the files go. A duplicate shows
// the job it duplicates, so both report the same result.
export async function view(c, id, extra = {}) {
  let receipt = isUuid(id) ? await readReceipt(c, id).catch(() => undefined) : undefined;
  const request = receipt && await readJson(paths(c).request(id)).catch(() => undefined);
  if (!receipt || !request) throw new Error('Unknown job. Use jobs_list to find recent job IDs.');
  if (receipt.status === 'duplicate_of') {
    const original = await readReceipt(c, receipt.duplicate_of).catch(() => undefined);
    if (original) receipt = { ...original, job_id: id, request_id: id, duplicate_of: receipt.duplicate_of, accepted_at: receipt.accepted_at };
  }
  if (receipt.status === 'running') {
    const seen = await stat(paths(c).beat(receipt.duplicate_of || id)).then(s => s.mtimeMs, () => 0);
    if (seen) receipt.heartbeat_at = iso(seen);
  }
  return { ...receipt, host_id: await hostId(c), output: request.output, ...extra };
}
async function replay(c, id, request) {
  const [saved, receipt] = await Promise.all([readJson(paths(c).request(id)).catch(() => undefined), readReceipt(c, id).catch(() => undefined)]);
  if (!saved || !receipt) return null; // Unknown, or left half-written by a crash: accept() completes it.
  if (['url', 'output', 'repo'].some(key => saved[key] !== request[key])) throw new Error('request_id already belongs to a different download');
  return view(c, id, { resumed: true, next: 'Read job_status; this request was not started again' });
}

// Store one request. Runs under the state lock. The request and the receipt
// are both on disk before anyone is told the request was accepted.
export async function accept(c, id, kind, request, deps) {
  const again = await replay(c, id, request);
  if (again) return again;
  const active = await loadActive(c);
  const twin = active.find(job => job.id !== id && job.request?.url === request.url);
  if (!twin && active.length >= QUEUE_CAP) throw new QueueFull(`The GoFi Companion queue is full (${QUEUE_CAP} requests). Nothing was started; keep this request and send it again later`);
  const p = paths(c);
  try {
    await mkdir(p.job(id), { recursive: true, mode: 0o700 });
    await atomicJson(p.request(id), request);
    await deps.fault('after_request');
    const now = deps.now();
    const receipt = { job_id: id, request_id: id, host_id: await hostId(c), kind, accepted_at: iso(now), seq: active.length };
    if (twin) Object.assign(receipt, { status: 'duplicate_of', duplicate_of: twin.id });
    else { Object.assign(receipt, { status: 'queued' }); await mark(c, id); }
    await writeReceipt(c, receipt);
    await deps.fault('after_receipt');
  } catch (e) {
    if (!STORE_ERRORS.has(e.code)) throw e;
    if (!await exists(p.receipt(id))) { await unmark(c, id).catch(() => {}); await rm(p.job(id), { recursive: true, force: true }).catch(() => {}); }
    throw new Error('Nothing was started: the GoFi Companion job store could not be written. Keep this request and send it again later');
  }
  return view(c, id, { resumed: false, next: 'Poll job_status; retain request_id across reconnects' });
}

export async function requireCapabilities(c) {
  if (!await exists(c.binary)) throw new Error('GoFi executable missing. Set GOFI_REPO to an existing checkout containing ./gofi');
  // Old GoFi releases lack --force/--check. Fail before any live auth request.
  const inspect = async args => (await exec(c.binary, args, { cwd: c.repo, timeout: 15000, maxBuffer: 128 * 1024 })).stdout;
  try {
    if (!(await inspect(['auth', 'spotify', '--help'])).includes('--check') || !(await inspect(['auth', 'deezer', '--help'])).includes('--force')) throw new Error();
  } catch { throw new Error('This GoFi build lacks auth spotify --check or auth deezer --force; configure a compatible current checkout'); }
}

export async function startDownload(c, args, deps = realDeps) {
  if (args.expected_host_id && ![await hostId(c), legacyHostId(c)].includes(args.expected_host_id)) throw new Error('GoFi host identity changed. Reconnect to the original host before starting or resuming');
  const kind = sourceKind(args.url);
  const request = { url: normalizedSource(args.url), output: await allowedOutput(c, args.output, kind), repo: c.repo };
  const id = args.request_id || randomUUID();
  // Like every tool call, one maintenance step first (a dead worker's lock is released here).
  await pump(c, deps).catch(e => { if (deps.inline) throw e; });
  // Replays must work even if GoFi/auth is currently unavailable.
  const previous = await replay(c, id, request);
  if (previous) return previous;
  await requireCapabilities(c);
  const accepted = await withStateLock(c, () => accept(c, id, kind, { ...request, via: 'direct' }, deps));
  if (accepted.resumed) return accepted;
  await pump(c, deps);
  return view(c, id, { resumed: false, next: 'Poll job_status; retain request_id across reconnects' });
}

// Resume a kept or waiting job on request. Same request_id, nothing entered again.
export async function jobRetry(c, args, deps = realDeps) {
  await pump(c, deps); // Liveness first: a dead worker's job becomes retryable here.
  let held = 0;
  await withStateLock(c, async () => {
    const receipt = await readReceipt(c, args.job_id).catch(() => undefined);
    const request = receipt && await readJson(paths(c).request(args.job_id)).catch(() => undefined);
    if (!receipt || !request) throw new Error('Unknown job. Use jobs_list to find recent job IDs.');
    if (receipt.status === 'duplicate_of') throw new Error('This request duplicates another job; retry that job instead');
    if (['verified', 'verified_existing', 'canceled'].includes(receipt.status)) throw new Error(`Job is already ${receipt.status}; nothing to retry`);
    if (['running', 'queued'].includes(receipt.status)) throw new Error(`Job is ${receipt.status}; nothing to retry`);
    const now = deps.now();
    if (receipt.last_retry_at && now - Date.parse(receipt.last_retry_at) < RETRY_GAP_MS) throw new Error('A retry for this job was requested less than a minute ago. Read job_status, then try again');
    // A person asked: let the next try go now instead of at the gate's time.
    // A time the provider itself named is different: nobody opens that gate early.
    const gates = await readGates(c);
    let changed = false;
    for (const provider of providersOf(request.url)) {
      if (!gates[provider]) continue;
      const deadline = Date.parse(gates[provider].deadline_at) || 0;
      if (deadline > now) { held = Math.max(held, deadline); continue; }
      gates[provider] = { ...gates[provider], next_at: iso(now), deadline_at: undefined };
      changed = true;
    }
    if (changed) await atomicJson(paths(c).gates, gates);
    const { retry, needs_auth, reason, finished_at, interrupted_at, retry_since, ...kept } = receipt;
    await mark(c, receipt.job_id);
    await writeReceipt(c, { ...kept, status: 'queued', last_retry_at: iso(now), retries: (receipt.retries || 0) + 1 });
    // A relay job is open again: the phone is told how this try ends.
    if (request.via === 'relay') await reopen(c, receipt.job_id);
  });
  await pump(c, deps);
  if (held) return view(c, args.job_id, { resumed: true, held_until: iso(held), next: `The provider asked for a pause until ${iso(held)}; the job waits for it. Poll job_status` });
  return view(c, args.job_id, { resumed: true, next: 'Poll job_status' });
}

export async function listJobs(c, args) {
  const source = args.source ? normalizedSource(args.source) : undefined;
  const host_id = await hostId(c);
  const entries = await readdir(paths(c).jobs, { withFileTypes: true }).catch(e => { if (e.code === 'ENOENT') return []; throw e; });
  const jobs = [];
  let unreadable_receipts = 0;
  for (const entry of entries) {
    if (!entry.isDirectory() || !isUuid(entry.name)) continue;
    try {
      const request = await readJson(paths(c).request(entry.name));
      if (source && request.url !== source) continue;
      const receipt = await view(c, entry.name);
      jobs.push({ job_id: receipt.job_id, status: receipt.status, kind: receipt.kind, source: request.url, output: request.output,
        started_at: receipt.accepted_at || receipt.started_at, finished_at: receipt.finished_at, ...(receipt.duplicate_of ? { duplicate_of: receipt.duplicate_of } : {}) });
    } catch { unreadable_receipts++; }
  }
  jobs.sort((a, b) => (b.started_at || '').localeCompare(a.started_at || ''));
  return { host_id, jobs: jobs.slice(0, args.limit || 20), unreadable_receipts };
}

// One maintenance step, run by every tool call: accept relay requests, check
// that the worker is alive, then start the next job that is queued or due.
// With nothing to do it only reads: no provider request and no file write.
export async function pump(c, deps = realDeps) {
  for (let round = 0; round < 200; round++) {
    const silent = await confirmSilent(c, deps);
    let out;
    try { out = await pumpOnce(c, deps, false, silent); }
    catch (e) {
      if (!(e instanceof NeedsWrite)) throw e;
      out = await withStateLock(c, () => pumpOnce(c, deps, true, silent));
    }
    if (!out.inline) return out;
    await work(c, out.inline, deps); // Tests run the job in this process, then look again.
  }
  return { busy: true };
}

async function pumpOnce(c, deps, write, silent) {
  const need = () => { if (!write) throw new NeedsWrite(); };
  const p = paths(c);
  const now = deps.now();
  const report = { accepted: 0, started: null, busy: false };
  // What is wrong with the relay folder is said in the report. It never stops the queue.
  const relayed = ({ problem, unread }) => {
    if (unread) report.relay_unread = unread;
    if (problem) report.relay_problem ||= problem;
  };
  if (c.relay) {
    const drained = await drainInbox(c, deps, need, (id, kind, request) => accept(c, id, kind, request, deps), id => view(c, id));
    report.accepted = drained.accepted;
    relayed(drained);
  }

  // 1. Liveness: a lock whose worker is gone is released; its job is kept, never replayed.
  let owner = await readFile(p.lock, 'utf8').catch(() => null);
  if (owner !== null) {
    const state = await ownerState(c, owner);
    // A silent worker counts as gone only after it was asked and did not answer.
    if (state.alive || (state.silent && !(silent?.id === owner && silent.seen === state.silent.seen))) report.busy = true;
    else {
      need();
      await stopOrphans(c, owner);
      const receipt = isUuid(owner) ? await readReceipt(c, owner).catch(() => undefined) : undefined;
      if (receipt && !DONE.has(receipt.status) && !KEPT.has(receipt.status)) {
        // A job that never reported a worker was not started: it simply stays queued.
        if (receipt.status !== 'queued' || receipt.worker_pid) {
          await writeReceipt(c, { ...receipt, status: 'interrupted', reason: 'worker_died', interrupted_at: iso(now) });
          await unmark(c, owner);
        }
      }
      await rm(p.lock, { force: true });
      owner = null;
    }
  }

  // 2. Waiting jobs, oldest first. A closed gate holds every job of that provider
  // with no provider request; when it is due, the oldest job alone tries.
  const gates = await readGates(c);
  const jobs = await loadActive(c);
  for (const job of jobs) {
    const receipt = job.receipt;
    if (!receipt || !job.request || DONE.has(receipt.status) || KEPT.has(receipt.status) || receipt.status === 'duplicate_of') {
      need(); await unmark(c, job.id); continue; // A stale marker.
    }
    if (job.id === owner) continue;
    if (!WAITING.has(receipt.status)) {
      // "running" with no worker holding the lock: the worker is gone. Keep the request.
      need();
      await writeReceipt(c, { ...receipt, status: 'interrupted', reason: 'worker_died', interrupted_at: iso(now) });
      await unmark(c, job.id);
      continue;
    }
    const gated = providersOf(job.request.url).filter(name => gates[name]);
    // Out of automatic tries after 24 h: the request is kept, not failed. A
    // provider deadline is always waited out first, however long it is.
    if (gated.length && gated.every(name => gates[name].mode === 'retry' && !gates[name].deadline_at)
      && receipt.retry_since && now - Date.parse(receipt.retry_since) > WINDOW) {
      need();
      const { retry, needs_auth, ...kept } = receipt;
      await writeReceipt(c, { ...kept, status: 'interrupted', reason: 'retries_exhausted', interrupted_at: iso(now) });
      await unmark(c, job.id);
      continue;
    }
    // A gate holds its jobs until it is due; then one job tries while the others keep waiting.
    const blocks = gated.filter(name => report.busy || now < Date.parse(gates[name].next_at));
    if (blocks.length) {
      const name = blocks.find(n => gates[n].mode === 'auth') || blocks[0];
      const gate = gates[name];
      const since = receipt.retry_since || iso(now);
      const want = gate.mode === 'auth'
        ? { status: 'needs_auth', needs_auth: { provider: name, since: gate.since, reason: gate.reason, next_probe_at: gate.next_at } }
        : { status: 'retry_wait', retry_since: since, retry: { attempt: gate.attempt, next_at: gate.next_at, reason: gate.reason, provider: name } };
      if (receipt.status !== want.status || JSON.stringify(receipt.retry) !== JSON.stringify(want.retry) || JSON.stringify(receipt.needs_auth) !== JSON.stringify(want.needs_auth)) {
        need();
        const { retry, needs_auth, ...kept } = receipt;
        await writeReceipt(c, { ...kept, ...want });
      }
      continue;
    }
    if (report.busy) {
      if (receipt.status !== 'queued') { // Its gate opened; it now simply waits its turn.
        need();
        const { retry, needs_auth, ...kept } = receipt;
        await writeReceipt(c, { ...kept, status: 'queued' });
      }
      continue;
    }
    need();
    if (await startWorker(c, job, deps)) { report.started = job.id; if (deps.inline) report.inline = job.id; }
    report.busy = true;
  }
  if (c.relay) relayed(await mirrorOpen(c, deps, need, id => view(c, id)));
  return report;
}

// Take the download lock for one job and start its worker. Under the state lock.
async function startWorker(c, job, deps) {
  const p = paths(c);
  let handle;
  try { handle = await open(p.lock, 'wx', 0o600); } catch (e) { if (e.code === 'EEXIST') return false; throw e; }
  await handle.writeFile(job.id);
  await handle.close();
  const receipt = job.receipt;
  const base = { ...receipt, status: 'running', started_at: receipt.started_at || iso(deps.now()), worker_started_at: iso(Date.now()) };
  await rm(p.beat(job.id), { force: true });
  if (deps.inline) {
    inlineRunning.add(job.id);
    await writeReceipt(c, { ...base, worker_pid: process.pid });
    return true;
  }
  try {
    const child = spawn(process.execPath, [join(root, 'runtime/worker.mjs'), p.job(job.id)], { detached: true, stdio: 'ignore', env: privateEnv() });
    await new Promise((ok, fail) => { child.once('spawn', ok); child.once('error', fail); });
    child.unref();
    await writeReceipt(c, { ...base, worker_pid: child.pid });
    return true;
  } catch {
    await writeReceipt(c, { ...receipt, status: 'interrupted', reason: 'worker_start_failed', interrupted_at: iso(deps.now()) });
    await unmark(c, job.id);
    await rm(p.lock, { force: true });
    return false;
  }
}

// Run the Python helper for one try. It owns the time budget; Node only steps
// in well after it, and then stops the helper's whole process group (GoFi too).
export function runAttempt(c, id, request, { budget = BUDGET_SECONDS, grace = BACKSTOP_SECONDS, onChild = () => {} } = {}) {
  const p = paths(c);
  const args = [join(root, 'skills/gofi-track/scripts/gofi_run.py'), request.url, '--repo', request.repo, '--output', request.output,
    '--concurrency', '2', '--result-json', join(p.job(id), 'gofi-result.json'), '--auth-verdict', p.verdict, '--budget-seconds', String(budget)];
  return new Promise((ok, fail) => {
    const child = spawn(c.python, args, { cwd: request.repo, env: privateEnv(), detached: true, stdio: ['ignore', 'pipe', 'ignore'] });
    const chunks = [];
    let size = 0;
    let stopped = false;
    child.stdout.on('data', chunk => { size += chunk.length; if (size <= 16 * 1024 * 1024) chunks.push(chunk); });
    const backstop = setTimeout(() => {
      stopped = true;
      try { process.kill(-child.pid, 'SIGKILL'); } catch { /* already gone */ }
    }, (budget + grace) * 1000);
    child.once('spawn', () => onChild(child));
    child.once('error', () => { clearTimeout(backstop); fail(Object.assign(new Error('Helper could not run; inspect the selected job before retrying'), { reason: 'helper_failed' })); });
    // If the helper is gone but something it started still holds its output
    // open, do not wait for that: stop what is left of its process group.
    child.once('exit', () => {
      const straggler = setTimeout(() => { try { process.kill(-child.pid, 'SIGKILL'); } catch { /* already gone */ } }, 2000);
      child.once('close', () => clearTimeout(straggler));
    });
    child.once('close', () => {
      clearTimeout(backstop);
      if (stopped) return fail(Object.assign(new Error('Helper exceeded its time budget and was stopped'), { reason: 'budget_exhausted' }));
      try { ok(JSON.parse(Buffer.concat(chunks).toString('utf8'))); }
      catch { fail(Object.assign(new Error('Helper returned invalid JSON; raw provider output withheld'), { reason: 'helper_failed' })); }
    });
  });
}

// The worker: try the job, record what happened, sleep through short retry
// waits, and release the lock. It never starts a different job by itself.
export async function work(c, id, deps = realDeps) {
  const p = paths(c);
  let timer;
  const beat = { pid: process.pid };
  const writeBeat = () => atomicJson(p.beat(id), beat).catch(() => {});
  const report = () => { const at = new Date(); utimes(p.beat(id), at, at).catch(writeBeat); };
  try {
    if (!deps.inline) {
      // The first heartbeat is written when the helper starts (onChild); until
      // then the receipt's worker_started_at stands in for it.
      timer = setInterval(report, HEARTBEAT_MS);
      timer.unref();
      process.on(NUDGE, report); // pump asks a silent worker to report; see confirmSilent.
    }
    const request = await readJson(p.request(id));
    for (;;) {
      await withStateLock(c, async () => {
        const receipt = await readReceipt(c, id);
        await writeReceipt(c, { ...receipt, status: 'running', worker_pid: process.pid, attempts: (receipt.attempts || 0) + 1 });
      });
      let result, error;
      try {
        result = await (deps.inline ? deps.attempt(c, id, request) : runAttempt(c, id, request, { onChild: child => { beat.child_pid = child.pid; writeBeat(); activeChild = child; } }));
      } catch (e) { error = e; }
      activeChild = null;
      const wake = await withStateLock(c, () => settle(c, id, request, result, error, deps));
      if (wake === null || wake - deps.now() > SLEEP_MAX) break;
      await deps.sleep(Math.max(0, wake - deps.now()));
    }
  } finally {
    clearInterval(timer);
    process.off(NUDGE, report);
    inlineRunning.delete(id);
    await withStateLock(c, async () => {
      const receipt = await readReceipt(c, id).catch(() => undefined);
      if (receipt?.status === 'running') { // The worker itself failed; keep the request.
        await writeReceipt(c, { ...receipt, status: 'interrupted', reason: 'worker_error', interrupted_at: iso(deps.now()) });
        await unmark(c, id);
      }
      // An operator may have replaced the lock; never remove another job's lock.
      if (await readFile(p.lock, 'utf8').catch(() => '') === id) await rm(p.lock, { force: true });
    }).catch(() => {});
  }
}
let activeChild = null;
// SIGTERM to the worker asks GoFi to stop cleanly; the job is then kept as interrupted.
export function stopActiveChild() {
  if (activeChild) { try { process.kill(activeChild.pid, 'SIGTERM'); } catch { /* gone */ } }
}

// Record the result of one try. Returns the time of the next try by this
// worker, or null when the worker is done with the job. Under the state lock.
async function settle(c, id, request, result, error, deps) {
  const now = deps.now();
  const { retry, needs_auth, reason, worker_pid, ...receipt } = await readReceipt(c, id);
  const gates = await readGates(c);
  const names = providersOf(request.url);
  const outcome = error ? { state: 'interrupted', reason: error.reason || 'helper_failed' }
    : result?.outcome?.state ? result.outcome
      : { state: result?.status === 'verified_new_files' ? 'verified' : 'needs_review' }; // Helper without outcomes.
  const saveGates = () => atomicJson(paths(c).gates, gates);
  const finish = async status => {
    const { retry_since, ...rest } = receipt;
    await writeReceipt(c, { ...rest, status, ...(outcome.reason ? { reason: outcome.reason } : {}), ...(result ? { result } : {}),
      ...(KEPT.has(status) ? { interrupted_at: iso(now) } : { finished_at: iso(now) }) });
    await unmark(c, id);
    return null;
  };

  if (outcome.state === 'needs_auth') {
    // The helper already made its one recovery attempt. Latch: hold this
    // provider's jobs without asking it again until the next probe is due.
    const name = names.includes(outcome.provider) ? outcome.provider : 'deezer';
    const since = gates[name]?.mode === 'auth' ? gates[name].since : iso(now);
    gates[name] = { mode: 'auth', since, reason: outcome.reason || 'auth_required', next_at: iso(now + PROBE_MS) };
    await saveGates();
    await writeReceipt(c, { ...receipt, status: 'needs_auth', result,
      needs_auth: { provider: name, since, reason: gates[name].reason, next_probe_at: gates[name].next_at } });
    return null;
  }
  if (outcome.state === 'retry') {
    const closed = names.includes(outcome.provider) ? [outcome.provider] : names;
    const attempt = Math.max(0, ...closed.map(name => (gates[name]?.mode === 'retry' ? gates[name].attempt : 0))) + 1;
    const deadline = Date.parse(outcome.retry_after_at) || 0;
    // The later of our backoff and the provider's deadline; jitter never shortens the deadline.
    const next = Math.max(now + schedule(attempt, deps.random()), deadline);
    // The gate closes for this failure too. A job whose 24 h ran out is kept by the next pump.
    for (const name of closed) {
      gates[name] = { mode: 'retry', attempt, next_at: iso(next), reason: outcome.reason, since: gates[name]?.since || iso(now),
        ...(deadline > now ? { deadline_at: iso(deadline) } : {}) };
    }
    await saveGates();
    await writeReceipt(c, { ...receipt, status: 'retry_wait', retry_since: receipt.retry_since || iso(now), result,
      retry: { attempt, next_at: iso(next), reason: outcome.reason, provider: closed[0] } });
    return next;
  }
  if (outcome.state === 'interrupted') return finish('interrupted');
  // A real answer came back, so the providers are reachable again.
  if (names.some(name => gates[name]) && outcome.reason !== 'configuration') { for (const name of names) delete gates[name]; await saveGates(); }
  return finish(DONE.has(outcome.state) ? outcome.state : 'needs_review');
}

// A successful sign-in check clears that provider's needs-auth latch.
export async function clearAuthLatch(c, providers) {
  if (!providers.length) return;
  const gates = await readGates(c);
  if (!providers.some(name => gates[name]?.mode === 'auth')) return;
  await withStateLock(c, async () => {
    const current = await readGates(c);
    for (const name of providers) if (current[name]?.mode === 'auth') delete current[name];
    await atomicJson(paths(c).gates, current);
  });
}
