// The launch agent is a printed template. Nothing is installed or loaded.
import test from 'node:test';
import assert from 'node:assert/strict';
import { mkdtemp, mkdir, writeFile, chmod, rm, readdir } from 'node:fs/promises';
import { execFile, spawn } from 'node:child_process';
import { promisify } from 'node:util';
import { tmpdir } from 'node:os';
import { join, dirname } from 'node:path';
import { fileURLToPath } from 'node:url';

const exec = promisify(execFile);
const root = dirname(dirname(fileURLToPath(import.meta.url)));
const script = join(root, 'scripts/relay-launch-agent.mjs');
const BARE = '/usr/bin:/bin:/usr/sbin:/sbin'; // What launchd gives a job.

async function fixture(profile, { flac = true } = {}) {
  const home = await mkdtemp(join(tmpdir(), 'gofi-agent '));
  await mkdir(join(home, '.config/gofi-companion'), { recursive: true });
  await writeFile(join(home, '.config/gofi-companion/profile.json'), JSON.stringify(profile));
  // A folder of the person's own, as Homebrew's is: the FLAC decoder lives there, not in a system folder.
  const tools = join(home, 'tools & <more>');
  await mkdir(tools);
  if (flac) { await writeFile(join(tools, 'flac'), '#!/bin/sh\n'); await chmod(join(tools, 'flac'), 0o700); }
  return { home, tools, env: { PATH: `${tools}:/usr/bin:/bin`, HOME: home, GOFI_REPO: join(home, 'repo & <co>'), GOFI_PYTHON: '/opt/python & co/python3' } };
}
// Read a property list the way macOS does.
function plist(xml) {
  return new Promise((resolve, reject) => {
    const child = spawn('/usr/bin/plutil', ['-convert', 'json', '-o', '-', '-'], { stdio: ['pipe', 'pipe', 'pipe'] });
    let out = '', err = '';
    child.stdout.on('data', chunk => { out += chunk; });
    child.stderr.on('data', chunk => { err += chunk; });
    child.on('close', code => (code === 0 ? resolve(JSON.parse(out)) : reject(new Error(`plutil: ${err || out}`))));
    child.stdin.end(xml);
  });
}

test('the launch agent is printed, not installed: pump at login, on wake, on inbox change and every 5 minutes', { skip: process.platform !== 'darwin' }, async () => {
  const { home, tools, env } = await fixture({ relay: { enabled: true, dir: '/private/relay folder & <more>' } });
  try {
    const { stdout, stderr } = await exec(process.execPath, [script], { env });
    const agent = await plist(stdout);
    assert.equal(agent.Label, 'gofi-companion.relay-pump');
    assert.deepEqual(agent.ProgramArguments, [process.execPath, join(root, 'runtime/cli.mjs'), 'pump']);
    assert.equal(agent.RunAtLoad, true);
    assert.deepEqual(agent.WatchPaths, ['/private/relay folder & <more>/inbox']);
    // Calendar times, unlike a plain interval, also fire when the Mac wakes.
    assert.deepEqual(agent.StartCalendarInterval.map(entry => entry.Minute), [0, 5, 10, 15, 20, 25, 30, 35, 40, 45, 50, 55]);
    assert.equal(agent.StartInterval, undefined);
    // The decoder's folder comes last: a system tool is never replaced by one of the same name there.
    assert.deepEqual(agent.EnvironmentVariables, { GOFI_UTCP_TRANSPORT: 'cli', GOFI_REPO: env.GOFI_REPO, GOFI_PYTHON: env.GOFI_PYTHON, PATH: `${BARE}:${tools}` });
    assert.match(stderr, /Nothing was installed/);
    assert.doesNotMatch(stderr, /flac/i);
    assert.deepEqual((await readdir(home)).sort(), ['.config', 'tools & <more>'], 'nothing was written');
  } finally { await rm(home, { recursive: true, force: true }); }
});

test('with the relay off the agent is still printed: it runs waiting jobs when they are due and watches no folder', { skip: process.platform !== 'darwin' }, async () => {
  const { home, env } = await fixture({ relay: { dir: '/private/relay' } });
  try {
    const { stdout, stderr } = await exec(process.execPath, [script], { env });
    const agent = await plist(stdout);
    assert.deepEqual(agent.ProgramArguments, [process.execPath, join(root, 'runtime/cli.mjs'), 'pump']);
    assert.equal(agent.RunAtLoad, true);
    assert.equal(agent.StartCalendarInterval.length, 12);
    assert.equal(agent.WatchPaths, undefined, 'no folder is watched: the relay is off');
    assert.match(stderr, /relay is off/i);
    assert.match(stderr, /Nothing was installed/);
  } finally { await rm(home, { recursive: true, force: true }); }
});

test('without a FLAC decoder the agent is printed with a warning: its jobs could not be checked in full', { skip: process.platform !== 'darwin' }, async () => {
  const { home, env } = await fixture({ relay: { enabled: true, dir: '/private/relay' } }, { flac: false });
  try {
    const { stdout, stderr } = await exec(process.execPath, [script], { env });
    assert.equal((await plist(stdout)).EnvironmentVariables.PATH, BARE);
    assert.match(stderr, /flac/);
    assert.match(stderr, /decoder_missing/);
  } finally { await rm(home, { recursive: true, force: true }); }
});
