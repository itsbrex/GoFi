package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/d-fi/GoFi/api"
	"github.com/d-fi/GoFi/download"
	"github.com/d-fi/GoFi/internal/failure"
	"github.com/d-fi/GoFi/internal/safefile"
	"github.com/d-fi/GoFi/request"
	"github.com/d-fi/GoFi/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/vbauerster/mpb/v8"
)

var errNetwork = &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("network is unreachable")}

func TestOutcomeForError(t *testing.T) {
	wrap := func(err error) error { return fmt.Errorf("download failed: %w", err) }
	tests := map[string]error{
		outcomeBrokenExisting:    wrap(&safefile.BrokenError{Path: "/music/a.flac"}),
		outcomeNotFound:          wrap(api.ErrNoMatch),
		outcomeFormatUnavailable: wrap(&download.FormatUnavailable{Format: "FLAC"}),
		outcomeLicense:           wrap(&download.WrongLicense{Format: "FLAC"}),
		outcomeGeoBlocked:        wrap(&download.GeoBlocked{Country: "US"}),
		outcomeAuthRequired:      wrap(request.ErrAuthRequired),
		outcomeTransient:         wrap(errNetwork),
		outcomeInterrupted:       wrap(context.Canceled),
		outcomeFailed:            errors.New("something odd"),
	}
	for want, err := range tests {
		assert.Equal(t, want, outcomeForError(err), want)
	}
	assert.Equal(t, outcomeTransient, outcomeForError(wrap(&request.RateLimitError{})))
	assert.Equal(t, outcomeInterrupted, outcomeForError(wrap(syscall.ENOSPC)), "a full disk interrupts the run; the request is kept")
}

func track(outcome string, class failure.Class) trackResult {
	return trackResult{Title: "t", Artist: "a", Outcome: outcome, class: class}
}

func TestDecideExit(t *testing.T) {
	ok := track(outcomeDownloaded, failure.None)
	deadline := time.Date(2026, 12, 6, 13, 0, 0, 0, time.UTC)
	tests := []struct {
		name     string
		tracks   []trackResult
		fatal    error
		signaled bool
		want     int
	}{
		{name: "all present", tracks: []trackResult{ok, track(outcomeExists, failure.None), track(outcomeLinked, failure.None)}, want: 0},
		{name: "a lower format still counts as present", tracks: []trackResult{track(outcomeFormatFallback, failure.None)}, want: 0},
		{name: "one of three failed", tracks: []trackResult{ok, track(outcomeFailed, failure.Other), ok}, want: failure.ExitPartial},
		{name: "one of three needs review", tracks: []trackResult{ok, track(outcomeBrokenExisting, failure.Other), ok}, want: failure.ExitPartial},
		{name: "single track not found", tracks: []trackResult{track(outcomeNotFound, failure.Other)}, want: failure.ExitFailure},
		{name: "single track no such format", tracks: []trackResult{track(outcomeFormatUnavailable, failure.Capability)}, want: failure.ExitCapability},
		{name: "nothing reachable", tracks: []trackResult{track(outcomeTransient, failure.Network), track(outcomeTransient, failure.Network)}, want: failure.ExitNetwork},
		{name: "provider down", tracks: []trackResult{track(outcomeTransient, failure.Provider)}, want: failure.ExitProvider},
		{name: "mixed failures and nothing present", tracks: []trackResult{track(outcomeTransient, failure.Network), track(outcomeNotFound, failure.Other)}, want: failure.ExitPartial},
		{name: "sign-in beats everything else", tracks: []trackResult{ok, track(outcomeAuthRequired, failure.AuthRequired), track(outcomeInterrupted, failure.Canceled)}, want: failure.ExitAuthRequired},
		{name: "disk full", tracks: []trackResult{ok, track(outcomeInterrupted, failure.Interrupted)}, fatal: fmt.Errorf("write: %w", syscall.ENOSPC), want: failure.ExitInterrupted},
		{name: "stopped by a long provider deadline", tracks: []trackResult{ok, track(outcomeTransient, failure.RateLimited)}, fatal: &request.RateLimitError{RetryAfter: deadline}, want: failure.ExitRateLimited},
		{name: "signal beats every other reason", tracks: []trackResult{ok, track(outcomeInterrupted, failure.Canceled)}, fatal: request.ErrAuthRequired, signaled: true, want: failure.ExitSignal},
		{name: "failed before any track: sign-in", fatal: request.ErrAuthRequired, want: failure.ExitAuthRequired},
		{name: "failed before any track: network", fatal: errNetwork, want: failure.ExitNetwork},
		{name: "failed before any track: bad link", fatal: &failure.Error{Class: failure.Configuration, Err: errors.New("unsupported URL")}, want: failure.ExitConfiguration},
		{name: "failed before any track: unknown", fatal: errors.New("something odd"), want: failure.ExitFailure},
		{name: "no tracks and no error", want: 0},
	}
	for _, test := range tests {
		assert.Equal(t, test.want, decideExit(test.tracks, test.fatal, test.signaled), test.name)
	}
}

func TestResultFileFollowsTheContract(t *testing.T) {
	deadline := time.Date(2026, 12, 6, 13, 0, 0, 0, time.UTC)
	r := newRun("https://www.deezer.com/album/302127", 9)
	r.setKind("album")
	r.record(trackResult{ID: "1", Title: "One", Artist: "A", ISRC: "GBDUW0000059", Path: "/music/One.flac", Quality: 9, Outcome: outcomeDownloaded})
	r.record(trackResult{ID: "2", Title: "Two", Artist: "A", Outcome: outcomeTransient, Message: "provider rate limit reached", class: failure.RateLimited})
	code := r.finish(&request.RateLimitError{RetryAfter: deadline}, false)
	path := filepath.Join(t.TempDir(), "out", "result.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))

	require.NoError(t, r.write(path))

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	var got map[string]any
	require.NoError(t, json.Unmarshal(data, &got))
	assert.Equal(t, failure.ExitRateLimited, code)
	assert.EqualValues(t, 1, got["schema"])
	assert.Equal(t, "https://www.deezer.com/album/302127", got["source"])
	assert.Equal(t, "album", got["kind"])
	assert.EqualValues(t, 9, got["requested_quality"])
	assert.EqualValues(t, failure.ExitRateLimited, got["exit_code"])
	assert.Equal(t, "rate_limited", got["status"])
	assert.Equal(t, "2026-12-06T13:00:00Z", got["retry_after_at"])
	tracks := got["tracks"].([]any)
	require.Len(t, tracks, 2)
	first := tracks[0].(map[string]any)
	assert.Equal(t, map[string]any{"id": "1", "title": "One", "artist": "A", "isrc": "GBDUW0000059", "path": "/music/One.flac", "quality": float64(9), "outcome": "downloaded"}, first)
	assert.Equal(t, "transient", tracks[1].(map[string]any)["outcome"])
	leftovers, err := filepath.Glob(filepath.Join(filepath.Dir(path), ".*.part"))
	require.NoError(t, err)
	assert.Empty(t, leftovers)
}

func TestResultFileOmitsTheDeadlineWhenTheProviderGaveNone(t *testing.T) {
	r := newRun("https://www.deezer.com/track/1", 9)
	r.setKind("track")
	r.record(trackResult{ID: "1", Title: "One", Artist: "A", Outcome: outcomeDownloaded})
	r.finish(nil, false)
	path := filepath.Join(t.TempDir(), "result.json")

	require.NoError(t, r.write(path))

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	var got map[string]any
	require.NoError(t, json.Unmarshal(data, &got))
	assert.NotContains(t, got, "retry_after_at")
	assert.NotContains(t, got, "provider")
	assert.Equal(t, "ok", got["status"])
	assert.EqualValues(t, 0, got["exit_code"])
}

func TestResultNamesTheProviderThatNeedsASignIn(t *testing.T) {
	r := newRun("https://open.spotify.com/track/x", 9)
	code := r.finish(&failure.Error{Class: failure.AuthRequired, Provider: "spotify", Err: errors.New("no token")}, false)

	assert.Equal(t, failure.ExitAuthRequired, code)
	assert.Equal(t, "spotify", r.result.Provider)
	assert.Equal(t, "auth_required", r.result.Status)
}

// ---- batch runner, with fake lookups and fake downloads ----

type fakeBatch struct {
	mu       sync.Mutex
	resolved []string
	fetched  []string
	lookup   func(ctx context.Context, id string) error
	fetch    func(ctx context.Context, id string) (string, error)
}

func (f *fakeBatch) jobs(n int) []batchJob {
	jobs := make([]batchJob, n)
	for i := range n {
		id := fmt.Sprint(i + 1)
		jobs[i] = batchJob{
			label: "Track " + id,
			seed:  trackResult{ID: id, Title: "Track " + id, Artist: "Artist"},
			resolve: func(ctx context.Context) (types.TrackType, error) {
				f.mu.Lock()
				f.resolved = append(f.resolved, id)
				f.mu.Unlock()
				if f.lookup != nil {
					if err := f.lookup(ctx, id); err != nil {
						return types.TrackType{}, err
					}
				}
				return types.TrackType{SongType: types.SongType{SNG_ID: id, SNG_TITLE: "Track " + id, ART_NAME: "Artist"}}, nil
			},
		}
	}
	return jobs
}

func (f *fakeBatch) fetchTrack(ctx context.Context, tr types.TrackType, _ string, quality int, _ *mpb.Bar) (trackResult, error) {
	f.mu.Lock()
	f.fetched = append(f.fetched, tr.SNG_ID)
	f.mu.Unlock()
	result := trackResult{ID: tr.SNG_ID, Title: tr.SNG_TITLE, Artist: tr.ART_NAME, Quality: quality}
	outcome := outcomeDownloaded
	if f.fetch != nil {
		var err error
		if outcome, err = f.fetch(ctx, tr.SNG_ID); err != nil {
			return result, err
		}
	}
	result.Outcome = outcome
	result.Path = "/music/" + tr.SNG_ID + ".flac"
	return result, nil
}

func outcomes(r *run) map[string]int {
	counts := map[string]int{}
	for _, tr := range r.result.Tracks {
		counts[tr.Outcome]++
	}
	return counts
}

func TestBatchCountsAFailedLookupAsAFailedTrack(t *testing.T) {
	fake := &fakeBatch{lookup: func(_ context.Context, id string) error {
		if id == "2" {
			return errors.New("API error: DATA_ERROR")
		}
		return nil
	}}
	r := newRun("https://www.deezer.com/album/1", 9)

	r.downloadBatch(context.Background(), fake.jobs(3), t.TempDir(), "", 9, 2, fake.fetchTrack)
	code := r.finish(nil, false)

	assert.Equal(t, map[string]int{outcomeDownloaded: 2, outcomeFailed: 1}, outcomes(r))
	ok, failed, interrupted := r.counts()
	assert.Equal(t, []int{2, 1, 0}, []int{ok, failed, interrupted}, "a track whose lookup failed must be counted, not dropped")
	assert.Equal(t, failure.ExitPartial, code, "a run with a failed track must not exit 0")
	assert.Len(t, r.result.Tracks, 3)
}

func TestBatchStopsAfterTheFirstSignInError(t *testing.T) {
	fake := &fakeBatch{fetch: func(_ context.Context, id string) (string, error) {
		if id == "3" {
			return "", fmt.Errorf("failed to fetch track info: %w", request.ErrAuthRequired)
		}
		return outcomeDownloaded, nil
	}}
	r := newRun("https://www.deezer.com/playlist/1", 9)

	r.downloadBatch(context.Background(), fake.jobs(20), t.TempDir(), "", 9, 1, fake.fetchTrack)
	code := r.finish(nil, false)

	assert.Equal(t, []string{"1", "2", "3"}, fake.fetched, "no track may start after the first sign-in error")
	assert.Equal(t, []string{"1", "2", "3"}, fake.resolved, "no lookup may be made after the first sign-in error")
	assert.Equal(t, map[string]int{outcomeDownloaded: 2, outcomeAuthRequired: 1, outcomeInterrupted: 17}, outcomes(r))
	assert.Equal(t, failure.ExitAuthRequired, code)
	assert.Equal(t, "deezer", r.result.Provider)
	assert.Len(t, r.notices, 1, "the person gets one message, not one per remaining track")
	assert.Contains(t, r.notices[0], "gofi auth deezer")
}

func TestBatchStopsOnASignal(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var started atomic.Int32
	twoStarted := make(chan struct{})
	fake := &fakeBatch{fetch: func(ctx context.Context, _ string) (string, error) {
		if started.Add(1) == 2 {
			close(twoStarted)
		}
		<-ctx.Done() // a transfer in flight ends when the run is told to stop
		return "", fmt.Errorf("download interrupted: %w", ctx.Err())
	}}
	r := newRun("https://www.deezer.com/playlist/1", 9)
	go func() {
		<-twoStarted
		cancel() // what SIGTERM does to the root context
	}()

	r.downloadBatch(ctx, fake.jobs(20), t.TempDir(), "", 9, 2, fake.fetchTrack)
	code := r.finish(nil, ctx.Err() != nil)

	assert.EqualValues(t, 2, started.Load(), "no new track may start after the signal")
	assert.Equal(t, map[string]int{outcomeInterrupted: 20}, outcomes(r))
	assert.Equal(t, failure.ExitSignal, code)
	assert.Equal(t, "stopped_by_signal", r.result.Status)
}

func TestBatchStopsOnAProviderDeadline(t *testing.T) {
	deadline := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	fake := &fakeBatch{fetch: func(_ context.Context, id string) (string, error) {
		if id == "2" {
			return "", fmt.Errorf("failed to fetch track info: %w", &request.RateLimitError{RetryAfter: deadline})
		}
		return outcomeDownloaded, nil
	}}
	r := newRun("https://www.deezer.com/playlist/1", 9)

	r.downloadBatch(context.Background(), fake.jobs(10), t.TempDir(), "", 9, 1, fake.fetchTrack)
	code := r.finish(nil, false)

	assert.Equal(t, []string{"1", "2"}, fake.fetched, "no call may be made before the provider's deadline")
	assert.Equal(t, failure.ExitRateLimited, code)
	require.NotNil(t, r.result.RetryAfterAt)
	assert.True(t, deadline.Equal(*r.result.RetryAfterAt))
	assert.Equal(t, map[string]int{outcomeDownloaded: 1, outcomeTransient: 1, outcomeInterrupted: 8}, outcomes(r))
}

func TestBatchStopsWhenTheNetworkStaysDown(t *testing.T) {
	fake := &fakeBatch{fetch: func(context.Context, string) (string, error) {
		return "", fmt.Errorf("failed to fetch track info: %w", errNetwork)
	}}
	r := newRun("https://www.deezer.com/playlist/1", 9)

	r.downloadBatch(context.Background(), fake.jobs(10), t.TempDir(), "", 9, 1, fake.fetchTrack)
	code := r.finish(nil, false)

	assert.Len(t, fake.fetched, networkFailureLimit, "an outage must not be tried once per remaining track")
	assert.Equal(t, failure.ExitNetwork, code)
	assert.Equal(t, map[string]int{outcomeTransient: networkFailureLimit, outcomeInterrupted: 10 - networkFailureLimit}, outcomes(r))
}

func TestBatchKeepsGoingAfterASingleNetworkFailure(t *testing.T) {
	fake := &fakeBatch{fetch: func(_ context.Context, id string) (string, error) {
		if id == "2" || id == "5" {
			return "", fmt.Errorf("audio transfer failed: %w", errNetwork)
		}
		return outcomeDownloaded, nil
	}}
	r := newRun("https://www.deezer.com/playlist/1", 9)

	r.downloadBatch(context.Background(), fake.jobs(6), t.TempDir(), "", 9, 1, fake.fetchTrack)
	code := r.finish(nil, false)

	assert.Len(t, fake.fetched, 6)
	assert.Equal(t, map[string]int{outcomeDownloaded: 4, outcomeTransient: 2}, outcomes(r))
	assert.Equal(t, failure.ExitPartial, code)
}

func TestBatchRecordsNotFoundSeparatelyFromSearchFailures(t *testing.T) {
	fake := &fakeBatch{lookup: func(_ context.Context, id string) error {
		switch id {
		case "1":
			return fmt.Errorf("no matching tracks found on Deezer: %w", api.ErrNoMatch)
		case "2":
			return fmt.Errorf("failed to search for track: %w", errNetwork)
		}
		return nil
	}}
	r := newRun("https://open.spotify.com/playlist/x", 9)

	r.downloadBatch(context.Background(), fake.jobs(3), t.TempDir(), "", 9, 1, fake.fetchTrack)

	assert.Equal(t, map[string]int{outcomeNotFound: 1, outcomeTransient: 1, outcomeDownloaded: 1}, outcomes(r),
		"a search that could not reach Deezer must not be reported as not found")
}

func TestRootContextEndsOnSIGTERM(t *testing.T) {
	ctx, stop := rootContext()
	defer stop()

	require.NoError(t, syscall.Kill(os.Getpid(), syscall.SIGTERM))

	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the root context did not end on SIGTERM")
	}
}

func TestExitCodeFor(t *testing.T) {
	assert.Equal(t, 0, exitCodeFor(nil))
	assert.Equal(t, 21, exitCodeFor(fmt.Errorf("download failed: %w", &exitError{code: 21, err: errors.New("some tracks failed")})))
	assert.Equal(t, failure.ExitAuthRequired, exitCodeFor(fmt.Errorf("check failed: %w", request.ErrAuthRequired)))
	assert.Equal(t, failure.ExitNetwork, exitCodeFor(fmt.Errorf("check failed: %w", errNetwork)))
	assert.Equal(t, failure.ExitFailure, exitCodeFor(errors.New("something odd")))
}

func TestSpotifyClientFailuresKeepTheirCause(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SPOTIFY_CLIENT_ID", "")
	t.Setenv("SPOTIFY_CLIENT_SECRET", "")
	_, err := authenticatedSpotifyClient(context.Background())
	assert.Equal(t, failure.Configuration, failure.Classify(err), "missing client credentials are a setup problem")

	t.Setenv("SPOTIFY_CLIENT_ID", "client-id")
	t.Setenv("SPOTIFY_CLIENT_SECRET", "client-secret")
	_, err = authenticatedSpotifyClient(context.Background())
	assert.Equal(t, failure.AuthRequired, failure.Classify(err), "no stored sign-in means sign-in is required")
	assert.Equal(t, "spotify", failure.ProviderOf(err))
}

func TestSpotifyCheckErrorAdvisesSignInOnlyWhenThatHelps(t *testing.T) {
	revoked := spotifyCheckError(&failure.Error{Class: failure.AuthRequired, Provider: "spotify", Err: errors.New("invalid_grant")})
	assert.Contains(t, revoked.Error(), "gofi auth spotify")
	assert.Equal(t, failure.ExitAuthRequired, exitCodeFor(revoked))

	timeout := spotifyCheckError(fmt.Errorf("spotify token refresh failed: %w", context.DeadlineExceeded))
	assert.NotContains(t, timeout.Error(), "gofi auth spotify", "a timeout must not send the person to sign in again")
	assert.Equal(t, failure.ExitNetwork, exitCodeFor(timeout))
}

func TestDownloadCommandOffersTheResultFlag(t *testing.T) {
	require.NotNil(t, downloadCmd.Flags().Lookup("result-json"), "wrappers detect this flag in `gofi download --help`")
}
