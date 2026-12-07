// Shared pieces: settings, source links, the host identity and safe file writes.
import { readFile, mkdir, rename, stat, open, rm, realpath } from 'node:fs/promises';
import { dirname, resolve, join, isAbsolute, basename, sep } from 'node:path';
import { homedir, hostname } from 'node:os';
import { fileURLToPath } from 'node:url';
import { randomUUID, randomBytes, createHash } from 'node:crypto';

export const root = resolve(dirname(fileURLToPath(import.meta.url)), '..');
export const uuidPattern = '^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$';
export const isUuid = value => typeof value === 'string' && new RegExp(uuidPattern).test(value);
export const iso = ms => new Date(ms).toISOString();

export function sourceKind(value) {
  const u = new URL(value);
  if (u.protocol !== 'https:' || u.username || u.password || (u.port && u.port !== '443')) throw new Error('Use an HTTPS provider URL without credentials');
  const match = u.hostname === 'open.spotify.com'
    ? u.pathname.match(/^\/(?:intl-[a-z]{2}\/)?(track|album|playlist)\/[A-Za-z0-9]+$/)
    : ['www.deezer.com', 'deezer.com'].includes(u.hostname) && u.pathname.match(/^\/(?:[a-z]{2}\/)?(track|album|playlist)\/\d+$/);
  if (!match) throw new Error('Unsupported Spotify or Deezer URL');
  return match[1];
}
export function normalizedSource(value) {
  sourceKind(value);
  const source = new URL(value);
  return source.origin + source.pathname;
}
// Every job needs Deezer (the audio source); a Spotify link also needs Spotify.
export const providersOf = url => (new URL(url).hostname === 'open.spotify.com' ? ['spotify', 'deezer'] : ['deezer']);

export async function settings() {
  let p = {};
  try { p = JSON.parse(await readFile(join(homedir(), '.config/gofi-companion/profile.json'), 'utf8')); }
  catch (e) { if (e.code !== 'ENOENT') throw new Error('Invalid GoFi Companion profile'); }
  const repo = resolve(process.env.GOFI_REPO || p.repo || join(homedir(), 'github/GoFi'));
  const tracks = resolve(p.track_output || join(homedir(), 'Music/d-fi-music/FLAC/Tracks'));
  const playlists = resolve(p.playlist_output || join(homedir(), 'Music/d-fi-music/FLAC/Playlist'));
  const extra = Array.isArray(p.output_roots) ? p.output_roots.filter(r => typeof r === 'string' && isAbsolute(r)).map(r => resolve(r)) : [];
  // The relay is off unless the Mac's own profile turns it on and names a folder.
  const relay = p.relay && p.relay.enabled === true && typeof p.relay.dir === 'string' && isAbsolute(p.relay.dir) ? resolve(p.relay.dir) : null;
  return {
    repo, binary: join(repo, 'gofi'), python: process.env.GOFI_PYTHON || 'python3', tracks, playlists,
    roots: [tracks, playlists, ...extra], relay,
    state: resolve(process.env.GOFI_COMPANION_STATE_DIR || join(homedir(), '.local/state/gofi-companion')),
  };
}
export async function exists(path) { try { return (await stat(path)).isFile(); } catch { return false; } }
export function privateEnv() {
  // Native GoFi/auth retain their established environment and .env precedence.
  return { ...process.env, PYTHONDONTWRITEBYTECODE: '1' };
}

// Before 1.3.0 the identity hashed the host name, which macOS may change
// between networks. It is still accepted so a retained ID keeps working.
export function legacyHostId(config) {
  return createHash('sha256').update(JSON.stringify([hostname(), homedir(), config.repo, config.state])).digest('hex').slice(0, 32);
}
export async function peekHostId(config) {
  const saved = (await readFile(join(config.state, 'install-id'), 'utf8').catch(() => '')).trim();
  return /^[a-f0-9]{32}$/.test(saved) ? saved : null;
}
// A routing identity, not a credential or a security boundary: a random ID
// stored with the job store. It survives network changes, renames and upgrades.
export async function hostId(config) {
  const saved = await peekHostId(config);
  if (saved) return saved;
  await mkdir(config.state, { recursive: true, mode: 0o700 });
  const path = join(config.state, 'install-id');
  try {
    const handle = await open(path, 'wx', 0o600);
    await handle.writeFile(randomBytes(16).toString('hex') + '\n');
    await handle.sync();
    await handle.close();
  } catch (e) { if (e.code !== 'EEXIST') throw e; }
  const created = await peekHostId(config);
  if (!created) throw new Error('GoFi Companion install ID is unreadable; inspect the state folder');
  return created;
}

export async function readJson(path) {
  let text;
  try { text = await readFile(path, 'utf8'); } catch (e) { if (e.code === 'ENOENT') return undefined; throw e; }
  return JSON.parse(text);
}
// The path only ever holds a complete document: temp file, flush, rename.
export async function atomicJson(path, data) {
  const tmp = join(dirname(path), `.${randomUUID()}.tmp`);
  const handle = await open(tmp, 'wx', 0o600);
  try {
    await handle.writeFile(JSON.stringify(data, null, 2) + '\n');
    await handle.sync();
    await handle.close();
    await rename(tmp, path);
  } catch (e) {
    await handle.close().catch(() => {});
    await rm(tmp, { force: true });
    throw e;
  }
}

// Resolve links in the part of a path that exists; keep the rest as written.
async function realDeep(path) {
  const rest = [];
  for (let current = resolve(path); ; current = dirname(current)) {
    try { return join(await realpath(current), ...rest); }
    catch (e) { if (e.code !== 'ENOENT' && e.code !== 'ENOTDIR') throw e; }
    if (dirname(current) === current) return resolve(path);
    rest.unshift(basename(current));
  }
}
// G3: a caller may only choose a folder inside the music folders this Mac configured.
export async function allowedOutput(config, output, kind) {
  if (output === undefined) return kind === 'track' ? config.tracks : config.playlists;
  if (!isAbsolute(output)) throw new Error('Output must be an absolute path');
  const target = await realDeep(output);
  for (const base of config.roots) {
    const allowed = await realDeep(base);
    if (target === allowed || target.startsWith(allowed.endsWith(sep) ? allowed : allowed + sep)) return resolve(output);
  }
  throw new Error('Output must be inside a configured GoFi music folder');
}
