#!/usr/bin/env node
// Prints a launchd agent that runs `pump` for the relay folder: at login, when
// the Mac wakes, when the inbox changes and every 5 minutes.
// It only prints. Nothing is installed, loaded or changed. See docs/mobile.md.
import { accessSync, constants } from 'node:fs';
import { join, delimiter, isAbsolute } from 'node:path';
import { root, settings } from '../runtime/core.mjs';

const LABEL = 'gofi-companion.relay-pump';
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
if (!c.relay) {
  console.error('The relay is off, so there is nothing to run. Turn it on first in ~/.config/gofi-companion/profile.json:\n  {"relay": {"enabled": true, "dir": "/absolute/path/to/a/private/folder"}}');
  process.exit(1);
}
const python = process.env.GOFI_PYTHON || onPath('python3');
if (!python || !isAbsolute(python)) {
  console.error('No python3 was found. Set GOFI_PYTHON to its full path and run this again.');
  process.exit(1);
}
const env = { GOFI_UTCP_TRANSPORT: 'cli', GOFI_REPO: c.repo, GOFI_PYTHON: python, PATH: '/usr/bin:/bin:/usr/sbin:/sbin' };
if (process.env.GOFI_COMPANION_STATE_DIR) env.GOFI_COMPANION_STATE_DIR = c.state;
const strings = values => values.map(value => `    <string>${text(value)}</string>`).join('\n');
// Calendar times are used instead of a plain interval: launchd runs a missed
// calendar time when the Mac wakes, and skips a missed interval.
const minutes = Array.from({ length: 12 }, (_, i) => `    <dict><key>Minute</key><integer>${i * 5}</integer></dict>`).join('\n');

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
  <true/>
  <key>WatchPaths</key>
  <array>
${strings([join(c.relay, 'inbox')])}
  </array>
  <key>StartCalendarInterval</key>
  <array>
${minutes}
  </array>
  <key>ProcessType</key>
  <string>Background</string>
</dict>
</plist>`);
console.error(`Nothing was installed. Review the text above. To use it, save it yourself as
  ~/Library/LaunchAgents/${LABEL}.plist
and load it with
  launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/${LABEL}.plist
Stop it with
  launchctl bootout gui/$(id -u)/${LABEL}
macOS may ask once to let Node read the relay folder.`);
