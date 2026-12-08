// The relay launch agent is a printed template. Nothing is installed or loaded.
import test from 'node:test';
import assert from 'node:assert/strict';
import { mkdtemp, mkdir, writeFile, rm, readdir } from 'node:fs/promises';
import { execFile, spawn } from 'node:child_process';
import { promisify } from 'node:util';
import { tmpdir } from 'node:os';
import { join, dirname } from 'node:path';
import { fileURLToPath } from 'node:url';

const exec = promisify(execFile);
const root = dirname(dirname(fileURLToPath(import.meta.url)));
const script = join(root, 'scripts/relay-launch-agent.mjs');

async function fixture(profile) {
  const home = await mkdtemp(join(tmpdir(), 'gofi-agent '));
  await mkdir(join(home, '.config/gofi-companion'), { recursive: true });
  await writeFile(join(home, '.config/gofi-companion/profile.json'), JSON.stringify(profile));
  return { home, env: { PATH: process.env.PATH, HOME: home, GOFI_REPO: join(home, 'repo & <co>'), GOFI_PYTHON: '/opt/python & co/python3' } };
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

test('the relay launch agent is printed, not installed: pump at login, on wake, on inbox change and every 5 minutes', { skip: process.platform !== 'darwin' }, async () => {
  const { home, env } = await fixture({ relay: { enabled: true, dir: '/private/relay folder & <more>' } });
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
    assert.deepEqual(agent.EnvironmentVariables, { GOFI_UTCP_TRANSPORT: 'cli', GOFI_REPO: env.GOFI_REPO, GOFI_PYTHON: env.GOFI_PYTHON, PATH: '/usr/bin:/bin:/usr/sbin:/sbin' });
    assert.match(stderr, /Nothing was installed/);
    assert.deepEqual(await readdir(home), ['.config'], 'nothing was written');
  } finally { await rm(home, { recursive: true, force: true }); }
});

test('with the relay off no launch agent is printed', async () => {
  const { home, env } = await fixture({ relay: { dir: '/private/relay' } });
  try {
    const failure = await exec(process.execPath, [script], { env }).then(() => null, error => error);
    assert.equal(failure?.code, 1);
    assert.equal(failure.stdout, '');
    assert.match(failure.stderr, /relay is off/i);
  } finally { await rm(home, { recursive: true, force: true }); }
});
