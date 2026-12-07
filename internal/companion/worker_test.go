package companion

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/d-fi/GoFi/internal/failure"
)

// What the worker does around a cancel and around a restart of the service.

// A cancel can land at any moment: just as the worker picks the job, says
// what it is doing, makes it wait or ends it.
func TestACanceledJobStaysCanceledWhateverLandsAfterwards(t *testing.T) {
	w := newWorld(t)
	w.got = func(*Job, string) fetched { return fetched{code: failure.ExitNetwork} }
	w.add(deezer(1))
	w.work() // Deezer's gate is closed now.
	j := w.add(deezer(2))
	w.work()
	if r := request(w.s, "POST", "/api/jobs/"+j.ID+"/cancel", "{}", "Bearer "+w.s.token, "", "1"); r.Code != 200 {
		t.Fatal(r.Code)
	}
	w.s.runJob(j)
	w.s.update(j, "running", "Downloading FLAC on your Mac")
	w.s.hold(j)
	w.s.end(j, "failed", "", "Could not create a download folder.")
	same(t, "state", j.Status, "canceled")
	same(t, "gofi runs", len(w.runs), 1)
}

// Cancel stops what is still to be done. A job at rest stays as it is: its
// state, what the person reads, and the time its folder is kept from.
func TestCancelLeavesAJobAtRestAsItIs(t *testing.T) {
	for state, run := range map[string]func(*Job, string) fetched{"complete": nil, "interrupted": interruptedRun} {
		t.Run(state, func(t *testing.T) {
			w := newWorld(t)
			if run != nil {
				w.got = run
			}
			j := w.add(deezer(1))
			w.work()
			same(t, "state", j.Status, state)
			before := picture(j)
			w.cancel(j)
			same(t, "the job", picture(j), before)
			same(t, "the job file", states(w.onDisk()...), []string{state})
		})
	}
}

// The page shows when a job last changed. Progress, starting to wait and
// coming to rest each move that time.
func TestEveryChangeOfAJobMovesItsChangeTime(t *testing.T) {
	w := newWorld(t)
	var during time.Time
	w.got = func(j *Job, _ string) fetched {
		w.s.mu.Lock()
		during = j.UpdatedAt
		w.s.mu.Unlock()
		return fetched{code: failure.ExitNetwork}
	}
	ran := w.add(deezer(1))
	w.work()
	if !during.After(ran.CreatedAt) {
		t.Fatal("progress did not move the change time")
	}
	held := w.add(deezer(2)) // It never runs: Deezer's gate is closed.
	w.work()
	same(t, "state", held.Status, "retry_wait")
	if !held.UpdatedAt.After(held.CreatedAt) {
		t.Fatal("starting to wait did not move the change time")
	}
	rested := w.add(deezer(3))
	if r := request(w.s, "POST", "/api/jobs/"+rested.ID+"/cancel", "{}", "Bearer "+w.s.token, "", "1"); r.Code != 200 {
		t.Fatal(r.Code)
	}
	if !rested.UpdatedAt.After(rested.CreatedAt) {
		t.Fatal("coming to rest did not move the change time")
	}
}

// How a job ended is in its file at once: a restart right after shows the same.
func TestTheEndOfAJobIsSavedAtOnce(t *testing.T) {
	w := newWorld(t)
	w.add(deezer(1))
	w.work()
	same(t, "state in the job file", states(w.onDisk()...), []string{"complete"})
}

func restart(t *testing.T, w *world) {
	t.Helper()
	restarted, e := New(context.Background(), w.s.cfg)
	if e != nil {
		t.Fatal(e)
	}
	w.install(restarted)
}

func TestARestartKeepsWhatALatchADownloadClosedRemembers(t *testing.T) {
	w := newWorld(t)
	w.got = func(*Job, string) fetched { return refused("deezer") }
	w.add(deezer(1))
	w.work()
	restart(t, w)
	w.pass(15 * time.Minute)
	w.work()
	// The probe passes, gofi refuses again: no second recovery.
	same(t, "helper runs", w.calls(), []string{"deezer+recover", "deezer+recover", "deezer"})
	same(t, "gofi runs", len(w.runs), 3)
}

// Waiting for the next try uses up no recovery, with or without a restart in
// between: a session that turns out to be gone is still recovered once.
func TestAfterARestartAJobThatWaitedForItsNextTryStillGetsTheOneRecovery(t *testing.T) {
	w := newWorld(t)
	w.got = func(*Job, string) fetched { return fetched{code: failure.ExitNetwork} }
	w.add(deezer(1))
	w.work()
	restart(t, w)
	w.answer["deezer"] = map[string]any{"status": "invalid"}
	w.pass(30 * time.Second)
	w.work()
	same(t, "helper runs", w.calls(), []string{"deezer+recover", "deezer+recover"})
	same(t, "state", w.s.jobs[0].Status, "needs_auth")
}

func TestAfterARestartAProviderIsLeftAloneUntilTheLatestTimeAJobWaitsFor(t *testing.T) {
	w := newWorld(t)
	w.answer["deezer"] = map[string]any{"status": "invalid"}
	a := w.add(deezer(1))
	w.add(deezer(2))
	w.work()
	// The service stopped while the list was half written: the older job still shows an earlier time.
	early := noon.Add(5 * time.Minute)
	w.s.mu.Lock()
	a.RetryAt = &early
	e := w.s.saveLocked()
	w.s.mu.Unlock()
	if e != nil {
		t.Fatal(e)
	}
	restart(t, w)
	w.pass(10 * time.Minute)
	w.work()
	same(t, "helper runs before the later time", w.calls(), []string{"deezer+recover"})
	w.pass(5 * time.Minute)
	w.work()
	same(t, "helper runs", w.calls(), []string{"deezer+recover", "deezer"})
}

// A list written by hand, or by a build to come, may lack what a gate needs.
func TestAWaitingJobSavedWithoutItsGateIsSimplyTriedAgain(t *testing.T) {
	for name, gate := range map[string]string{"nothing about its gate": ``, "a provider but no time": `"provider":"deezer","reason":"network","attempt":2,`} {
		t.Run(name, func(t *testing.T) {
			s := testServer(t)
			history := `[{"id":"0123456789abcdef0123456789abcdef","key":"request-number-0001","status":"retry_wait",` + gate + `
				"preview":{"source":{"service":"deezer","kind":"track","id":"1","url":"https://www.deezer.com/track/1"}}}]`
			if e := os.WriteFile(filepath.Join(s.cfg.StateDir, "jobs.json"), []byte(history), 0600); e != nil {
				t.Fatal(e)
			}
			restarted, e := New(context.Background(), s.cfg)
			if e != nil {
				t.Fatal(e)
			}
			restarted.mu.Lock()
			j, _ := restarted.next()
			restarted.mu.Unlock()
			// No gate holds it: it is in the queue again and it is the next to run.
			if j == nil || j.Status != "queued" {
				t.Fatalf("the job was not picked up: %+v", j)
			}
		})
	}
}

// A restart changes nothing about a wait: why the job waits, how often it
// has tried, and how long the next wait will be.
func TestARestartKeepsWhyAJobWaitsAndHowOftenItTried(t *testing.T) {
	w := newWorld(t)
	w.got = func(*Job, string) fetched { return fetched{code: failure.ExitNetwork} }
	w.add(deezer(1))
	w.work()
	w.pass(30 * time.Second)
	w.work() // The second failed try: two minutes.
	restart(t, w)
	w.work()
	j := w.s.jobs[0]
	same(t, "the wait after the restart", []any{j.Status, j.Reason, j.Attempt, j.Message}, []any{"retry_wait", "network", 2, "Deezer could not be reached."})
	w.pass(2 * time.Minute)
	w.work() // The third failed try: ten minutes.
	same(t, "tries", j.Attempt, 3)
	if j.RetryAt == nil || !j.RetryAt.Equal(w.at.Add(10*time.Minute)) {
		t.Fatalf("next try at %v, want ten minutes after the third failure", j.RetryAt)
	}
}

// Nor does it shorten a pause the provider asked for: the person's check
// still cannot end it.
func TestARestartKeepsAProviderDeadline(t *testing.T) {
	w := newWorld(t)
	deadline := noon.Add(time.Hour)
	w.got = pausedUntil("deezer", deadline)
	w.add(deezer(1))
	w.work()
	restart(t, w)
	w.got = w.ok
	w.pass(time.Minute)
	w.check()
	w.work()
	j := w.s.jobs[0]
	same(t, "gofi runs before the deadline", len(w.runs), 1)
	if !j.Deadline || j.RetryAt == nil || !j.RetryAt.Equal(deadline) {
		t.Fatalf("next try at %v (the provider's own time: %v), want the deadline", j.RetryAt, j.Deadline)
	}
	w.pass(time.Hour)
	w.work()
	same(t, "state after the deadline", j.Status, "complete")
}

// The same list, with a gate but without the count of failed tries.
func TestAWaitingJobSavedWithoutATryCountStartsWithTheFirstWait(t *testing.T) {
	w := newWorld(t)
	history := `[{"id":"0123456789abcdef0123456789abcdef","key":"request-number-0001","status":"retry_wait",
		"provider":"deezer","reason":"network","retry_at":"2026-12-06T12:00:00Z",
		"preview":{"source":{"service":"deezer","kind":"track","id":"1","url":"https://www.deezer.com/track/1"}}}]`
	if e := os.WriteFile(filepath.Join(w.s.cfg.StateDir, "jobs.json"), []byte(history), 0600); e != nil {
		t.Fatal(e)
	}
	restart(t, w)
	// The time is up. A page load looks first and cannot reach Deezer.
	w.answer["deezer"] = map[string]any{"status": "transport_error"}
	w.status()
	w.work()
	j := w.s.jobs[0]
	same(t, "state", []string{j.Status, j.Reason}, []string{"retry_wait", "network"})
	if j.RetryAt == nil || !j.RetryAt.Equal(noon.Add(30*time.Second)) {
		t.Fatalf("next try at %v, want 30 s after the page load", j.RetryAt)
	}
}

// The whole service, started the way the launcher starts it, with its own
// clock, its own helper program and its own way to run gofi. A job whose wait
// ended while the Mac was down is finished without anyone.
func TestAStartedServiceFinishesAWaitingJobByItself(t *testing.T) {
	python, e := exec.LookPath("python3")
	if e != nil {
		t.Skip("python3 unavailable")
	}
	w := newWorld(t) // For its folders and its stand-ins for flac, metaflac and the iCloud helper.
	cfg := w.s.cfg
	cfg.Addr, cfg.Python, cfg.AuthHelper = "127.0.0.1:0", python, filepath.Join(t.TempDir(), "fixture.py")
	write := func(path, text string) {
		t.Helper()
		if e := os.WriteFile(path, []byte(text), 0600); e != nil {
			t.Fatal(e)
		}
	}
	write(cfg.AuthHelper, "def prepare(repo, **kwargs): return {'deezer': {'status': 'authenticated', 'lossless': True}}, {}, 0\n")
	dir := gofiStandIn(t, w.s, "Flags:\n      --result-json string\n")
	write(filepath.Join(dir, "track.flac"), "fLaC fixture")
	write(filepath.Join(dir, "result.json"), `{"schema":1,"exit_code":0}`)
	history := filepath.Join(cfg.StateDir, "jobs.json")
	write(history, `[{"id":"0123456789abcdef0123456789abcdef","key":"request-number-0001","status":"retry_wait","total":1,
		"provider":"deezer","reason":"network","attempt":2,"retry_at":"2026-01-01T00:00:00Z",
		"preview":{"source":{"service":"deezer","kind":"track","id":"1","url":"https://www.deezer.com/track/1"},
			"title":"Song 1","tracks":[{"id":"1","title":"Song 1","artist":"Artist"}],"total":1}}]`)
	settings, e := json.Marshal(cfg)
	if e != nil {
		t.Fatal(e)
	}
	config := filepath.Join(t.TempDir(), "config.json")
	write(config, string(settings))

	ctx, stop := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() { ended <- Run(ctx, config) }()
	state := func() string {
		var jobs []Job
		b, _ := os.ReadFile(history)
		if json.Unmarshal(b, &jobs) != nil || len(jobs) != 1 {
			return "unreadable"
		}
		return jobs[0].Status + ": " + jobs[0].Message
	}
	for deadline := time.Now().Add(10 * time.Second); !strings.HasPrefix(state(), "complete"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			stop()
			t.Fatalf("the job is still %q", state())
		}
	}
	stop()
	select {
	case e := <-ended:
		if e != nil {
			t.Fatal(e)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the service did not stop")
	}
}
