// The tool surface: schemas, validation and one entry point for every call.
import { execFile } from 'node:child_process';
import { promisify } from 'node:util';
import { realpath } from 'node:fs/promises';
import { join, isAbsolute } from 'node:path';
import Ajv from 'ajv';
import { root, settings, sourceKind, uuidPattern, exists, privateEnv, hostId, atomicJson } from './core.mjs';
import { realDeps, pump, startDownload, jobRetry, listJobs, view, work, stopActiveChild, clearAuthLatch, requireCapabilities, QUEUE_CAP } from './jobs.mjs';

export { root, settings, sourceKind, hostId, atomicJson };
const exec = promisify(execFile);
const object = (properties = {}, required = []) => ({ type: 'object', properties, required, additionalProperties: false });
const string = { type: 'string', minLength: 1, maxLength: 4096 };
const uuid = { type: 'string', pattern: uuidPattern };
const WRITES = ['auth_ensure', 'download_start', 'job_retry', 'pump'];
export const definitions = [
  ['status', 'Read local GoFi paths and prerequisites. No provider requests.', object()],
  ['version', 'Read the configured GoFi executable version.', object()],
  ['help', 'Read GoFi help without opening authentication or downloading.', object({ command: { enum: ['root', 'download', 'auth'] } })],
  ['auth_check', 'Check Deezer live authentication without recovery. Explicit provider request.', object()],
  ['auth_ensure', 'Recover supported stored/browser authentication and refresh Spotify when requested. May write private credentials.', object({ spotify: { type: 'boolean' } })],
  ['verify_audio', 'Fully decode an explicitly selected FLAC and report metadata, artwork and SHA-256.', object({ path: string }, ['path'])],
  ['download_start', `Start or queue an explicit FLAC download. Retain one UUID request_id before sending; repeats return the same receipt without restarting work. A busy host queues the request (up to ${QUEUE_CAP}); the same link already active returns duplicate_of. Output must be inside a configured music folder. Pin expected_host_id from status. No sharing or messaging.`, object({ url: string, output: string, request_id: uuid, expected_host_id: { type: 'string', pattern: '^[a-f0-9]{32}$' } }, ['url'])],
  ['job_status', 'Read a download receipt, including after reconnect. States: queued, running, verified, verified_existing, needs_review, needs_auth, retry_wait, interrupted, failed.', object({ job_id: uuid }, ['job_id'])],
  ['jobs_list', 'Recover recent job IDs after a lost response. Optionally filter by exact source URL. Never resumes or restarts an interrupted job.', object({ source: string, limit: { type: 'integer', minimum: 1, maximum: 50 } })],
  ['job_retry', 'Resume a kept job (interrupted, needs_review, failed) or probe a waiting one now, under the same request_id. At most one per job per minute. A provider\'s own deadline is never skipped: the answer then names it in held_until. Explicit provider request.', object({ job_id: uuid }, ['job_id'])],
  ['pump', 'Run one maintenance step: check the worker is alive, start the next queued or due job, and drain the relay inbox when enabled. Never restarts an interrupted job. No provider request when nothing is due. relay_problem in the answer names a fault of the relay folder.', object()],
].map(([name, description, inputSchema]) => ({ name, description, inputSchema, annotations: {
  readOnlyHint: !WRITES.includes(name),
  destructiveHint: false,
  openWorldHint: ['auth_check', ...WRITES].includes(name),
} }));
const ajv = new Ajv({ allErrors: true });
const validators = new Map(definitions.map(t => [t.name, ajv.compile(t.inputSchema)]));
export function validate(name, args) {
  const v = validators.get(name);
  if (!v || !v(args)) throw new Error(`Invalid ${name} arguments`);
}
async function pythonJson(config, relative, args, timeout = 120000) {
  let result;
  try { result = await exec(config.python, [join(root, 'skills', relative), ...args], { cwd: config.repo, env: privateEnv(), timeout, maxBuffer: 16 * 1024 * 1024 }); }
  catch (e) {
    if (e.killed || typeof e.code !== 'number') throw new Error('Helper could not run or timed out; inspect the selected job before retrying');
    result = e; // Expected nonzero helper codes carry redacted JSON.
  }
  try { return JSON.parse(result.stdout); } catch { throw new Error('Helper returned invalid JSON; raw provider output withheld'); }
}
export async function invoke(name, args = {}, deps = realDeps) {
  validate(name, args);
  const c = await settings();
  if (name === 'download_start') return startDownload(c, args, deps);
  if (name === 'job_retry') return jobRetry(c, args, deps);
  if (name === 'pump') return pump(c, deps);
  // Every other call also runs one maintenance step. It is best effort: a
  // problem there must not hide the answer the caller asked for.
  await pump(c, deps).catch(e => { if (deps.inline) throw e; });
  if (name === 'status') return { ...c, python: undefined, host_id: await hostId(c), platform: process.platform, node: process.version, cli: join(root, 'runtime/cli.mjs'), node_executable: process.execPath, binary_exists: await exists(c.binary), quality: 9, concurrency: 2, queue_cap: QUEUE_CAP, relay: c.relay ? 'on' : 'off', cloud_finalization: 'explicit skill workflow', sharing: 'host approval required', messaging: 'host approval required' };
  if (name === 'job_status') return view(c, args.job_id);
  if (name === 'jobs_list') return listJobs(c, args);
  if (name === 'verify_audio') {
    if (!isAbsolute(args.path) || !args.path.toLowerCase().endsWith('.flac')) throw new Error('Select an absolute FLAC file path');
    await realpath(args.path);
    return pythonJson({ ...c, repo: root }, 'gofi-verify-library/scripts/verify_audio.py', [args.path]);
  }
  if (!await exists(c.binary)) throw new Error('GoFi executable missing. Set GOFI_REPO to an existing checkout containing ./gofi');
  if (name === 'version' || name === 'help') {
    const command = name === 'version' ? ['--version'] : args.command && args.command !== 'root' ? [args.command, '--help'] : ['--help'];
    try {
      const { stdout } = await exec(c.binary, command, { cwd: c.repo, env: privateEnv(), timeout: 15000, maxBuffer: 128 * 1024 });
      return { text: stdout.trim() };
    } catch { throw new Error('GoFi inspection failed; provider output withheld'); }
  }
  if (name === 'auth_check' || name === 'auth_ensure') {
    if (name === 'auth_ensure') await requireCapabilities(c);
    const argv = [name === 'auth_check' ? 'check' : 'ensure', '--repo', c.repo];
    if (name === 'auth_ensure') argv.push('--require-lossless', ...(args.spotify ? ['--spotify'] : []));
    const report = await pythonJson(c, 'gofi-auth/scripts/gofi_auth.py', argv);
    // A person checked and sign-in works: release the jobs held for it.
    const working = ['deezer', 'spotify'].filter(provider => report?.[provider]?.status === 'authenticated');
    if (working.length) { await clearAuthLatch(c, working); await pump(c, deps).catch(() => {}); }
    return report;
  }
  throw new Error('Unknown GoFi tool');
}
export async function runWorker(dir) {
  const c = await settings();
  const id = dir.split(/[\\/]/).filter(Boolean).at(-1);
  for (const signal of ['SIGTERM', 'SIGINT', 'SIGHUP']) process.on(signal, stopActiveChild);
  try { await work(c, id, realDeps); }
  finally { await pump(c, realDeps).catch(() => {}); } // Hand on to the next queued job.
}
