# AGENTS.md

This file is the canonical guide for AI coding agents (Claude Code, Codex, Cursor, etc.) working in this repository. `CLAUDE.md` is a one-line shim (`@AGENTS.md`) that exists only so Claude Code's auto-discovery still finds this content — edit `AGENTS.md`, not the shim.

## Project Overview

GoFi is a Go implementation of a music download tool, originally for Deezer but expanding to support multiple services including Spotify. It allows users to search and download music from these platforms through a command-line interface.

## Build Commands

```bash
# Build the new CLI with Spotify support
make build-cli

# Build and install locally
make install                # Install to /usr/local/bin
make install PREFIX=$HOME/.local  # Install to custom directory
make install-dev           # Create symlink for development

# Build the d-fi CLI (upstream entrypoint at ./cmd/d-fi)
make build

# Build all binaries
make build-all

# Run tests
make test

# Clean build artifacts
make clean

# Uninstall
make uninstall

# Build with version injection
go build -ldflags "-X github.com/d-fi/GoFi/cmd/gofi/cmd.version=$(git describe --tags --always)" -o gofi ./cmd/gofi
```

## Installation Methods

### For End Users

```bash
# One-liner install (macOS/Linux)
curl -fsSL https://raw.githubusercontent.com/d-fi/GoFi/main/scripts/install.sh | bash

# One-liner install (Windows PowerShell)
iwr -useb https://raw.githubusercontent.com/d-fi/GoFi/main/scripts/install.ps1 | iex
```

### Installation Scripts

- `scripts/install.sh`: Cross-platform bash script that detects OS/arch and downloads appropriate binary
- `scripts/install.ps1`: PowerShell script for Windows installation with PATH management

## Usage Examples

```bash
# Authenticate with Deezer (automatic browser cookie detection)
gofi auth deezer

# Authenticate with Spotify (required before using Spotify features)
gofi auth spotify

# Validate and refresh stored Spotify auth without opening a browser
gofi auth spotify --check

# Force fresh provider authentication
gofi auth spotify --force
gofi auth deezer --force

# Download a Spotify track and convert to FLAC
gofi -q 9 download https://open.spotify.com/track/2YarjDYjBJuH63dUIh9OWv

# Download a Spotify album to a specific directory
gofi -o ~/Music/Downloads -q 3 download https://open.spotify.com/album/1DFixLWuPkv3KT3TnV35m3

# Download a Spotify playlist in FLAC quality to a specific directory
gofi -o ~/Music/Playlists -q 9 download https://open.spotify.com/playlist/37i9dQZF1DXcBWIGoYBM5M

# Download an album with 5 concurrent downloads
gofi -c 5 download https://www.deezer.com/album/302127

# Download a playlist with only 2 concurrent downloads to be gentle on the API
gofi -c 2 download https://open.spotify.com/playlist/37i9dQZF1DXcBWIGoYBM5M

# Download from Deezer URL (no Spotify auth needed)
gofi -q 9 download https://www.deezer.com/track/3135556

# Check version
gofi --version
```

## Code Architecture

### Core Components

1. **API Clients**: Service-specific API clients for fetching music data
   - Deezer: `api/api.go`
   - Spotify: `internal/services/spotify/spotify.go`
   - Service Matching: `api/spotify_deezer_match.go` matches content between services

2. **Authentication**:
   - Deezer: 
     - Automatic browser cookie detection: `internal/auth/browser_cookies.go`
     - Supports Chrome, Firefox, Edge, Arc, and Comet browsers; Safari parsing is not implemented
     - ARL helper functions: `internal/auth/arl_helper.go`
     - CLI command: `cmd/gofi/cmd/auth_deezer.go`
     - `gofi auth deezer --force` requires live-validated browser-cookie extraction and disables saved-token fallback
     - No longer requires manual DEEZER_ARL environment variable
   - Spotify: 
     - OAuth2 flow in `internal/services/spotify/auth.go`
     - Loopback callback: `http://127.0.0.1:8888/callback` (must match Spotify dashboard exactly)
     - Stores and atomically refreshes private tokens in `~/.config/gofi/spotify_token.json`
     - `gofi auth spotify --check` validates stored auth without opening a browser
     - `gofi auth spotify --force` bypasses stored auth and starts fresh OAuth
     - CLI command: `cmd/gofi/cmd/auth_spotify.go`

3. **Download Engine**: `download/download.go` handles the actual download of music files
   - Concurrent downloads for albums/playlists (configurable 1-10 threads)
   - Quality selection (FLAC, MP3 320kbps, MP3 128kbps)
   - Smart file existence checking to avoid re-downloads:
     - Uses `os.Lstat()` to detect files without following symlinks
     - Automatically skips existing files (regular files, symlinks, or macOS aliases)
     - Checks both custom filenames and default ID-based naming schemes
   - Improved error handling with retry logic
   - Thread-safe API client with mutex protection (`request/client.go`)

4. **Metadata Management**: Adds appropriate metadata to downloaded files
   - ID3 tags for MP3: `metadata/id3_tag.go`
   - FLAC metadata: `metadata/flac_meta.go`
   - Album cover art: `metadata/album_cover.go`

5. **CLI Interface**:
   - Cobra-based `gofi` CLI: `cmd/gofi/cmd/` (Deezer + Spotify; this fork's primary CLI)
   - Improved download handler: `cmd/gofi/cmd/download_handler_improved.go`
   - Upstream `d-fi` CLI + app layer: `cmd/d-fi/` on top of `internal/dfi/` (ported from d-fi/GoFi; `make build`)
   - Version support with automatic injection during build

7. **Upstream packages** (from d-fi/GoFi, through v2.3.5):
   - Link converters: `converter/` (Spotify, Tidal, YouTube, Deezer) with `spotify_match.go` for cross-service matching
   - Application layer: `internal/dfi/` (config, search, download orchestration used by `cmd/d-fi`)
   - Web UI: `internal/web/` (embedded HTTP server, HTML/CSS/JS assets)
   - Save-layout templating: `utils/layout.go`, release packaging via `make pkg` / `make verify-pkg`

6. **User Interface**: Beautiful terminal output
   - Display manager: `internal/ui/display.go`
   - Multi-progress bar manager: `internal/ui/progress_manager.go` (wraps `mpb`)
   - Uses `github.com/vbauerster/mpb/v8` for clean concurrent progress display
   - Legacy progress: `internal/ui/simple_progress.go` (deprecated, kept for reference)
   - Color-coded output using `github.com/fatih/color`
   - Icons and visual feedback for better UX
   - Progress bars update at 10 FPS (100ms interval) for smooth rendering
   - Each concurrent download gets its own fixed progress bar line (no overlapping output)

8. **Failures, exit codes and what is shown**:
   - `internal/failure` sorts an error into a class (sign-in, capability, network, rate limit, provider, configuration, interrupted and so on) and names the provider. The class sets the exit code and the outcome in the result file (`cmd/gofi/cmd/run_result.go`; table in `README.md`).
   - Wrap errors with `%w`, never `%v`: the class is found with `errors.Is` and `errors.As`.
   - `request.Refused(status, header)` reads the HTTP status of an answer as a failure: `*request.RateLimitError` with the provider's deadline for 429, `*request.StatusError` for any other error status. `request.ErrBadAnswer` is an answer that cannot be read. Every Deezer call reads its status this way; a new call must too.
   - `internal/redact` cuts links down before they are shown or recorded. A session id or a signed link must never reach an error text, a log line, the screen or the result file. Log through `logger`: it cuts every line.
   - `internal/safefile` writes a file under a hidden temporary name and renames it when it is complete.
   - A folder named by a provider (artist, album, playlist) is made by `downloadBatch(ctx, jobs, base, name, …)` in `cmd/gofi/cmd/batch.go`, which keeps it inside the output folder. Do not join a provider's name to a path anywhere else.

### Data Flow

#### For Spotify URLs:
1. User provides a Spotify URL
2. URL parsing (`internal/utils/urlparser.go`) identifies the content type (track, album, playlist)
3. Spotify API fetches metadata through OAuth2 authentication
4. The Spotify content is matched to equivalent Deezer content (`api/spotify_deezer_match.go`)
5. Deezer API is used to download the matched tracks
6. Metadata is added to downloaded files
7. Files are saved according to the format: `<artist> - <track>.<ext>`

#### For Deezer URLs:
1. User provides a Deezer URL
2. URL parsing (`internal/utils/urlparser.go`) identifies the content type (track, album, playlist)
3. Deezer API fetches content directly (no Spotify auth needed)
4. Content is downloaded using the Deezer API
5. Metadata is added to downloaded files
6. Files are saved according to the format: `<artist> - <track>.<ext>`

## Configuration

The application accepts configuration through:
1. Command-line flags
2. Environment variables in a `.env` file
3. JSON configuration file

Main environment variables:

Authentication:
- `SPOTIFY_CLIENT_ID`: Spotify API client ID
- `SPOTIFY_CLIENT_SECRET`: Spotify API client secret
- `DEEZER_ARL`: Deezer authentication token (optional - can be auto-detected)

Configuration (Priority: CLI flags > Environment variables > Default values):
- `GOFI_OUTPUT_DIR`: Default download directory fallback (default: "./downloads")
- `GOFI_TRACK_OUTPUT_DIR`: Default output directory for track URLs
- `GOFI_ALBUM_OUTPUT_DIR`: Default output directory for album URLs
- `GOFI_PLAYLIST_OUTPUT_DIR`: Default output directory for playlist URLs
- `GOFI_QUALITY`: Default audio quality - 1, 3, or 9 (default: 9)
- `GOFI_CONCURRENCY`: Max concurrent downloads - 1 to 10 (default: 5)
- `GOFI_LOG_LEVEL`: Default log level - debug, info, warn, error (default: "info")
- `GOFI_SYMLINK_EXISTING_TRACKS`: Enable recursive duplicate lookup and symlink instead of re-download (`1`/`true` to enable)
- `GOFI_SYMLINK_SEARCH_DIRS`: Optional extra duplicate-search roots, separated by comma, colon, or new line

## Important File Paths

- **Spotify Authentication**: `~/.config/gofi/spotify_token.json` - Stores OAuth2 tokens
- **Environment Variables**: caller environment, `GOFI_ENV_FILE` when set, current-directory `.env`, then `.env` beside the resolved repo binary; existing environment values win. `gofi auth deezer` saves the session to the file it was loaded from (override: `--env-file` / `GOFI_ENV_FILE`), atomically and with mode 0600
- **Binary Location**: `gofi` in project root (excluded from git)

## Cover Size Settings

When downloading music, ensure appropriate cover sizes are used based on quality:
- MP3 128kbps (quality=1): 500px
- MP3 320kbps (quality=3): 500px
- FLAC (quality=9): 1000px

## Testing

Tests are offline by default. A plain `go test ./...` contacts no provider and reads no browser data.

- Tests that contact a provider are gated by `internal/livetest` and run only with `GOFI_LIVE_TESTS=1`.
- A Deezer session for live tests is read from `DEEZER_ARL` only, and only when that switch is set.
- New provider tests must call `livetest.Require(t)` or `livetest.RequireDeezer(t)` first.

Run all tests:
```bash
make test
```

Prove a run stays on this machine (fails if any test tries to reach another host):
```bash
make test-offline
```

Run specific tests:
```bash
go test -v ./path/to/package -run TestName
```

Current test coverage focuses on:
- URL handling and parsing
- API client functionality
- Metadata management
- Browser cookie extraction
- ARL token validation

## CI/CD

### GitHub Actions Workflows

1. **test.yml**: Runs on all pushes and PRs to main
   - Checks repository hygiene (`scripts/check_hygiene.py`: secrets, transcripts, files over 1 MB, compiled binaries)
   - Sets up the Go version from `go.mod`; checks formatting, module files, vet and golangci-lint
   - Runs all tests offline behind `scripts/offline_guard.py`, then again with `GOFI_LIVE_TESTS=1` (no Deezer secret is used)
   
2. **release.yml**: Triggered by version tags (e.g., v1.0.0)
   - Builds binaries for multiple platforms:
     - macOS (Intel and Apple Silicon)
     - Linux (AMD64 and ARM64)
     - Windows (AMD64)
   - Injects version number into binaries
   - Creates GitHub release with all binaries

## Recent Improvements

1. **Automatic ARL Detection**: 
   - No manual token configuration needed
   - Supports multiple browsers
   - Secure cookie extraction with proper decryption

2. **Installation Scripts**:
   - Platform detection and automatic binary selection
   - Proper permission handling
   - PATH management on Windows

3. **Build System**:
   - Version injection during build
   - Multiple installation targets
   - Development-friendly symlink option

4. **Testing**:
   - Tests work without environment variables
   - Better error handling for invalid tokens
   - Graceful test skipping

5. **Error Handling**:
   - Improved error messages throughout
   - Better handling of API responses
   - Retry logic for network failures

6. **Concurrent Downloads**:
   - Configurable concurrency (1-10 threads)
   - Applies to albums and playlists
   - Thread-safe progress display
   - Default: 5 concurrent downloads

7. **Thread-Safety**:
   - Mutex protection for Deezer API initialization
   - Safe concurrent access to shared session variables
   - Prevents race conditions during parallel downloads

8. **Professional Progress Display** (mpb integration):
   - Multi-progress bar support using `github.com/vbauerster/mpb/v8`
   - Each concurrent download has its own fixed line (no overlapping output)
   - Progress bars show: percentage, size (current/total), download speed, and ETA
   - Updates at 10 FPS (100ms interval) for smooth rendering
   - Automatically cleans up completed bars
   - Graceful handling of file-already-exists scenarios
   - Thread-safe progress updates across concurrent workers

## Development Tips

1. Use `make install-dev` during development to create a symlink that updates automatically. Use `make install` for a copied binary.
2. The `gofi` binary is git-ignored, so it won't be committed
3. Version is automatically set from git tags during build
4. Tests are offline by default; provider tests need `GOFI_LIVE_TESTS=1`
5. Always clean ARL tokens to remove control characters before use

## Current Status

The project now includes:
- Full Spotify integration alongside Deezer support
- Automatic URL detection for both Spotify and Deezer URLs
- Beautiful CLI interface with progress bars and colored output
- Smart file management that skips already downloaded files
- Improved error handling and user feedback
- Automatic browser-based authentication for Deezer
- Cross-platform installation scripts
- GitHub Actions for automated testing and releases

Users can authenticate with Spotify, browse Spotify content, and download matched content from Deezer in high quality formats. Deezer URLs work directly without requiring Spotify authentication.
