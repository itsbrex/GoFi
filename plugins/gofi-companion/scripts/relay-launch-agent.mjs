#!/usr/bin/env node
// Prints a launchd agent that runs `pump`: at login, when the Mac wakes and
// every 5 minutes, so waiting jobs go on when they are due. With the relay on
// it also runs when the relay inbox changes.
// It only prints. Nothing is installed, loaded or changed. See docs/mobile.md.
import { accessSync, constants } from 'node:fs';
import { join, dirname, delimiter, isAbsolute } from 'node:path';
import { root, settings } from '../runtime/core.mjs';

const LABEL = 'gofi-companion.relay-pump';
const BARE = ['/usr/bin', '/bin', '/usr/sbin', '/sbin']; // What launchd gives a job.
const text = value => String(value).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;');
// launchd gives a job a bare PATH, so every program is named in full.
function onPath(name) {
  for (const dir of (process.env.PATH || '').split(delimiter)) {
    const candidate = join(dir, name);
    try { if (isAbsolute(candidate)) { accessSync(candidate, constants.X_OK); return candidate; } } catch { /* next */ }
  }
  return null;
}

const c = await settings();
const python = process.env.GOFI_PYTHON || onPath('python3');
if (!python || !isAbsolute(python)) {
  console.error('No python3 was found. Set GOFI_PYTHON to its full path and run this again.');
  process.exit(1);
}
// The FLAC decoder checks every downloaded file. It is usually not in a system
// folder, so its folder is added, last: a system tool is never replaced by one
// of the same name there.
const flac = onPath('flac');
const folders = flac ? [...BARE, dirname(flac)] : BARE;
const env = { GOFI_UTCP_TRANSPORT: 'cli', GOFI_REPO: c.repo, GOFI_PYTHON: python, PATH: folders.join(delimiter) };
if (process.env.GOFI_COMPANION_STATE_DIR) env.GOFI_COMPANION_STATE_DIR = c.state;
const strings = values => values.map(value => `    <string>${text(value)}</string>`).join('\n');
// Calendar times are used instead of a plain interval: launchd runs a missed
// calendar time when the Mac wakes, and skips a missed interval.
const minutes = Array.from({ length: 12 }, (_, i) => `    <dict><key>Minute</key><integer>${i * 5}</integer></dict>`).join('\n');
const watch = c.relay ? `
  <key>WatchPaths</key>
  <array>
${strings([join(c.relay, 'inbox')])}
  </array>` : '';

console.log(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>${LABEL}</string>
  <key>ProgramArguments</key>
  <array>
${strings([process.execPath, join(root, 'runtime/cli.mjs'), 'pump'])}
  </array>
  <key>EnvironmentVariables</key>
  <dict>
${Object.entries(env).map(([key, value]) => `    <key>${text(key)}</key>\n    <string>${text(value)}</string>`).join('\n')}
  </dict>
  <key>RunAtLoad</key>
  <true/>${watch}
  <key>StartCalendarInterval</key>
  <array>
${minutes}
  </array>
  <key>ProcessType</key>
  <string>Background</string>
</dict>
</plist>`);
if (!c.relay) console.error(`The relay is off, so this agent watches no folder. It only lets waiting jobs go on when they are due.
To use the relay, turn it on in ~/.config/gofi-companion/profile.json and print this again:
  {"relay": {"enabled": true, "dir": "/absolute/path/to/a/private/folder"}}
`);
if (!flac) console.error(`No flac program was found on PATH. Jobs this agent runs cannot decode their files, so each ends as
needs_review with the reason decoder_missing. Install flac, then print this again.
`);
console.error(`Nothing was installed. Review the text above. To use it, save it yourself as
  ~/Library/LaunchAgents/${LABEL}.plist
and load it with
  launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/${LABEL}.plist
Stop it with
  launchctl bootout gui/$(id -u)/${LABEL}${c.relay ? '\nmacOS may ask once to let Node read the relay folder.' : ''}`);
