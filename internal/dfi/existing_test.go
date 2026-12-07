package dfi

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/d-fi/GoFi/internal/safefile"
	"github.com/d-fi/GoFi/types"
)

func fixtureTrack() types.TrackType {
	return types.TrackType{SongType: types.SongType{SNG_ID: "1", SNG_TITLE: "Song", ART_NAME: "Artist", ALB_TITLE: "Album"}}
}

func TestDownloadTrackFailsOnADanglingLinkAndLeavesItAlone(t *testing.T) {
	dir := t.TempDir()
	savePath := filepath.Join(dir, "Song.flac")
	target := filepath.Join(dir, "library", "gone.flac")
	if err := os.Symlink(target, savePath); err != nil {
		t.Fatal(err)
	}
	skipped := false

	_, err := DownloadTrack(context.Background(), DownloadTrackOptions{
		Track:   fixtureTrack(),
		Quality: "flac",
		Path:    filepath.Join(dir, "{SNG_TITLE}"),
		Hooks:   DownloadTrackHooks{Skip: func(types.TrackType, string, string) { skipped = true }},
	})

	var broken *safefile.BrokenError
	if !errors.As(err, &broken) || broken.Path != savePath {
		t.Fatalf("DownloadTrack() error = %v, want a broken-file error for %s", err, savePath)
	}
	if skipped {
		t.Fatal("a broken link must not be reported as an existing track")
	}
	if got, err := os.Readlink(savePath); err != nil || got != target {
		t.Fatalf("link = %q, %v; want it untouched (%q)", got, err, target)
	}
}

func TestDownloadTrackSkipsACompleteExistingFile(t *testing.T) {
	dir := t.TempDir()
	savePath := filepath.Join(dir, "Song.flac")
	if err := os.WriteFile(savePath, []byte("audio"), 0o644); err != nil {
		t.Fatal(err)
	}
	reason := ""

	got, err := DownloadTrack(context.Background(), DownloadTrackOptions{
		Track:   fixtureTrack(),
		Quality: "flac",
		Path:    filepath.Join(dir, "{SNG_TITLE}"),
		Hooks:   DownloadTrackHooks{Skip: func(_ types.TrackType, _ string, why string) { reason = why }},
	})

	if err != nil || got != savePath || reason != "exists" {
		t.Fatalf("DownloadTrack() = %q, %v, skip reason %q; want %q, nil, exists", got, err, reason, savePath)
	}
}

func TestExistingTrackTreatsAZeroByteFileAsMissing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "Song.flac")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	exists, err := existingTrack(path)

	if err != nil || exists {
		t.Fatalf("existingTrack() = %t, %v; an empty file is not a track", exists, err)
	}
}

func TestSaveTrackFileReplacesAnEmptyFileAndLeavesNoTemporaryFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "Song.flac")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	if err := saveTrackFile(path, []byte("tagged audio")); err != nil {
		t.Fatal(err)
	}

	if got, err := os.ReadFile(path); err != nil || string(got) != "tagged audio" {
		t.Fatalf("file = %q, %v", got, err)
	}
	leftovers, err := filepath.Glob(filepath.Join(filepath.Dir(path), ".*.part"))
	if err != nil || len(leftovers) != 0 {
		t.Fatalf("temporary files left behind: %v, %v", leftovers, err)
	}
}

func TestSaveTrackFileCreatesTheFolder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "Artist", "Album", "Song.flac")

	if err := saveTrackFile(path, []byte("tagged audio")); err != nil {
		t.Fatal(err)
	}

	if got, err := os.ReadFile(path); err != nil || string(got) != "tagged audio" {
		t.Fatalf("file = %q, %v", got, err)
	}
}
