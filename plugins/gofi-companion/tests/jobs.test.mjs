// Offline job-store tests with a fake clock and a fake provider. No worker
// processes: jobs run inline, so every provider request is counted exactly.
import test, { after } from 'node:test';
import assert from 'node:assert/strict';
import { mkdtemp, mkdir, writeFile, chmod, rm, readFile, readdir, stat, symlink, utimes } from 'node:fs/promises';
import { randomUUID } from 'node:crypto';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { performance } from 'node:perf_hooks';

const home = await mkdtemp(join(tmpdir(), 'gofi-jobs '));
process.env.HOME = home;
process.env.GOFI_REPO = join(home, 'repo');
process.env.GOFI_PYTHON = join(home, 'no-python');
delete process.env.GOFI_ENV_FILE;
await mkdir(join(home, 'repo'), { recursive: true });
await mkdir(join(home, '.config/gofi-companion'), { recursive: true });
await writeFile(join(home, 'repo/gofi'), '#!/bin/sh\ncase "$*" in\n  *"--help") echo "--check --force --result-json --env-file";;\n  *) exit 99;;\nesac\n');
await chmod(join(home, 'repo/gofi'), 0o700);
after(async () => { await chmod(join(home), 0o700).catch(() => {}); await rm(home, { recursive: true, force: true }); });

const { invoke } = await import('../runtime/adapter.mjs');
const { settings, hostId, legacyHostId } = await import('../runtime/core.mjs');
const { pump, schedule, withStateLock, QUEUE_CAP } = await import('../runtime/jobs.mjs');

const T0 = Date.parse('2030-01-01T00:00:00.000Z');
const MIN = 60_000, HOUR = 60 * MIN;
const track = n => `https://www.deezer.com/track/${n}`;
const spotify = n => `https://open.spotify.com/track/s${n}`;
const ok = { status: 'verified_new_files', outcome: { state: 'verified' }, files: [{ path: '/music/a.flac', status: 'verified', sha256: 'ab'.repeat(32), bytes: 10, codec: 'FLAC' }] };
const down = { status: 'needs_review', outcome: { state: 'retry', reason: 'network', code: 12 } };

// A private world per test: its own state folder, profile, clock and provider.
async function world(provider, { relay = false, roots = [] } = {}) {
  const dir = await mkdtemp(join(home, 'w-'));
  process.env.GOFI_COMPANION_STATE_DIR = join(dir, 'state');
  const profile = { track_output: join(dir, 'Tracks'), playlist_output: join(dir, 'Playlist'), output_roots: roots };
  if (relay) profile.relay = { enabled: true, dir: join(dir, 'relay') };
  await writeFile(join(home, '.config/gofi-companion/profile.json'), JSON.stringify(profile));
  const w = { dir, t: T0, calls: [], slept: [], relay: join(dir, 'relay'), state: join(dir, 'state') };
  w.deps = {
    inline: true, now: () => w.t, random: () => 0.5, fault: async () => {},
    sleep: async ms => { w.slept.push(ms); w.t += ms; },
    attempt: async (c, id, request) => { w.calls.push({ id, url: request.url, at: w.t }); return provider(request, w); },
  };
  w.start = (url, more = {}) => invoke('download_start', { url, ...more }, w.deps);
  w.status = id => invoke('job_status', { job_id: id }, w.deps);
  w.pump = () => invoke('pump', {}, w.deps);
  w.retry = id => invoke('job_retry', { job_id: id }, w.deps);
  w.statuses = async ids => Promise.all(ids.map(async id => (await w.status(id)).status));
  w.c = await settings();
  return w;
}
const ids = n => Array.from({ length: n }, () => randomUUID());
async function tree(dir) {
  const out = [`${dir}:${await stat(dir).then(s => s.mtimeMs, () => 0)}`];
  for (const entry of await readdir(dir, { withFileTypes: true, recursive: true }).catch(() => [])) {
    const path = join(entry.parentPath, entry.name);
    out.push(`${path}:${(await stat(path)).mtimeMs}`);
  }
  return out.sort();
}

test('helper outcomes map to job states (B11)', async () => {
  const table = [
    [{ state: 'verified' }, 'verified'], [{ state: 'verified_existing' }, 'verified_existing'],
    [{ state: 'needs_review', reason: 'partial' }, 'needs_review'], [{ state: 'failed', reason: 'not_found' }, 'failed'],
    [{ state: 'interrupted', reason: 'disk_full' }, 'interrupted'], [{ state: 'needs_auth', provider: 'deezer', reason: 'auth_required' }, 'needs_auth'],
    [{ state: 'retry', reason: 'network', code: 12 }, 'retry_wait'],
  ];
  for (const [outcome, expected] of table) {
    const w = await world(() => ({ status: 'x', outcome }));
    w.deps.sleep = async () => { throw new Error('stop after the first try'); };
    const job = await w.start(track(1)).catch(() => null);
    const receipt = await w.status(job?.job_id || (await invoke('jobs_list', {}, w.deps)).jobs[0].job_id);
    assert.equal(receipt.status, expected, JSON.stringify(outcome));
    if (outcome.reason && expected !== 'retry_wait' && expected !== 'needs_auth') assert.equal(receipt.reason, outcome.reason);
  }
  // A helper from an older build has no outcome: only its verified status counts.
  for (const [status, expected] of [['verified_new_files', 'verified'], ['needs_collection_reconciliation', 'needs_review']]) {
    const w = await world(() => ({ status }));
    assert.equal((await w.status((await w.start(track(1))).job_id)).status, expected);
  }
  const broken = await world(() => { throw new Error('Helper returned invalid JSON; raw provider output withheld'); });
  const receipt = await broken.status((await broken.start(track(1))).job_id);
  assert.deepEqual([receipt.status, receipt.reason], ['interrupted', 'helper_failed']);
});

test('retry waits are 30 s, 2 min, 10 min, then 30 min, with bounded jitter', () => {
  assert.deepEqual([1, 2, 3, 4, 9].map(n => schedule(n, 0.5)), [30_000, 120_000, 600_000, 1_800_000, 1_800_000]);
  for (const n of [1, 2, 3]) {
    assert.equal(schedule(n, 0), schedule(n, 0.5) * 0.8);
    assert.equal(schedule(n, 1), schedule(n, 0.5) * 1.2);
  }
  // "At most one try per 30 min": the slow step is never shortened.
  assert.equal(schedule(4, 0), 1_800_000);
  assert.equal(schedule(4, 1), 1_800_000 * 1.2);
});

test('FI-12: an outage is waited out with one request per step for all jobs', async () => {
  // The three ways a provider can be out: no network, a 503, and a 429 that names no time.
  for (const [reason, code] of [['network', 12], ['provider_error', 14], ['rate_limited', 13]]) {
    let up = false;
    const w = await world(() => (up ? ok : { status: 'needs_review', outcome: { state: 'retry', reason, code } }));
    const jobs = ids(5);
    for (const [i, id] of jobs.entries()) await w.start(track(i + 1), { request_id: id });
    // The first job tried at 0 s, +30 s, +2 min and +10 min, sleeping in between.
    assert.deepEqual(w.slept, [30_000, 120_000, 600_000], reason);
    assert.equal(w.calls.length, 4, reason);
    assert(w.calls.every(call => call.id === jobs[0]), `${reason}: only the oldest job asks the provider`);
    assert.deepEqual(await w.statuses(jobs), Array(5).fill('retry_wait'), reason);
    const first = await w.status(jobs[0]);
    assert.deepEqual([first.retry.attempt, first.retry.reason], [4, reason]);
    assert.equal(Date.parse(first.retry.next_at), w.t + 30 * MIN, reason);
    assert.deepEqual((await w.status(jobs[4])).retry, first.retry, `${reason}: every held job shows the same wait`);
    // Three hours of outage: one request per 30 minutes, whatever the number of jobs or pump runs.
    const before = w.calls.length;
    for (let step = 0; step < 6; step++) {
      w.t += 10 * MIN; await w.pump();
      w.t += 10 * MIN; await w.pump();
      w.t += 10 * MIN; await w.pump();
    }
    assert.equal(w.calls.length - before, 6, reason);
    assert((await w.statuses(jobs)).every(status => status === 'retry_wait'), `${reason}: no job ends failed`);
    // Provider back: one probe by the oldest job, then the rest follow in order.
    up = true;
    w.t += 30 * MIN;
    const mark = w.calls.length;
    await w.pump();
    assert.deepEqual(w.calls.slice(mark).map(call => call.id), jobs, reason);
    assert.deepEqual(await w.statuses(jobs), Array(5).fill('verified'), reason);
  }
});

test('FI-12: after 24 h without success a job is kept as interrupted and one retry finishes it', async () => {
  let up = false;
  const w = await world(() => (up ? ok : down));
  const jobs = ids(2);
  for (const [i, id] of jobs.entries()) await w.start(track(i + 1), { request_id: id });
  for (let i = 0; i < 60 && (await w.status(jobs[0])).status === 'retry_wait'; i++) { w.t += 30 * MIN; await w.pump(); }
  const kept = await w.status(jobs[0]);
  assert.deepEqual([kept.status, kept.reason], ['interrupted', 'retries_exhausted']);
  assert(w.t - T0 > 24 * HOUR && w.t - T0 < 25 * HOUR);
  const calls = w.calls.length;
  w.t += 5 * HOUR; await w.pump();
  assert.equal(w.calls.length, calls, 'an interrupted job is never started by pump');
  up = true;
  assert.equal((await w.retry(jobs[0])).status, 'verified');
  assert.equal(w.calls.length, calls + 1);
});

test('FI-20: a provider deadline is waited out in full, also across a restart', async () => {
  for (const form of ['seconds', 'date']) {
    let phase = 0;
    const w = await world((request, world) => {
      if (phase === 0) { phase = 1; return { status: 'x', outcome: { state: 'retry', reason: 'rate_limited', code: 13, provider: 'deezer', retry_after_at: new Date(world.t + (form === 'seconds' ? HOUR : 2 * HOUR)).toISOString() } }; }
      return ok;
    });
    const deadline = T0 + (form === 'seconds' ? HOUR : 2 * HOUR);
    const jobs = ids(3);
    for (const [i, id] of jobs.entries()) await w.start(track(i + 1), { request_id: id });
    assert.equal(w.calls.length, 1);
    assert.deepEqual(w.slept, [], 'a long deadline frees the worker instead of sleeping');
    const held = async when => {
      for (const id of jobs) {
        const receipt = await w.status(id);
        assert.equal(receipt.status, 'retry_wait', when);
        assert(Date.parse(receipt.retry.next_at) >= deadline, `${when}: next_at is at or after the deadline`);
      }
    };
    await held('at the start');
    // "Restart" at +10 min: nothing is in memory; the saved absolute time still holds.
    w.t += 10 * MIN; await w.pump();
    await held('after the restart');
    w.t = deadline - 1; await w.pump();
    await held('just before the deadline');
    assert.equal(w.calls.length, 1, 'zero provider calls before the deadline');
    w.t = deadline; await w.pump();
    assert.deepEqual(w.calls.slice(1).map(call => call.id), jobs, 'one probe, then the rest in order');
  }
});

test('a deadline longer than the 24 h window is still waited out', async () => {
  let phase = 0;
  const w = await world((request, world) => (phase++ === 0
    ? { status: 'x', outcome: { state: 'retry', reason: 'rate_limited', code: 13, provider: 'deezer', retry_after_at: new Date(world.t + 30 * HOUR).toISOString() } } : ok));
  const job = await w.start(track(1));
  w.t += 29 * HOUR; await w.pump();
  assert.equal((await w.status(job.job_id)).status, 'retry_wait');
  w.t += HOUR; await w.pump();
  assert.equal((await w.status(job.job_id)).status, 'verified');
});

test('FI-21: a missing sign-in holds jobs without provider calls, then they run by themselves', async () => {
  let signedIn = false;
  const w = await world(() => (signedIn ? ok : { status: 'preflight_blocked', outcome: { state: 'needs_auth', provider: 'deezer', reason: 'auth_required' } }));
  const jobs = ids(3);
  for (const [i, id] of jobs.entries()) await w.start(track(i + 1), { request_id: id });
  assert.equal(w.calls.length, 1, 'only the first job met the provider');
  assert.deepEqual(await w.statuses(jobs), Array(3).fill('needs_auth'));
  assert.equal((await w.status(jobs[2])).needs_auth.provider, 'deezer');
  // Re-probe at most every 15 minutes, by one job.
  w.t += 14 * MIN; await w.pump();
  assert.equal(w.calls.length, 1);
  w.t += MIN; await w.pump(); await w.pump();
  assert.equal(w.calls.length, 2);
  assert.deepEqual(await w.statuses(jobs), Array(3).fill('needs_auth'));
  // Sign-in restored: the next due probe works and the held jobs follow in order.
  signedIn = true;
  w.t += 15 * MIN;
  const mark = w.calls.length;
  await w.pump();
  assert.deepEqual(w.calls.slice(mark).map(call => call.id), jobs);
  assert.deepEqual(await w.statuses(jobs), Array(3).fill('verified'));
});

test('a successful sign-in check releases the held jobs at once', async () => {
  let signedIn = false;
  const w = await world(() => (signedIn ? ok : { status: 'x', outcome: { state: 'needs_auth', provider: 'deezer', reason: 'auth_required' } }));
  const jobs = ids(2);
  for (const [i, id] of jobs.entries()) await w.start(track(i + 1), { request_id: id });
  assert.deepEqual(await w.statuses(jobs), ['needs_auth', 'needs_auth']);
  signedIn = true;
  // A stand-in for the sign-in helper: it reports that Deezer works.
  await writeFile(process.env.GOFI_PYTHON, '#!/bin/sh\necho \'{"deezer":{"status":"authenticated"},"spotify":{"status":"not_requested"}}\'\n');
  await chmod(process.env.GOFI_PYTHON, 0o700);
  try {
    w.t += MIN; // Long before the next 15-minute probe.
    assert.equal((await invoke('auth_check', {}, w.deps)).deezer.status, 'authenticated');
  } finally { await rm(process.env.GOFI_PYTHON); }
  assert.deepEqual(await w.statuses(jobs), ['verified', 'verified']);
});

test('a Spotify outage does not hold Deezer links', async () => {
  const w = await world(request => (request.url.includes('spotify')
    ? { status: 'x', outcome: { state: 'retry', reason: 'network', code: 12, provider: 'spotify' } } : ok));
  w.deps.sleep = async () => { throw new Error('stop after the first try'); };
  const [a, b] = ids(2);
  await w.start(spotify(1), { request_id: a }).catch(() => {});
  await w.start(track(2), { request_id: b });
  assert.deepEqual(await w.statuses([a, b]), ['retry_wait', 'verified']);
});

test('a Spotify sign-in problem does not hold Deezer links', async () => {
  const w = await world(request => (request.url.includes('spotify')
    ? { status: 'x', outcome: { state: 'needs_auth', provider: 'spotify', reason: 'auth_required' } } : ok));
  const [a, b, c] = ids(3);
  await w.start(spotify(1), { request_id: a });
  await w.start(spotify(2), { request_id: b });
  await w.start(track(3), { request_id: c });
  assert.deepEqual(await w.statuses([a, b, c]), ['needs_auth', 'needs_auth', 'verified']);
  assert.deepEqual(w.calls.map(call => call.id), [a, c]);
});

test('a Deezer sign-in problem also holds Spotify links, which need Deezer for the audio', async () => {
  const w = await world(() => ({ status: 'x', outcome: { state: 'needs_auth', provider: 'deezer', reason: 'auth_required' } }));
  const [a, b] = ids(2);
  await w.start(track(1), { request_id: a });
  await w.start(spotify(2), { request_id: b });
  assert.deepEqual(await w.statuses([a, b]), ['needs_auth', 'needs_auth']);
  assert.equal(w.calls.length, 1);
});

test('a user retry of a held job probes at once', async () => {
  let signedIn = false;
  const w = await world(() => (signedIn ? ok : { status: 'x', outcome: { state: 'needs_auth', provider: 'deezer', reason: 'auth_required' } }));
  const [a, b] = ids(2);
  await w.start(track(1), { request_id: a });
  await w.start(track(2), { request_id: b });
  signedIn = true;
  w.t += 2 * MIN;
  await w.retry(b);
  assert.deepEqual(await w.statuses([a, b]), ['verified', 'verified']);
});

test('FI-9: a busy host queues another link and names a duplicate of the same link', async () => {
  let release;
  const gate = new Promise(resolve => { release = resolve; });
  const w = await world(async () => { await gate; return ok; });
  const [a, b, dup] = ids(3);
  const running = w.start(track(1), { request_id: a });
  for (let i = 0; i < 200 && !w.calls.length; i++) await new Promise(resolve => setTimeout(resolve, 5));
  const queued = await w.start(track(2), { request_id: b });
  assert.equal(queued.status, 'queued');
  const twin = await w.start(track(1) + '?utm=x', { request_id: dup });
  assert.equal(twin.duplicate_of, a);
  assert.equal(twin.job_id, dup);
  release();
  await running;
  await w.pump();
  assert.deepEqual(await w.statuses([a, b]), ['verified', 'verified']);
  const shown = await w.status(dup);
  assert.deepEqual([shown.status, shown.duplicate_of, shown.result.files[0].sha256], ['verified', a, ok.files[0].sha256]);
  assert.deepEqual(w.calls.map(call => call.id), [a, b], 'the duplicate started no work');
});

test('the queue holds at most the cap and refuses the next request without a receipt', async () => {
  const w = await world(() => down);
  w.deps.sleep = async ms => { w.t += ms; };
  const jobs = ids(QUEUE_CAP + 1);
  for (const [i, id] of jobs.slice(0, QUEUE_CAP).entries()) await w.start(track(i + 1), { request_id: id });
  await assert.rejects(w.start(track(99), { request_id: jobs[QUEUE_CAP] }), /queue is full.*Nothing was started/i);
  await assert.rejects(w.status(jobs[QUEUE_CAP]), /Unknown job/);
});

test('job_retry: fixed errors, one per minute, never while running or done (B10, B14)', async () => {
  let outcome = { state: 'interrupted', reason: 'disk_full' };
  const w = await world(() => ({ status: 'x', outcome }));
  await assert.rejects(w.status(randomUUID()), error => error.message === 'Unknown job. Use jobs_list to find recent job IDs.' && !error.message.includes(w.state));
  await assert.rejects(w.retry(randomUUID()), /Unknown job/);
  const job = await w.start(track(1));
  assert.deepEqual([(await w.status(job.job_id)).status, w.calls.length], ['interrupted', 1]);
  w.t += 5 * HOUR; await w.pump();
  assert.equal(w.calls.length, 1, 'no automatic retry of an interrupted job');
  outcome = { state: 'interrupted', reason: 'stopped' };
  assert.equal((await w.retry(job.job_id)).status, 'interrupted');
  assert.equal(w.calls.length, 2);
  await assert.rejects(w.retry(job.job_id), /less than a minute ago/);
  w.t += MIN;
  outcome = { state: 'verified' };
  const done = await w.retry(job.job_id);
  assert.deepEqual([done.status, done.job_id, done.request_id, w.calls.length], ['verified', job.job_id, job.job_id, 3]);
  w.t += MIN;
  await assert.rejects(w.retry(job.job_id), /already verified/);
});

test('G3: output must be inside a configured music folder, also through links', async () => {
  const w = await world(() => ok, { roots: [] });
  const outside = join(w.dir, 'elsewhere');
  await mkdir(outside, { recursive: true });
  await mkdir(join(w.dir, 'Tracks'), { recursive: true });
  await symlink(outside, join(w.dir, 'Tracks/escape'));
  for (const output of [outside, join(w.dir, 'Tracks/../elsewhere'), join(w.dir, 'Tracks/escape/sub'), '/'])
    await assert.rejects(w.start(track(1), { output }), /inside a configured GoFi music folder/);
  await assert.rejects(w.start(track(1), { output: 'relative/path' }), /absolute/);
  assert.equal(w.calls.length, 0);
  assert.equal((await w.start(track(1), { output: join(w.dir, 'Tracks/new/sub') })).status, 'verified');
  assert.equal((await w.start(track(2), { output: join(w.dir, 'Playlist') })).status, 'verified');
  // An extra folder is allowed only when the Mac's own profile names it.
  const extraRoot = join(home, 'extra-root');
  const extra = await world(() => ok, { roots: [extraRoot] });
  assert.equal((await extra.start(track(3), { output: join(extraRoot, 'sub') })).status, 'verified');
});

test('B13: the host identity is a stored install ID, and the old hash is still accepted', async () => {
  const w = await world(() => ok);
  const first = (await invoke('status', {}, w.deps)).host_id;
  assert.match(first, /^[a-f0-9]{32}$/);
  assert.equal((await invoke('status', {}, w.deps)).host_id, first);
  assert.equal((await readFile(join(w.state, 'install-id'), 'utf8')).trim(), first);
  assert.equal((await stat(join(w.state, 'install-id'))).mode & 0o777, 0o600);
  assert.notEqual(first, legacyHostId(w.c), 'not derived from the host name');
  assert.equal(await hostId(w.c), first);
  assert.equal((await w.start(track(1), { expected_host_id: legacyHostId(w.c) })).status, 'verified');
  assert.equal((await w.start(track(2), { expected_host_id: first })).status, 'verified');
  await assert.rejects(w.start(track(3), { expected_host_id: '0'.repeat(32) }), /host identity changed/);
});

test('FI-11: an unwritable job store accepts nothing and says so', async () => {
  const w = await world(() => ok);
  await mkdir(join(w.state, 'jobs'), { recursive: true });
  await chmod(join(w.state, 'jobs'), 0o500);
  const id = randomUUID();
  try {
    await assert.rejects(w.start(track(1), { request_id: id }), /Nothing was started/);
  } finally { await chmod(join(w.state, 'jobs'), 0o700); }
  assert.equal(w.calls.length, 0);
  await assert.rejects(w.status(id), /Unknown job/);
  assert.equal((await w.start(track(1), { request_id: id })).status, 'verified', 'the same request works once space is back');
});

test('PB9: pump with nothing to do is fast, asks no provider and writes nothing', async () => {
  const w = await world(() => down, { relay: true });
  await invoke('status', {}, w.deps);
  await w.pump(); // The first run pairs the relay folder (host.json).
  await mkdir(join(w.relay, 'inbox'), { recursive: true });
  for (const waiting of [false, true]) {
    if (waiting) {
      const job = await w.start(track(1)); // Leaves one job waiting for a retry that is not due.
      assert.equal((await w.status(job.job_id)).status, 'retry_wait');
    }
    const calls = w.calls.length;
    const before = [await tree(w.state), await tree(w.relay)];
    const started = performance.now();
    for (let i = 0; i < 5; i++) await pump(w.c, w.deps);
    const each = (performance.now() - started) / 5;
    assert.deepEqual([await tree(w.state), await tree(w.relay)], before, 'no file was written');
    assert.equal(w.calls.length, calls);
    assert(each < 100, `pump took ${each.toFixed(1)} ms`);
  }
});

test('a state lock left by a dead process is taken over', async () => {
  const w = await world(() => ok);
  await mkdir(w.state, { recursive: true });
  await writeFile(join(w.state, 'state.lock'), '999999');
  assert.equal(await withStateLock(w.c, async () => 'entered'), 'entered');
  await assert.rejects(stat(join(w.state, 'state.lock')));
  // A lock with no readable owner is released once it is old.
  await writeFile(join(w.state, 'state.lock'), '');
  const old = new Date(Date.now() - 60_000);
  await utimes(join(w.state, 'state.lock'), old, old);
  assert.equal((await w.start(track(1))).status, 'verified');
});

test('a state lock that was taken over is not removed by the earlier holder', async () => {
  const w = await world(() => ok);
  const path = join(w.state, 'state.lock');
  await withStateLock(w.c, async () => { await writeFile(path, 'someone else'); });
  assert.equal(await readFile(path, 'utf8'), 'someone else');
  await rm(path);
});

// ---- Relay inbox (C6) ----------------------------------------------------
async function drop(w, id, body, name = `${id}.json`) {
  await mkdir(join(w.relay, 'inbox'), { recursive: true });
  await writeFile(join(w.relay, 'inbox', name), typeof body === 'string' ? body : JSON.stringify(body));
}
const json = async path => JSON.parse(await readFile(path, 'utf8'));
const missing = path => assert.rejects(stat(path), { code: 'ENOENT' });

test('relay is off by default: an inbox is never read', async () => {
  const w = await world(() => ok);
  const id = randomUUID();
  await drop(w, id, { schema: 1, request_id: id, url: track(1), expected_host_id: await hostId(w.c) });
  await w.pump();
  assert.equal(w.calls.length, 0);
  assert.deepEqual(await readdir(join(w.relay, 'inbox')), [`${id}.json`]);
  await missing(join(w.relay, 'host.json'));
  // Naming a folder is not enough: the profile must switch the relay on.
  const profile = join(home, '.config/gofi-companion/profile.json');
  await writeFile(profile, JSON.stringify({ ...JSON.parse(await readFile(profile, 'utf8')), relay: { dir: w.relay } }));
  await w.pump();
  assert.equal(w.calls.length, 0);
  await missing(join(w.relay, 'host.json'));
});

test('FI-15: one relay request, repeated and also sent directly, is one job with one receipt', async () => {
  const w = await world(() => ok, { relay: true });
  await w.pump();
  const host = await json(join(w.relay, 'host.json'));
  assert.deepEqual([host.schema, host.host_id], [1, await hostId(w.c)]);
  const id = randomUUID();
  const body = { schema: 1, request_id: id, url: track(7) + '?si=tracking', created_at: 'x', expected_host_id: host.host_id, output: '/etc', quality: 1, command: 'rm -rf /' };
  await drop(w, id, body);
  await w.pump();
  const receipt = await json(join(w.relay, 'receipts', `${id}.json`));
  assert.deepEqual([receipt.request_id, receipt.host_id, receipt.status], [id, host.host_id, 'verified']);
  const stored = await json(join(w.state, 'jobs', id, 'request.json'));
  assert.deepEqual([stored.url, stored.output, stored.via], [track(7), join(w.dir, 'Tracks'), 'relay'], 'paths and commands in the file are ignored');
  await missing(join(w.relay, 'inbox', `${id}.json`));
  for (let i = 0; i < 3; i++) { await drop(w, id, body); await w.pump(); }
  const direct = await w.start(track(7), { request_id: id, expected_host_id: host.host_id });
  assert.equal(direct.resumed, true);
  assert.equal(w.calls.length, 1, 'one worker start');
  assert.deepEqual(await json(join(w.relay, 'receipts', `${id}.json`)), receipt, 'one identical receipt');
  const result = await json(join(w.relay, 'results', `${id}.json`));
  assert.deepEqual([result.request_id, result.status, result.files], [id, 'verified', [{ name: 'a.flac', sha256: ok.files[0].sha256, bytes: 10, codec: 'FLAC' }]]);
  const mirrored = JSON.stringify([receipt, result, host]);
  assert(!mirrored.includes(w.dir) && !mirrored.includes('/music/'), 'no absolute path leaves the Mac');
});

test('FI-16: a crash at any step of the drain neither loses nor doubles the request', async () => {
  for (const step of ['relay_read', 'after_request', 'after_receipt', 'before_mirror']) {
    const w = await world(() => ok, { relay: true });
    const id = randomUUID();
    await drop(w, id, { schema: 1, request_id: id, url: track(1), expected_host_id: await hostId(w.c) });
    let armed = true;
    w.deps.fault = async at => { if (armed && at === step) { armed = false; throw new Error(`killed at ${at}`); } };
    await assert.rejects(w.pump(), /killed at/, step);
    const haveReceipt = await stat(join(w.state, 'jobs', id, 'result.json')).then(() => true, () => false);
    const haveMirror = await stat(join(w.relay, 'receipts', `${id}.json`)).then(() => true, () => false);
    assert(!haveMirror || haveReceipt, `${step}: never a mirrored receipt without a job-store receipt`);
    await w.pump();
    assert.equal((await json(join(w.relay, 'receipts', `${id}.json`))).status, 'verified', step);
    assert.equal(w.calls.length, 1, `${step}: one job`);
    assert.equal((await invoke('jobs_list', {}, w.deps)).jobs.length, 1, step);
  }
});

test('FI-17: a lost acknowledgement is answered with the same receipt', async () => {
  const w = await world(() => ok, { relay: true });
  const id = randomUUID();
  const body = { schema: 1, request_id: id, url: track(1), expected_host_id: await hostId(w.c) };
  await drop(w, id, body);
  await w.pump();
  const receipt = await json(join(w.relay, 'receipts', `${id}.json`));
  await rm(join(w.relay, 'receipts', `${id}.json`)); // The mirror never reached the phone.
  await drop(w, id, body);                             // So the phone sends again.
  await w.pump();
  assert.deepEqual(await json(join(w.relay, 'receipts', `${id}.json`)), receipt);
  await missing(join(w.relay, 'inbox', `${id}.json`)); // The item leaves waiting.
  assert.equal(w.calls.length, 1);
});

test('FI-18: bad, foreign and unfinished inbox files start nothing and never stop the drain', async () => {
  const w = await world(() => ok, { relay: true });
  const host = await hostId(w.c);
  const [foreign, broken, renamed, link, big, syncing, fresh, good] = ids(8);
  await drop(w, foreign, { schema: 1, request_id: foreign, url: track(1), expected_host_id: 'f'.repeat(32) });
  await drop(w, broken, '{"schema": 1, "request_id": ');
  const old = new Date(Date.now() - 10 * MIN);
  await utimes(join(w.relay, 'inbox', `${broken}.json`), old, old);
  await drop(w, renamed, { schema: 1, request_id: randomUUID(), url: track(1), expected_host_id: host });
  await drop(w, link, { schema: 1, request_id: link, url: 'https://evil.test/track/1', expected_host_id: host });
  await drop(w, big, { schema: 1, request_id: big, url: track(1), expected_host_id: host, pad: 'x'.repeat(1024 * 1024) });
  await drop(w, syncing, '', `.${syncing}.json.icloud`);
  await drop(w, fresh, '{"schema": 1, "requ'); // Still being written: tried again next pass.
  await drop(w, 'notes', 'hello', 'notes.txt');
  await drop(w, good, { schema: 1, request_id: good, url: track(2), expected_host_id: host });
  await w.pump();
  assert.deepEqual(w.calls.map(call => call.id), [good], 'only the valid request started a job');
  const left = (await readdir(join(w.relay, 'inbox'))).sort();
  assert.deepEqual(left, [`.${syncing}.json.icloud`, `${foreign}.json`, `${fresh}.json`].sort(), 'other-host and unfinished files are untouched');
  const rejected = Object.fromEntries(await Promise.all((await readdir(join(w.relay, 'rejected'))).filter(name => name.endsWith('.reason.json'))
    .map(async name => [name.replace('.reason.json', ''), (await json(join(w.relay, 'rejected', name))).reason])));
  assert.deepEqual(rejected, { [`${broken}.json`]: 'broken_json', [`${renamed}.json`]: 'name_does_not_match_request_id', [`${link}.json`]: 'unsupported_link', [`${big}.json`]: 'too_large', 'notes.txt': 'bad_name' });
  for (const id of [foreign, broken, renamed, link, big, fresh]) await missing(join(w.relay, 'receipts', `${id}.json`));
  // The unfinished file completes later and is then accepted.
  await drop(w, fresh, { schema: 1, request_id: fresh, url: track(3), expected_host_id: host });
  await w.pump();
  assert.equal((await json(join(w.relay, 'receipts', `${fresh}.json`))).status, 'verified');
});

test('FI-19: inbox files beyond the queue cap wait without a receipt and are accepted later', async () => {
  let up = false;
  const w = await world(() => (up ? ok : down), { relay: true });
  w.deps.sleep = async ms => { w.t += ms; };
  const host = await hostId(w.c);
  const jobs = ids(QUEUE_CAP + 2);
  for (const [i, id] of jobs.entries()) await drop(w, id, { schema: 1, request_id: id, url: track(i + 1), expected_host_id: host });
  await w.pump();
  const accepted = (await readdir(join(w.relay, 'receipts'))).length;
  assert.equal(accepted, QUEUE_CAP, 'no more than the cap is accepted');
  assert.equal((await readdir(join(w.relay, 'inbox'))).length, 2, 'the others wait in the inbox with no receipt');
  up = true;
  w.t += HOUR;
  await w.pump(); // Jobs finish, so the next pass has room.
  await w.pump();
  const receipts = await readdir(join(w.relay, 'receipts'));
  assert.equal(receipts.length, jobs.length, 'none lost');
  assert.equal(new Set(w.calls.filter(call => call.at >= T0 + HOUR).map(call => call.id)).size, jobs.length, 'none doubled or skipped');
  assert.deepEqual(await readdir(join(w.relay, 'inbox')), []);
  for (const id of jobs) assert.equal((await json(join(w.relay, 'results', `${id}.json`))).status, 'verified');
});

test('relay mirrors waiting states and reads at most 20 files per pass', async () => {
  const w = await world(() => ({ status: 'x', outcome: { state: 'needs_auth', provider: 'deezer', reason: 'auth_required' } }), { relay: true });
  const host = await hostId(w.c);
  const id = randomUUID();
  await drop(w, id, { schema: 1, request_id: id, url: track(1), expected_host_id: host });
  await w.pump();
  const receipt = await json(join(w.relay, 'receipts', `${id}.json`));
  assert.deepEqual([receipt.status, receipt.needs_auth.provider], ['needs_auth', 'deezer']);
  await missing(join(w.relay, 'results', `${id}.json`));
  const junk = ids(25);
  for (const name of junk) await drop(w, name, 'not json at all', `${name}.txt`);
  await w.pump();
  assert.equal((await readdir(join(w.relay, 'inbox'))).length, 5);
});

test('relay: while GoFi is not usable the inbox is kept, nothing is acknowledged and nothing is written', async () => {
  const w = await world(() => ok, { relay: true });
  await w.pump(); // Pairs the relay folder.
  const id = randomUUID();
  await drop(w, id, { schema: 1, request_id: id, url: track(1), expected_host_id: await hostId(w.c) });
  const gofi = join(home, 'repo/gofi');
  const working = await readFile(gofi, 'utf8');
  await writeFile(gofi, '#!/bin/sh\necho "an old build"\n');
  try {
    const before = [await tree(w.state), await tree(w.relay)];
    await w.pump();
    assert.deepEqual([await tree(w.state), await tree(w.relay)], before);
    assert.equal(w.calls.length, 0);
  } finally { await writeFile(gofi, working); }
  await w.pump();
  assert.equal((await json(join(w.relay, 'receipts', `${id}.json`))).status, 'verified');
  assert.deepEqual(await readdir(join(w.relay, 'inbox')), []);
});

test('a try that fails after the 24 h window still closes the gate: the job is kept and the next job waits', async () => {
  let slow = false;
  const w = await world((request, w) => { if (slow) w.t += 20 * MIN; return down; });
  const [a, b] = ids(2);
  await w.start(track(1), { request_id: a });
  while (w.t - T0 < 12 * HOUR) { w.t += 30 * MIN; await w.pump(); }
  await w.start(track(2), { request_id: b }); // Accepted 12 h later: its own window is still open.
  while (w.t - T0 < 23 * HOUR) { w.t += 30 * MIN; await w.pump(); }
  assert.deepEqual(await w.statuses([a, b]), ['retry_wait', 'retry_wait']);
  // This try starts inside the first job's window and fails after it.
  slow = true;
  w.t += 30 * MIN;
  assert(w.t - T0 < 24 * HOUR);
  const before = w.calls.length;
  await w.pump();
  assert(w.t - T0 > 24 * HOUR);
  const kept = await w.status(a);
  assert.deepEqual([kept.status, kept.reason, kept.retry], ['interrupted', 'retries_exhausted', undefined]);
  assert.equal(w.calls.length, before + 1, 'one provider request for this step, not one per job');
  const next = await w.status(b);
  assert.equal(next.status, 'retry_wait');
  assert.equal(Date.parse(next.retry.next_at), w.t + 30 * MIN);
});

test('after a success the waits start again at 30 s', async () => {
  let up = false;
  const w = await world(() => (up ? ok : down));
  const [a, b] = ids(2);
  await w.start(track(1), { request_id: a });
  assert.equal((await w.status(a)).retry.attempt, 4);
  up = true;
  w.t += 30 * MIN;
  await w.pump();
  assert.equal((await w.status(a)).status, 'verified');
  // A new, unrelated failure is a first failure again.
  up = false;
  w.deps.sleep = async () => { throw new Error('stop after the first try'); };
  await w.start(track(2), { request_id: b }).catch(() => null);
  const receipt = await w.status(b);
  assert.equal(receipt.status, 'retry_wait');
  assert.equal(receipt.retry.attempt, 1);
  assert.equal(Date.parse(receipt.retry.next_at), w.t + 30_000);
  assert.equal(receipt.retry_since, new Date(w.t).toISOString());
});

test('job_retry leaves a running or a queued job alone', async () => {
  const [a, b] = ids(2);
  const seen = {};
  const w = await world(async (request, w) => {
    if (request.url === track(1)) {
      seen.second = (await w.start(track(2), { request_id: b })).status;
      seen.running = await w.retry(a).then(() => 'restarted', error => error.message);
      seen.queued = await w.retry(b).then(() => 'restarted', error => error.message);
    }
    return ok;
  });
  await w.start(track(1), { request_id: a });
  assert.deepEqual(seen, { second: 'queued', running: 'Job is running; nothing to retry', queued: 'Job is queued; nothing to retry' });
  assert.deepEqual(w.calls.map(call => call.id), [a, b], 'each job ran once');
  assert.deepEqual(await w.statuses([a, b]), ['verified', 'verified']);
});

test('relay: a request ID that already belongs to another link is rejected and the drain goes on', async () => {
  const w = await world(() => ok, { relay: true });
  const host = await hostId(w.c);
  const [used, good] = ids(2).sort(); // The reused ID is read first.
  await w.start(track(1), { request_id: used });
  await drop(w, used, { schema: 1, request_id: used, url: track(2), expected_host_id: host });
  await drop(w, good, { schema: 1, request_id: good, url: track(3), expected_host_id: host });
  await w.pump();
  assert.equal((await json(join(w.relay, 'rejected', `${used}.json.reason.json`))).reason, 'request_id_already_used');
  await missing(join(w.relay, 'inbox', `${used}.json`));
  assert.equal((await json(join(w.relay, 'receipts', `${good}.json`))).status, 'verified');
  assert.deepEqual(w.calls.map(call => call.url), [track(1), track(3)], 'the reused ID started nothing');
  assert.equal((await json(join(w.state, 'jobs', used, 'request.json'))).url, track(1), 'the first request is unchanged');
});
