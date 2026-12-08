// Real worker processes against a fake helper. Offline; nothing leaves this Mac.
import test, { after } from 'node:test';
import assert from 'node:assert/strict';
import { mkdtemp, mkdir, writeFile, chmod, rm, readFile, stat, utimes } from 'node:fs/promises';
import { randomUUID } from 'node:crypto';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import { spawn } from 'node:child_process';

const home = await mkdtemp(join(tmpdir(), 'gofi-worker '));
process.env.HOME = home;
process.env.GOFI_REPO = join(home, 'repo');
process.env.GOFI_COMPANION_STATE_DIR = join(home, 'state');
process.env.GOFI_PYTHON = join(home, 'fake-python');
const repo = process.env.GOFI_REPO, state = process.env.GOFI_COMPANION_STATE_DIR;
await mkdir(repo, { recursive: true });
await mkdir(join(home, '.config/gofi-companion'), { recursive: true });
await writeFile(join(home, '.config/gofi-companion/profile.json'), JSON.stringify({ track_output: join(home, 'Tracks'), playlist_output: join(home, 'Playlist') }));
await writeFile(join(repo, 'gofi'), '#!/bin/sh\ncase "$*" in\n  *"--help") echo "--check --force --result-json --env-file";;\n  *) exit 99;;\nesac\n');
await chmod(join(repo, 'gofi'), 0o700);
// The fake helper: logs each start, can hang (with a child, like GoFi) and
// prints the report stored for the test.
await writeFile(process.env.GOFI_PYTHON, `#!/bin/sh
printf '%s\\n' "$2" >> "$GOFI_REPO/starts"
if [ -f "$GOFI_REPO/hang" ]; then sleep 300 & echo $! > "$GOFI_REPO/grandchild"; wait; fi
started="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
sleep "$(cat "$GOFI_REPO/delay" 2>/dev/null || echo 0.2)"
if [ -f "$GOFI_REPO/report" ]; then cat "$GOFI_REPO/report"; else printf '{"status":"verified_new_files","outcome":{"state":"verified"},"files":[],"timings":{"gofi_started_at":"%s"}}\\n' "$started"; fi
`);
await chmod(process.env.GOFI_PYTHON, 0o700);
after(async () => { await rm(home, { recursive: true, force: true }); });

const { invoke } = await import('../runtime/adapter.mjs');
const { runAttempt, pump, realDeps } = await import('../runtime/jobs.mjs');
const { settings } = await import('../runtime/core.mjs');

const track = n => `https://www.deezer.com/track/${n}`;
const starts = async () => (await readFile(join(repo, 'starts'), 'utf8').catch(() => '')).split('\n').filter(Boolean);
const alive = pid => { try { process.kill(pid, 0); return true; } catch { return false; } };
async function until(check, ms = 8000) {
  for (const end = Date.now() + ms; Date.now() < end; await delay(40)) { const value = await check(); if (value) return value; }
  throw new Error('condition not reached in time');
}
const settled = id => until(async () => { const r = await invoke('job_status', { job_id: id }); return ['running', 'queued'].includes(r.status) ? null : r; });

test('a running job reports its worker and a heartbeat; the lock is freed at the end', async () => {
  // The helper runs for a second, so that a slow machine still sees the job while it runs.
  await writeFile(join(repo, 'delay'), '1');
  const job = await invoke('download_start', { url: track(1) });
  assert.equal(job.status, 'running');
  const live = await until(async () => { const r = await invoke('job_status', { job_id: job.job_id }); return r.heartbeat_at ? r : null; });
  assert(alive(live.worker_pid));
  assert.match(live.worker_started_at, /^\d{4}-/);
  assert(Date.now() - Date.parse(live.heartbeat_at) < 5000);
  const done = await settled(job.job_id);
  assert.equal(done.status, 'verified');
  await until(async () => !(await stat(join(state, 'download.lock')).catch(() => null)));
  // PB7: with nothing to wait for, GoFi starts within a second of the request being accepted.
  const wait = Date.parse(done.result.timings.gofi_started_at) + 999 - Date.parse(done.accepted_at);
  assert(wait < 2000, `accept to start took about ${wait} ms`);
  await rm(join(repo, 'delay'));
});

test('G2: a second link is queued and started by the first worker when it ends', async () => {
  const before = (await starts()).length;
  await writeFile(join(repo, 'delay'), '0.6');
  const [a, b] = [randomUUID(), randomUUID()];
  assert.equal((await invoke('download_start', { url: track(2), request_id: a })).status, 'running');
  assert.equal((await invoke('download_start', { url: track(3), request_id: b })).status, 'queued');
  // No tool call is made while waiting: the worker hands on by itself.
  await until(async () => JSON.parse(await readFile(join(state, 'jobs', b, 'result.json'), 'utf8')).status === 'verified', 10000);
  assert.deepEqual((await starts()).slice(before), [track(2), track(3)]);
  await rm(join(repo, 'delay'));
});

test('FI-7: a killed worker becomes interrupted, frees the lock, and one retry finishes the job', async () => {
  const before = (await starts()).length;
  await writeFile(join(repo, 'hang'), '');
  const id = randomUUID();
  await invoke('download_start', { url: track(4), request_id: id });
  const grandchild = Number(await until(() => readFile(join(repo, 'grandchild'), 'utf8').catch(() => null)));
  const running = await invoke('job_status', { job_id: id });
  process.kill(running.worker_pid, 'SIGKILL');
  const startedAt = Date.now();
  const kept = await until(async () => { const r = await invoke('job_status', { job_id: id }); return r.status === 'interrupted' ? r : null; });
  assert(Date.now() - startedAt < 90_000);
  assert.equal(kept.reason, 'worker_died');
  await assert.rejects(stat(join(state, 'download.lock')), { code: 'ENOENT' });
  await until(() => !alive(grandchild));
  // Nothing replays it by itself, whatever is called.
  await invoke('jobs_list', {});
  await invoke('pump', {});
  await delay(300);
  assert.equal((await starts()).length - before, 1);
  assert.equal((await invoke('job_status', { job_id: id })).status, 'interrupted');
  // A new, different request is not blocked by the dead one.
  await rm(join(repo, 'hang'));
  const other = await invoke('download_start', { url: track(5) });
  assert.equal((await settled(other.job_id)).status, 'verified');
  const again = await invoke('job_retry', { job_id: id });
  assert.equal(again.job_id, id);
  assert.equal((await settled(id)).status, 'verified');
  assert.deepEqual((await starts()).slice(before), [track(4), track(5), track(4)]);
});

test('FI-8: the same request replayed while running, after it ended and after a stale lock starts one worker', async () => {
  const before = (await starts()).length;
  const request = { url: track(6), request_id: randomUUID() };
  const first = await invoke('download_start', request);
  assert.equal(first.resumed, false);
  const during = await Promise.all([invoke('download_start', request), invoke('download_start', request)]);
  assert(during.every(reply => reply.resumed && reply.job_id === request.request_id));
  assert.equal((await settled(request.request_id)).status, 'verified');
  assert.equal((await invoke('download_start', request)).status, 'verified');
  // A lock left behind by a process that no longer exists.
  await writeFile(join(state, 'download.lock'), request.request_id);
  const old = new Date(Date.now() - 60_000);
  await utimes(join(state, 'download.lock'), old, old);
  const after = await invoke('download_start', request);
  assert.deepEqual([after.resumed, after.status], [true, 'verified']);
  await assert.rejects(stat(join(state, 'download.lock')), { code: 'ENOENT' });
  assert.deepEqual((await starts()).slice(before), [track(6)]);
});

test('three identical simultaneous requests are one job', async () => {
  const before = (await starts()).length;
  const request = { url: track(7), request_id: randomUUID() };
  const replies = await Promise.all([invoke('download_start', request), invoke('download_start', request), invoke('download_start', request)]);
  assert.equal(replies.filter(reply => !reply.resumed).length, 1);
  assert.equal((await settled(request.request_id)).status, 'verified');
  assert.equal((await starts()).length - before, 1);
});

test('B12: a helper that overruns its budget is stopped together with its children', { timeout: 30_000 }, async () => {
  await writeFile(join(repo, 'hang'), '');
  await rm(join(repo, 'grandchild'), { force: true });
  const c = await settings();
  const id = randomUUID();
  await mkdir(join(state, 'jobs', id), { recursive: true });
  const started = Date.now();
  const attempt = runAttempt(c, id, { url: track(8), repo, output: join(home, 'Tracks') }, { budget: 1, grace: 1 });
  await assert.rejects(attempt, error => error.reason === 'budget_exhausted');
  assert(Date.now() - started >= 2000 && Date.now() - started < 8000);
  const grandchild = Number(await readFile(join(repo, 'grandchild'), 'utf8'));
  await until(() => !alive(grandchild), 3000);
  await rm(join(repo, 'hang'));
});

test('the helper gets one budget, the job result path and the verdict cache path', async () => {
  await writeFile(process.env.GOFI_PYTHON + '-args', `#!/bin/sh\nprintf '%s\\n' "$@" > "$GOFI_REPO/args"\nprintf '{"status":"x","outcome":{"state":"verified"}}\\n'\n`);
  await chmod(process.env.GOFI_PYTHON + '-args', 0o700);
  const c = { ...await settings(), python: process.env.GOFI_PYTHON + '-args' };
  const id = randomUUID();
  await runAttempt(c, id, { url: track(9), repo, output: join(home, 'Tracks') });
  const args = (await readFile(join(repo, 'args'), 'utf8')).trim().split('\n');
  assert.deepEqual(args.slice(1), [track(9), '--repo', repo, '--output', join(home, 'Tracks'), '--concurrency', '2',
    '--result-json', join(state, 'jobs', id, 'gofi-result.json'), '--auth-verdict', join(state, 'auth-verdict.json'), '--budget-seconds', '7200']);
});

test('a worker asked to stop passes the signal on and keeps the request', { timeout: 30_000 }, async () => {
  await writeFile(join(repo, 'hang'), '');
  await rm(join(repo, 'grandchild'), { force: true });
  const id = randomUUID();
  await invoke('download_start', { url: track(10), request_id: id });
  await until(() => readFile(join(repo, 'grandchild'), 'utf8').catch(() => null));
  process.kill((await invoke('job_status', { job_id: id })).worker_pid, 'SIGTERM');
  const kept = await until(async () => { const r = await invoke('job_status', { job_id: id }); return r.status === 'interrupted' ? r : null; });
  assert.equal(kept.reason, 'helper_failed');
  await rm(join(repo, 'hang'));
});

const idle = () => until(async () => !(await stat(join(state, 'download.lock')).catch(() => null)));
const longAgo = () => new Date(Date.now() - 10 * 60_000);

test('a healthy worker whose heartbeat looks old (the Mac slept) is asked to report and left running', { timeout: 30_000 }, async () => {
  await idle();
  await writeFile(join(repo, 'hang'), '');
  await rm(join(repo, 'grandchild'), { force: true });
  const id = randomUUID();
  await invoke('download_start', { url: track(11), request_id: id });
  await until(() => readFile(join(repo, 'grandchild'), 'utf8').catch(() => null));
  const beat = join(state, 'jobs', id, 'heartbeat.json');
  await until(() => stat(beat).catch(() => null));
  await utimes(beat, longAgo(), longAgo());
  const report = await pump(await settings(), { ...realDeps, patience: 1500 });
  assert.equal(report.busy, true);
  const now = await invoke('job_status', { job_id: id });
  assert.equal(now.status, 'running');
  assert(alive(now.worker_pid));
  assert(Date.now() - (await stat(beat)).mtimeMs < 5000, 'the worker answered by reporting');
  process.kill(now.worker_pid, 'SIGTERM');
  await until(async () => (await invoke('job_status', { job_id: id })).status === 'interrupted');
  await rm(join(repo, 'hang'));
});

test('a worker that stays silent when asked is stopped with its children, and the request is kept', { timeout: 30_000 }, async () => {
  await idle();
  await writeFile(join(repo, 'hang'), '');
  await rm(join(repo, 'grandchild'), { force: true });
  const id = randomUUID();
  await invoke('download_start', { url: track(12), request_id: id });
  const grandchild = Number(await until(() => readFile(join(repo, 'grandchild'), 'utf8').catch(() => null)));
  const beat = join(state, 'jobs', id, 'heartbeat.json');
  await until(() => stat(beat).catch(() => null));
  const { worker_pid } = await invoke('job_status', { job_id: id });
  process.kill(worker_pid, 'SIGSTOP'); // Frozen: it can neither report by itself nor answer.
  await utimes(beat, longAgo(), longAgo());
  const started = Date.now();
  await pump(await settings(), { ...realDeps, patience: 600 });
  assert(Date.now() - started >= 600, 'it was given time to answer first');
  const kept = await invoke('job_status', { job_id: id });
  assert.deepEqual([kept.status, kept.reason], ['interrupted', 'worker_died']);
  await until(() => !alive(worker_pid) && !alive(grandchild));
  await assert.rejects(stat(join(state, 'download.lock')), { code: 'ENOENT' });
  await rm(join(repo, 'hang'));
});

test('a process that only has the old worker\'s number is never stopped, with or without a process list', { timeout: 30_000 }, async () => {
  await idle();
  await delay(300);
  const c = await settings();
  const path = process.env.PATH;
  await mkdir(join(home, 'no-ps'), { recursive: true });
  await writeFile(join(home, 'no-ps/ps'), '#!/bin/sh\nexit 1\n');
  await chmod(join(home, 'no-ps/ps'), 0o700);
  for (const list of [true, false]) {
    const stranger = spawn('/bin/sleep', ['300'], { detached: true, stdio: 'ignore' });
    await new Promise(resolve => stranger.once('spawn', resolve));
    try {
      const id = randomUUID();
      const old = longAgo();
      await mkdir(join(state, 'jobs', id), { recursive: true });
      await mkdir(join(state, 'active'), { recursive: true });
      await writeFile(join(state, 'jobs', id, 'request.json'), JSON.stringify({ url: track(20), output: join(home, 'Tracks'), repo }));
      await writeFile(join(state, 'jobs', id, 'result.json'), JSON.stringify({ job_id: id, request_id: id, kind: 'track', status: 'running',
        accepted_at: old.toISOString(), worker_pid: stranger.pid, worker_started_at: old.toISOString() }));
      await writeFile(join(state, 'jobs', id, 'heartbeat.json'), JSON.stringify({ pid: stranger.pid, child_pid: stranger.pid }));
      await utimes(join(state, 'jobs', id, 'heartbeat.json'), old, old);
      await writeFile(join(state, 'active', id), '');
      await writeFile(join(state, 'download.lock'), id);
      await utimes(join(state, 'download.lock'), old, old);
      if (!list) process.env.PATH = `${join(home, 'no-ps')}:${path}`;
      try { await pump(c, { ...realDeps, patience: 300 }); } finally { process.env.PATH = path; }
      const kept = await invoke('job_status', { job_id: id });
      assert.deepEqual([kept.status, kept.reason], ['interrupted', 'worker_died'], `process list: ${list}`);
      await assert.rejects(stat(join(state, 'download.lock')), { code: 'ENOENT' });
      await delay(200);
      assert(alive(stranger.pid), `the unrelated process survived (process list: ${list})`);
    } finally { stranger.kill('SIGKILL'); }
  }
});
