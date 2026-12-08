# Mobile sessions and the Mac executor

GoFi runs on the connected Mac. The phone is a client: it does not need Node,
the GoFi binary or a copy of music credentials. `gofi-connect` automatically
checks a GoFi MCP connection, then the host CLI through an authorized executor.
It verifies host identity and paths instead of guessing from screen size.

## Connect an existing Mac

Remote Desktop Commander is a supported executor. Use its existing account and
paired device; keep other devices and permissions unchanged. First check whether
the device is already online. If it is offline, its official command is:

```bash
npx --yes @wonderwhy-er/desktop-commander@0.3.1 remote
```

This is the tested version; it needs Node 22.12 or newer. Normal restarts reuse
the saved device session. A new device needs the vendor's browser OAuth pairing:
compare the displayed codes and finish sign-in. Never upload the device session
file, provider tokens or `.env` to the plugin. The agent must remain running on
the Mac; an installed plugin alone does not keep a sleeping/offline Mac reachable.
Persistent startup is a separate, explicitly requested setup action.

In the phone's AI client, connect the existing Remote Desktop Commander account
using its supported connector. For hosts that accept remote MCP configuration,
the official endpoint is `https://mcp.desktopcommander.app/mcp` with OAuth.
The plugin does not silently install a second connector or change its permissions.

[Vendor setup](https://github.com/wonderwhy-er/DesktopCommanderMCP/blob/main/src/remote-device/README.md)
and [device dashboard](https://mcp.desktopcommander.app/) explain pairing and
revocation. Remote commands execute under the Mac user's existing permissions.

## Prepare the CLI on that Mac

Use the packaged CLI tarball from the plugin's tested distributions. With Node
22/24, install into a private prefix or use the prepared plugin directory:

```bash
npm install --prefix "$HOME/.local/share/gofi-companion/host" /absolute/path/itsbrex-gofi-code-mode-cli-1.3.0.tgz
"$HOME/.local/share/gofi-companion/host/node_modules/.bin/gofi-code-mode-cli" connect
```

The Node native build needs the same isolated-vm install-script allowance as the
main plugin. Follow the existing npm policy; do not disable global safeguards.
`connect` is read only. It returns `host_id`, `binary_exists`, executable paths,
destinations, and the selected backend. `client: "cli"` identifies the CLI
entrypoint; `transport` identifies its internal UTCP adapter. Force CLI transport
with `GOFI_UTCP_TRANSPORT=cli` when testing the complete CLI path.

Retain the verified executor device ID, host ID and absolute Node/CLI paths in
the Mac's private GoFi profile. No device ID or personal path belongs in the
distributable package. On mobile, the agent discovers executor tools and runs
this CLI on the paired Mac, not in an unrelated cloud sandbox.

## Reconnect without another download

Before submitting a new request, retain a UUID and the verified `host_id`.
Send them as `request_id` and `expected_host_id`. The request ID becomes the job
ID. The request and its receipt are both on disk before the Mac answers, so an
answer always means the request is kept. Reusing that ID with the same request
returns the receipt; a different source/output is rejected.

If a response or connection is lost:

1. Finish polling any remote executor `call_id` or process PID already returned.
2. Reconnect to the same Mac and verify its host ID.
3. Read `resume JOB_ID` or `jobs SOURCE_URL`; never invent a replacement request.
4. If no receipt exists, send the same request again. One ID is one job.

The router falls back only during transport initialization. It never retries a
download, provider sign-in, or other tool call through another transport.
Job receipts survive phone/client restarts.

`host_id` is a random ID stored with the job store. It stays the same across
networks, host renames and plugin updates. An ID issued by version 1.2 is still
accepted.

## Job states

| State | Meaning | What to do |
| --- | --- | --- |
| `queued` | Kept. Another download is running, or this one is next. | Wait. |
| `running` | The worker is downloading. The receipt shows `worker_pid`, `worker_started_at` and `heartbeat_at`. | Wait. |
| `verified` | New FLAC files were fully decoded and checked. | Done. |
| `verified_existing` | Every file was already there and checks out. | Done. |
| `needs_review` | Finished, but something needs a look: partial, lower quality, a failed check, or files that no decoder could check (`decoder_missing`). | Read `reason`; reconcile before any retry. For `decoder_missing`, install `flac` on the Mac, then `job_retry`: the files that are there are checked, not downloaded again. |
| `retry_wait` | The network or the provider failed. The job is kept and tried again when its wait is over. `retry` shows the attempt, the next time and the reason. | Wait, or use `job_retry` to try now. A provider's own deadline is not skipped. |
| `needs_auth` | Sign-in for `needs_auth.provider` stopped working. Jobs for that provider are held with no provider request. | Sign in on the Mac (gofi-auth). Held jobs go on at the next maintenance step. |
| `interrupted` | Stopped before the end; the request is kept. `reason` says why, for example `worker_died`, `retries_exhausted`, `disk_full` or `budget_exhausted`. | `job_retry` resumes it under the same ID. Finished files are skipped. |
| `failed` | A permanent cause: not found, no such format, the account cannot stream it, or bad configuration. | Fix the cause. A retry alone will not help. |

A second link while one is running is `queued`; at most 10 requests are kept
at a time. The same link again under a new ID returns `duplicate_of` and shows
the result of the first. A full queue answers "Nothing was started". No
receipt exists then, so keep the request and send it again later.

Nothing restarts an `interrupted` job by itself. `job_retry({job_id})`, or CLI
`retry JOB_ID`, resumes it under the same ID, at most once a minute.

Only network, rate-limit and provider errors are retried: after 30 s, 2 min
and 10 min, then at most once per 30 min for 24 h. A provider's own deadline is
always waited out in full, however long. `job_retry` does not shorten it: the
job is queued again behind the deadline, and the answer names the time in
`held_until`. One request tests the provider for all waiting jobs. After 24 h
without success a job becomes `interrupted`; it is kept, not failed.

Every tool call also runs one maintenance step. `pump`, or CLI `pump`, runs
only that step: it checks that the worker is alive, starts the next queued or
due job and, when the relay is on, reads its inbox. With nothing to do it makes
no provider request and writes no file. A worker that looks silent, for example
after the Mac slept, is asked to report before anything is stopped.

### When waiting jobs go on

A waiting job (`queued`, `retry_wait` or `needs_auth`) goes on only when a
maintenance step runs. Three things run one:

- A worker runs one when it ends, so the next queued job starts by itself.
  A worker also waits out a wait of up to 10 minutes itself. For a longer
  wait it exits.
- Every tool call runs one step.
- The launch agent described below runs one at login, when the Mac wakes and
  every 5 minutes. It is the only timer, and it works with the relay off too.

Without that agent and without a tool call, a waiting job stays as it is. It
is kept, not lost, and goes on at the next call.

## Relay folder (optional, off by default)

The relay lets the phone hand over a request while the Mac is asleep, off or on
another network. It is a private folder in the owner's iCloud Drive: not
shared, no public link. Turn it on in the Mac's own profile,
`~/.config/gofi-companion/profile.json`:

```json
{ "relay": { "enabled": true, "dir": "/absolute/path/to/the/private/relay/folder" } }
```

| Path | Written by | Content |
| --- | --- | --- |
| `host.json` | Mac | `{schema: 1, host_id}`: this Mac's ID, for pairing. |
| `inbox/<request_id>.json` | Phone | `{schema: 1, request_id, url, created_at, expected_host_id}`. |
| `receipts/<request_id>.json` | Mac | The job's state. Written only after the job-store receipt is on disk. |
| `results/<request_id>.json` | Mac | Written when the job has ended: the state and, per file, `name`, `sha256`, `bytes` and `codec`. Removed when the job is tried again, and written again at its new end. For a request the Mac will never take: `{schema: 1, request_id, host_id, status: "rejected", reason}`. |
| `rejected/` | Mac | Bad inbox files, each with a reason record, `<stored name>.reason.json`. A file keeps its name only when that is a lowercase `<uuid>.json`. Any other file is stored as `<new uuid>.rejected`, and the name it came with is in its reason record. |

Rules the Mac applies:

- A relay file can only ask for one download of a Spotify or Deezer music
  link. Any path, quality or command in it is ignored. Files go to this Mac's
  default folders. The link must be a full `open.spotify.com`,
  `www.deezer.com` or `deezer.com` link. A short share link is refused
  (`unsupported_link`): share the full link, or let the Shortcut expand a
  short one before it saves the request.
- Accepted: `<uuid>.json` of at most 4 KB whose `request_id` equals the file
  name and whose `expected_host_id` is this Mac's ID. The UUID must be in
  lowercase letters. Files for another Mac are left alone. A file that is
  still syncing is tried again on the next pass.
- A request the Mac will never take is moved to `rejected/` and answered in
  `results/` with `status: "rejected"` and a `reason`:
  `request_id_not_lowercase`, `too_large`, `broken_json`,
  `name_does_not_match_request_id`, `missing_host`, `unsupported_link` or
  `request_id_already_used`. The answer never replaces the result of a job. A
  file whose name is no UUID at all (`bad_name`) gets no answer: the phone
  could not look for it.
- The inbox file is removed once its receipt is mirrored. Sending the same
  file again is harmless: one ID is one job.
- At most 200 inbox entries are looked at per pass, and at most 20 of them
  are accepted or rejected. A full queue leaves the file in the inbox with no
  receipt.
- Only plain files in the inbox are read. A link or a folder there is left
  alone. `inbox`, `rejected`, `receipts` and `results` must be plain folders:
  while one of them is a link or a file, the relay is not used.
- A problem with the relay folder never stops the queue; direct requests go
  on. The `pump` answer names the problem in `relay_problem`, and shows in
  `relay_unread` how many inbox entries wait beyond the 200.
- While GoFi is not usable on the Mac, inbox files are left alone and nothing
  is acknowledged.
- Receipts and results carry no absolute path and no credential.

## Launch agent (optional)

The launch agent is the only timer. It lets waiting jobs go on without a tool
call and, with the relay on, reads the inbox. Print it and review it:

```bash
node scripts/relay-launch-agent.mjs
```

It only prints. Nothing is installed or loaded. The agent runs `pump` at
login, when the Mac wakes and every 5 minutes; with the relay on, also when
the inbox changes. Saving and loading it is the owner's step: the script
prints the commands. With the relay on, macOS may ask once to let Node read
the relay folder. The printed text holds this Mac's own paths: keep it private.

Print it again after you turn the relay on or off, move the plugin or install
`flac`. A launch agent finds programs in the system folders only, so the
script adds the folder of `flac`, the FLAC decoder, when it finds one. When it
finds none it says so, and each job the agent then runs ends as `needs_review`
with the reason `decoder_missing`.

## Phone outbox: Shortcut action list

Promise: once the phone shows "Saved on this phone", the request is a file on
the phone. It is not lost and is never typed again. Not promised: a time. iOS
decides when a Shortcut or a file sync may run.

One Shortcut, run with a shared link or with nothing (to look at the list):

1. If a link came in, look in the on-device folder `outbox/` for an item with
   the same link. If there is none, make one UUID in lowercase letters and
   save `outbox/<request_id>.json` with `schema` (1), `request_id`, `url`,
   `created_at` and `expected_host_id` (from the phone's copy of `host.json`).
   This is the first action, before any network action. Show "Saved on this
   phone". The Shortcut never edits, moves or deletes an outbox file.
2. For each outbox item with no receipt and no result on the phone, save the
   same file under the same name to the relay's `inbox/`. Repeats are harmless.
3. For each outbox item, read `receipts/<request_id>.json` and
   `results/<request_id>.json` from the relay when they exist, and keep a copy
   on the phone. An item counts as accepted only with a receipt that has the
   same `request_id` and the paired `host_id`. A result with
   `status: "rejected"` means the Mac will never take this file: show its
   `reason` and do not send the file again.
4. Show the list from the files on the phone: waiting, accepted with the Mac's
   state, refused with the reason, or done with its result. This works offline.

Pairing, once: copy `host.json` from the relay folder to the phone.

A waiting item moves when the Shortcut runs again, when an automation the
owner switched on runs it, or when iCloud syncs the relay copy by itself.
Until then it stays visibly waiting. The link is never entered again.

The exported Shortcut holds personal folder choices and stays private.

## Physical-phone acceptance

Use an already authorized track. From the phone client, discover the existing
Mac, probe the CLI, submit one request ID, leave/reopen the client, and recover
the same receipt. Confirm one worker and one artifact, then verify recording
identity, full FLAC decode and any scoped iCloud finalization. A desktop relay
test, simulator, or browser viewport is not proof of this physical-phone flow.

The queue, the retry rules, the relay folder and the launch agent text are
covered by offline tests on the Mac. The Shortcut outbox, iCloud delivery and
the launch agent running under macOS privacy rules are proven only by the
owner's checks on a real phone.
