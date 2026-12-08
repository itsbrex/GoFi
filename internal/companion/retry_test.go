package companion

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/d-fi/GoFi/internal/failure"
)

// Trying a stopped job again by hand, and what a restart of the service does
// to the queue.

// retry presses Retry on a job, as the page does.
func (w *world) retry(j *Job) *httptest.ResponseRecorder {
	w.t.Helper()
	return request(w.s, "POST", "/api/jobs/"+j.ID+"/retry", "{}", "Bearer "+w.s.token, "", "1")
}

func (w *world) cancel(j *Job) {
	w.t.Helper()
	if r := request(w.s, "POST", "/api/jobs/"+j.ID+"/cancel", "{}", "Bearer "+w.s.token, "", "1"); r.Code != 200 {
		w.t.Fatalf("cancel refused: %d", r.Code)
	}
}

// job finds a job again after a restart.
func (w *world) job(id string) *Job {
	w.t.Helper()
	w.s.mu.Lock()
	defer w.s.mu.Unlock()
	for _, j := range w.s.jobs {
		if j.ID == id {
			return j
		}
	}
	w.t.Fatalf("job %s is gone", id)
	return nil
}

// picture is everything about a job that a retry could change.
func picture(j *Job) []any {
	return []any{j.Status, j.Reason, j.Message, j.Provider, j.Attempt, j.RetryAt, j.Deadline, j.HeldSince, j.UpdatedAt}
}

func (w *world) gatesNow() map[string]gate {
	w.s.authMu.Lock()
	defer w.s.authMu.Unlock()
	out := map[string]gate{}
	for name, g := range w.s.gates {
		out[name] = *g
	}
	return out
}

func wait(t *testing.T, what string, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal(what)
	}
}

var (
	interruptedRun = func(*Job, string) fetched { return fetched{code: failure.ExitInterrupted} }
	unreachedRun   = func(*Job, string) fetched { return fetched{code: failure.ExitNetwork} }
)

// FI-10: the service stops with one job running and two queued.
func TestFI10ARestartKeepsQueuedJobsAndARetryDownloadsNothingTwice(t *testing.T) {
	w := newWorld(t)
	album := w.add("https://www.deezer.com/album/77", "First", "Second")
	b, c := w.add(deezer(2)), w.add(deezer(3))
	// The service dies when gofi has saved the first of the album's two tracks.
	file := filepath.Join(w.s.cfg.StateDir, "jobs.json")
	var atDeath []byte
	var stages []string
	w.got = func(_ *Job, stage string) fetched {
		stages = append(stages, stage)
		if e := os.WriteFile(filepath.Join(stage, "Artist - First.flac"), []byte("fLaC fixture"), 0600); e != nil {
			t.Error(e)
		}
		w.saved = append(w.saved, "First")
		atDeath, _ = os.ReadFile(file)
		return fetched{code: failure.ExitSignal}
	}
	w.s.step()
	if e := os.WriteFile(file, atDeath, 0600); e != nil {
		t.Fatal(e)
	}
	w.got = func(j *Job, stage string) fetched { stages = append(stages, stage); return w.ok(j, stage) }
	restart(t, w)
	album, b, c = w.job(album.ID), w.job(b.ID), w.job(c.ID)
	same(t, "states after the restart", states(album, b, c), []string{"interrupted", "queued", "queued"})
	same(t, "why the album stopped", album.Reason, "service_restarted")
	// The queued jobs run by themselves, oldest first. The album waits for the person.
	w.work()
	same(t, "gofi runs", w.runs, []string{"Album 77", "Song 2", "Song 3"})
	same(t, "states", states(album, b, c), []string{"interrupted", "complete", "complete"})
	// Retry continues the album in its own folder: the finished track is not fetched again.
	same(t, "retry", w.retry(album).Code, 200)
	w.work()
	same(t, "the album", []any{album.Status, album.Matched, len(w.s.jobs)}, []any{"complete", 2, 3})
	same(t, "downloaded tracks", w.saved, []string{"First", "Song 2", "Song 3", "Second"})
	same(t, "the album's folder is used again", []bool{len(stages) == 4, stages[0] == stages[len(stages)-1]}, []bool{true, true})
}

// The worker of a started service takes the queue up without being told.
func TestAStartedServiceRunsWhatWasQueuedBeforeItStopped(t *testing.T) {
	w := newWorld(t)
	j := w.add(deezer(1))
	restart(t, w)
	w.start()
	w.until(w.job(j.ID), "complete")
}

// B20: Retry tapped twice, or tapped again because the answer was lost, is
// one job and one more run.
func TestTwoRetryTapsAreOneJobAndOneRun(t *testing.T) {
	w := newWorld(t)
	w.got = interruptedRun
	j := w.add(deezer(1))
	w.work()
	same(t, "state", j.Status, "interrupted")
	w.got = w.ok
	var answers []any
	for range 2 {
		r := w.retry(j)
		var out map[string]any
		_ = json.Unmarshal(r.Body.Bytes(), &out)
		answers = append(answers, r.Code, out["id"], out["key"], out["status"])
	}
	same(t, "answers", answers, []any{200, j.ID, j.Key, "queued", 200, j.ID, j.Key, "queued"})
	w.work()
	same(t, "gofi runs", w.runs, []string{"Song 1", "Song 1"})
	same(t, "the job", []any{j.Status, len(w.s.jobs)}, []any{"complete", 1})
	// A tap that arrives after the end changes nothing either.
	same(t, "late tap", w.retry(j).Code, 200)
	w.work()
	same(t, "gofi runs after the late tap", len(w.runs), 2)
}

// A job that is still to be done, or done, needs no retry: the answer is the
// job as it is. No gate moves and nobody is asked.
func TestRetryLeavesAJobAloneThatIsStillToBeDoneOrDone(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reach func(w *world) *Job
		want  string
	}{
		{"queued", func(w *world) *Job { return w.add(deezer(1)) }, "queued"},
		{"waiting for the next try", func(w *world) *Job { w.got = unreachedRun; j := w.add(deezer(1)); w.work(); return j }, "retry_wait"},
		{"waiting for a sign-in", func(w *world) *Job {
			w.answer["deezer"] = map[string]any{"status": "invalid"}
			j := w.add(deezer(1))
			w.work()
			return j
		}, "needs_auth"},
		{"complete", func(w *world) *Job { j := w.add(deezer(1)); w.work(); return j }, "complete"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			j := tc.reach(w)
			same(t, "state", j.Status, tc.want)
			before, gates, asked, ran := picture(j), w.gatesNow(), len(w.calls()), len(w.runs)
			r := w.retry(j)
			same(t, "answer", r.Code, 200)
			same(t, "the job", picture(j), before)
			same(t, "the gates", w.gatesNow(), gates)
			if tc.want == "queued" {
				return
			}
			w.work()
			same(t, "helper and gofi runs", []int{len(w.calls()), len(w.runs)}, []int{asked, ran})
			same(t, "the job after the worker looked", picture(j), before)
		})
	}
	w := newWorld(t)
	r := request(w.s, "POST", "/api/jobs/"+strings.Repeat("0", 32)+"/retry", "{}", "Bearer "+w.s.token, "", "1")
	same(t, "answer for a job that does not exist", r.Code, 404)
}

func TestRetryLeavesARunningJobAlone(t *testing.T) {
	w := newWorld(t)
	entered, release := make(chan struct{}), make(chan struct{})
	w.got = func(j *Job, stage string) fetched { close(entered); <-release; return w.ok(j, stage) }
	j := w.add(deezer(1))
	done := make(chan struct{})
	go func() { w.s.step(); close(done) }()
	wait(t, "gofi never started", entered)
	r := w.retry(j)
	var out map[string]any
	_ = json.Unmarshal(r.Body.Bytes(), &out)
	same(t, "answer", []any{r.Code, out["status"]}, []any{200, "running"})
	close(release)
	wait(t, "the run never ended", done)
	w.work()
	same(t, "the job", []any{j.Status, len(w.runs)}, []any{"complete", 1})
}

func TestRetryPutsEveryStoppedJobBackInTheQueue(t *testing.T) {
	for _, tc := range []struct {
		state string
		stop  func(w *world, j *Job)
	}{
		{"interrupted", func(w *world, _ *Job) { w.got = interruptedRun; w.work() }},
		{"failed", func(w *world, _ *Job) {
			w.got = func(*Job, string) fetched { return fetched{code: failure.ExitConfiguration} }
			w.work()
		}},
		{"needs_review", func(w *world, _ *Job) {
			w.got = func(*Job, string) fetched { return fetched{code: failure.ExitPartial} }
			w.work()
		}},
		{"blocked", func(w *world, _ *Job) {
			// The music folder cannot be opened, then it can again.
			if e := os.Remove(w.s.cfg.CloudRoot); e != nil {
				w.t.Fatal(e)
			}
			w.work()
			if e := os.Mkdir(w.s.cfg.CloudRoot, 0700); e != nil {
				w.t.Fatal(e)
			}
		}},
		{"canceled", func(w *world, j *Job) { w.cancel(j) }},
	} {
		t.Run(tc.state, func(t *testing.T) {
			w := newWorld(t)
			j := w.add(deezer(1))
			tc.stop(w, j)
			same(t, "state", j.Status, tc.state)
			w.got = w.ok
			ran := len(w.runs)
			select {
			case <-w.s.wake:
			default:
			}
			r := w.retry(j)
			var out map[string]any
			_ = json.Unmarshal(r.Body.Bytes(), &out)
			same(t, "answer", []any{r.Code, out["id"], out["status"]}, []any{200, j.ID, "queued"})
			same(t, "the job", []any{j.Status, j.Reason, j.Message}, []any{"queued", "", "Waiting for your Mac"})
			same(t, "the job file", states(w.onDisk()...), []string{"queued"})
			select {
			case <-w.s.wake:
			default:
				t.Fatal("the worker was not woken")
			}
			w.work()
			same(t, "after the run", []any{j.Status, len(w.runs) - ran, len(w.s.jobs)}, []any{"complete", 1, 1})
		})
	}
}

// A retry puts the job back in line. It opens no gate: the job waits for the
// provider like every other job, and the oldest still tries first.
func TestARetriedJobWaitsBehindAClosedGateLikeTheOthers(t *testing.T) {
	for _, tc := range []struct {
		name string
		fail func(*Job, string) fetched
		wait time.Duration
	}{
		{"a wait for the next try", unreachedRun, 30 * time.Second},
		{"a pause the provider asked for", pausedUntil("deezer", noon.Add(time.Hour)), time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			w.got = tc.fail
			first, second := w.add(deezer(1)), w.add(deezer(2))
			w.work()
			w.cancel(second)
			w.got = w.ok
			asked := len(w.calls())
			same(t, "retry", w.retry(second).Code, 200)
			w.work()
			same(t, "states", states(first, second), []string{"retry_wait", "retry_wait"})
			w.pass(tc.wait - time.Second)
			w.work()
			same(t, "gofi runs before the gate is due", w.runs, []string{"Song 1"})
			same(t, "helper runs before the gate is due", len(w.calls()), asked)
			w.pass(time.Second)
			w.work()
			same(t, "gofi runs", w.runs, []string{"Song 1", "Song 1", "Song 2"})
			same(t, "states", states(first, second), []string{"complete", "complete"})
		})
	}
}

// FI-12, last part: a job that was given up after 24 hours is finished by a
// retry. While the provider is still away, a retry is one more try in the
// same slow rhythm, not a fresh start at 30 seconds.
func TestFI12AJobGivenUpAfter24HoursIsFinishedByARetry(t *testing.T) {
	w := newWorld(t)
	w.got = unreachedRun
	j := w.add(deezer(1))
	for ; j.Status != "interrupted"; w.pass(30 * time.Minute) {
		if w.at.Sub(noon) > 26*time.Hour {
			t.Fatal("the job was never given up")
		}
		w.work()
	}
	same(t, "why it was given up", j.Reason, "retries_exhausted")
	same(t, "retry", w.retry(j).Code, 200)
	ran := len(w.runs)
	w.work()
	same(t, "the retry tried once", len(w.runs)-ran, 1)
	same(t, "state", []string{j.Status, j.Reason}, []string{"retry_wait", "network"})
	if j.RetryAt == nil || !j.RetryAt.Equal(w.at.Add(30*time.Minute)) || j.HeldSince == nil || !j.HeldSince.Equal(w.at) {
		t.Fatalf("next try %v, failing since %v; want half an hour from %v and a new 24 hours", j.RetryAt, j.HeldSince, w.at)
	}
	w.got = w.ok
	w.pass(30 * time.Minute)
	w.work()
	same(t, "state once Deezer is back", j.Status, "complete")
}

func TestAJobCanBeRetriedByHandOncePerMinute(t *testing.T) {
	w := newWorld(t)
	w.got = interruptedRun
	j := w.add(deezer(1))
	w.work()
	same(t, "first retry", w.retry(j).Code, 200)
	w.work()
	same(t, "state", j.Status, "interrupted")
	w.pass(59 * time.Second)
	before := picture(j)
	r := w.retry(j)
	same(t, "second retry within the minute", r.Code, 429)
	if !strings.Contains(r.Body.String(), "minute") {
		t.Fatalf("the refusal does not say when to come back: %s", r.Body.String())
	}
	same(t, "the job", picture(j), before)
	w.pass(time.Second)
	same(t, "retry after a minute", w.retry(j).Code, 200)
	w.work()
	same(t, "gofi runs", len(w.runs), 3)
}

func TestARetryDoesNotGoPastAFullQueue(t *testing.T) {
	w := newWorld(t)
	w.got = interruptedRun
	stopped := w.add(deezer(1))
	w.work()
	same(t, "one retry", w.retry(stopped).Code, 200)
	w.work()
	w.pass(time.Minute)
	w.got = w.ok
	for n := 2; n <= 11; n++ {
		w.add(deezer(n))
	}
	before := picture(stopped)
	same(t, "retry with ten jobs waiting", w.retry(stopped).Code, 429)
	same(t, "the job", picture(stopped), before)
	w.work()
	// There is room again, and the refused retry did not count as one.
	same(t, "retry with room", w.retry(stopped).Code, 200)
	w.work()
	same(t, "state", stopped.Status, "complete")
}

// The job that is running takes one of the ten places.
func TestTheRunningJobCountsTowardsTheTenPlaces(t *testing.T) {
	w := newWorld(t)
	entered, release := make(chan struct{}), make(chan struct{})
	w.got = func(j *Job, stage string) fetched { close(entered); <-release; return w.ok(j, stage) }
	for n := 1; n <= 10; n++ {
		w.add(deezer(n))
	}
	done := make(chan struct{})
	go func() { w.s.step(); close(done) }()
	wait(t, "gofi never started", entered)
	same(t, "an eleventh request while one runs and nine wait", w.post(deezer(11)), 429)
	close(release)
	wait(t, "the run never ended", done)
	same(t, "a request once that one is done", w.post(deezer(12)), 202)
}

// Only the page's own request retries a job: a link or a picture on another
// page cannot.
func TestOnlyAChangeRequestFromThePageRetriesAJob(t *testing.T) {
	w := newWorld(t)
	w.got = interruptedRun
	j := w.add(deezer(1))
	w.work()
	before := picture(j)
	path := "/api/jobs/" + j.ID + "/retry"
	same(t, "a plain GET", request(w.s, "GET", path, "", "Bearer "+w.s.token, "", "").Code, 404)
	same(t, "a POST without the page's mark", request(w.s, "POST", path, "{}", "Bearer "+w.s.token, "", "").Code, 403)
	same(t, "the job", picture(j), before)
}

// A canceled run takes a moment to stop. Until it has, the job cannot start
// again: the old run would end the new one.
func TestARetryWaitsUntilTheCanceledRunHasStopped(t *testing.T) {
	w := newWorld(t)
	entered, release := make(chan struct{}), make(chan struct{})
	w.got = func(*Job, string) fetched {
		close(entered)
		<-release
		return fetched{code: failure.ExitSignal}
	}
	j := w.add(deezer(1))
	done := make(chan struct{})
	go func() { w.s.step(); close(done) }()
	wait(t, "gofi never started", entered)
	w.cancel(j)
	r := w.retry(j)
	var out map[string]any
	_ = json.Unmarshal(r.Body.Bytes(), &out)
	same(t, "retry while gofi is still stopping", r.Code, 409)
	if text, _ := out["error"].(string); !strings.Contains(text, "stopping") {
		t.Fatalf("the refusal does not say why: %v", out)
	}
	close(release)
	wait(t, "the run never ended", done)
	same(t, "state once it stopped", j.Status, "canceled")
	w.got = w.ok
	same(t, "retry afterwards", w.retry(j).Code, 200)
	w.work()
	same(t, "the job", []any{j.Status, len(w.runs)}, []any{"complete", 2})
}

// A retry that cannot be written down did not happen.
func TestARetryThatCannotBeSavedStartsNothing(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write anywhere")
	}
	w := newWorld(t)
	w.got = interruptedRun
	j := w.add(deezer(1))
	w.work()
	before := picture(j)
	if e := os.Chmod(w.s.cfg.StateDir, 0500); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = os.Chmod(w.s.cfg.StateDir, 0700) })
	r := w.retry(j)
	same(t, "answer", r.Code, 422)
	if !strings.Contains(r.Body.String(), "Nothing was started") {
		t.Fatalf("the refusal does not say that nothing happened: %s", r.Body.String())
	}
	same(t, "the job", picture(j), before)
	same(t, "the worker finds something to run", w.s.step(), false)
	if e := os.Chmod(w.s.cfg.StateDir, 0700); e != nil {
		t.Fatal(e)
	}
	// The refused retry did not count as one.
	same(t, "retry once the folder can be written", w.retry(j).Code, 200)
}

// G1, web half: the page must be able to tell "preview this again" from any
// other refusal, so it can preview by itself and send the same request again.
func TestARequestWithoutAFreshPreviewSaysSoInAWayThePageCanRead(t *testing.T) {
	s := testServer(t)
	r := request(s, "POST", "/api/jobs", `{"url":"https://www.deezer.com/track/5","key":"1234567890123456"}`, "Bearer "+s.token, "", "1")
	var out map[string]string
	if r.Code != 422 || json.Unmarshal(r.Body.Bytes(), &out) != nil || out["code"] != "preview_required" || out["error"] == "" {
		t.Fatalf("%d %s", r.Code, r.Body.String())
	}
}
