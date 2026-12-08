# GoFi web companion

A small, private browser interface for the `gofi` CLI. You paste a Spotify or
Deezer link on a phone; a Mac you own downloads, verifies and files the FLAC.

The companion is not a hosted service. It is one loopback-only program on your
own Mac plus a static page that you publish behind your own access control.

## Components and data boundaries

```text
Signed-in browser
  -> https://gofi.example.com        (your static site, restricted to you)
  -> /api                            (your proxy; it adds the bearer token on the server)
  -> your private tunnel
  -> 127.0.0.1:<port>                (gofi-web on the Mac)
  -> the gofi CLI, provider sessions and your music folder
```

- `web/companion/`: static HTML, CSS, JavaScript, manifest and icons. Only this
  directory is published. No account or proxy secret belongs here.
- `web/companion-card.html`: editable share-card source, outside the published root.
- `cmd/gofi-web/` and `internal/companion/`: the Go API and its serial download worker.
- A private state directory on the Mac (mode 0700) holds the configuration,
  the proxy token, download staging and job history (files mode 0600).

The API requires a random bearer token and rejects foreign origins. Requests that
change something must also send JSON and the header `X-GoFi-Request: 1`. The
bearer token lives on the proxy and on the Mac; it is never sent to the browser.
Provider credentials stay on the Mac. The page stores no credential and uses no
service worker. In the browser it keeps one thing: the downloads that the Mac
has not taken yet (see "Downloads kept on your device").

## Configuration

Start the service with a private JSON file:

```bash
gofi-web -config /absolute/path/to/config.json
```

| Field | Meaning |
| --- | --- |
| `repo` | Folder that holds the `gofi` binary and its `.env` |
| `addr` | Loopback address to listen on, for example `127.0.0.1:8769` |
| `origin` | Exact HTTPS origin of your published page |
| `token_file` | Private file (no group or world access) with 32 random bytes as hex |
| `state_dir` | Private state directory |
| `auth_helper`, `python` | The GoFi Companion sign-in helper and the Python that runs it |
| `cloud_helper` | Script that files a verified track into the cloud folder |
| `local_root`, `cloud_root` | Local link root and the cloud music root |
| `metaflac`, `flac` | Paths of the FLAC tools |

Every path must be absolute. The service refuses to start if it is not bound to a
loopback address, if the origin is not an exact HTTPS origin, or if the token
file is readable by others.

## Supported flow

1. Paste a full Spotify or Deezer track, album or playlist URL.
2. Preview the provider metadata and the complete track count.
3. Save. The page writes the request down on your device, then sends it. The
   server stores an idempotent job before it starts any work.
4. The worker checks folder access, sign-in state and Deezer FLAC capability.
5. `gofi` runs with quality 9 and concurrency 2. A matching file that already
   exists can be linked instead of downloaded again.
6. FLAC integrity and track identity are checked before a job is called
   complete. ISRC wins when both sides have one; otherwise title and artist must
   match after normalization.
7. The cloud helper files each track with conflict policy `fail`.
8. The library is paged and searchable. File responses support byte ranges.

Collections over 2,000 tracks, incomplete provider results, local Spotify
tracks and episodes are rejected. A partial CLI result, a wrong license, an
unavailable format, a corrupt FLAC or an identity mismatch can never become a
successful job. Verified files are kept for review. Cancel stops the whole
process group.

## Sign-in

- Deezer: the GoFi Companion helper validates the session and the account's
  capabilities. It can recover a usable session from a supported local browser.
  A complete token can also be submitted in Connections; it is validated and
  saved privately without entering command arguments or logs.
- Spotify: the stored OAuth token is checked and refreshed by
  `gofi auth spotify --check`. Revoked authorization needs an interactive
  sign-in on the Mac. Private playlists need a scope this build does not request.
- Sign-in state and format availability are separate results. A network timeout
  must not be reported as an invalid session, and it must never cause a valid
  session to be replaced.

Account checks run in the background. Status requests return at once and the
page polls for the result, so a slow provider cannot make a reachable Mac look
offline.

The answer "signed in" is reused for five minutes, any other answer for ten
seconds. Opening the page never recovers a session and never makes a wait
longer. Only a job that is about to download, or you pressing **Check
connections**, may recover a saved browser session, and a job does so once.

## When a download cannot go on

A job that cannot run now is kept and continues by itself. It is never dropped
and you never have to paste the link again.

| State | Meaning | What ends it |
| --- | --- | --- |
| `queued` | Waiting for its turn | The worker |
| `running` | Checking, downloading or verifying | The worker |
| `needs_auth` | A sign-in is missing or was refused | You sign in (Connections), then it continues by itself |
| `retry_wait` | The provider or the network could not be used | Time: it tries again by itself |
| `interrupted` | Stopped by a restart, or out of automatic tries after 24 hours | You press Retry |
| `blocked` | macOS has not allowed the music folder yet | You approve folder access, then Retry |
| `needs_review` | Some tracks are missing or failed a check | You review the files |
| `failed` | Waiting cannot help: the account may not stream FLAC, or GoFi is not set up | You fix the cause |
| `complete`, `canceled` | Done | Nothing |

How the waiting works:

- Each provider has one gate. While Deezer cannot be used, every job waits and
  only the oldest one tries when the time is up. A Spotify problem holds
  Spotify links only.
- `retry_wait` comes from `gofi` exit codes 12 (network), 13 (rate limit) and
  14 (provider), or from a sign-in check that could not reach the provider.
  The waits are 30 seconds, 2 minutes and 10 minutes (each within 20 %), then
  one try every 30 minutes. After 24 hours of failed tries the job is kept as
  `interrupted` with the reason `retries_exhausted`.
- When the provider itself names a time (`Retry-After`), the job waits until
  then, however long. Nothing ends that wait early: no check, no new sign-in
  and no restart. It is not counted against the 24 hours.
- While such a wait runs, a preview does not ask that provider either. The
  Mac answers `429` with `"code":"provider_wait"` and `retry_at`, and the page
  says until when. A preview the Mac still holds is answered as usual. A
  missing sign-in refuses no preview.
- A job whose gate has opened is `queued` again, also while the job in front
  of it makes the try.
- `needs_auth` starts after one recovery of a saved session did not help. The
  Mac looks again every 15 minutes at most, or when you check connections or
  save a session. Waiting for you is not counted against the 24 hours.
- A restart keeps the queue. A job that was `queued` stays queued and runs. A
  waiting job stays behind its gate, with its time. The job that was running
  becomes `interrupted` with the reason `service_restarted`: the tracks it had
  finished stay in its folder for 7 days, and Retry continues it.

**Retry** continues the same job (`POST /api/jobs/{id}/retry`): the same entry
and the same folder, so a track that is already downloaded is not fetched
again. After 7 days the folder is gone and Retry starts the download over (see
"The job list, the history and the download folders"). It puts an
`interrupted`, `failed`, `needs_review`, `blocked` or `canceled` job back in
the queue. A job that is still to be done, or complete,
is answered as it is, so a second tap, or a tap whose answer was lost, changes
nothing and never makes a second job. A retry opens no gate: the job waits for
its provider like every other job. Each job can be retried once per minute, and
not while its canceled run is still stopping or while ten jobs are active.

In the job list a waiting job carries `reason`, `provider`, `attempt`,
`retry_at`, `deadline` (the provider named the time) and `held_since`. These
fields are left out when the job is not waiting, so an older build still reads
the file.

## The job list, the history and the download folders

The page reads the job list (`GET /api/jobs`) every 2.5 seconds while a
download is queued or running, and every 15 seconds otherwise. The answer is
kept small:

- An entry has what a card shows. It has no track list and no file list.
  `file_count` says how many files the job saved.
- `GET /api/jobs/{id}` answers one job in full. The page reads it when you
  open **Saved files**.
- The answer carries an `ETag`. The page sends it back (`If-None-Match`).
  While nothing changed, the Mac answers `304` and sends no list. Your proxy
  must pass both headers through; a weak tag (`W/"…"`) is fine. Without them
  the page still works and gets the small list each time.
- A request that makes, retries or cancels a job is answered with the entry
  of that job, not with its tracks.

The Mac does not keep everything forever:

- The download folder of a `complete` job is removed at once. Its tracks are
  in the music folder.
- A job that stopped (`interrupted`, `canceled`, `failed`, `needs_review`,
  `blocked`) keeps its download folder for 7 days, counted from the time it
  stopped. Retry within that time continues where the download stopped. Then
  the folder is removed. The job stays in the history, and Retry starts the
  download over.
- A job that is still to be done keeps its folder, however long it waits.
- The history holds 200 jobs. When there are more, the oldest jobs that are
  not still to be done leave it, each one together with its download folder.
- This removes download folders only. It removes nothing from the music
  folder.

The job file (`jobs.json`) has the same fields as before, so an older build
still reads it.

## Downloads kept on your device

The page writes a download down in the browser before it sends it
(`localStorage`, key `gofi.pending`: link, request key, title, artist, cover
and time). When the Mac does not answer (no network, a timeout, or a sign-in
page in its place), the download is shown as **Pending** in Activity and stays
on the device.

- It is sent again with the same request key when the page opens, comes back
  into view or back online, and each time the page reads the Mac's list (at
  least every 15 seconds while it is open). The same key means the Mac makes
  one job for it, however often it is sent.
- The Mac keeps a preview for 30 minutes. After that the page looks the link
  up again by itself. You enter nothing again.
- When the Mac refuses a download for now (a full queue, for example), the
  card shows the reason and the page tries again after 1 minute, 5 minutes,
  then every 30 minutes. This holds right after you press Save as well.
  **Remove** drops it.
- A request the Mac can never take is answered with `422` and
  `"code":"rejected"` (a link it does not support, a collection with more
  than 2,000 tracks or with items it cannot download). Right after
  you press Save the reason is shown and nothing is kept. For a download that
  was kept, the card shows the reason and the page does not send it again.
- When a link cannot be looked up now (the Mac does not answer, or the
  provider is in a wait), **Save for later** keeps the link itself. The page
  previews it and sends it when the Mac can take it.
- The browser keeps one list for every open page of the site. A page shows
  what another page keeps, and does not send what another page has sent.
- A browser that cannot store data keeps the download only while the page
  stays open. The page says so.

## Operate

- Keep the Mac awake, signed in and online. `caffeinate` protects an active
  download; it does not make a sleeping Mac reachable.
- On macOS a background service needs your approval before it can read a cloud
  folder (System Settings > Privacy & Security). Until then the library route
  answers 503 and jobs stop at the folder check. This is not an empty library.
- Run it under a launch agent of your own. A restart loses nothing, but the job
  that is running stops and waits for Retry. Restart when no job is running if
  you can.

Build and test:

```bash
go test -race ./internal/companion ./cmd/gofi-web
go vet ./internal/companion ./cmd/gofi-web
node --check web/companion/app.js
go build -o gofi-web ./cmd/gofi-web
```

The tests are offline fixtures. They do not prove a live download, a cloud
folder transfer or a provider sign-in on your machine. Some of them run small
stand-in scripts with `python3` and `node`; a test whose tool is missing is
skipped.
