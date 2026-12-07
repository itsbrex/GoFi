package download

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/d-fi/GoFi/api"
	"github.com/d-fi/GoFi/decrypt"
	"github.com/d-fi/GoFi/logger"
	"github.com/d-fi/GoFi/metadata"
	"github.com/d-fi/GoFi/utils"
)

// DownloadTrack downloads a track, adds metadata, and saves it to the specified directory.
func DownloadTrack(ctx context.Context, options DownloadTrackOptions) (string, error) {
	logger.Debug("Starting download for track ID: %s with quality: %d", options.SngID, options.Quality)
	track, err := api.GetTrackInfo(options.SngID)
	if err != nil {
		logger.Debug("Failed to fetch track info: %v", err)
		return "", fmt.Errorf("failed to fetch track info: %v", err)
	}

	ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Deezer may only have lower qualities for a track; the extension must follow
	// the quality that actually resolved, not the one requested.
	trackData, quality, err := GetTrackDownloadUrlWithFallback(ctx, track, options.Quality)
	if err != nil || trackData == nil {
		logger.Debug("Failed to retrieve downloadable URL: %v", err)
		return "", fmt.Errorf("failed to retrieve downloadable URL: %v", err)
	}
	logger.Debug("Download URL retrieved: %s", trackData.TrackUrl)

	ext := "mp3"
	if quality == 9 {
		ext = "flac"
	}

	var savedPath string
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
		return "", fmt.Errorf("failed to create directory: %v", err)
	}

	// Check if the file exists with this name or with the ID-based name.
	// Use Lstat to detect files, symlinks, and aliases without following symlinks,
	// and skip the download without renaming or touching timestamps.
	if _, err := os.Lstat(savedPath); err == nil {
		// File exists with the specified name (regular file, symlink, or alias)
		logger.Debug("File already exists (skipping download): %s", savedPath)
		return savedPath, nil
	}

	// Also check if the file exists with the default ID-based naming scheme
	// if we're using a custom filename, to avoid duplicates
	if options.Filename != "" {
		safeTitle := utils.SanitizeFileName(track.SNG_TITLE)
		defaultPath := filepath.Join(options.SaveToDir, fmt.Sprintf("%s-%s.%s", safeTitle, track.SNG_ID, ext))
		if _, err := os.Lstat(defaultPath); err == nil {
			// File exists with default name - skip download
			logger.Debug("File already exists with default name (skipping download): %s", defaultPath)
			return defaultPath, nil
		}
	}

	// Open the destination file
	out, err := os.Create(savedPath)
	if err != nil {
		logger.Debug("Failed to create file: %v", err)
		return "", fmt.Errorf("failed to create file: %v", err)
	}
	complete := false
	defer func() {
		out.Close()
		if !complete {
			logger.Debug("Removing incomplete file: %s", savedPath)
			_ = os.Remove(savedPath)
		}
	}()

	if err := downloadAudio(ctx, trackData, out, options.OnProgress); err != nil {
		return "", err
	}
	if err := out.Close(); err != nil {
		return "", fmt.Errorf("failed to close downloaded file: %w", err)
	}

	logger.Debug("Track downloaded successfully")

	// Decrypt the downloaded track if necessary
	trackBody, err := os.ReadFile(savedPath)
	if err != nil {
		logger.Debug("Failed to read downloaded file for decryption: %v", err)
		return "", fmt.Errorf("failed to read downloaded file for decryption: %v", err)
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
		return "", fmt.Errorf("failed to add metadata: %v", err)
	}
	logger.Debug("Metadata added successfully")

	// Write the track with metadata back to the specified file
	if err := os.WriteFile(savedPath, trackWithMetadata, 0644); err != nil {
		logger.Debug("Failed to save track with metadata: %v", err)
		return "", fmt.Errorf("failed to save track with metadata: %v", err)
	}
	if metadata.ShouldSaveCoverFile(metadata.CoverMode(options.CoverMode)) {
		if _, err := metadata.SaveAlbumCoverFile(filepath.Dir(savedPath), options.CoverName, track.ALB_PICTURE, options.CoverSize); err != nil {
			logger.Debug("Failed to save album cover file: %v", err)
			return "", fmt.Errorf("failed to save album cover file: %v", err)
		}
	}
	logger.Debug("Track saved with metadata to: %s", savedPath)
	complete = true

	return savedPath, nil
}
