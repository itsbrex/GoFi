package companion

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/d-fi/GoFi/internal/failure"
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

var deezerSong = map[string]any{"id": float64(2), "title": "Song", "duration": float64(180), "isrc": "FIXTURE00002",
	"artist": map[string]any{"name": "Artist"}, "album": map[string]any{}}

// While a provider's wait runs, nothing asks that provider: no download and no
// preview. The page previews by itself for a download it holds, so a preview
// is asked for without the person. It is refused, and the answer says until
// when.
func TestAPreviewAsksNoProviderWhileThatProvidersWaitRuns(t *testing.T) {
	for name, c := range map[string]struct {
		provider, held, link, other, says string
		fails                             func(at time.Time) func(*Job, string) fetched
	}{
		"Spotify named a time": {"spotify", spotifyLink, "https://open.spotify.com/track/abc2", deezer(2), "Spotify asked for a pause.", func(at time.Time) func(*Job, string) fetched {
			return pausedUntil("spotify", at)
		}},
		"Deezer could not be reached": {"deezer", deezer(1), deezer(2), "https://open.spotify.com/track/abc2", "Deezer could not be reached.", func(time.Time) func(*Job, string) fetched {
			return func(*Job, string) fetched {
				return fetched{code: failure.ExitNetwork, result: &gofiResult{Schema: 1, ExitCode: failure.ExitNetwork, Provider: "deezer"}}
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			home := t.TempDir()
			t.Setenv("HOME", home)
			storeSpotifyToken(t, home, "old")
			var asked []string
			w.s.getJSON = func(_ context.Context, target, token string) (map[string]any, error) {
				asked = append(asked, target)
				if strings.Contains(target, "api.deezer.com") {
					return deezerSong, nil
				}
				if token == "old" {
					return nil, errUnauthorized // The access token ran out: a preview would renew it.
				}
				return spotifySong, nil
			}
			w.s.ask = func(ask func(context.Context, []string, []string) map[string]any) func(context.Context, []string, []string) map[string]any {
				return func(ctx context.Context, recover, want []string) map[string]any {
					storeSpotifyToken(t, home, "new")
					return ask(ctx, recover, want)
				}
			}(w.s.ask)
			w.got = c.fails(noon.Add(time.Hour))
			j := w.add(c.held)
			w.work()
			same(t, "state", []string{j.Status, j.Provider}, []string{"retry_wait", c.provider})
			until := *j.RetryAt
			helper := w.calls()

			r := askPreview(w, c.link)
			var answer struct {
				Error   string    `json:"error"`
				Code    string    `json:"code"`
				RetryAt time.Time `json:"retry_at"`
			}
			if e := json.Unmarshal(r.Body.Bytes(), &answer); e != nil {
				t.Fatal(e)
			}
			same(t, "the answer", []any{r.Code, answer.Code, answer.Error}, []any{429, "provider_wait", c.says})
			if !answer.RetryAt.Equal(until) {
				t.Fatalf("the answer names %v, the wait ends at %v", answer.RetryAt, until)
			}
			same(t, "requests to a provider", asked, []string(nil))
			same(t, "helper runs", w.calls(), helper)
			w.work()
			same(t, "gofi runs before the wait is over", len(w.runs), 1)
			if !j.RetryAt.Equal(until) {
				t.Fatalf("next try at %v, want %v", j.RetryAt, until)
			}

			// The other provider has no wait: its links are previewed as ever.
			if r := askPreview(w, c.other); r.Code != 200 {
				t.Fatalf("a link of the other provider: %d %s", r.Code, r.Body.String())
			}
			// When the wait is over the same link is previewed.
			w.pass(until.Sub(w.at))
			asked = nil
			if r := askPreview(w, c.link); r.Code != 200 {
				t.Fatalf("after the wait: %d %s", r.Code, r.Body.String())
			}
			if len(asked) == 0 || !strings.Contains(asked[0], "api."+c.provider+".com") {
				t.Fatalf("after the wait the provider was asked: %v", asked)
			}
		})
	}
}

// A preview the service still holds costs no request, so a wait does not refuse it.
func TestAPreviewTheServiceStillHoldsIsAnsweredDuringAWait(t *testing.T) {
	w := newWorld(t)
	asked := 0
	w.s.getJSON = func(context.Context, string, string) (map[string]any, error) { asked++; return deezerSong, nil }
	if r := askPreview(w, deezer(2)); r.Code != 200 {
		t.Fatalf("%d %s", r.Code, r.Body.String())
	}
	w.got = func(*Job, string) fetched { return fetched{code: failure.ExitNetwork} }
	w.add(deezer(1))
	w.work()
	if r := askPreview(w, deezer(2)); r.Code != 200 {
		t.Fatalf("%d %s", r.Code, r.Body.String())
	}
	same(t, "requests to Deezer", asked, 1)
}

// A link that can never be taken is refused with a code of its own, so the
// page does not keep it for a later try.
func TestALinkThatCanNeverBeTakenIsRefusedForGood(t *testing.T) {
	w := newWorld(t)
	for _, link := range []string{"https://example.com/track/1", "http://www.deezer.com/track/1", "https://www.deezer.com/artist/1"} {
		for _, r := range []*httptest.ResponseRecorder{
			askPreview(w, link),
			request(w.s, "POST", "/api/jobs", fmt.Sprintf(`{"url":%q,"key":"request-number-0001"}`, link), "Bearer "+w.s.token, "", "1"),
		} {
			if r.Code != 422 || !strings.Contains(r.Body.String(), `"code":"rejected"`) {
				t.Fatalf("%s: %d %s", link, r.Code, r.Body.String())
			}
		}
	}
	// A refusal that can pass carries no such code.
	for n := 1; n <= queueLimit; n++ {
		w.add(deezer(n))
	}
	w.post(deezer(11))
	body := fmt.Sprintf(`{"url":%q,"key":"request-number-9999"}`, deezer(11))
	if r := request(w.s, "POST", "/api/jobs", body, "Bearer "+w.s.token, "", "1"); r.Code != 429 || strings.Contains(r.Body.String(), "rejected") {
		t.Fatalf("a full queue: %d %s", r.Code, r.Body.String())
	}
}

// What the provider answers decides too: some items this service never takes.
// The page must not keep such a link and look it up again and again.
func TestAnItemTheServiceNeverTakesIsRefusedForGood(t *testing.T) {
	songs := func(count int) map[string]any {
		data := make([]any, count)
		for n := range data {
			data[n] = deezerSong
		}
		return map[string]any{"data": data}
	}
	for name, item := range map[string]map[string]any{
		"more than 2,000 tracks":       {"title": "Long", "nb_tracks": float64(2001), "tracks": songs(2001)},
		"no track at all":              {"title": "Empty", "nb_tracks": float64(0), "tracks": songs(0)},
		"fewer tracks than it must be": {"title": "Short", "nb_tracks": float64(3), "tracks": songs(2)},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.s.getJSON = func(context.Context, string, string) (map[string]any, error) { return item, nil }
			r := askPreview(w, "https://www.deezer.com/playlist/7")
			if r.Code != 422 || !strings.Contains(r.Body.String(), `"code":"rejected"`) {
				t.Fatalf("%d %s", r.Code, r.Body.String())
			}
		})
	}
	// A provider that cannot be asked now is no such refusal.
	w := newWorld(t)
	w.s.getJSON = func(context.Context, string, string) (map[string]any, error) { return nil, errProvider }
	if r := askPreview(w, "https://www.deezer.com/playlist/7"); r.Code != 422 || strings.Contains(r.Body.String(), "rejected") {
		t.Fatalf("a provider that is down: %d %s", r.Code, r.Body.String())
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
