package companion

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/d-fi/GoFi/internal/failure"
)

// The plan's failure cases that need more than one step to show: a disk that
// is full when a request arrives or in the middle of a download, and a
// provider that names a time while several jobs wait and the service restarts.

// FI-11, when a request arrives: the job file cannot be written. The request
// gets no job and is told so, so the sender keeps it and sends it again.
func TestFI11ARequestThatCannotBeSavedStartsNothing(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write anywhere")
	}
	w := newWorld(t)
	if e := os.Chmod(w.s.cfg.StateDir, 0500); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = os.Chmod(w.s.cfg.StateDir, 0700) })
	same(t, "answer", w.post(deezer(1)), 422)
	// The sender still has the request and sends it again, with the same key.
	again := func() *httptest.ResponseRecorder {
		body := fmt.Sprintf(`{"url":%q,"key":"request-number-0001"}`, deezer(1))
		return request(w.s, "POST", "/api/jobs", body, "Bearer "+w.s.token, "", "1")
	}
	r := again()
	same(t, "answer to the same request", r.Code, 422)
	if !strings.Contains(r.Body.String(), "Nothing was started") {
		t.Fatalf("the refusal does not say that nothing happened: %s", r.Body.String())
	}
	w.s.mu.Lock()
	kept := len(w.s.jobs)
	w.s.mu.Unlock()
	same(t, "jobs the service holds", kept, 0)
	if b, _ := os.ReadFile(filepath.Join(w.s.cfg.StateDir, "jobs.json")); strings.Contains(string(b), "request-number-0001") {
		t.Fatalf("the job file holds the refused request: %s", b)
	}
	same(t, "the worker finds something to run", w.s.step(), false)
	same(t, "gofi runs", len(w.runs), 0)
	// There is room again: the same request is taken, once.
	if e := os.Chmod(w.s.cfg.StateDir, 0700); e != nil {
		t.Fatal(e)
	}
	same(t, "answer once the job file can be written", again().Code, 202)
	w.work()
	same(t, "the job file", states(w.onDisk()...), []string{"complete"})
	same(t, "gofi runs", w.runs, []string{"Song 1"})
}

// FI-11, in the middle of a download: the disk is full when gofi has saved the
// first of two tracks. The job stops and is kept, nothing tries again by
// itself, and one Retry finishes it once there is room.
func TestFI11AFullDiskKeepsTheJobAndARetryFinishesIt(t *testing.T) {
	w := newWorld(t)
	w.got = func(_ *Job, stage string) fetched {
		if e := os.WriteFile(filepath.Join(stage, "Artist - First.flac"), []byte("fLaC fixture"), 0600); e != nil {
			t.Error(e)
		}
		w.saved = append(w.saved, "First")
		return fetched{code: failure.ExitInterrupted, result: &gofiResult{Schema: 1, ExitCode: failure.ExitInterrupted, Reason: "disk_full"}}
	}
	j := w.add("https://www.deezer.com/album/77", "First", "Second")
	w.work()
	same(t, "state", []string{j.Status, j.Reason}, []string{"interrupted", "disk_full"})
	if !strings.Contains(j.Message, "out of disk space") || !strings.Contains(j.Message, "retry") {
		t.Fatalf("the person reads %q, want the full disk and what to do", j.Message)
	}
	// Two days pass. The job waits for the person; the request is still there.
	w.got = w.ok
	w.pass(48 * time.Hour)
	w.work()
	same(t, "gofi runs without the person", len(w.runs), 1)
	same(t, "the job file", states(w.onDisk()...), []string{"interrupted"})
	// Room is free again. One Retry finishes the job; the saved track is not fetched again.
	same(t, "retry", w.retry(j).Code, 200)
	w.work()
	same(t, "the job", []any{j.Status, j.Matched, len(w.s.jobs), len(w.runs)}, []any{"complete", 2, 1, 2})
	same(t, "downloaded tracks", w.saved, []string{"First", "Second"})
}

// deezerAsks counts the runs of the sign-in helper that asked Deezer.
func deezerAsks(w *world) int {
	n := 0
	for _, call := range w.calls() {
		if strings.Contains(call, "deezer") {
			n++
		}
	}
	return n
}

// FI-20: Deezer asks for a pause of an hour and, when asked again, for two
// more hours. Three jobs wait, the page is open the whole time, and the
// service restarts ten minutes in.
func TestFI20ThreeJobsWaitOutAProviderDeadlineAcrossARestart(t *testing.T) {
	w := newWorld(t)
	first := noon.Add(time.Hour)
	w.got = pausedUntil("deezer", first)
	a, b, c := w.add(deezer(1)), w.add(deezer(2)), w.add(deezer(3))
	w.work()
	same(t, "gofi runs", w.runs, []string{"Song 1"})

	// held: every job says, to the page too, that it waits for the time Deezer named.
	held := func(deadline time.Time) {
		t.Helper()
		list := listed(t, w.list(""))
		same(t, "jobs listed", len(list), 3)
		for _, entry := range list {
			at, e := time.Parse(time.RFC3339, fmt.Sprint(entry["retry_at"]))
			if entry["status"] != "retry_wait" || entry["deadline"] != true || e != nil || at.Before(deadline) {
				t.Fatalf("%v after noon a job says: %v, next try %v, the provider's own time: %v; want it to wait until %v",
					w.at.Sub(noon), entry["status"], entry["retry_at"], entry["deadline"], deadline)
			}
		}
	}
	// quiet lets the time pass, five minutes at a step. At every step the page
	// loads, previews a Deezer link by itself, and the worker looks. Deezer
	// must not hear a thing.
	quiet := func(to, deadline time.Time) {
		t.Helper()
		asked, ran, previews := deezerAsks(w), len(w.runs), 0
		w.s.getJSON = func(context.Context, string, string) (map[string]any, error) { previews++; return deezerSong, nil }
		for {
			w.status()
			if r := askPreview(w, deezer(9)); r.Code != 429 {
				t.Fatalf("%v after noon a preview of a Deezer link is answered %d %s", w.at.Sub(noon), r.Code, r.Body.String())
			}
			w.work()
			same(t, "what reached Deezer by "+w.at.Sub(noon).String()+" (helper runs, gofi runs, preview requests)", []int{deezerAsks(w), len(w.runs), previews}, []int{asked, ran, 0})
			held(deadline)
			if !w.at.Before(to) {
				return
			}
			w.pass(min(5*time.Minute, to.Sub(w.at)))
		}
	}

	quiet(noon.Add(10*time.Minute), first)
	restart(t, w)
	quiet(first.Add(-time.Second), first)

	// The hour is over. One job asks, alone, and is told to wait two more hours.
	second := first.Add(2 * time.Hour)
	w.got = pausedUntil("deezer", second)
	w.pass(time.Second)
	asked := deezerAsks(w)
	w.work()
	same(t, "gofi runs when the hour is over", w.runs, []string{"Song 1", "Song 1"})
	if more := deezerAsks(w) - asked; more > 1 {
		t.Fatalf("%d helper runs for one try", more)
	}
	quiet(second.Add(-time.Second), second)

	// That time is over too. One try works, and the rest follow in order.
	w.got = w.ok
	w.pass(time.Second)
	w.work()
	same(t, "gofi runs", w.runs, []string{"Song 1", "Song 1", "Song 1", "Song 2", "Song 3"})
	same(t, "saved in order", w.saved, []string{"Song 1", "Song 2", "Song 3"})
	same(t, "states", states(w.job(a.ID), w.job(b.ID), w.job(c.ID)), []string{"complete", "complete", "complete"})
}
