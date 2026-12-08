package companion

import (
	"context"
	"testing"
	"time"

	"github.com/d-fi/GoFi/internal/failure"
)

// Who may ask the sign-in helper, when, and with or without the one recovery.

func TestAnyOtherAnswerIsReusedForTenSeconds(t *testing.T) {
	w := newWorld(t)
	w.answer["deezer"] = map[string]any{"status": "configuration_error"}
	w.add(deezer(1))
	w.work()
	w.pass(9 * time.Second)
	w.add(deezer(2))
	w.work()
	same(t, "helper runs within ten seconds", len(w.calls()), 1)
	w.pass(2 * time.Second)
	w.add(deezer(3))
	w.work()
	same(t, "helper runs after ten seconds", len(w.calls()), 2)
}

func TestThePageAsksOnlyTheProviderWhoseAnswerIsDue(t *testing.T) {
	w := newWorld(t)
	w.answer["deezer"] = map[string]any{"status": "invalid"}
	w.status() // Noon: both are asked. Deezer needs a sign-in: its gate closes for 15 minutes.
	w.pass(6 * time.Minute)
	w.status() // Spotify's five minutes are over. Deezer is left alone.
	w.pass(5 * time.Minute)
	w.status() // The same again.
	w.pass(4 * time.Minute)
	w.status() // 15 minutes: Deezer's probe is due. Spotify's answer is four minutes old.
	same(t, "helper runs", w.calls(), []string{"deezer,spotify", "spotify", "spotify", "deezer"})
}

func TestCheckConnectionsAlwaysAsksAndMayRecover(t *testing.T) {
	w := newWorld(t)
	w.status()
	w.check()
	same(t, "helper runs", w.calls(), []string{"deezer,spotify", "deezer+recover,spotify+recover"})
}

// Pressed again while the first check is still at work: no second run.
func TestCheckConnectionsPressedTwiceRunsTheHelperOnce(t *testing.T) {
	w := newWorld(t)
	ask := w.s.ask
	entered, release := make(chan struct{}, 4), make(chan struct{})
	w.s.ask = func(ctx context.Context, recover, want []string) map[string]any {
		entered <- struct{}{}
		<-release
		return ask(ctx, recover, want)
	}
	press := func() {
		t.Helper()
		if r := request(w.s, "POST", "/api/auth/check", "{}", "Bearer "+w.s.token, "", "1"); r.Code != 202 {
			t.Fatal(r.Code)
		}
	}
	press()
	select {
	case <-entered: // The helper is at work.
	case <-time.After(5 * time.Second):
		t.Fatal("the check never started")
	}
	press()
	w.s.authMu.Lock()
	done := w.s.authDone // The check the page is told to wait for.
	w.s.authMu.Unlock()
	close(release)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the check never finished")
	}
	same(t, "helper runs", w.calls(), []string{"deezer+recover,spotify+recover"})
}

func TestAJobRightAfterAPageLoadStillGetsTheOneRecovery(t *testing.T) {
	w := newWorld(t)
	w.answer["deezer"] = map[string]any{"status": "invalid"}
	w.status()
	j := w.add(deezer(1))
	w.work()
	same(t, "helper runs", w.calls(), []string{"deezer,spotify", "deezer+recover"})
	same(t, "state", j.Status, "needs_auth")
	same(t, "downloads started", len(w.runs), 0)
}

// The worker never picks a job whose gate is closed. Should the gate close
// just after the job was picked, the check still leaves the provider alone.
func TestACheckForAJobNeverAsksAProviderWhoseGateIsClosed(t *testing.T) {
	w := newWorld(t)
	w.got = pausedUntil("deezer", noon.Add(time.Hour))
	w.add(deezer(1))
	w.work()
	w.pass(10 * time.Minute) // The last answer is too old to reuse.
	w.s.checkAuth(context.Background(), []string{"deezer"}, checkJob)
	same(t, "helper runs", w.calls(), []string{"deezer+recover"})
}

func TestCheckConnectionsLetsAJobThatWaitsForItsNextTryRunAtOnce(t *testing.T) {
	w := newWorld(t)
	w.got = func(*Job, string) fetched { return fetched{code: failure.ExitNetwork} }
	j := w.add(deezer(1))
	w.work()
	same(t, "state", j.Status, "retry_wait")
	w.got = w.ok
	w.check()
	w.work()
	same(t, "state after the check", j.Status, "complete")
}

// The person signed in again: what went wrong before is over. A sign-in
// problem after that is a first one, with its own recovery.
func TestCheckConnectionsThatFindsASignInClearsALatchADownloadClosed(t *testing.T) {
	w := newWorld(t)
	w.got = func(*Job, string) fetched { return refused("deezer") }
	j := w.add(deezer(1))
	w.work()
	same(t, "gofi runs before the check", len(w.runs), 2)
	w.check()
	w.work()
	same(t, "helper runs", w.calls(), []string{"deezer+recover", "deezer+recover", "deezer+recover,spotify+recover", "deezer+recover"})
	same(t, "gofi runs", len(w.runs), 4)
	same(t, "state", j.Status, "needs_auth")
}

// Without the person, a latch that a download closed keeps its memory: the
// helper may see the problem for a while and then not see it any more.
func TestALatchADownloadClosedRemembersItsRecoveryWhateverTheHelperSaysLater(t *testing.T) {
	w := newWorld(t)
	w.got = func(*Job, string) fetched { return refused("deezer") }
	w.add(deezer(1))
	w.work()
	w.answer["deezer"] = map[string]any{"status": "invalid"}
	w.pass(15 * time.Minute)
	w.work()
	same(t, "gofi runs while the helper sees the problem", len(w.runs), 2)
	w.answer["deezer"] = signedIn()
	w.pass(15 * time.Minute)
	w.work()
	same(t, "helper runs", w.calls(), []string{"deezer+recover", "deezer+recover", "deezer", "deezer"})
	same(t, "gofi runs", len(w.runs), 3)
}

// gofi does not always say which account it means. Then every account of the
// job is asked, and only one that has not had its recovery may recover.
func TestWhenGofiNamesNoProviderOnlyAProviderThatHasNotRecoveredMayRecover(t *testing.T) {
	w := newWorld(t)
	runs := 0
	w.got = func(*Job, string) fetched {
		runs++
		if runs <= 2 {
			return refused("deezer")
		}
		return refused("")
	}
	j := w.add(spotifyLink)
	w.work()
	same(t, "held by", []string{j.Status, j.Provider}, []string{"needs_auth", "deezer"})
	w.pass(15 * time.Minute)
	w.work()
	same(t, "helper runs", w.calls(), []string{
		"deezer+recover,spotify+recover", "deezer+recover", // The first failure: Deezer's one recovery.
		"deezer,spotify+recover", "deezer,spotify+recover", // The probe, then a failure nobody was named for.
	})
	same(t, "gofi runs", len(w.runs), 4)
}

func TestAfterSavingASessionThePageAsksDeezerAtOnce(t *testing.T) {
	w := newWorld(t)
	w.answer["deezer"] = map[string]any{"status": "invalid"}
	w.status()
	w.answer["deezer"] = signedIn()
	same(t, "saving a session", w.saveSession("authenticated"), 200)
	w.status()
	same(t, "helper runs", w.calls(), []string{"deezer,spotify", "deezer"})
}
