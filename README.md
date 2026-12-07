# GoFi

GoFi is a Go implementation of a music download tool. It allows you to download music from both Deezer and Spotify URLs.

## Features

- **Automatic URL detection** - Works with both Spotify and Deezer URLs
- **Beautiful CLI interface** - Clean progress bars, colored output, and organized display
- Download high-quality music (MP3 128/320kbps, FLAC lossless)
- Support for tracks, albums, and playlists from both services
- **Spotify integration** - Spotify content is matched and downloaded from Deezer
- **Direct Deezer downloads** - No Spotify authentication needed for Deezer URLs
- **Smart file management** - Skips already downloaded files, organized folder structure
- Command-line interface for easy automation
- Written in Go for high performance and cross-platform compatibility
- Support for configuration files and environment variables
- Concurrent downloads for albums and playlists (configurable 1-10 threads)

## Installation

### Quick Install (Recommended)

**One-liner install:**
```bash
# macOS/Linux
curl -fsSL https://raw.githubusercontent.com/d-fi/GoFi/main/scripts/install.sh | bash

# Windows (PowerShell as Administrator)
iwr -useb https://raw.githubusercontent.com/d-fi/GoFi/main/scripts/install.ps1 | iex
```

#### macOS/Linux
```bash
# Download and run the install script
curl -fsSL https://raw.githubusercontent.com/d-fi/GoFi/main/scripts/install.sh | bash

# Or download the script first to review it
curl -fsSL https://raw.githubusercontent.com/d-fi/GoFi/main/scripts/install.sh -o install.sh
chmod +x install.sh
./install.sh
```

#### Windows (PowerShell)
```powershell
# Run the install script
iwr -useb https://raw.githubusercontent.com/d-fi/GoFi/main/scripts/install.ps1 | iex

# Or download and run manually
Invoke-WebRequest -Uri https://raw.githubusercontent.com/d-fi/GoFi/main/scripts/install.ps1 -OutFile install.ps1
./install.ps1
```

### Manual Installation

Download the latest release for your platform from the [releases page](https://github.com/d-fi/GoFi/releases).

#### macOS
```bash
# Intel Macs
curl -L https://github.com/d-fi/GoFi/releases/latest/download/gofi-darwin-amd64.tar.gz | tar -xz
sudo mv gofi-darwin-amd64 /usr/local/bin/gofi

# Apple Silicon Macs (M1/M2/M3)
curl -L https://github.com/d-fi/GoFi/releases/latest/download/gofi-darwin-arm64.tar.gz | tar -xz
sudo mv gofi-darwin-arm64 /usr/local/bin/gofi
```

#### Linux
```bash
# AMD64
curl -L https://github.com/d-fi/GoFi/releases/latest/download/gofi-linux-amd64.tar.gz | tar -xz
sudo mv gofi-linux-amd64 /usr/local/bin/gofi

# ARM64
curl -L https://github.com/d-fi/GoFi/releases/latest/download/gofi-linux-arm64.tar.gz | tar -xz
sudo mv gofi-linux-arm64 /usr/local/bin/gofi
```

#### Windows
Download `gofi-windows-amd64.zip` from the [releases page](https://github.com/d-fi/GoFi/releases) and extract it to a directory in your PATH.

### Building from Source

Prerequisites:
- Go 1.23 or later
- Make (optional, for easier building)

1. Clone the repository:
```bash
git clone https://github.com/d-fi/GoFi.git
cd GoFi
```

2. Build and install:
```bash
# Build and install to /usr/local/bin (may require sudo)
make install

# Or install to a custom directory
make install PREFIX=$HOME/.local

# For development: create a symlink instead of copying
make install-dev

# Verify the global command and symlink target
command -v gofi
readlink /usr/local/bin/gofi
gofi --version

# Build only (without installing)
make build-cli
# This creates a 'gofi' binary in the current directory

# Build using go directly
go build -o gofi ./cmd/gofi
```

`make install-dev` links the global command to the repository's `./gofi` build artifact. `make clean` removes that artifact and leaves the development symlink dangling until the next build. Use `make install` when you want an independent copied binary.

`scripts/dev-build-watch.py --watch` can keep a development build current. It checks Go sources, build inputs, and embedded web assets every two seconds, builds to a temporary executable, checks its version, then atomically replaces `./gofi` and verifies the global symlink. Concurrent build requests share a lock; source changes during a build trigger another build before installation. A failed build keeps the previous executable. Retry an unchanged failed build with `python3 scripts/dev-build-watch.py --force`. Go is pinned to 1.25.7 in `.tool-versions`.

3. Uninstall (if installed via make):
```bash
make uninstall
```

## Usage

### Setting Up Authentication

#### Deezer Authentication

To use GoFi with Deezer, you need a Deezer ARL token. This token is used to authenticate with Deezer's API.

**Option 1: Automatic Browser Cookie Detection (Recommended)**

```bash
./gofi auth deezer
```

This command will automatically:
- Search for ARL cookies in supported browser profiles (Chrome, Firefox, Edge, Arc, Comet)
- Ask Deezer to confirm an authenticated user and download license before accepting the token
- Save it to your `.env` file

**Option 2: Manual Token Retrieval**

1. Log in to [Deezer](https://www.deezer.com) in your web browser
2. Open developer tools (F12 or right-click and select "Inspect")
3. Go to the "Application" tab (in Chrome) or "Storage" tab (in Firefox)
4. Look for cookies (under "Storage" -> "Cookies" -> "https://www.deezer.com")
5. Find the cookie named "arl" and copy its value (should be 192 characters)

#### Spotify Authentication

To use GoFi with Spotify, you need to register an application with Spotify:

1. Go to the [Spotify Developer Dashboard](https://developer.spotify.com/dashboard)
2. Create a new application
3. Set the redirect URI to `http://127.0.0.1:8888/callback` exactly
4. Note your Client ID and Client Secret
5. Add these credentials to your `.env` file (see below)

### Environment Configuration

#### Authentication Variables

Create a `.env` file in the project root with the following content:

```
# Spotify API credentials
SPOTIFY_CLIENT_ID=your_spotify_client_id_here
SPOTIFY_CLIENT_SECRET=your_spotify_client_secret_here

# Deezer authentication
DEEZER_ARL=your_deezer_arl_here
```

GoFi reads the caller's environment first, then the file named by `GOFI_ENV_FILE` when that is set, then `.env` in the current directory, then `.env` beside the resolved repository binary. Existing environment variables are never overwritten. This lets `/usr/local/bin/gofi` remain a symlink to the repo build while still finding repo-root credentials from a launcher or another working directory.

`gofi auth deezer` saves a refreshed session back to the file it was loaded from, wherever you run the command. Use `--env-file FILE` (or `GOFI_ENV_FILE`) to name another file. The file is replaced in one step, is readable by its owner only, and only its `DEEZER_ARL` line changes. The command prints the file's path, never the value.

Spotify access and refresh tokens are not stored in `.env`. GoFi writes structured OAuth state atomically to `~/.config/gofi/spotify_token.json` with mode `0600`. Keeping mutable tokens separate avoids rewriting static credentials and malformed `.env` state.

#### GoFi Configuration Variables

GoFi supports the following environment variables to set default values:

```bash
# Set default output directory
export GOFI_OUTPUT_DIR="$HOME/Music/Downloads"

# Set content-specific default output directories
export GOFI_TRACK_OUTPUT_DIR="$HOME/Music/Downloads/Tracks"
export GOFI_ALBUM_OUTPUT_DIR="$HOME/Music/Downloads/Albums"
export GOFI_PLAYLIST_OUTPUT_DIR="$HOME/Music/Downloads/Playlists"

# Set default quality (1=128kbps MP3, 3=320kbps MP3, 9=FLAC)
export GOFI_QUALITY=9

# Set maximum concurrent downloads (1-10)
export GOFI_CONCURRENCY=5

# Symlink matching tracks from configured output folders instead of re-downloading
export GOFI_SYMLINK_EXISTING_TRACKS=1
export GOFI_SYMLINK_SEARCH_DIRS="$HOME/Music/Archive"

# Set default log level (debug, info, warn, error)
export GOFI_LOG_LEVEL=info
```

These can also be added to your `.env` file:

```
GOFI_OUTPUT_DIR=/path/to/music
GOFI_TRACK_OUTPUT_DIR=/path/to/music/Tracks
GOFI_ALBUM_OUTPUT_DIR=/path/to/music/Albums
GOFI_PLAYLIST_OUTPUT_DIR=/path/to/music/Playlists
GOFI_QUALITY=9
GOFI_SYMLINK_EXISTING_TRACKS=1
GOFI_SYMLINK_SEARCH_DIRS=/path/to/archive
GOFI_LOG_LEVEL=info
```

When `GOFI_TRACK_OUTPUT_DIR`, `GOFI_ALBUM_OUTPUT_DIR`, or `GOFI_PLAYLIST_OUTPUT_DIR` is set, GoFi uses the matching directory for that content type. `-o/--output` always overrides content-specific defaults.

When `GOFI_SYMLINK_EXISTING_TRACKS` is enabled, GoFi recursively searches the active output folder, the configured track/album/playlist output folders, `GOFI_OUTPUT_DIR`, and any `GOFI_SYMLINK_SEARCH_DIRS` roots for a matching track filename. If a match is found, GoFi skips the download and creates a symlink in the requested destination.

Alternatively, you can set these as environment variables:

```bash
export SPOTIFY_CLIENT_ID=your_spotify_client_id_here
export SPOTIFY_CLIENT_SECRET=your_spotify_client_secret_here
export DEEZER_ARL=your_deezer_arl_here
```

### Authenticating with Services

#### Spotify Authentication

Before using Spotify features, you need to authenticate:

```bash
./gofi auth spotify

# Validate/refresh stored auth without opening a browser
./gofi auth spotify --check

# Ignore stored auth and start a fresh browser OAuth flow
./gofi auth spotify --force
```

`auth spotify` validates existing auth first. Valid or refreshable tokens are reused and persisted automatically. Browser authorization starts only when token loading, refresh, or Spotify validation fails. `--check` is noninteractive and returns nonzero instead of opening a browser. `--force` bypasses stored auth and always starts OAuth; the previous token remains available unless a successful callback atomically replaces it. `--check` and `--force` cannot be combined.

The callback server binds only `127.0.0.1:8888` and starts before the browser opens. Dashboard and code callback values must match exactly.

#### Deezer Authentication

To set up Deezer authentication automatically:

```bash
./gofi auth deezer

# Require fresh browser-cookie extraction; never fall back to saved DEEZER_ARL
./gofi auth deezer --force
```

This finds and saves an ARL token from browser cookies. `--force` bypasses configured `DEEZER_ARL`, rejects anonymous/stale browser cookies, and continues to later browsers until Deezer confirms an authenticated user and download license. It does not create a new Deezer cookie, so log into Deezer in a supported browser first.

### Basic Commands

#### Downloading with URLs

GoFi automatically detects whether you're using a Spotify or Deezer URL:

```bash
# Download from Spotify URLs (requires Spotify authentication)
./gofi download https://open.spotify.com/track/2YarjDYjBJuH63dUIh9OWv
./gofi download https://open.spotify.com/album/1DFixLWuPkv3KT3TnV35m3
./gofi download https://open.spotify.com/playlist/37i9dQZF1DXcBWIGoYBM5M

# Download from Deezer URLs (no Spotify auth needed)
./gofi download https://www.deezer.com/track/3135556
./gofi download https://www.deezer.com/album/302127
./gofi download https://www.deezer.com/playlist/1234567890

# Specify output directory and quality
./gofi -o ~/Music/Downloads -q 9 download https://www.deezer.com/playlist/13872511521
```

For Spotify URLs, the app will search for matching content on Deezer and download it.
For Deezer URLs, content is downloaded directly.

### User Interface

GoFi features a polished command-line interface with:

- **Progress Bars**: Real-time download progress with speed and ETA
- **Colored Output**: Easy-to-read color-coded messages
- **Status Icons**: Visual feedback with ✓ for success, ✗ for errors, ℹ for info
- **Smart Display**: Clean, organized output that doesn't clutter your terminal
- **Download Summary**: Clear summary of successful and failed downloads

### Quality Settings

GoFi supports different quality settings for music downloads:

- **FLAC (9)**: Lossless audio format, highest quality
- **MP3 320kbps (3)**: High quality MP3 (default)
- **MP3 128kbps (1)**: Standard quality MP3

Specify quality with the `-q` flag:

```bash
./gofi -q 9 download https://open.spotify.com/track/2YarjDYjBJuH63dUIh9OWv
```

### Advanced Options

- `-o, --output`: Set the download directory
- `-q, --quality`: Set the audio quality (1, 3, or 9)
- `-c, --concurrency`: Set max concurrent downloads (1-10, default 5)
- `-l, --log-level`: Set the log level (debug, info, warn, error)

```bash
# Download with all options
./gofi -o ./my-music -q 9 -c 5 -l debug download https://open.spotify.com/album/1DFixLWuPkv3KT3TnV35m3

# Download album with 10 concurrent downloads for maximum speed
./gofi -c 10 download https://www.deezer.com/album/302127

# Download playlist with only 2 concurrent downloads to be gentle on the API
./gofi -c 2 download https://open.spotify.com/playlist/37i9dQZF1DXcBWIGoYBM5M
```

### Exit codes and result file

`gofi` ends with an exit code that says what kind of problem it met. Any non-zero code is a failure, so scripts that only test for zero keep working.

| Code | Meaning | Worth retrying? |
| --- | --- | --- |
| 0 | Every requested track is present and complete | — |
| 10 | Sign-in required (Deezer or Spotify) | No. Sign in, then run the same command again |
| 11 | The format or an account capability is not available | No |
| 12 | Network: the provider could not be reached | Yes, after a pause |
| 13 | The provider asked for a pause (rate limit) | Yes, but not before the provider's deadline |
| 14 | The provider answered with an error status, or with something that is not an answer | Yes, after a pause |
| 15 | Configuration: a bad link or missing setup | No |
| 20 | Interrupted by the machine, for example a full disk | After the cause is fixed |
| 21 | Some tracks failed or need a look | Read the result file |
| 130 | Stopped by Ctrl-C or SIGTERM | Run the same command again |

A sign-in error, a provider deadline and a network outage stop the batch at once: no further track is started, and the message is printed once. One Ctrl-C stops every worker; nothing partial is left at a track's final name. Running the same command again skips the tracks that are already there.

`gofi download --result-json FILE <url>` also writes what happened to every track. The file is written in one step at exit, on failure too.

```json
{
  "schema": 1,
  "source": "https://www.deezer.com/album/1234567",
  "kind": "album",
  "requested_quality": 9,
  "exit_code": 21,
  "status": "partial",
  "tracks": [
    {"id": "1000001", "title": "First Track", "artist": "Example Artist", "isrc": "XX0000000001", "path": "/music/Example Album/Example Artist - First Track.flac", "quality": 9, "outcome": "downloaded"},
    {"id": "1000002", "title": "Second Track", "artist": "Example Artist", "outcome": "transient", "message": "audio transfer failed after 3 attempt(s): connection reset by peer"}
  ]
}
```

- `outcome` is one of `downloaded`, `linked`, `exists`, `format_fallback` (present, but in a lower quality than requested; see `quality`), `broken_existing` (a link that leads nowhere sits at the destination; it is left untouched), `not_found`, `format_unavailable`, `license`, `geo_blocked`, `auth_required`, `transient` (network, rate limit or provider error), `interrupted` (not finished because the run stopped) and `failed`.
- `provider` names the provider when the status is `auth_required` or `rate_limited`.
- `retry_after_at` appears only when a provider gave a deadline. It is an absolute UTC time; do not call again before it.
- `reason` is `disk_full` when the disk ran out of space.
- `message` is for people. Links in it are cut down: no session id and no signed link is shown, here, on the screen or in the debug log. Its wording can change; scripts read `outcome`, `status` and `exit_code`.

An album, a playlist and a single track get a folder inside the output folder, named after the album, the playlist or the artist. That name comes from the provider. A name that would lead out of the output folder, such as `..`, is used as one plain folder name instead, so nothing is written outside the folder you chose.

## Troubleshooting

- Run `./gofi auth spotify --check` for a noninteractive Spotify diagnostic. Run `./gofi auth spotify` only when it reports that authorization is required (exit code 10). A timeout or a server error (exit codes 12 and 14) leaves the stored sign-in unchanged and is not fixed by signing in again.
- `./gofi auth deezer` checks the saved session first. When Deezer cannot be reached it says so, exits with code 12 and leaves the saved session alone; it searches your browsers only after Deezer has rejected the saved session.
- A `DEEZER_ARL` set in your shell wins over the saved file. When it holds another session than the one `./gofi auth deezer` just saved, the command says so. Remove it there (`unset DEEZER_ARL`, and the line that sets it in your shell setup), then run the command again.
- A download that ends with exit code 10 and names Deezer means that Deezer no longer accepts the saved session. Run `./gofi auth deezer`.
- If downloads fail, try increasing the log level with `-l debug` for more information
- ARL tokens expire periodically, so you may need to obtain a new one if you haven't used the tool in a while

## Contributing

Contributions to this project are welcome. If you find any bugs or have suggestions for new features, please open an issue or submit a pull request.

## License

This project is licensed under the [MIT License](LICENSE).
