package cmd

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/d-fi/GoFi/internal/safefile"
	"github.com/d-fi/GoFi/utils"
)

type existingTrackMatch struct {
	SourcePath string
	LinkPath   string
}

func linkExistingTrackIfConfigured(destinationDir string, customFilename string, quality int) (*existingTrackMatch, bool, error) {
	return linkExistingTrack(newExistingIndex(), destinationDir, customFilename, quality)
}

// linkExistingTrack is linkExistingTrackIfConfigured with a shared index.
func linkExistingTrack(index *existingIndex, destinationDir string, customFilename string, quality int) (*existingTrackMatch, bool, error) {
	ext := "mp3"
	if quality == 9 {
		ext = "flac"
	}

	linkPath := filepath.Join(destinationDir, fmt.Sprintf("%s.%s", utils.SanitizeFileName(customFilename), ext))
	// Only a complete file counts as "already there". An empty file is treated
	// as missing; a link that leads nowhere fails the track and stays untouched.
	state, err := safefile.Inspect(linkPath)
	if err != nil {
		return nil, false, fmt.Errorf("failed to inspect destination %q: %w", linkPath, err)
	}
	switch state {
	case safefile.Complete:
		return &existingTrackMatch{SourcePath: linkPath, LinkPath: linkPath}, false, nil
	case safefile.Broken:
		return nil, false, &safefile.BrokenError{Path: linkPath}
	}

	if !symlinkExisting {
		return nil, false, nil
	}

	sourcePath, err := index.find(linkPath, filepath.Base(linkPath), defaultOutputSearchRoots(destinationDir))
	if err != nil {
		return nil, false, err
	}
	if sourcePath == "" {
		return nil, false, nil
	}

	if err := os.MkdirAll(destinationDir, 0755); err != nil {
		return nil, false, fmt.Errorf("failed to create symlink destination directory %q: %w", destinationDir, err)
	}
	if state == safefile.Empty {
		// The empty file holds nothing; make room for the link.
		if err := os.Remove(linkPath); err != nil {
			return nil, false, fmt.Errorf("failed to replace empty file %q: %w", linkPath, err)
		}
	}
	if err := os.Symlink(sourcePath, linkPath); err != nil {
		return nil, false, fmt.Errorf("failed to symlink existing track %q -> %q: %w", linkPath, sourcePath, err)
	}

	return &existingTrackMatch{SourcePath: sourcePath, LinkPath: linkPath}, true, nil
}

// findExistingTrackFile searches roots once for a file named filename. A run
// that looks up many tracks shares one existingIndex instead, so that each
// root is walked only once.
func findExistingTrackFile(destinationPath string, filename string, roots []string) (string, error) {
	return newExistingIndex().find(destinationPath, filename, roots)
}
