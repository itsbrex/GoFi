package download

import (
	"bytes"
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/d-fi/GoFi/internal/safefile"
	"github.com/stretchr/testify/require"
)

func hiddenPartFiles(t *testing.T, dir string) []string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(dir, ".*.part"))
	require.NoError(t, err)
	return matches
}

// heldAudioServer sends the first half of audio, signals started, and sends
// the rest only after release is called. A failing test releases it too, so
// the server can always shut down.
func heldAudioServer(t *testing.T, audio []byte) (server *httptest.Server, started chan struct{}, release func()) {
	t.Helper()
	started = make(chan struct{})
	held := make(chan struct{})
	var startOnce, releaseOnce sync.Once
	release = func() { releaseOnce.Do(func() { close(held) }) }
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(audio)))
		if r.Method == http.MethodHead {
			return
		}
		_, _ = w.Write(audio[:len(audio)/2])
		w.(http.Flusher).Flush()
		startOnce.Do(func() { close(started) })
		select {
		case <-held:
			_, _ = w.Write(audio[len(audio)/2:])
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(server.Close)
	t.Cleanup(release) // runs before server.Close
	return server, started, release
}

func countingAudioServer(t *testing.T, audio []byte) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var transfers atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(audio)))
		if r.Method == http.MethodHead {
			return
		}
		transfers.Add(1)
		_, _ = w.Write(audio)
	}))
	t.Cleanup(server.Close)
	return server, &transfers
}

func fixtureAudio(t *testing.T) []byte {
	t.Helper()
	audio, err := base64.StdEncoding.DecodeString(silenceFLAC)
	require.NoError(t, err)
	return audio
}

func TestDownloadTrackKeepsTheFinalNameEmptyWhileTransferring(t *testing.T) {
	server, started, release := heldAudioServer(t, fixtureAudio(t))
	id := mockTrackDownload(t, server.URL)
	dir := t.TempDir()
	path := filepath.Join(dir, "track.flac")

	done := make(chan error, 1)
	go func() {
		_, err := DownloadTrack(context.Background(), DownloadTrackOptions{SngID: id, Quality: 9, CoverMode: "none", SavePath: path})
		done <- err
	}()
	<-started

	_, err := os.Lstat(path)
	require.ErrorIs(t, err, os.ErrNotExist, "a partial file must never sit at the final name")
	require.Len(t, hiddenPartFiles(t, dir), 1, "the transfer must go to one hidden temporary file")

	release()
	require.NoError(t, <-done)
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.True(t, bytes.HasPrefix(data, []byte("fLaC")))
	require.Contains(t, string(data), "TITLE=Retry Track")
	require.Empty(t, hiddenPartFiles(t, dir))
}

func TestDownloadTrackCancelLeavesNoFileOfAnyKind(t *testing.T) {
	server, started, _ := heldAudioServer(t, fixtureAudio(t))
	id := mockTrackDownload(t, server.URL)
	dir := t.TempDir()
	path := filepath.Join(dir, "track.flac")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		_, err := DownloadTrack(ctx, DownloadTrackOptions{SngID: id, Quality: 9, CoverMode: "none", SavePath: path})
		done <- err
	}()
	<-started
	cancel()

	require.ErrorIs(t, <-done, context.Canceled)
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Empty(t, entries)
}

// TestHelperProcessDownload is not a test of its own.
// TestDownloadTrackSurvivesAHardKill re-runs this test binary with it, so that
// a real process can be killed in the middle of a transfer.
func TestHelperProcessDownload(t *testing.T) {
	audioURL, path := os.Getenv("GOFI_HELPER_AUDIO_URL"), os.Getenv("GOFI_HELPER_SAVE_PATH")
	if audioURL == "" || path == "" {
		t.Skip("helper process only")
	}
	id := mockTrackDownload(t, audioURL)
	_, _ = DownloadTrack(context.Background(), DownloadTrackOptions{SngID: id, Quality: 9, CoverMode: "none", SavePath: path})
}

func TestDownloadTrackSurvivesAHardKill(t *testing.T) {
	server, started, release := heldAudioServer(t, fixtureAudio(t))
	dir := t.TempDir()
	path := filepath.Join(dir, "track.flac")

	helper := exec.Command(os.Args[0], "-test.run=^TestHelperProcessDownload$")
	helper.Env = append(os.Environ(), "GOFI_HELPER_AUDIO_URL="+server.URL, "GOFI_HELPER_SAVE_PATH="+path)
	require.NoError(t, helper.Start())
	<-started
	require.NoError(t, helper.Process.Kill()) // SIGKILL: no cleanup code can run
	_ = helper.Wait()

	_, err := os.Lstat(path)
	require.ErrorIs(t, err, os.ErrNotExist, "a killed download must not leave a file at the final name")
	leftovers := hiddenPartFiles(t, dir)
	require.Len(t, leftovers, 1, "only the hidden temporary file may remain after a hard kill")

	// A day later the next download into this folder finishes and removes the leftover.
	old := time.Now().Add(-25 * time.Hour)
	require.NoError(t, os.Chtimes(leftovers[0], old, old))
	release()
	id := mockTrackDownload(t, server.URL)
	got, err := DownloadTrack(context.Background(), DownloadTrackOptions{SngID: id, Quality: 9, CoverMode: "none", SavePath: path})
	require.NoError(t, err)
	require.Equal(t, path, got)
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.True(t, bytes.HasPrefix(data, []byte("fLaC")))
	require.Empty(t, hiddenPartFiles(t, dir), "the stale temporary file must be swept")
}

func TestDownloadTrackKeepsACompleteExistingFile(t *testing.T) {
	server, transfers := countingAudioServer(t, []byte("unused"))
	id := mockTrackDownload(t, server.URL)
	path := filepath.Join(t.TempDir(), "track.flac")
	require.NoError(t, os.WriteFile(path, []byte("already here"), 0o644))

	got, err := DownloadTrack(context.Background(), DownloadTrackOptions{SngID: id, Quality: 9, CoverMode: "none", SavePath: path})
	require.NoError(t, err)
	require.Equal(t, path, got)
	require.Zero(t, transfers.Load())
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, "already here", string(data))
}

func TestDownloadTrackReplacesAZeroByteFile(t *testing.T) {
	server, transfers := countingAudioServer(t, fixtureAudio(t))
	id := mockTrackDownload(t, server.URL)
	path := filepath.Join(t.TempDir(), "track.flac")
	require.NoError(t, os.WriteFile(path, nil, 0o644))

	_, err := DownloadTrack(context.Background(), DownloadTrackOptions{SngID: id, Quality: 9, CoverMode: "none", SavePath: path})
	require.NoError(t, err)
	require.EqualValues(t, 1, transfers.Load(), "an empty file is not a track; it must be downloaded again")
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.True(t, bytes.HasPrefix(data, []byte("fLaC")))
}

func TestDownloadTrackFailsOnADanglingLinkAndLeavesItAlone(t *testing.T) {
	server, transfers := countingAudioServer(t, []byte("unused"))
	id := mockTrackDownload(t, server.URL)
	dir := t.TempDir()
	path := filepath.Join(dir, "track.flac")
	target := filepath.Join(dir, "library", "gone.flac")
	require.NoError(t, os.Symlink(target, path))

	_, err := DownloadTrack(context.Background(), DownloadTrackOptions{SngID: id, Quality: 9, CoverMode: "none", SavePath: path})

	var broken *safefile.BrokenError
	require.ErrorAs(t, err, &broken)
	require.Equal(t, path, broken.Path)
	require.Zero(t, transfers.Load())
	got, err := os.Readlink(path)
	require.NoError(t, err)
	require.Equal(t, target, got, "the broken link must be left untouched")
}

func TestDownloadTrackFailsOnADanglingLinkAtTheDefaultName(t *testing.T) {
	server, transfers := countingAudioServer(t, []byte("unused"))
	id := mockTrackDownload(t, server.URL)
	dir := t.TempDir()
	defaultPath := filepath.Join(dir, "Retry Track-"+id+".flac")
	require.NoError(t, os.Symlink(filepath.Join(dir, "gone.flac"), defaultPath))

	_, err := DownloadTrack(context.Background(), DownloadTrackOptions{SngID: id, Quality: 9, CoverMode: "none", SaveToDir: dir, Filename: "Fixture - Retry Track"})

	var broken *safefile.BrokenError
	require.ErrorAs(t, err, &broken)
	require.Equal(t, defaultPath, broken.Path)
	require.Zero(t, transfers.Load())
}
