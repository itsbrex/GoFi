package download

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/d-fi/GoFi/api"
	"github.com/d-fi/GoFi/decrypt"
	"github.com/d-fi/GoFi/internal/safefile"
	"github.com/d-fi/GoFi/logger"
	"github.com/d-fi/GoFi/metadata"
	"github.com/d-fi/GoFi/utils"
)

// TrackDownloadResult describes what a download call did.
type TrackDownloadResult struct {
	// Path is where the track is.
	Path string
	// Quality is the quality that resolved. It is lower than the requested
	// one when the provider had no file, or no license, for that format.
	Quality int
	// Existing is true when a complete file was already there and nothing
	// was downloaded.
	Existing bool
}

// DownloadTrack downloads a track, adds metadata, and saves it to the specified directory.
func DownloadTrack(ctx context.Context, options DownloadTrackOptions) (string, error) {
	result, err := DownloadTrackWithResult(ctx, options)
	return result.Path, err
}

// DownloadTrackWithResult is DownloadTrack with a fuller answer: the caller
// learns whether the track was downloaded or already there, and at which quality.
//
// It stops when ctx ends. It installs no signal handler of its own: the
// program that calls it owns the signals.
func DownloadTrackWithResult(ctx context.Context, options DownloadTrackOptions) (TrackDownloadResult, error) {
	path, quality, existing, err := downloadTrack(ctx, options)
	if err != nil {
		return TrackDownloadResult{}, err
	}
	return TrackDownloadResult{Path: path, Quality: quality, Existing: existing}, nil
}

func downloadTrack(ctx context.Context, options DownloadTrackOptions) (savedPath string, quality int, existing bool, err error) {
	logger.Debug("Starting download for track ID: %s with quality: %d", options.SngID, options.Quality)
	track, err := api.GetTrackInfo(options.SngID)
	if err != nil {
		logger.Debug("Failed to fetch track info: %v", err)
		return "", 0, false, fmt.Errorf("failed to fetch track info: %w", err)
	}

	// Deezer may only have lower qualities for a track; the extension must follow
	// the quality that actually resolved, not the one requested.
	trackData, quality, err := GetTrackDownloadUrlWithFallback(ctx, track, options.Quality)
	if err != nil || trackData == nil {
		logger.Debug("Failed to retrieve downloadable URL: %v", err)
		return "", 0, false, fmt.Errorf("failed to retrieve downloadable URL: %w", err)
	}
	logger.Debug("Download URL retrieved: %s", trackData.TrackUrl)

	ext := "mp3"
	if quality == 9 {
		ext = "flac"
	}

	if options.SavePath != "" {
		// Use the exact path provided by the caller.
		savedPath = options.SavePath
	} else if options.Filename != "" {
		// Use the provided filename within the save directory.
		savedPath = filepath.Join(options.SaveToDir, fmt.Sprintf("%s.%s", options.Filename, ext))
	} else {
		// Fall back to the default naming scheme
		safeTitle := utils.SanitizeFileName(track.SNG_TITLE)
		savedPath = filepath.Join(options.SaveToDir, fmt.Sprintf("%s-%s.%s", safeTitle, track.SNG_ID, ext))
	}
	logger.Debug("Saving track as: %s", savedPath)

	// Create the destination directory (supports nested SavePath and disc layouts).
	if err := os.MkdirAll(filepath.Dir(savedPath), 0755); err != nil {
		logger.Debug("Failed to create directory: %v", err)
		return "", 0, false, fmt.Errorf("failed to create directory: %w", err)
	}

	// A destination counts as "already there" only when it holds a complete
	// file. Timestamps and names are never touched for an existing file.
	if exists, err := completeTrackExists(savedPath); err != nil {
		return "", 0, false, err
	} else if exists {
		logger.Debug("File already exists (skipping download): %s", savedPath)
		return savedPath, quality, true, nil
	}

	// Also check the default ID-based name when a custom filename is used,
	// to avoid duplicates.
	if options.Filename != "" {
		safeTitle := utils.SanitizeFileName(track.SNG_TITLE)
		defaultPath := filepath.Join(options.SaveToDir, fmt.Sprintf("%s-%s.%s", safeTitle, track.SNG_ID, ext))
		if exists, err := completeTrackExists(defaultPath); err != nil {
			return "", 0, false, err
		} else if exists {
			logger.Debug("File already exists with default name (skipping download): %s", defaultPath)
			return defaultPath, quality, true, nil
		}
	}

	// Write beside the destination and rename only when the track is complete,
	// so a kill or power loss can never leave a partial file at the final name.
	sweepStaleOnce(filepath.Dir(savedPath))
	pending, err := safefile.Create(savedPath)
	if err != nil {
		logger.Debug("Failed to create file: %v", err)
		return "", 0, false, fmt.Errorf("failed to create file: %w", err)
	}
	defer pending.Discard()

	if err := downloadAudio(ctx, trackData, pending.File(), options.OnProgress); err != nil {
		return "", 0, false, err
	}

	logger.Debug("Track downloaded successfully")

	// Decrypt the downloaded track if necessary
	trackBody, err := os.ReadFile(pending.Name())
	if err != nil {
		logger.Debug("Failed to read downloaded file for decryption: %v", err)
		return "", 0, false, fmt.Errorf("failed to read downloaded file for decryption: %w", err)
	}

	if trackData.IsEncrypted {
		logger.Debug("Track is encrypted, starting decryption process")
		trackBody = decrypt.DecryptDownload(trackBody, track.SNG_ID)
		logger.Debug("Track decrypted successfully")
	}

	// Add metadata to the downloaded track
	trackWithMetadata, err := metadata.AddTrackTags(trackBody, track, metadata.TagOptions{
		CoverSize: options.CoverSize,
		CoverMode: metadata.CoverMode(options.CoverMode),
	})
	if err != nil {
		logger.Debug("Failed to add metadata: %v", err)
		return "", 0, false, fmt.Errorf("failed to add metadata: %w", err)
	}
	logger.Debug("Metadata added successfully")

	if err := pending.Replace(trackWithMetadata); err != nil {
		logger.Debug("Failed to save track with metadata: %v", err)
		return "", 0, false, notSaved(err)
	}
	if metadata.ShouldSaveCoverFile(metadata.CoverMode(options.CoverMode)) {
		if _, err := metadata.SaveAlbumCoverFile(filepath.Dir(savedPath), options.CoverName, track.ALB_PICTURE, options.CoverSize); err != nil {
			logger.Debug("Failed to save album cover file: %v", err)
			return "", 0, false, fmt.Errorf("failed to save album cover file: %w", err)
		}
	}
	// The cover is saved first: a track is only reported when everything is in place.
	if err := pending.Commit(); err != nil {
		logger.Debug("Failed to save track with metadata: %v", err)
		return "", 0, false, notSaved(err)
	}
	logger.Debug("Track saved with metadata to: %s", savedPath)

	return savedPath, quality, false, nil
}

// notSaved is the failure to write the finished track or to put it in place.
// The cause stays in it: a full disk must still be seen as a full disk.
func notSaved(err error) error {
	return fmt.Errorf("failed to save track with metadata: %w", err)
}

// completeTrackExists reports whether path already holds a complete file. A
// zero-byte file is not a track and may be replaced. A link that leads
// nowhere is an error: it is left untouched and the track fails.
func completeTrackExists(path string) (bool, error) {
	state, err := safefile.Inspect(path)
	if err != nil {
		return false, fmt.Errorf("failed to inspect destination: %w", err)
	}
	switch state {
	case safefile.Complete:
		return true, nil
	case safefile.Broken:
		return false, &safefile.BrokenError{Path: path}
	}
	return false, nil
}

var sweptFolders sync.Map

// sweepStaleOnce removes day-old temporary files a killed run left in dir.
// One look per folder per process is enough.
func sweepStaleOnce(dir string) {
	if _, seen := sweptFolders.LoadOrStore(dir, struct{}{}); seen {
		return
	}
	if removed, err := safefile.SweepStale(dir, 24*time.Hour); err != nil {
		logger.Debug("Could not sweep stale temporary files in %s: %v", dir, err)
	} else if removed > 0 {
		logger.Debug("Removed %d stale temporary file(s) from %s", removed, dir)
	}
}
