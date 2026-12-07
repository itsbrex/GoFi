package companion

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const spotifyLink = "https://open.spotify.com/track/abc1"

var spotifySong = map[string]any{"id": "abc1", "name": "Song", "duration_ms": float64(180000),
	"artists": []any{map[string]any{"name": "Artist"}}, "external_ids": map[string]any{"isrc": "FIXTURE00001"}, "album": map[string]any{}}

// storeSpotifyToken writes the access token where gofi keeps it, in a home
// folder that belongs to the test.
func storeSpotifyToken(t *testing.T, home, access string) {
	t.Helper()
	dir := filepath.Join(home, ".config", "gofi")
	if e := os.MkdirAll(dir, 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(filepath.Join(dir, "spotify_token.json"), []byte(`{"access_token":"`+access+`"}`), 0600); e != nil {
		t.Fatal(e)
	}
}

func askPreview(w *world, link string) *httptest.ResponseRecorder {
	return request(w.s, "POST", "/api/preview", fmt.Sprintf(`{"url":%q}`, link), "Bearer "+w.s.token, "", "1")
}

// B21: boot, then preview.
func TestTheFirstSpotifyPreviewAfterAStartWaitsForTheSignInCheck(t *testing.T) {
	w := newWorld(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	storeSpotifyToken(t, home, "stored")
	ask := w.s.ask
	w.s.ask = func(ctx context.Context, recover, want []string) map[string]any {
		time.Sleep(150 * time.Millisecond) // A check takes a moment. The preview waits for it.
		return ask(ctx, recover, want)
	}
	var tokens []string
	w.s.getJSON = func(_ context.Context, _, token string) (map[string]any, error) {
		tokens = append(tokens, token)
		return spotifySong, nil
	}
	start := time.Now()
	r := askPreview(w, spotifyLink)
	if r.Code != 200 {
		t.Fatalf("%d %s", r.Code, r.Body.String())
	}
	same(t, "helper runs", w.calls(), []string{"deezer,spotify"})
	same(t, "tokens sent", tokens, []string{"stored"})
	// It goes on as soon as the check is done, not when its own patience ends.
	if took := time.Since(start); took > 4*time.Second {
		t.Fatalf("the preview took %v after a check of 150 ms", took)
	}
}

// A check can take longer than a request may wait, and a request can be
// dropped while it waits. Either ends the wait; the check goes on alone.
func TestARequestWaitsForARunningCheckOnlySoLong(t *testing.T) {
	for name, wait := range map[string]func(*Server) map[string]any{
		"its limit": func(s *Server) map[string]any { return s.waitAuth(context.Background(), 50*time.Millisecond) },
		"a dropped request": func(s *Server) map[string]any {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			return s.waitAuth(ctx, time.Minute)
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			release := make(chan struct{})
			ask := w.s.ask
			w.s.ask = func(ctx context.Context, recover, want []string) map[string]any {
				<-release
				return ask(ctx, recover, want)
			}
			t.Cleanup(func() { close(release); w.status() })
			done := make(chan map[string]any, 1)
			go func() { done <- wait(w.s) }()
			select {
			case a := <-done:
				same(t, "answers known while the check runs", len(a), 0)
			case <-time.After(3 * time.Second):
				t.Fatal("the wait did not end")
			}
		})
	}
}

func TestASpotifyPreviewBehindAClosedSignInGateFailsAtOnceWithoutAsking(t *testing.T) {
	w := newWorld(t)
	w.answer["spotify"] = map[string]any{"status": "reauth_required"}
	w.status()
	w.s.getJSON = func(context.Context, string, string) (map[string]any, error) {
		t.Error("Spotify was asked")
		return nil, errProvider
	}
	start := time.Now()
	r := askPreview(w, spotifyLink)
	if r.Code != 422 || !strings.Contains(r.Body.String(), "Spotify needs attention") {
		t.Fatalf("%d %s", r.Code, r.Body.String())
	}
	if time.Since(start) > time.Second {
		t.Fatal("the preview waited though no check can run")
	}
	same(t, "helper runs", w.calls(), []string{"deezer,spotify"})
}

// B21: an access token that ran out is not an expired session.
func TestAnExpiredSpotifyAccessTokenIsRefreshedOnceAndThePreviewWorks(t *testing.T) {
	w := newWorld(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	storeSpotifyToken(t, home, "old")
	w.status()
	ask := w.s.ask
	w.s.ask = func(ctx context.Context, recover, want []string) map[string]any {
		storeSpotifyToken(t, home, "new") // The check is what refreshes the stored token.
		return ask(ctx, recover, want)
	}
	var tokens []string
	w.s.getJSON = func(_ context.Context, _, token string) (map[string]any, error) {
		tokens = append(tokens, token)
		if token == "old" {
			return nil, errUnauthorized
		}
		return spotifySong, nil
	}
	r := askPreview(w, spotifyLink)
	if r.Code != 200 {
		t.Fatalf("%d %s", r.Code, r.Body.String())
	}
	same(t, "tokens sent", tokens, []string{"old", "new"})
	same(t, "helper runs", w.calls(), []string{"deezer,spotify", "spotify"})
}

func TestASpotifySessionThatStaysRefusedIsReportedAfterOneRefresh(t *testing.T) {
	w := newWorld(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	storeSpotifyToken(t, home, "old")
	w.status()
	var tokens []string
	w.s.getJSON = func(_ context.Context, _, token string) (map[string]any, error) {
		tokens = append(tokens, token)
		return nil, errUnauthorized
	}
	r := askPreview(w, spotifyLink)
	if r.Code != 422 || !strings.Contains(r.Body.String(), "Account session expired") {
		t.Fatalf("%d %s", r.Code, r.Body.String())
	}
	same(t, "tokens sent", tokens, []string{"old", "old"})
	same(t, "helper runs", w.calls(), []string{"deezer,spotify", "spotify"})
}

// One preview renews the token once, however many pages it reads.
func TestAPreviewRenewsTheSpotifyTokenOnlyOnceForAllItsPages(t *testing.T) {
	w := newWorld(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	storeSpotifyToken(t, home, "old")
	w.status()
	first := 0
	w.s.getJSON = func(_ context.Context, target, _ string) (map[string]any, error) {
		if strings.Contains(target, "offset=") {
			return nil, errUnauthorized // The second page is refused, whatever token is sent.
		}
		if first++; first == 1 {
			return nil, errUnauthorized // The stored token ran out.
		}
		return map[string]any{"name": "Album", "tracks": map[string]any{"total": float64(2), "items": []any{spotifySong},
			"next": "https://api.spotify.com/v1/albums/abc1/tracks?offset=1"}}, nil
	}
	r := askPreview(w, "https://open.spotify.com/album/abc1")
	if r.Code != 422 || !strings.Contains(r.Body.String(), "Account session expired") {
		t.Fatalf("%d %s", r.Code, r.Body.String())
	}
	same(t, "helper runs", w.calls(), []string{"deezer,spotify", "spotify"})
}

// Renewing the token is a check that passes. It is not a reason to ask
// Spotify for downloads before the time Spotify named.
func TestRenewingTheSpotifyTokenForAPreviewNeverCutsAProviderDeadlineShort(t *testing.T) {
	w := newWorld(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	storeSpotifyToken(t, home, "old")
	deadline := noon.Add(time.Hour)
	w.got = pausedUntil("spotify", deadline)
	j := w.add(spotifyLink)
	w.work()
	same(t, "state", []string{j.Status, j.Provider}, []string{"retry_wait", "spotify"})
	ask := w.s.ask
	w.s.ask = func(ctx context.Context, recover, want []string) map[string]any {
		storeSpotifyToken(t, home, "new")
		return ask(ctx, recover, want)
	}
	w.s.getJSON = func(_ context.Context, _, token string) (map[string]any, error) {
		if token == "old" {
			return nil, errUnauthorized
		}
		return spotifySong, nil
	}
	if r := askPreview(w, "https://open.spotify.com/track/abc2"); r.Code != 200 {
		t.Fatalf("%d %s", r.Code, r.Body.String())
	}
	w.work()
	same(t, "gofi runs before the deadline", len(w.runs), 1)
	if j.RetryAt == nil || !j.RetryAt.Equal(deadline) {
		t.Fatalf("next try at %v, want the deadline", j.RetryAt)
	}
}

func TestARefusedProviderRequestIsRecognizable(t *testing.T) {
	if !errors.Is(providerError(401), errUnauthorized) || providerError(401).Error() != "Account session expired. Check connections." {
		t.Fatalf("401 became %v", providerError(401))
	}
	if errors.Is(providerError(403), errUnauthorized) {
		t.Fatal("403 looks like an expired token")
	}
}
