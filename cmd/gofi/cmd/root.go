package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/d-fi/GoFi/internal/redact"
	"github.com/d-fi/GoFi/internal/ui"
	"github.com/d-fi/GoFi/logger"
	"github.com/rs/zerolog"
	"github.com/spf13/cobra"
)

var (
	downloadPath       string
	trackOutputPath    string
	albumOutputPath    string
	playlistOutputPath string
	symlinkExisting    bool
	symlinkSearchDirs  []string
	quality            int
	concurrency        int
	logLevel           string
	version            = "dev" // Set by build flags
)

// rootCmd represents the base command when called without any subcommands
var rootCmd = &cobra.Command{
	Use:           "gofi",
	Short:         "GoFi is a music download tool for Deezer with Spotify integration",
	SilenceErrors: true,
	SilenceUsage:  true,
	Long: `GoFi is a music download tool written in Go that allows you to search
and download music from Deezer. It now supports Spotify integration for finding
tracks on Deezer using Spotify URLs.

You can download tracks, albums, and playlists in different qualities.`,
	Version: version,
	PersistentPreRun: func(cmd *cobra.Command, args []string) {
		level, err := zerolog.ParseLevel(logLevel)
		if err != nil {
			ui.Warning("Invalid log level '%s', defaulting to 'info'", logLevel)
			level = zerolog.InfoLevel
		}
		logger.SetLogLevel(level)
	},
}

// Execute adds all child commands to the root command and sets flags appropriately.
// This is called by main.main(). It only needs to happen once to the rootCmd.
func Execute() {
	if err := rootCmd.Execute(); err != nil {
		os.Exit(report(err, ui.Error))
	}
}

// report says why a run failed and returns its exit code. The text of an
// error may hold a link with a session id or a signature in it, so the link
// is cut down first.
func report(err error, say func(format string, a ...any)) int {
	say("%s", redact.Text(err.Error()))
	return exitCodeFor(err)
}

func init() {
	// Load environment variables from .env file if it exists
	loadEnvFile()

	// Check for GOFI_* environment variables and set defaults
	defaultOutput := getEnvOrDefault("GOFI_OUTPUT_DIR", "./downloads")
	defaultTrackOutput := os.Getenv("GOFI_TRACK_OUTPUT_DIR")
	defaultAlbumOutput := os.Getenv("GOFI_ALBUM_OUTPUT_DIR")
	defaultPlaylistOutput := os.Getenv("GOFI_PLAYLIST_OUTPUT_DIR")
	defaultSymlinkExisting := getEnvBoolOrDefault("GOFI_SYMLINK_EXISTING_TRACKS", false)
	defaultSymlinkSearchDirs := splitPathList(os.Getenv("GOFI_SYMLINK_SEARCH_DIRS"))
	defaultQuality := getEnvIntOrDefault("GOFI_QUALITY", 9)
	defaultConcurrency := getEnvIntOrDefault("GOFI_CONCURRENCY", 5)
	defaultLogLevel := getEnvOrDefault("GOFI_LOG_LEVEL", "info")

	// Validate quality value from environment
	if defaultQuality != 1 && defaultQuality != 3 && defaultQuality != 9 {
		ui.Warning("Invalid GOFI_QUALITY value '%d'. Must be 1, 3, or 9. Using default: 9", defaultQuality)
		defaultQuality = 9
	}

	// Validate concurrency value from environment
	if defaultConcurrency < 1 || defaultConcurrency > 10 {
		ui.Warning("Invalid GOFI_CONCURRENCY value '%d'. Must be between 1 and 10. Using default: 5", defaultConcurrency)
		defaultConcurrency = 5
	}

	// Persistent flags that are global across all commands
	rootCmd.PersistentFlags().StringVarP(&downloadPath, "output", "o", defaultOutput, "Directory to save downloaded files (env: GOFI_OUTPUT_DIR)")
	rootCmd.PersistentFlags().IntVarP(&quality, "quality", "q", defaultQuality, "Audio quality - 1=128kbps MP3, 3=320kbps MP3, 9=FLAC (env: GOFI_QUALITY)")
	rootCmd.PersistentFlags().IntVarP(&concurrency, "concurrency", "c", defaultConcurrency, "Max concurrent downloads (1-10) (env: GOFI_CONCURRENCY)")
	rootCmd.PersistentFlags().StringVarP(&logLevel, "log-level", "l", defaultLogLevel, "Log level - debug, info, warn, error (env: GOFI_LOG_LEVEL)")
	rootCmd.PersistentFlags().StringVar(&trackOutputPath, "track-output", defaultTrackOutput, "Default output directory for track downloads (env: GOFI_TRACK_OUTPUT_DIR)")
	rootCmd.PersistentFlags().StringVar(&albumOutputPath, "album-output", defaultAlbumOutput, "Default output directory for album downloads (env: GOFI_ALBUM_OUTPUT_DIR)")
	rootCmd.PersistentFlags().StringVar(&playlistOutputPath, "playlist-output", defaultPlaylistOutput, "Default output directory for playlist downloads (env: GOFI_PLAYLIST_OUTPUT_DIR)")
	rootCmd.PersistentFlags().BoolVar(&symlinkExisting, "symlink-existing", defaultSymlinkExisting, "Symlink matching tracks from output folders instead of re-downloading (env: GOFI_SYMLINK_EXISTING_TRACKS)")
	rootCmd.PersistentFlags().StringSliceVar(&symlinkSearchDirs, "symlink-search-dir", defaultSymlinkSearchDirs, "Additional recursive directory to search for existing tracks; repeat or comma-separate (env: GOFI_SYMLINK_SEARCH_DIRS)")

	// Add subcommands
	rootCmd.AddCommand(authCmd)
	rootCmd.AddCommand(downloadCmd)
}

// envSources records, for each variable an environment file supplied, the
// absolute path of that file. A value the caller exported is not in it.
var envSources = map[string]string{}

// envFileCandidates lists the environment files that are read, in order:
// GOFI_ENV_FILE when set, .env in the current folder, then .env beside the
// resolved program. Paths are absolute and listed once.
func envFileCandidates() []string {
	var candidates []string
	if explicit := os.Getenv("GOFI_ENV_FILE"); explicit != "" {
		candidates = append(candidates, explicit)
	}
	candidates = append(candidates, ".env")
	if executable, err := os.Executable(); err == nil {
		if resolved, resolveErr := filepath.EvalSymlinks(executable); resolveErr == nil {
			candidates = append(candidates, filepath.Join(filepath.Dir(resolved), ".env"))
		}
	}

	seen := make(map[string]struct{}, len(candidates))
	absolutes := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		absolute, err := filepath.Abs(candidate)
		if err != nil {
			continue
		}
		if _, ok := seen[absolute]; ok {
			continue
		}
		seen[absolute] = struct{}{}
		absolutes = append(absolutes, absolute)
	}
	return absolutes
}

// loadEnvFile loads environment variables from the environment files.
func loadEnvFile() {
	for _, path := range envFileCandidates() {
		if err := loadEnvFileAt(path); err != nil && !os.IsNotExist(err) {
			logger.Debug("Unable to load environment file %s: %v", path, err)
		}
	}
}

// resolveEnvTarget decides which environment file a refreshed session is
// saved to: an explicit flag, then GOFI_ENV_FILE, then the file the session
// was loaded from, then the first candidate that exists, then a new file at
// the first candidate.
func resolveEnvTarget(flagValue, envValue, loadedFrom string, candidates []string) string {
	for _, explicit := range []string{flagValue, envValue} {
		if explicit != "" {
			if absolute, err := filepath.Abs(explicit); err == nil {
				return absolute
			}
			return explicit
		}
	}
	if loadedFrom != "" {
		return loadedFrom
	}
	for _, candidate := range candidates {
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate
		}
	}
	if len(candidates) > 0 {
		return candidates[0]
	}
	return ".env"
}

func loadEnvFileAt(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}

	logger.Debug("Loading environment variables from %s", path)

	lines := strings.SplitSeq(string(data), "\n")
	for line := range lines {
		// Skip empty lines and comments
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		// Split key and value
		parts := strings.SplitN(line, "=", 2)
		if len(parts) != 2 {
			// Skip lines that don't have a key=value format
			continue
		}

		key := strings.TrimSpace(parts[0])
		value := strings.TrimSpace(parts[1])

		// Remove quotes if present
		if len(value) > 1 && (value[0] == '"' || value[0] == '\'') && value[0] == value[len(value)-1] {
			value = value[1 : len(value)-1]
		}

		if _, exists := os.LookupEnv(key); exists {
			continue
		}
		if err := os.Setenv(key, value); err != nil {
			return fmt.Errorf("set environment variable %s: %w", key, err)
		}
		envSources[key] = path
		logger.Debug("Set environment variable: %s", key)
	}
	return nil
}

// getEnvOrDefault returns the value of an environment variable or a default value if not set
func getEnvOrDefault(key, defaultValue string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return defaultValue
}

// getEnvIntOrDefault returns the integer value of an environment variable or a default value if not set or invalid
func getEnvIntOrDefault(key string, defaultValue int) int {
	if value := os.Getenv(key); value != "" {
		if intValue, err := strconv.Atoi(value); err == nil {
			return intValue
		}
		ui.Warning("Invalid integer value '%s' for %s", value, key)
	}
	return defaultValue
}

func getEnvBoolOrDefault(key string, defaultValue bool) bool {
	value := strings.TrimSpace(strings.ToLower(os.Getenv(key)))
	if value == "" {
		return defaultValue
	}
	switch value {
	case "1", "true", "yes", "y", "on", "enabled":
		return true
	case "0", "false", "no", "n", "off", "disabled":
		return false
	default:
		ui.Warning("Invalid boolean value '%s' for %s", os.Getenv(key), key)
		return defaultValue
	}
}

func splitPathList(value string) []string {
	fields := strings.FieldsFunc(value, func(r rune) bool {
		return r == ',' || r == '\n' || r == ':'
	})
	paths := make([]string, 0, len(fields))
	for _, field := range fields {
		field = strings.TrimSpace(field)
		if field != "" {
			paths = append(paths, field)
		}
	}
	return paths
}
