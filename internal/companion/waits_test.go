package companion

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/d-fi/GoFi/internal/failure"
)

// How a job waits: for a sign-in, or for its next try.

func TestWhatTheHelperSaysDecidesHowAJobWaits(t *testing.T) {
	const signIn = "Deezer sign-in needed. Open Connections and sign in. This download then continues by itself."
	for status, want := range map[string][]string{
		"missing":            {"needs_auth", "auth_required", signIn},
		"invalid":            {"needs_auth", "auth_required", signIn},
		"reauth_required":    {"needs_auth", "auth_required", signIn},
		"transport_error":    {"retry_wait", "network", "Deezer could not be reached."},
		"rate_limited":       {"retry_wait", "rate_limited", "Deezer asked for a pause."},
		"provider_error":     {"retry_wait", "provider_error", "Deezer had a problem."},
		"malformed_response": {"retry_wait", "provider_error", "Deezer had a problem."},
	} {
		t.Run(status, func(t *testing.T) {
			w := newWorld(t)
			w.answer["deezer"] = map[string]any{"status": status}
			j := w.add(deezer(1))
			w.work()
			same(t, "state", []string{j.Status, j.Reason, j.Message}, want)
			same(t, "downloads started", len(w.runs), 0)
		})
	}
}

func TestAHelperThatSaysNothingAboutAProviderCountsAsNotReached(t *testing.T) {
	w := newWorld(t)
	delete(w.answer, "deezer")
	j := w.add(deezer(1))
	w.work()
	same(t, "state", []string{j.Status, j.Reason}, []string{"retry_wait", "network"})
	same(t, "answer shown", statusOf(w.status(), "deezer"), "transport_error")
}

func TestTheWaitsRememberEveryFailedTryWhetherACheckOrADownloadFailed(t *testing.T) {
	w := newWorld(t)
	w.got = func(*Job, string) fetched { return fetched{code: failure.ExitNetwork} }
	j := w.add(deezer(1))
	for range 3 { // Three downloads fail: 30 s, 2 min, 10 min.
		w.work()
		w.pass(j.RetryAt.Sub(w.at))
	}
	// By now the last answer is too old to reuse. This time the check fails.
	w.answer["deezer"] = map[string]any{"status": "transport_error"}
	w.work()
	same(t, "tries after the failed check", j.Attempt, 4)
	same(t, "gofi runs after the failed check", len(w.runs), 3)
	// Then the check passes and the download fails: try five, not try one.
	w.answer["deezer"] = signedIn()
	w.pass(j.RetryAt.Sub(w.at))
	w.work()
	same(t, "tries", j.Attempt, 5)
	same(t, "gofi runs", len(w.runs), 4)
}

// FI-12: Deezer cannot be used for three hours while five jobs wait. Whether
// the network is down, Deezer answers with an error of its own, or it asks for
// a pause without naming a time: the wait is the same.
func TestFI12FiveWaitingJobsCostOneTryPerStepAndFinishInOrder(t *testing.T) {
	for name, tc := range map[string]struct {
		code   int
		reason string
	}{
		"the network is down":                  {failure.ExitNetwork, "network"},
		"Deezer answers 503":                   {failure.ExitProvider, "provider_error"},
		"Deezer answers 429 and names no time": {failure.ExitRateLimited, "rate_limited"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.got = func(*Job, string) fetched { return fetched{code: tc.code} }
			var jobs []*Job
			for n := 1; n <= 5; n++ {
				jobs = append(jobs, w.add(deezer(n)))
			}
			var tries []time.Duration // when gofi was started, counted from noon
			for ; w.at.Sub(noon) < 3*time.Hour; w.pass(10 * time.Second) {
				before := len(w.runs)
				w.work()
				for range w.runs[before:] {
					tries = append(tries, w.at.Sub(noon))
				}
				same(t, "states after "+w.at.Sub(noon).String(), states(jobs...), []string{"retry_wait", "retry_wait", "retry_wait", "retry_wait", "retry_wait"})
				for _, j := range jobs {
					same(t, "why a job waits after "+w.at.Sub(noon).String(), []any{j.Reason, j.Deadline}, []any{tc.reason, false})
				}
			}
			// 30 s, 2 min and 10 min after each failure, then every 30 minutes.
			same(t, "tries", tries, []time.Duration{0, 30 * time.Second, 150 * time.Second, 750 * time.Second,
				2550 * time.Second, 4350 * time.Second, 6150 * time.Second, 7950 * time.Second, 9750 * time.Second})
			// The oldest job tries alone, and the helper never runs more often than gofi.
			same(t, "who tried", slices.Compact(slices.Clone(w.runs)), []string{"Song 1"})
			if asked := len(w.calls()); asked > len(tries) {
				t.Fatalf("%d helper runs for %d tries", asked, len(tries))
			}
			// Deezer is back: at the next try all five finish, oldest first.
			w.got = w.ok
			w.pass(jobs[0].RetryAt.Sub(w.at))
			w.work()
			same(t, "states", states(jobs...), []string{"complete", "complete", "complete", "complete", "complete"})
			same(t, "saved in order", w.saved, []string{"Song 1", "Song 2", "Song 3", "Song 4", "Song 5"})
		})
	}
}

// What only a check closed, a check opens: the helper could not reach Deezer
// and now it can. A download that fails after that is a first failed try.
func TestACheckThatPassesEndsTheWaitThatOnlyACheckBegan(t *testing.T) {
	w := newWorld(t)
	w.answer["deezer"] = map[string]any{"status": "transport_error"}
	j := w.add(deezer(1))
	w.work()
	same(t, "tries after the failed check", j.Attempt, 1)
	w.answer["deezer"] = signedIn()
	w.got = func(*Job, string) fetched { return fetched{code: failure.ExitNetwork} }
	w.pass(30 * time.Second)
	w.work()
	same(t, "gofi runs", len(w.runs), 1)
	same(t, "tries after the failed download", j.Attempt, 1)
	if j.RetryAt == nil || !j.RetryAt.Equal(noon.Add(time.Minute)) {
		t.Fatalf("next try at %v, want 30 s after the failed download", j.RetryAt)
	}
}

func TestAfter24HoursOfFailedDownloadsTheJobIsKeptAsInterrupted(t *testing.T) {
	w := newWorld(t)
	w.got = func(*Job, string) fetched { return fetched{code: failure.ExitNetwork} }
	j := w.add(deezer(1))
	for w.at.Sub(noon) <= 24*time.Hour {
		w.work()
		if j.Status != "retry_wait" {
			t.Fatalf("after %v the job is %s", w.at.Sub(noon), j.Status)
		}
		w.pass(30 * time.Minute)
	}
	w.work()
	same(t, "state", []string{j.Status, j.Reason}, []string{"interrupted", "retries_exhausted"})
}

// Waiting for the person is not a failed try.
func TestWaitingForASignInDoesNotUseUpThe24Hours(t *testing.T) {
	w := newWorld(t)
	w.answer["deezer"] = map[string]any{"status": "transport_error"}
	j := w.add(deezer(1))
	w.work()
	same(t, "state", j.Status, "retry_wait")
	// The session turns out to be gone. The person signs in again 30 hours later.
	w.answer["deezer"] = map[string]any{"status": "invalid"}
	w.pass(30 * time.Second)
	w.work()
	same(t, "state", j.Status, "needs_auth")
	w.answer["deezer"] = signedIn()
	w.got = func(*Job, string) fetched { return fetched{code: failure.ExitNetwork} }
	w.pass(30 * time.Hour)
	w.work()
	same(t, "state after the sign-in", j.Status, "retry_wait")
	// A new 24 hours began with this failed try.
	w.pass(30 * time.Second)
	w.work()
	same(t, "state at the next try", []string{j.Status, j.Reason}, []string{"retry_wait", "network"})
}

func TestAJobThatTurnsOutToNeedASignInAfter24HoursIsNotGivenUp(t *testing.T) {
	w := newWorld(t)
	w.answer["deezer"] = map[string]any{"status": "transport_error"}
	j := w.add(deezer(1))
	for w.at.Sub(noon) <= 24*time.Hour {
		w.work()
		w.pass(30 * time.Minute)
	}
	// Just then a page load finds the reason: the session is gone.
	w.answer["deezer"] = map[string]any{"status": "invalid"}
	w.status()
	w.work()
	same(t, "state", []string{j.Status, j.Reason}, []string{"needs_auth", "auth_required"})
}

// The 24 hours are for a job that something still holds. One whose gate has
// opened is simply run, however long it has waited.
func TestAJobWhoseGateHasOpenedIsRunNotGivenUp(t *testing.T) {
	w := newWorld(t)
	w.got = pausedUntil("deezer", noon.Add(25*time.Hour))
	j := w.add(deezer(1))
	w.work()
	w.got = w.ok
	w.pass(25 * time.Hour)
	w.check() // The pause is over and the person looks: Deezer is fine. Its gate opens.
	w.work()
	same(t, "state", j.Status, "complete")
}

// A waiting mark says that a closed gate holds the job now. When the gate
// opens, the jobs behind the one that runs are in the queue again: they do not
// go on asking for a sign-in that was made, or naming a next try that is over.
// A restart at that moment closes no gate again.
func TestJobsBehindAGateThatOpenedAreInTheQueueAgain(t *testing.T) {
	for name, c := range map[string]struct {
		held        string
		close, open func(w *world)
	}{
		"the person signed in": {"needs_auth",
			func(w *world) { w.answer["deezer"] = map[string]any{"status": "invalid"} },
			func(w *world) { w.answer["deezer"] = signedIn(); w.check() }},
		"the next try is due": {"retry_wait",
			func(w *world) { w.got = unreachedRun },
			func(w *world) { w.pass(30 * time.Second) }},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			c.close(w)
			first, second, third := w.add(deezer(1)), w.add(deezer(2)), w.add(deezer(3))
			w.work()
			same(t, "states while the gate is closed", states(first, second, third), []string{c.held, c.held, c.held})
			c.open(w)
			// The first job runs for a while. Meanwhile the others are looked at:
			// in the service, and in its file as a restart would read it.
			looked := false
			w.got = func(j *Job, stage string) fetched {
				if !looked {
					looked = true
					var seen [][]any
					w.s.mu.Lock()
					for _, behind := range []*Job{second, third} {
						seen = append(seen, []any{behind.Status, behind.Message, behind.Provider, behind.RetryAt == nil})
					}
					w.s.mu.Unlock()
					queued := []any{"queued", "Waiting for your Mac", "", true}
					same(t, "the jobs behind the one that runs", seen, [][]any{queued, queued})
					restarted, e := New(context.Background(), w.s.cfg)
					if e != nil {
						t.Fatal(e)
					}
					same(t, "gates a restart at this moment closes again", len(restarted.gates), 0)
					same(t, "states after such a restart", states(restarted.jobs...), []string{"queued", "queued", "interrupted"})
				}
				return w.ok(j, stage)
			}
			w.work()
			if !looked {
				t.Fatal("the first job never ran")
			}
			same(t, "gofi runs", w.runs[len(w.runs)-3:], []string{"Song 1", "Song 2", "Song 3"})
			same(t, "states", states(first, second, third), []string{"complete", "complete", "complete"})
		})
	}
}

// What the page and the phone read about a job, by name.
func TestAHeldJobSaysOnTheWireWhyItWaitsAndUntilWhen(t *testing.T) {
	w := newWorld(t)
	w.got = pausedUntil("deezer", noon.Add(time.Hour))
	w.add(deezer(1))
	w.work()
	held := []string{"reason", "provider", "attempt", "retry_at", "deadline", "held_since"}
	wire := func() map[string]any {
		t.Helper()
		r := request(w.s, "GET", "/api/jobs", "", "Bearer "+w.s.token, "", "")
		var list []map[string]any
		if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &list) != nil || len(list) != 1 {
			t.Fatalf("job list: %d %s", r.Code, r.Body.String())
		}
		got := map[string]any{"status": list[0]["status"]}
		for _, name := range held {
			if value, ok := list[0][name]; ok {
				got[name] = value
			}
		}
		return got
	}
	same(t, "a held job", wire(), map[string]any{"status": "retry_wait", "reason": "rate_limited", "provider": "deezer", "attempt": float64(1),
		"retry_at": "2026-12-06T13:00:00Z", "deadline": true, "held_since": "2026-12-06T12:00:00Z"})
	// A job that waits for nothing says nothing about waiting.
	w.got = w.ok
	w.pass(time.Hour)
	w.work()
	same(t, "a finished job", wire(), map[string]any{"status": "complete"})
}

func TestAJobThatNeedsASignInSaysSoEvenWhenItsOtherProviderOnlyNeedsTime(t *testing.T) {
	w := newWorld(t)
	w.answer["deezer"] = map[string]any{"status": "transport_error"}
	w.answer["spotify"] = map[string]any{"status": "reauth_required"}
	j := w.add(spotifyLink)
	w.work()
	same(t, "state", []string{j.Status, j.Provider}, []string{"needs_auth", "spotify"})
}

// A sign-in comes first whatever the times are: it is the one that needs the
// person.
func TestAJobThatNeedsASignInSaysSoEvenWhenItsOtherWaitIsLonger(t *testing.T) {
	w := newWorld(t)
	w.got = pausedUntil("spotify", noon.Add(time.Hour))
	j := w.add(spotifyLink)
	w.work()
	same(t, "state", []string{j.Status, j.Provider}, []string{"retry_wait", "spotify"})
	// Six minutes later the Deezer session is gone. A Deezer link finds out.
	w.answer["deezer"] = map[string]any{"status": "invalid"}
	w.pass(6 * time.Minute)
	other := w.add(deezer(1))
	w.work()
	same(t, "the Deezer link", other.Status, "needs_auth")
	same(t, "the Spotify link", []string{j.Status, j.Provider}, []string{"needs_auth", "deezer"})
}

// The later wait can be the second account's.
func TestAJobBehindTwoWaitsWaitsForTheLaterOneWhicheverAccountItIs(t *testing.T) {
	w := newWorld(t)
	w.got = pausedUntil("spotify", noon.Add(time.Hour))
	j := w.add(spotifyLink)
	w.work()
	w.got = func(*Job, string) fetched { return fetched{code: failure.ExitNetwork} }
	w.add(deezer(1))
	w.work() // Deezer: first failed try, 30 s.
	same(t, "state", []string{j.Status, j.Provider}, []string{"retry_wait", "spotify"})
	if !j.RetryAt.Equal(noon.Add(time.Hour)) {
		t.Fatalf("next try at %v, want the later of the two waits", j.RetryAt)
	}
}

func TestAJobBehindTwoWaitsWaitsForTheLaterOne(t *testing.T) {
	w := newWorld(t)
	w.answer["deezer"] = map[string]any{"status": "transport_error"}
	w.answer["spotify"] = map[string]any{"status": "transport_error"}
	w.add(deezer(1))
	w.work() // Deezer: first failed try, 30 s.
	w.pass(30 * time.Second)
	w.work()   // Deezer: second failed try, 2 min.
	w.status() // A page load finds Spotify out of reach too: 30 s.
	j := w.add(spotifyLink)
	w.work()
	same(t, "state", []string{j.Status, j.Provider}, []string{"retry_wait", "deezer"})
	if !j.RetryAt.Equal(noon.Add(150 * time.Second)) {
		t.Fatalf("next try at %v, want the later of the two waits", j.RetryAt)
	}
}
