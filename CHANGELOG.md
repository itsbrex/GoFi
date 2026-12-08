# Changelog

All notable changes to GoFi are recorded here. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the project aims for [Semantic Versioning](https://semver.org/spec/v2.0.0.html). Until a `v0.1.0` tag is cut, everything lives under [Unreleased].

## [Unreleased]

### Added

- **`gofi auth deezer --env-file FILE`** and **`GOFI_ENV_FILE`** name the environment file a session is read from and saved to.
- **Exit codes that name the problem**: 10 sign-in required, 11 format or capability unavailable, 12 network, 13 rate limited, 14 provider error, 15 configuration, 20 interrupted, 21 some tracks failed, 130 stopped by a signal. Any non-zero code is still a failure.
- **`gofi download --result-json FILE`** writes one outcome per track, the exit code, the provider that needs a sign-in and a provider deadline (`retry_after_at`) in one atomic step at exit.
- **AGENTS.md** as the canonical agent guide; `CLAUDE.md` reduced to a `@AGENTS.md` shim so Claude Code's auto-discovery still works while making the doc agent-agnostic (Codex, Cursor, etc.).
- **Spotify integration** — OAuth2 flow, URL parsing for tracks/albums/playlists, and Spotify→Deezer content matching so Spotify URLs download via the Deezer pipeline. Tokens stored at `~/.config/gofi/spotify_token.json`.
- **Automatic Deezer ARL authentication** — extracts the ARL token from local browser cookies (Chrome, Firefox, Edge, Arc, Comet). No more manual `DEEZER_ARL` environment variable.
- **Concurrent downloads** for albums and playlists, configurable 1–10 threads via `-c` / `GOFI_CONCURRENCY` (default 5). Thread-safe Deezer API client with mutex-guarded initialization.
- **mpb v8 progress bars** — multi-progress bar display where each concurrent download gets its own fixed line (no overlapping output), with percentage / size / speed / ETA. Bars are created dynamically as downloads start.
- **Beautiful CLI** built on Cobra: colored output via `fatih/color`, automatic URL detection (Spotify vs. Deezer), and improved error messages.
- **Configuration via environment variables**: `GOFI_OUTPUT_DIR`, `GOFI_QUALITY`, `GOFI_CONCURRENCY`, `GOFI_LOG_LEVEL`. Precedence: CLI flags > env vars > defaults.
- **One-line installers** at `scripts/install.sh` (macOS/Linux) and `scripts/install.ps1` (Windows) with OS/arch detection and PATH management.
- **GitHub Actions release workflow** that builds macOS (Intel + Apple Silicon), Linux (amd64 + arm64), and Windows (amd64) binaries on version tags, with `-X cmd.version` injection from `git describe`.
- **`auth deezer` and `auth spotify` subcommands** for explicit authentication flows.
- **Symlink-existing-tracks support** — recursive duplicate lookup across configured output roots, creating a symlink instead of re-downloading. Controlled by `GOFI_SYMLINK_EXISTING_TRACKS` and `GOFI_SYMLINK_SEARCH_DIRS`.
- **Per-content-type output directories** via `GOFI_TRACK_OUTPUT_DIR`, `GOFI_ALBUM_OUTPUT_DIR`, and `GOFI_PLAYLIST_OUTPUT_DIR`.
- **Noninteractive Spotify auth check** via `gofi auth spotify --check`. Normal auth now reuses or refreshes valid credentials and opens a browser only when recovery fails.
- **Forced provider reauthentication** via `gofi auth spotify --force` and `gofi auth deezer --force`. Spotify bypasses stored OAuth state; Deezer requires browser-cookie extraction and disables cached ARL fallback.

### Changed

- **Linking existing tracks scans each search folder once per run**, not once per track. With `--symlink-existing`, 100 tracks against a 40,000-file library took 27 seconds of scanning; they now take a quarter of a second.
- **The first transfer of an album or playlist starts at once.** Track lookups run inside the workers instead of one after another before any download.
- **Skip-existing logic in `download/download.go`** now uses `os.Lstat` and returns immediately when a target file exists (regular file, symlink, or macOS alias). Previous behavior renamed ID-based files to the new naming scheme and updated timestamps; that churn is gone — existing files are left untouched.
- **Test suite** is offline by default. Tests that contact a provider run only with `GOFI_LIVE_TESTS=1`, and read a Deezer session from `DEEZER_ARL` only. `make test-offline` fails if any test tries to reach another host.
- **Project documentation** consolidated into `AGENTS.md` (previously in `CLAUDE.md`). Covers build/install commands, code architecture, data flow, configuration, and conventions.
- **Spotify OAuth callback** now uses `http://127.0.0.1:8888/callback`, binds only the IPv4 loopback interface, and starts the listener before opening the authorization URL.
- **Spotify credential loading** preserves caller environment and discovers repo-root `.env` through the resolved binary path. Mutable OAuth tokens remain separate from static client credentials.
- **Spotify token writes** are atomic, private (`0600`), and refreshed tokens are persisted automatically.
- **Deezer authentication** now requires live authenticated-user and download-license proof before persisting an ARL. Browser discovery skips stale/anonymous cookies across default/named Chromium and all Firefox profiles, uses unique private temporary database copies, never prints token previews, and fails when `.env` persistence fails.

### Security

- **The Deezer session cookie, session id and API key are now sent to Deezer hosts only.** The shared HTTP client used to attach them to every request, including requests to media CDNs and to other providers such as Tidal.
- **No session id and no signed link in errors, logs, on the screen or in the result file.** A failed web request used to carry its full link in the error text. Links are now cut down wherever they are shown or recorded, and the HTTP library's own lines go to the debug log.
- **A folder name from the provider never leads out of the output folder.** A playlist, album or artist named `..` or `../x` used to put the music outside the folder you chose. Such a name is now used as one plain folder name.

### Fixed

- **A Deezer session that Deezer signed out is a sign-in problem** (exit code 10, one notice, no further track), not a list of failed tracks. So is a saved session that is too short to be one.
- **Every Deezer call reads the status of its answer.** An error status is a provider error (exit code 14); "too many requests" is a pause with the provider's deadline (exit code 13) on the API, the session start, the link call, the size check, the audio transfer and the cover. A Spotify pause carries its deadline too. An answer that cannot be read is a provider error, never a crash.
- **A failed step keeps its cause.** A full disk at the last write, or a rate limit while tagging, now stops the batch as what it is instead of failing one track after another.
- **`gofi auth deezer` says when a `DEEZER_ARL` set in the shell hides the session it just saved**, and how to remove it.

- **A refreshed Deezer session is saved to the file it was loaded from**, not always to `./.env` in the current folder, so running `gofi auth deezer` from another folder no longer leaves the real file stale. The file is replaced in one step and is readable by its owner only (it used to be created with mode 0644 and written in place).
- **The macOS keychain lookup has a 10 second limit** and is made once per browser instead of once per cookie. When the keychain is waiting for a person at an unattended Mac, `gofi auth deezer` says so, stops searching other browsers and exits with code 10 instead of hanging.
- **Long tracks on slow links are no longer cut off.** The five-minute limit on a transfer was a total limit, so a slow but working download failed three times from the start. A transfer now ends only when no byte arrives for 60 seconds, or when it cannot finish inside an allowance that grows with the file size.
- **A track whose lookup failed is now counted as failed.** Albums and playlists used to drop it and could still print "All downloads completed successfully" with exit code 0. Lookups now run inside the workers.
- **Network trouble is no longer reported as "sign in again".** A Spotify timeout, a Deezer check that cannot reach Deezer and a failed Deezer search each say what happened. `gofi auth deezer` leaves the saved session unchanged unless Deezer itself rejected it.
- **One Ctrl-C or SIGTERM stops the whole run.** Signal handling used to be per track, so the remaining tracks kept downloading. A sign-in error, a provider deadline and a network outage also stop the batch at once, with one message.
- **Starting the program no longer contacts Deezer.** Loading the request package used to ping Deezer whenever `DEEZER_ARL` was exported, even for `--version` and `--help` (four attempts and about nine seconds when offline). A session is now started on first use.
- **Concurrent first calls share one session start**, and a failed start is not repeated for 30 seconds instead of once per request.
- **A sign-in error from Deezer is now a typed error** (`request.ErrAuthRequired`). After the first one, later gateway calls fail at once without contacting Deezer, so a playlist no longer asks again for every remaining track.
- **API calls have a 30 second limit.** A provider "too many requests" answer becomes `request.RateLimitError` with the provider deadline; a deadline of up to 30 seconds is waited out once.
- **Killed or interrupted downloads** no longer leave a partial or still-encrypted file at the final name. Both CLIs write to a hidden temporary file beside the destination and rename it only when the track is complete and tagged. Temporary files left by a hard kill are removed after a day.
- **A link that leads nowhere or an empty file** is no longer counted as an existing track. A broken link fails that track and is left untouched; an empty file is downloaded again.
- **Tracks Deezer only has as MP3** no longer fail with `lookup e-cdns-proxy-N.dzcdn.net: no such host`. An empty `get_url` media list is now a typed `FormatUnavailable` error, the dead legacy CDN is skipped for it, and `download.DownloadTrack` steps down FLAC → MP3 320 → MP3 128 (also on `WrongLicense`), logging a warning and saving with the extension of the quality that actually resolved. When the legacy CDN fallback does fail, the media-API error is reported instead of the DNS noise.
- **Interrupted audio downloads** now retry the full stream up to three times after connection resets, short reads, timeouts, or transient HTTP errors. Each retry discards partial bytes; cancellation, permanent HTTP errors, and disk failures stop immediately, and failed downloads remove incomplete files.
- **`download/download.go` timestamp side effects** — the old skip-existing path called `os.Chtimes` on every cache hit, modifying access/modification times even when no work was done. Now a hit returns the path with no side effects.
- **Race condition** in the Deezer API client during parallel downloads, via mutex-guarded session initialization.
- **Deezer ARL token extraction** — strips a leading `W` character that some browsers prefix to the cookie value.
- **Spotify download diagnostics** now return actionable Cobra errors instead of suppressing failures with nested fatal exits.
- **Existing-track lookup** skips broken symlink candidates and continues recursive search for a valid file.

### Notes

- `make install-dev` creates a symlink from `$PREFIX/bin/gofi` (default `/usr/local/bin/gofi`) to the repo binary. Use `make install` for an independent copied binary.

---

## Upstream release history (d-fi/GoFi)

Releases inherited from the upstream project.

## 2.3.5 - 2026-09-01

This release fixes album metadata decoding for releases without contributor information and updates dependencies and tooling.

### Changed

- Updated Go module dependencies including `golang.org/x/crypto`, `golang.org/x/text`, and `testify`.
- Added golangci-lint to CI for static analysis and lint checks.

### Fixed

- Fixed album metadata decoding failing when Deezer returns `ALB_CONTRIBUTORS` as an empty array, which affected certain soundtracks and various-artist albums. Song contributor fields now handle the same shape defensively.

## 2.3.4 - 2026-06-23

This release fixes quality fallback during downloads and updates Go module dependencies.

### Changed

- Updated `golang.org/x/crypto` and `golang.org/x/text`.

### Fixed

- Fixed `fallbackQuality` not retrying at a lower bitrate when URL resolution or the download itself failed with an error. FLAC and MP3 320 requests now correctly fall back to MP3 320 and MP3 128 when higher qualities are unreachable.

## 2.3.3 - 2026-06-02

This release is a small stability and polish update for the CLI and web UI. It fixes a Deezer authentication panic reported on Windows, smooths progress refresh behavior, and improves how the web interface remembers and orders download state.

### Changed

- Web download quality is now remembered in the browser, so the last selected quality is restored when reopening the web UI.
- Web download history is now returned in a stable order: active jobs first, then most recently updated jobs.
- CLI and web progress updates are now aligned to a 1 second interval for a more consistent download experience.

### Fixed

- Fixed a panic when Deezer returns nullable stream capability flags during download URL authentication.
- Deezer download authentication data is now cached safely across concurrent download workers.

## 2.3.2 - 2026-05-31

This release continues the 2.3.x follow-up work around save layouts, release dates, cover artwork, and web UI polish.

### Changed

- Aligned metadata release-date tagging with save layout release-date selection.
- Metadata tags now prefer richer album dates when available, including original and physical release dates, before falling back to Deezer's public album release date.
- The web layout Fields modal now shows sample values for common fields when a preview is loaded.
- Shared struct-to-map conversion is now centralized in `utils`.

### Fixed

- Fixed separate cover-file placement for single-disc albums when the save layout contains `{DISK_FOLDER}`. Covers now stay inside the album folder instead of moving up to the artist folder.
- Fixed public Deezer API HTTP errors being cached as valid responses.
- Fixed failed Deezer cover CDN responses being cached or saved as artwork.
- Added `ORIGINAL_RELEASE_DATE` decoding from Deezer album data so release date fields can use it when Deezer provides it.

## 2.3.1 - 2026-05-30

This release is a focused follow-up to 2.3.0. It improves compatibility with current Deezer links and playlist responses, adds more flexible save layouts for multi-disc albums, and tightens cover artwork handling in the CLI and web UI.

### Added

- Added support for modern Deezer share links such as `https://link.deezer.com/s/...`.
- Added fallback save layout placeholders using `{FIRST|SECOND|THIRD}` syntax.
- Added opt-in multi-disc folder layouts with `{DISK_FOLDER}` and `{DISK_NUMBER}`.
- Added support for custom cover sizes between `50` and `1800`.
- Added web handling for custom saved cover sizes, shown as custom dropdown options.

### Changed

- Kept the existing default multi-disc album behavior unchanged unless `{DISK_FOLDER}` is used in the save layout.
- Changed separate cover-file saving for `{DISK_FOLDER}` layouts so one cover file is saved at the album root instead of once per disc folder.
- Improved release date placeholder fallback behavior for layouts.
- Improved web preview behavior by removing redundant success toasts when tracks are already shown in the preview table.
- Improved release package checks so package contents are verified after `make pkg`.

### Fixed

- Fixed Deezer playlist decoding when `ALB_ID`, `ART_ID`, `SNG_ID`, and related IDs are returned as numbers instead of strings.
- Fixed request cache collisions by including request params in cache keys.
- Fixed cover size validation so web-selected high-resolution values like `1200` and `1400` do not fail during download.
- Fixed invalid manual cover sizes so out-of-range values fall back to the existing/default value instead of being saved.
- Fixed layout placeholder parsing for fallback placeholders and disc-folder detection.

## 2.3.0 - 2026-05-29

This release focuses on the web UI, Spotify conversion reliability, cover artwork handling, and release packaging.

### Added

- Added Linux ARM64, macOS ARM64, and Windows ARM64 release packages.
- Added a dark/light theme switch to the web UI, saved locally in the browser.
- Added explicit Save buttons for each web settings section.
- Added a collapsible Deezer ARL section in the web UI.
- Added a CLI-style track range selector to the web preview table.
- Added a web layout fields reference modal for save layout placeholders.
- Added configurable cover artwork behavior:
  - embed artwork in tracks
  - save artwork as a separate file
  - embed and save artwork
  - disable artwork
- Added configurable cover file names.
- Added release date layout placeholders including release date and release year.
- Added Spotify partner playlist fallback for playlist conversion.
- Added Spotify metadata matching fallback when ISRC matching is unavailable.

### Changed

- Improved Spotify playlist conversion and matching against Deezer.
- Switched Spotify matching to authenticated Deezer search.
- Tuned request retry behavior and converter concurrency.
- Improved Spotify match safety by rejecting mismatched featured artists and requiring the primary artist to match.
- Improved web preview flow so the Preview button sits beside the query input and Enter starts preview.
- Changed cover size inputs in the web UI to selectors with known working sizes.
- Disabled cover filename input when the selected cover mode does not write a separate file.
- Split the web UI into dedicated HTML, CSS, and JavaScript assets.
- Cleaned up web internals and removed stale request fields and handlers.
- Simplified cover metadata APIs and cover config normalization.
- Improved disabled field styling in the web UI.

### Fixed

- Fixed search result decoding when Deezer returns string booleans.
- Fixed Spotify matching edge cases around featured artists and version conflicts.
- Fixed release year parsing to use safer string splitting.
- Fixed stale/unnecessary web code after UI changes.

### Notes

- Existing package names remain for amd64 users:
  - `d-fi-linux.zip`
  - `d-fi-macos.zip`
  - `d-fi-win.zip`
- New ARM64 packages are:
  - `d-fi-linux-arm64.zip`
  - `d-fi-macos-arm64.zip`
  - `d-fi-win-arm64.zip`

[Unreleased]: https://github.com/itsbrex/GoFi/commits/main
