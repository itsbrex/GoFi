package download

import (
	"context"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/d-fi/GoFi/request"
	"github.com/stretchr/testify/require"
)

// What a caller does with a failed track depends on its cause: a full disk and
// a provider's pause end the whole run, a lost connection is tried again. Each
// test here makes one step fail and looks for that cause in the error.

// answer builds what a provider says to one call of a fixture.
func answer(r *http.Request, status int, body string, header ...string) *http.Response {
	head := http.Header{"Content-Type": {"application/json"}}
	for i := 0; i+1 < len(header); i += 2 {
		head.Set(header[i], header[i+1])
	}
	return &http.Response{
		StatusCode: status, Status: http.StatusText(status), Header: head,
		Body: io.NopCloser(strings.NewReader(body)), Request: r,
	}
}

func requireNotRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("the administrator may write to a folder that is closed to writing")
	}
}

func TestARateLimitWhileTaggingIsStillARateLimit(t *testing.T) {
	server, _ := countingAudioServer(t, fixtureAudio(t))
	id := mockProvider(t, server.URL, func(r *http.Request) (*http.Response, error) {
		if strings.HasPrefix(r.URL.Path, "/album/") {
			return answer(r, http.StatusTooManyRequests, `{}`, "Retry-After", "3600"), nil
		}
		return nil, nil
	})
	path := filepath.Join(t.TempDir(), "track.flac")

	_, err := DownloadTrack(context.Background(), DownloadTrackOptions{SngID: id, Quality: 9, CoverMode: "none", SavePath: path})

	var limited *request.RateLimitError
	require.ErrorAs(t, err, &limited, "the provider's pause must reach the caller: %v", err)
	require.WithinDuration(t, time.Now().Add(time.Hour), limited.RetryAfter, time.Minute)
	_, err = os.Lstat(path)
	require.ErrorIs(t, err, fs.ErrNotExist)
}

func TestAFolderThatCannotBeMadeKeepsItsCause(t *testing.T) {
	server, transfers := countingAudioServer(t, fixtureAudio(t))
	id := mockTrackDownload(t, server.URL)
	notAFolder := filepath.Join(t.TempDir(), "a-file")
	require.NoError(t, os.WriteFile(notAFolder, []byte("x"), 0o644))

	_, err := DownloadTrack(context.Background(), DownloadTrackOptions{SngID: id, Quality: 9, CoverMode: "none", SavePath: filepath.Join(notAFolder, "album", "track.flac")})

	require.ErrorIs(t, err, syscall.ENOTDIR)
	require.Zero(t, transfers.Load())
}

func TestATemporaryFileThatCannotBeMadeKeepsItsCause(t *testing.T) {
	requireNotRoot(t)
	server, transfers := countingAudioServer(t, fixtureAudio(t))
	id := mockTrackDownload(t, server.URL)
	dir := t.TempDir()
	require.NoError(t, os.Chmod(dir, 0o555))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })

	_, err := DownloadTrack(context.Background(), DownloadTrackOptions{SngID: id, Quality: 9, CoverMode: "none", SavePath: filepath.Join(dir, "track.flac")})

	require.ErrorIs(t, err, fs.ErrPermission)
	require.Zero(t, transfers.Load())
}

func TestAnAudioFileThatVanishedKeepsItsCause(t *testing.T) {
	server, _ := countingAudioServer(t, fixtureAudio(t))
	id := mockTrackDownload(t, server.URL)
	dir := t.TempDir()

	_, err := DownloadTrack(context.Background(), DownloadTrackOptions{
		SngID: id, Quality: 9, CoverMode: "none", SavePath: filepath.Join(dir, "track.flac"),
		// Something else clears the folder while the track is on its way.
		OnProgress: func(float64, int64, int64) {
			for _, part := range hiddenPartFiles(t, dir) {
				_ = os.Remove(part)
			}
		},
	})

	require.ErrorIs(t, err, fs.ErrNotExist)
}

func TestACoverFileThatCannotBeFetchedKeepsItsCause(t *testing.T) {
	server, _ := countingAudioServer(t, fixtureAudio(t))
	id := mockProvider(t, server.URL, func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/images/cover/") {
			return nil, &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}
		}
		return nil, nil
	})
	path := filepath.Join(t.TempDir(), "track.flac")

	_, err := DownloadTrack(context.Background(), DownloadTrackOptions{SngID: id, Quality: 9, CoverMode: "file", CoverSize: 500, SavePath: path})

	require.ErrorIs(t, err, syscall.ECONNRESET)
	_, err = os.Lstat(path)
	require.ErrorIs(t, err, fs.ErrNotExist, "a track is in place only together with its cover")
}

func TestATrackThatCannotBePutInPlaceKeepsItsCause(t *testing.T) {
	requireNotRoot(t)
	server, _ := countingAudioServer(t, fixtureAudio(t))
	id := mockTrackDownload(t, server.URL)
	dir := t.TempDir()
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })

	_, err := DownloadTrack(context.Background(), DownloadTrackOptions{
		SngID: id, Quality: 9, CoverMode: "none", SavePath: filepath.Join(dir, "track.flac"),
		// The folder closes to writing after the temporary file was made.
		OnProgress: func(float64, int64, int64) { _ = os.Chmod(dir, 0o555) },
	})

	require.ErrorIs(t, err, fs.ErrPermission)
}

func TestAMediaLinkThatCannotBeReachedKeepsItsCause(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	gone := server.URL
	server.Close()
	id := mockTrackDownload(t, gone)

	_, err := DownloadTrack(context.Background(), DownloadTrackOptions{SngID: id, Quality: 9, CoverMode: "none", SavePath: filepath.Join(t.TempDir(), "track.flac")})

	require.ErrorIs(t, err, syscall.ECONNREFUSED)
}

func TestAMediaLinkToAnEmptyFileSaysSo(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "0")
	}))
	t.Cleanup(server.Close)
	id := mockTrackDownload(t, server.URL)

	_, err := DownloadTrack(context.Background(), DownloadTrackOptions{SngID: id, Quality: 9, CoverMode: "none", SavePath: filepath.Join(t.TempDir(), "track.flac")})

	require.ErrorContains(t, err, "the media file is empty")
	require.NotContains(t, err.Error(), "nil")
}

// The size check is the first call a track makes to the audio host. A pause
// that the host asks for arrives there, before any transfer.
func TestAMediaLinkThatTheServerRefusesSaysWhy(t *testing.T) {
	refusing := func(t *testing.T, status int) string {
		t.Helper()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodHead {
				t.Errorf("after a refused size check no transfer may start, got %s", r.Method)
			}
			w.Header().Set("Retry-After", "600")
			w.WriteHeader(status)
		}))
		t.Cleanup(server.Close)
		return mockTrackDownload(t, server.URL)
	}
	download := func(t *testing.T, id string) error {
		t.Helper()
		_, err := DownloadTrack(context.Background(), DownloadTrackOptions{SngID: id, Quality: 9, CoverMode: "none", SavePath: filepath.Join(t.TempDir(), "track.flac")})
		return err
	}

	t.Run("a pause", func(t *testing.T) {
		err := download(t, refusing(t, http.StatusTooManyRequests))

		var limited *request.RateLimitError
		require.ErrorAs(t, err, &limited)
		require.WithinDuration(t, time.Now().Add(10*time.Minute), limited.RetryAfter, 10*time.Second)
	})

	t.Run("a broken server", func(t *testing.T) {
		err := download(t, refusing(t, http.StatusServiceUnavailable))

		var status *request.StatusError
		require.ErrorAs(t, err, &status)
		require.Equal(t, http.StatusServiceUnavailable, status.Status)
	})
}
