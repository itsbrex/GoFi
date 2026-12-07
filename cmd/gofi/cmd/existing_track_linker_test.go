package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/d-fi/GoFi/internal/safefile"
)

func TestFindExistingTrackFileSkipsBrokenSymlinkAndSearchesRecursively(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	localRoot := filepath.Join(tempDir, "local")
	cloudRoot := filepath.Join(tempDir, "cloud")
	filename := "Artist - Track.flac"
	brokenPath := filepath.Join(localRoot, "Playlist", filename)
	validPath := filepath.Join(cloudRoot, "Tracks", "Artist", filename)
	destination := filepath.Join(localRoot, "Tracks", "Artist", filename)

	if err := os.MkdirAll(filepath.Dir(brokenPath), 0755); err != nil {
		t.Fatalf("create broken-link directory: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(validPath), 0755); err != nil {
		t.Fatalf("create valid-file directory: %v", err)
	}
	if err := os.Symlink(filepath.Join(tempDir, "missing.flac"), brokenPath); err != nil {
		t.Fatalf("create broken symlink: %v", err)
	}
	if err := os.WriteFile(validPath, []byte("flac fixture"), 0644); err != nil {
		t.Fatalf("write valid candidate: %v", err)
	}

	found, err := findExistingTrackFile(destination, filename, []string{localRoot, cloudRoot})
	if err != nil {
		t.Fatalf("findExistingTrackFile() error = %v", err)
	}
	if found != validPath {
		t.Fatalf("findExistingTrackFile() = %q, want %q", found, validPath)
	}
}

func TestLinkExistingTrackIfConfiguredCreatesSymlinkFromSearchRoots(t *testing.T) {
	withSymlinkGlobals(t, func(tmp string) {
		symlinkExisting = true
		trackOutputPath = filepath.Join(tmp, "tracks")
		destinationDir := filepath.Join(tmp, "playlist", "Road Trip")

		sourcePath := filepath.Join(trackOutputPath, "Artist - Song.flac")
		if err := os.MkdirAll(filepath.Dir(sourcePath), 0755); err != nil {
			t.Fatalf("failed to create source dir: %v", err)
		}
		if err := os.WriteFile(sourcePath, []byte("audio"), 0644); err != nil {
			t.Fatalf("failed to write source file: %v", err)
		}

		match, linked, err := linkExistingTrackIfConfigured(destinationDir, "Artist - Song", 9)
		if err != nil {
			t.Fatalf("linkExistingTrackIfConfigured() returned error: %v", err)
		}
		if match == nil || !linked {
			t.Fatalf("expected symlinked existing match, got match=%v linked=%v", match, linked)
		}

		linkInfo, err := os.Lstat(match.LinkPath)
		if err != nil {
			t.Fatalf("expected symlink at %s: %v", match.LinkPath, err)
		}
		if linkInfo.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("expected %s to be a symlink", match.LinkPath)
		}
		target, err := os.Readlink(match.LinkPath)
		if err != nil {
			t.Fatalf("failed to read symlink: %v", err)
		}
		if target != sourcePath {
			t.Fatalf("symlink target = %q, want %q", target, sourcePath)
		}
	})
}

func TestLinkExistingTrackIfConfiguredDoesNothingWhenDisabled(t *testing.T) {
	withSymlinkGlobals(t, func(tmp string) {
		symlinkExisting = false
		trackOutputPath = filepath.Join(tmp, "tracks")
		destinationDir := filepath.Join(tmp, "playlist")

		sourcePath := filepath.Join(trackOutputPath, "Artist - Song.flac")
		if err := os.MkdirAll(filepath.Dir(sourcePath), 0755); err != nil {
			t.Fatalf("failed to create source dir: %v", err)
		}
		if err := os.WriteFile(sourcePath, []byte("audio"), 0644); err != nil {
			t.Fatalf("failed to write source file: %v", err)
		}

		match, linked, err := linkExistingTrackIfConfigured(destinationDir, "Artist - Song", 9)
		if err != nil {
			t.Fatalf("linkExistingTrackIfConfigured() returned error: %v", err)
		}
		if match != nil || linked {
			t.Fatalf("expected no match when disabled, got match=%v linked=%v", match, linked)
		}
	})
}

func TestLinkExistingTrackIfConfiguredReportsExistingDestination(t *testing.T) {
	withSymlinkGlobals(t, func(tmp string) {
		symlinkExisting = true
		destinationDir := filepath.Join(tmp, "tracks")
		existingPath := filepath.Join(destinationDir, "Artist - Song.flac")
		if err := os.MkdirAll(destinationDir, 0755); err != nil {
			t.Fatalf("failed to create destination dir: %v", err)
		}
		if err := os.WriteFile(existingPath, []byte("audio"), 0644); err != nil {
			t.Fatalf("failed to write destination file: %v", err)
		}

		match, linked, err := linkExistingTrackIfConfigured(destinationDir, "Artist - Song", 9)
		if err != nil {
			t.Fatalf("linkExistingTrackIfConfigured() returned error: %v", err)
		}
		if match == nil || linked {
			t.Fatalf("expected existing destination without new symlink, got match=%v linked=%v", match, linked)
		}
		if match.SourcePath != existingPath || match.LinkPath != existingPath {
			t.Fatalf("match = %+v, want existing path %q", match, existingPath)
		}
	})
}

func TestLinkExistingTrackIfConfiguredFailsOnADanglingDestinationLink(t *testing.T) {
	withSymlinkGlobals(t, func(tmp string) {
		destinationDir := filepath.Join(tmp, "tracks")
		linkPath := filepath.Join(destinationDir, "Artist - Song.flac")
		target := filepath.Join(tmp, "library", "gone.flac")
		if err := os.MkdirAll(destinationDir, 0755); err != nil {
			t.Fatalf("failed to create destination dir: %v", err)
		}
		if err := os.Symlink(target, linkPath); err != nil {
			t.Fatalf("failed to create dangling link: %v", err)
		}

		match, linked, err := linkExistingTrackIfConfigured(destinationDir, "Artist - Song", 9)

		var broken *safefile.BrokenError
		if !errors.As(err, &broken) || broken.Path != linkPath {
			t.Fatalf("error = %v, want a broken-file error for %s", err, linkPath)
		}
		if match != nil || linked {
			t.Fatalf("a dangling link must not count as an existing track, got match=%v linked=%v", match, linked)
		}
		if got, err := os.Readlink(linkPath); err != nil || got != target {
			t.Fatalf("link = %q, %v; want it untouched (%q)", got, err, target)
		}
	})
}

func TestLinkExistingTrackIfConfiguredTreatsAnEmptyDestinationAsMissing(t *testing.T) {
	withSymlinkGlobals(t, func(tmp string) {
		destinationDir := filepath.Join(tmp, "tracks")
		if err := os.MkdirAll(destinationDir, 0755); err != nil {
			t.Fatalf("failed to create destination dir: %v", err)
		}
		if err := os.WriteFile(filepath.Join(destinationDir, "Artist - Song.flac"), nil, 0644); err != nil {
			t.Fatalf("failed to write empty file: %v", err)
		}

		match, linked, err := linkExistingTrackIfConfigured(destinationDir, "Artist - Song", 9)

		if err != nil || match != nil || linked {
			t.Fatalf("an empty file must be downloaded again, got match=%v linked=%v err=%v", match, linked, err)
		}
	})
}

func TestLinkExistingTrackIfConfiguredReplacesAnEmptyDestinationWithALink(t *testing.T) {
	withSymlinkGlobals(t, func(tmp string) {
		symlinkExisting = true
		trackOutputPath = filepath.Join(tmp, "tracks")
		destinationDir := filepath.Join(tmp, "playlist")
		sourcePath := filepath.Join(trackOutputPath, "Artist - Song.flac")
		linkPath := filepath.Join(destinationDir, "Artist - Song.flac")
		for _, dir := range []string{trackOutputPath, destinationDir} {
			if err := os.MkdirAll(dir, 0755); err != nil {
				t.Fatalf("failed to create dir: %v", err)
			}
		}
		if err := os.WriteFile(sourcePath, []byte("audio"), 0644); err != nil {
			t.Fatalf("failed to write source file: %v", err)
		}
		if err := os.WriteFile(linkPath, nil, 0644); err != nil {
			t.Fatalf("failed to write empty file: %v", err)
		}

		match, linked, err := linkExistingTrackIfConfigured(destinationDir, "Artist - Song", 9)

		if err != nil || match == nil || !linked {
			t.Fatalf("expected a new link, got match=%v linked=%v err=%v", match, linked, err)
		}
		if got, err := os.Readlink(linkPath); err != nil || got != sourcePath {
			t.Fatalf("link = %q, %v; want %q", got, err, sourcePath)
		}
	})
}

func TestFindExistingTrackFileSkipsEmptyCandidates(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	emptyRoot := filepath.Join(tempDir, "a-empty")
	validRoot := filepath.Join(tempDir, "b-valid")
	filename := "Artist - Track.flac"
	for _, dir := range []string{emptyRoot, validRoot} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatalf("create root: %v", err)
		}
	}
	if err := os.WriteFile(filepath.Join(emptyRoot, filename), nil, 0644); err != nil {
		t.Fatalf("write empty candidate: %v", err)
	}
	validPath := filepath.Join(validRoot, filename)
	if err := os.WriteFile(validPath, []byte("flac fixture"), 0644); err != nil {
		t.Fatalf("write valid candidate: %v", err)
	}

	found, err := findExistingTrackFile(filepath.Join(tempDir, "dest", filename), filename, []string{emptyRoot, validRoot})

	if err != nil || found != validPath {
		t.Fatalf("findExistingTrackFile() = %q, %v; want %q", found, err, validPath)
	}
}

func withSymlinkGlobals(t *testing.T, fn func(tmp string)) {
	t.Helper()
	oldSymlinkExisting := symlinkExisting
	oldTrack := trackOutputPath
	oldAlbum := albumOutputPath
	oldPlaylist := playlistOutputPath
	oldDownload := downloadPath
	oldSearchDirs := symlinkSearchDirs
	t.Cleanup(func() {
		symlinkExisting = oldSymlinkExisting
		trackOutputPath = oldTrack
		albumOutputPath = oldAlbum
		playlistOutputPath = oldPlaylist
		downloadPath = oldDownload
		symlinkSearchDirs = oldSearchDirs
	})

	symlinkExisting = false
	trackOutputPath = ""
	albumOutputPath = ""
	playlistOutputPath = ""
	downloadPath = ""
	symlinkSearchDirs = nil
	fn(t.TempDir())
}
