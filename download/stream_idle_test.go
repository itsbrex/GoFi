package download

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/d-fi/GoFi/request"
	"github.com/go-resty/resty/v2"
	"github.com/stretchr/testify/require"
)

// transferLimits swaps the transfer time limits for one test.
func transferLimits(t *testing.T, idle, base time.Duration, minBytesPerSecond int64) {
	t.Helper()
	oldIdle, oldBase, oldRate := transferIdleLimit, transferBaseLimit, transferMinBytesPerSecond
	transferIdleLimit, transferBaseLimit, transferMinBytesPerSecond = idle, base, minBytesPerSecond
	t.Cleanup(func() { transferIdleLimit, transferBaseLimit, transferMinBytesPerSecond = oldIdle, oldBase, oldRate })
}

func plainTransferClient(t *testing.T) {
	t.Helper()
	oldClient := request.Client
	request.Client = resty.New()
	t.Cleanup(func() { request.Client = oldClient })
}

func transferTarget(t *testing.T) *os.File {
	t.Helper()
	out, err := os.Create(filepath.Join(t.TempDir(), "audio"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = out.Close() })
	return out
}

// A server that goes silent must cost one idle limit per attempt, not the
// whole transfer allowance.
func TestStalledTransferEndsAtTheIdleLimit(t *testing.T) {
	transferLimits(t, 150*time.Millisecond, time.Hour, 1)
	plainTransferClient(t)
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.Header().Set("Content-Length", "1000")
		_, _ = io.WriteString(w, "some bytes, then silence")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	t.Cleanup(server.Close)

	started := time.Now()
	err := downloadAudio(context.Background(), &TrackDownloadUrl{TrackUrl: server.URL, FileSize: 1000}, transferTarget(t), nil)

	require.ErrorIs(t, err, ErrTransferStalled)
	require.ErrorIs(t, err, context.DeadlineExceeded, "a stall is a network problem for callers that classify errors")
	require.EqualValues(t, audioTransferAttempts, attempts.Load(), "a stalled attempt must be retried")
	require.Less(t, time.Since(started), 10*time.Second)
}

func TestServerThatNeverAnswersEndsAtTheIdleLimit(t *testing.T) {
	transferLimits(t, 150*time.Millisecond, time.Hour, 1)
	plainTransferClient(t)
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done() // not even headers
	}))
	t.Cleanup(server.Close)

	started := time.Now()
	err := downloadAudio(context.Background(), &TrackDownloadUrl{TrackUrl: server.URL, FileSize: 1000}, transferTarget(t), nil)

	require.ErrorIs(t, err, ErrTransferStalled)
	require.Less(t, time.Since(started), 10*time.Second)
}

// A slow link that keeps delivering bytes must be allowed to finish, even
// when the transfer takes longer than the base allowance.
func TestSlowButMovingTransferOutlivesTheBaseLimit(t *testing.T) {
	transferLimits(t, 400*time.Millisecond, 200*time.Millisecond, 100) // 600 bytes at 100 B/s: allowance 6 s
	plainTransferClient(t)
	chunk := make([]byte, 100)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(6*len(chunk)))
		for range 6 {
			_, _ = w.Write(chunk)
			w.(http.Flusher).Flush()
			time.Sleep(120 * time.Millisecond) // slower than the base limit in total, faster than the idle limit
		}
	}))
	t.Cleanup(server.Close)
	out := transferTarget(t)

	started := time.Now()
	err := downloadAudio(context.Background(), &TrackDownloadUrl{TrackUrl: server.URL, FileSize: 600}, out, nil)

	require.NoError(t, err)
	require.Greater(t, time.Since(started), 200*time.Millisecond, "the fixture must really outlast the base limit")
	info, err := out.Stat()
	require.NoError(t, err)
	require.EqualValues(t, 600, info.Size())
}

// Moving, but hopelessly slow: the size-scaled allowance still ends it.
func TestTransferFarBelowTheMinimumRateIsCut(t *testing.T) {
	transferLimits(t, time.Hour, 100*time.Millisecond, 1000) // 300 bytes at 1000 B/s: allowance = base + 0.3 s
	plainTransferClient(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "300")
		for range 300 {
			_, _ = w.Write([]byte("x"))
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
				return
			case <-time.After(50 * time.Millisecond):
			}
		}
	}))
	t.Cleanup(server.Close)

	started := time.Now()
	err := downloadAudio(context.Background(), &TrackDownloadUrl{TrackUrl: server.URL, FileSize: 300}, transferTarget(t), nil)

	require.ErrorIs(t, err, ErrTransferTooSlow)
	require.Less(t, time.Since(started), 10*time.Second)
}

func TestTransferAllowanceGrowsWithTheFileSize(t *testing.T) {
	transferLimits(t, time.Minute, 5*time.Minute, 16*1024)

	require.Equal(t, 5*time.Minute, transferAllowance(0), "an unknown size gets the base allowance")
	require.Equal(t, 5*time.Minute+64*time.Second, transferAllowance(1024*1024))
	require.Equal(t, 5*time.Minute+2560*time.Second, transferAllowance(40*1024*1024), "a 40 MB track gets about 48 minutes")
}

func TestCallerCancelIsNotMistakenForAStall(t *testing.T) {
	transferLimits(t, time.Hour, time.Hour, 1)
	plainTransferClient(t)
	started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000")
		_, _ = io.WriteString(w, "some bytes")
		w.(http.Flusher).Flush()
		close(started)
		<-r.Context().Done()
	}))
	t.Cleanup(server.Close)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-started
		cancel()
	}()

	err := downloadAudio(ctx, &TrackDownloadUrl{TrackUrl: server.URL, FileSize: 1000}, transferTarget(t), nil)

	require.ErrorIs(t, err, context.Canceled)
	require.NotErrorIs(t, err, ErrTransferStalled)
}
