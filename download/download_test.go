package download

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/d-fi/GoFi/request"
	"github.com/go-resty/resty/v2"
	"github.com/stretchr/testify/require"
)

// A real 20 ms, mono FLAC fixture, generated once from silence. Tests need no encoder.
const silenceFLAC = "ZkxhQwAAACIDcgNyAAANAAANCsRA8AAAA3K1I7ovRD6wi4SEuiIjSZZohAAALAwAAABMYXZmNjMuMS4xMDEBAAAAFAAAAGVuY29kZXI9TGF2ZjYzLjEuMTAx//h5CAADcQ4AAAAB4A=="

type downloadRoundTripFunc func(*http.Request) (*http.Response, error)

func (f downloadRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

var downloadFixtureID atomic.Int64

// mockTrackDownload serves a fixture track whose audio lives at audioURL.
// Formats listed in unavailable get Deezer's empty-media get_url answer.
func mockTrackDownload(t *testing.T, audioURL string, unavailable ...string) string {
	t.Helper()
	return mockProvider(t, audioURL, nil, unavailable...)
}

// mockProvider is mockTrackDownload with a say of its own: first is asked
// about every provider call, and a call it does not answer gets the fixture.
func mockProvider(t *testing.T, audioURL string, first func(*http.Request) (*http.Response, error), unavailable ...string) string {
	t.Helper()
	t.Setenv("DEEZER_ARL", "")
	id := strconv.FormatInt(900000000+downloadFixtureID.Add(1), 10)
	oldClient := request.Client
	userDataMu.Lock()
	oldUser := userData
	userData = &UserData{LicenseToken: "fixture", CanStreamLossless: true, CanStreamHQ: true}
	userDataMu.Unlock()
	t.Cleanup(func() {
		request.Client = oldClient
		userDataMu.Lock()
		userData = oldUser
		userDataMu.Unlock()
	})
	request.Client = resty.New().SetBaseURL("https://fixture.invalid").SetTransport(downloadRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if strings.HasPrefix(r.URL.String(), audioURL) {
			return http.DefaultTransport.RoundTrip(r)
		}
		if first != nil {
			if resp, err := first(r); resp != nil || err != nil {
				return resp, err
			}
		}
		var value any
		switch {
		case r.URL.Query().Get("method") == "song.getData":
			value = map[string]any{"results": map[string]any{"SNG_ID": id, "SNG_TITLE": "Retry Track", "ALB_ID": id, "ALB_PICTURE": "fixturecover", "ART_NAME": "Fixture", "TRACK_TOKEN": "fixture"}}
		case r.URL.Path == "/v1/get_url":
			media := []any{map[string]any{"sources": []any{map[string]any{"url": audioURL}}}}
			var body struct {
				Media []struct {
					Formats []struct{ Format string } `json:"formats"`
				} `json:"media"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				return nil, err
			}
			if slices.Contains(unavailable, body.Media[0].Formats[0].Format) {
				media = []any{}
			}
			value = map[string]any{"data": []any{map[string]any{"media": media}}}
		case r.URL.Path == "/album/"+id:
			value = map[string]any{"id": json.Number(id), "title": "Fixture Album"}
		default:
			return nil, fmt.Errorf("unexpected fixture request: %s", r.URL.Path)
		}
		body, err := json.Marshal(value)
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(body)), Request: r}, nil
	}))
	return id
}

func TestDownloadTrackRetriesInterruptedAudio(t *testing.T) {
	audio, err := base64.StdEncoding.DecodeString(silenceFLAC)
	require.NoError(t, err)
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(audio)))
		if r.Method == http.MethodHead {
			return
		}
		if attempts.Add(1) == 1 {
			// Disconnect before the promised length. The retry must discard old bytes,
			// including a suffix beyond the size of the eventual complete response.
			w.Header().Set("Content-Length", "200")
			_, _ = io.WriteString(w, strings.Repeat("x", 150))
			return
		}
		_, _ = w.Write(audio)
	}))
	t.Cleanup(server.Close)
	id := mockTrackDownload(t, server.URL)
	path := filepath.Join(t.TempDir(), "track.flac")
	got, err := DownloadTrack(context.Background(), DownloadTrackOptions{SngID: id, Quality: 9, CoverMode: "none", SavePath: path})
	require.NoError(t, err)
	require.Equal(t, path, got)
	require.EqualValues(t, 2, attempts.Load())
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.True(t, bytes.HasPrefix(data, []byte("fLaC")))
	require.Contains(t, string(data), "TITLE=Retry Track")
	require.True(t, bytes.HasSuffix(data, audio[len(audio)-13:]), "retry must replace partial bytes, not append them")
}

func TestDownloadTrackRejectsHTTPError(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Length", "100")
			return
		}
		attempts.Add(1)
		http.Error(w, "Forbidden", http.StatusForbidden)
	}))
	t.Cleanup(server.Close)
	id := mockTrackDownload(t, server.URL)
	path := filepath.Join(t.TempDir(), "track.flac")
	_, err := DownloadTrack(context.Background(), DownloadTrackOptions{SngID: id, Quality: 9, CoverMode: "none", SavePath: path})
	require.ErrorContains(t, err, "403")
	require.EqualValues(t, 1, attempts.Load())
	_, err = os.Lstat(path)
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestDownloadTrackFailureRemovesPartialFile(t *testing.T) {
	for _, cancelTransfer := range []bool{false, true} {
		t.Run(fmt.Sprintf("cancel=%t", cancelTransfer), func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var attempts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Length", "100")
				if r.Method == http.MethodHead {
					return
				}
				attempts.Add(1)
				_, _ = io.WriteString(w, "incomplete")
			}))
			t.Cleanup(server.Close)
			id := mockTrackDownload(t, server.URL)
			path := filepath.Join(t.TempDir(), "track.flac")
			_, err := DownloadTrack(ctx, DownloadTrackOptions{
				SngID: id, Quality: 9, CoverMode: "none", SavePath: path,
				OnProgress: func(_ float64, downloaded, _ int64) {
					if cancelTransfer && downloaded > 0 {
						cancel()
					}
				},
			})
			if cancelTransfer {
				require.ErrorIs(t, err, context.Canceled)
				require.EqualValues(t, 1, attempts.Load())
			} else {
				require.ErrorIs(t, err, io.ErrUnexpectedEOF)
				require.EqualValues(t, 3, attempts.Load())
			}
			_, err = os.Lstat(path)
			require.ErrorIs(t, err, os.ErrNotExist)
		})
	}

}

type resetBody struct{ closed *bool }

func (r resetBody) Read([]byte) (int, error) {
	return 0, &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}
}
func (r resetBody) Close() error { *r.closed = true; return nil }

func TestDownloadAudioRecoversConnectionReset(t *testing.T) {
	oldClient := request.Client
	t.Cleanup(func() { request.Client = oldClient })
	calls := 0
	closed := false
	request.Client = resty.New().SetTransport(downloadRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		var body io.ReadCloser = resetBody{closed: &closed}
		if calls > 1 {
			body = io.NopCloser(strings.NewReader("complete"))
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), ContentLength: 8, Body: body, Request: r}, nil
	}))
	out, err := os.Create(filepath.Join(t.TempDir(), "audio"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = out.Close() })
	require.NoError(t, downloadAudio(context.Background(), &TrackDownloadUrl{TrackUrl: "https://fixture.invalid/audio"}, out, nil))
	require.Equal(t, 2, calls)
	require.True(t, closed, "failed response body must close before retry")
	got, err := os.ReadFile(out.Name())
	require.NoError(t, err)
	require.Equal(t, "complete", string(got))
}

func TestDownloadAudioDoesNotRetryDiskError(t *testing.T) {
	oldClient := request.Client
	t.Cleanup(func() { request.Client = oldClient })
	calls := 0
	request.Client = resty.New().SetTransport(downloadRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 200, Header: make(http.Header), ContentLength: 8, Body: io.NopCloser(strings.NewReader("complete")), Request: r}, nil
	}))
	out, err := os.Create(filepath.Join(t.TempDir(), "audio"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = out.Close() })
	err = downloadAudio(context.Background(), &TrackDownloadUrl{TrackUrl: "https://fixture.invalid/audio"}, out, func(_ float64, _, _ int64) { _ = out.Close() })
	require.ErrorIs(t, err, os.ErrClosed)
	require.Equal(t, 1, calls)
}

func TestDownloadTrackFallsBackToMP3WhenFLACMissing(t *testing.T) {
	audio := []byte("not-a-real-mp3-but-tagger-only-needs-bytes")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(audio)))
		if r.Method != http.MethodHead {
			_, _ = w.Write(audio)
		}
	}))
	t.Cleanup(server.Close)
	id := mockTrackDownload(t, server.URL, "FLAC")
	dir := t.TempDir()
	got, err := DownloadTrack(context.Background(), DownloadTrackOptions{SngID: id, Quality: 9, CoverMode: "none", SaveToDir: dir, Filename: "Fixture - Retry Track"})
	require.NoError(t, err)
	require.Equal(t, filepath.Join(dir, "Fixture - Retry Track.mp3"), got, "a track Deezer only has as MP3 must not be saved with a .flac extension")
	_, err = os.Lstat(got)
	require.NoError(t, err)
}
