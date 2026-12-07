package download

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDownloadTrackWithResultReportsAFreshDownload(t *testing.T) {
	server, _ := countingAudioServer(t, fixtureAudio(t))
	id := mockTrackDownload(t, server.URL)
	path := filepath.Join(t.TempDir(), "track.flac")

	result, err := DownloadTrackWithResult(context.Background(), DownloadTrackOptions{SngID: id, Quality: 9, CoverMode: "none", SavePath: path})

	require.NoError(t, err)
	require.Equal(t, TrackDownloadResult{Path: path, Quality: 9, Existing: false}, result)
}

func TestDownloadTrackWithResultReportsAnExistingTrack(t *testing.T) {
	server, transfers := countingAudioServer(t, fixtureAudio(t))
	id := mockTrackDownload(t, server.URL)
	path := filepath.Join(t.TempDir(), "track.flac")
	require.NoError(t, os.WriteFile(path, []byte("already here"), 0o644))

	result, err := DownloadTrackWithResult(context.Background(), DownloadTrackOptions{SngID: id, Quality: 9, CoverMode: "none", SavePath: path})

	require.NoError(t, err)
	require.Equal(t, TrackDownloadResult{Path: path, Quality: 9, Existing: true}, result)
	require.Zero(t, transfers.Load())
}

func TestDownloadTrackWithResultReportsTheQualityThatResolved(t *testing.T) {
	server, _ := countingAudioServer(t, []byte("not-a-real-mp3-but-tagger-only-needs-bytes"))
	id := mockTrackDownload(t, server.URL, "FLAC")
	dir := t.TempDir()

	result, err := DownloadTrackWithResult(context.Background(), DownloadTrackOptions{SngID: id, Quality: 9, CoverMode: "none", SaveToDir: dir, Filename: "Fixture - Retry Track"})

	require.NoError(t, err)
	require.Equal(t, TrackDownloadResult{Path: filepath.Join(dir, "Fixture - Retry Track.mp3"), Quality: 3, Existing: false}, result,
		"a caller that asked for FLAC must be able to see that it got MP3")
}

func TestDownloadTrackStillReturnsOnlyThePath(t *testing.T) {
	server, _ := countingAudioServer(t, fixtureAudio(t))
	id := mockTrackDownload(t, server.URL)
	path := filepath.Join(t.TempDir(), "track.flac")

	got, err := DownloadTrack(context.Background(), DownloadTrackOptions{SngID: id, Quality: 9, CoverMode: "none", SavePath: path})

	require.NoError(t, err)
	require.Equal(t, path, got)
}
