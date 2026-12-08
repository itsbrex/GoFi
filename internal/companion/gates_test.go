package companion

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/d-fi/GoFi/internal/failure"
)

var noon = time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

// world is one companion service with a clock the test moves by hand, a
// counted sign-in helper and a stand-in for gofi.
type world struct {
	t      *testing.T
	s      *Server
	mu     sync.Mutex
	at     time.Time
	asks   []string                  // every helper run: "deezer", "deezer,spotify", with "+recover" after each provider that may recover
	answer map[string]map[string]any // what the helper says about each provider now
	runs   []string                  // the jobs handed to gofi, in order
	saved  []string                  // the tracks gofi really downloaded, in order
	got    func(j *Job, stage string) fetched
	ok     func(j *Job, stage string) fetched
	keys   int
}

func signedIn() map[string]any { return map[string]any{"status": "authenticated", "lossless": true} }
func deezer(n int) string      { return fmt.Sprintf("https://www.deezer.com/track/%d", n) }

func same(t *testing.T, what string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: got %v, want %v", what, got, want)
	}
}

func script(t *testing.T, name, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if e := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0700); e != nil {
		t.Fatal(e)
	}
	return path
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{t: t, at: noon}
	w.answer = map[string]map[string]any{"deezer": signedIn(), "spotify": {"status": "authenticated"}}
	w.ok = func(j *Job, stage string) fetched { w.download(j, stage); return fetched{code: failure.ExitOK} }
	w.got = w.ok
	w.install(testServer(t))
	if e := os.MkdirAll(w.s.cfg.CloudRoot, 0700); e != nil {
		t.Fatal(e)
	}
	return w
}

// install puts the hand clock, the counted helper and the stand-in for gofi
// into a service.
func (w *world) install(s *Server) {
	t := w.t
	w.s = s
	s.cfg.Flac = script(t, "flac", "exit 0\n")
	s.cfg.Metaflac = script(t, "metaflac", `for last; do :; done
name=$(basename "$last" .flac)
echo "ARTIST=${name%% - *}"
echo "TITLE=${name#* - }"
`)
	// finalize <file> <stage> <cloud folder>: file the track, leave a link behind.
	s.cfg.CloudHelper = script(t, "cloud-helper", `[ "$1" = finalize ] || exit 2
[ -L "$2" ] && exit 0
mkdir -p "$4" && mv "$2" "$4/" && ln -s "$4/$(basename "$2")" "$2"
`)
	s.now = func() time.Time { w.mu.Lock(); defer w.mu.Unlock(); return w.at }
	s.random = func() float64 { return 0.5 } // The middle of the ±20 %: every wait is exact.
	s.ask = func(_ context.Context, recover, want []string) map[string]any {
		w.mu.Lock()
		defer w.mu.Unlock()
		var call []string
		out := map[string]any{}
		for _, name := range want {
			out[name] = w.answer[name]
			if slices.Contains(recover, name) {
				name += "+recover"
			}
			call = append(call, name)
		}
		w.asks = append(w.asks, strings.Join(call, ","))
		return out
	}
	s.fetch = func(_ context.Context, j *Job, stage string) fetched {
		w.mu.Lock()
		w.runs = append(w.runs, j.Preview.Title)
		got := w.got
		w.mu.Unlock()
		return got(j, stage)
	}
}

// download stands in for gofi: like gofi it fetches only the tracks that are
// not in the folder yet.
func (w *world) download(j *Job, stage string) {
	for _, track := range j.Preview.Tracks {
		path := filepath.Join(stage, track.Artist+" - "+track.Title+".flac")
		if _, e := os.Lstat(path); e == nil {
			continue
		}
		if e := os.WriteFile(path, []byte("fLaC fixture"), 0600); e != nil {
			w.t.Error(e)
		}
		w.mu.Lock()
		w.saved = append(w.saved, track.Title)
		w.mu.Unlock()
	}
}

// add previews a link and asks for its download, as the page does. A link
// with track titles is an album of these tracks.
func (w *world) add(link string, tracks ...string) *Job {
	w.t.Helper()
	r := w.post(link, tracks...)
	if r != 202 {
		w.t.Fatalf("job refused: %d", r)
	}
	w.s.mu.Lock()
	defer w.s.mu.Unlock()
	return w.s.jobs[0]
}

func (w *world) post(link string, tracks ...string) int {
	w.t.Helper()
	source, e := parseSource(link)
	if e != nil {
		w.t.Fatal(e)
	}
	title := "Song " + source.ID
	p := Preview{Source: source, Title: title, Tracks: []Track{{ID: source.ID, Title: title, Artist: "Artist"}}, At: time.Now()}
	if len(tracks) > 0 {
		p.Title, p.Tracks = "Album "+source.ID, nil
		for _, track := range tracks {
			p.Tracks = append(p.Tracks, Track{ID: track, Title: track, Artist: "Artist"})
		}
	}
	p.Total = len(p.Tracks)
	w.s.mu.Lock()
	w.s.previews[source.URL] = p
	w.s.mu.Unlock()
	w.keys++
	body := fmt.Sprintf(`{"url":%q,"key":"request-number-%04d"}`, source.URL, w.keys)
	return request(w.s, "POST", "/api/jobs", body, "Bearer "+w.s.token, "", "1").Code
}

// work lets the worker do everything that is ready at this moment.
func (w *world) work() {
	w.t.Helper()
	for n := 0; w.s.step(); n++ {
		if n > 50 {
			w.t.Fatal("the worker never came to rest")
		}
	}
}

func (w *world) pass(d time.Duration) { w.mu.Lock(); w.at = w.at.Add(d); w.mu.Unlock() }

func (w *world) calls() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.asks...)
}

// status loads the page's status until no check is running, as the page does.
func (w *world) status() map[string]any {
	w.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		r := request(w.s, "GET", "/api/status", "", "Bearer "+w.s.token, "", "")
		var out struct {
			Auth     map[string]any `json:"auth"`
			Checking bool           `json:"checking"`
		}
		if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &out) != nil {
			w.t.Fatalf("status: %d %s", r.Code, r.Body.String())
		}
		if !out.Checking {
			return out.Auth
		}
		if time.Now().After(deadline) {
			w.t.Fatal("the sign-in check never finished")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// check presses Check connections and waits for the answer.
func (w *world) check() {
	w.t.Helper()
	if r := request(w.s, "POST", "/api/auth/check", "{}", "Bearer "+w.s.token, "", "1"); r.Code != 202 {
		w.t.Fatal(r.Code)
	}
	w.status()
}

// saveSession pastes a Deezer session into the page. A stand-in for
// gofi_auth.py says status about it.
func (w *world) saveSession(status string) int {
	w.t.Helper()
	python, e := exec.LookPath("python3")
	if e != nil {
		w.t.Skip("python3 unavailable")
	}
	w.s.cfg.Python = python
	w.s.cfg.AuthHelper = filepath.Join(w.t.TempDir(), "fixture.py")
	fixture := fmt.Sprintf("def probe(token): return {'status': %q, 'lossless': True}\ndef read_env(path): return b'', {}\ndef replace_arl(path, token, original): pass\n", status)
	if e := os.WriteFile(w.s.cfg.AuthHelper, []byte(fixture), 0600); e != nil {
		w.t.Fatal(e)
	}
	body := fmt.Sprintf(`{"token":%q}`, strings.Repeat("a", 192))
	return request(w.s, "POST", "/api/auth/deezer", body, "Bearer "+w.s.token, "", "1").Code
}

// realHelper makes the service run its real helper program, against a
// stand-in for gofi_auth.py that notes every call and says deezerStatus about
// Deezer. It returns a function that reads the notes.
func (w *world) realHelper(deezerStatus string) func() string {
	t := w.t
	t.Helper()
	python, e := exec.LookPath("python3")
	if e != nil {
		t.Skip("python3 unavailable")
	}
	w.s.ask = w.s.askHelper
	w.s.cfg.Python = python
	w.s.cfg.AuthHelper = filepath.Join(t.TempDir(), "fixture.py")
	log := filepath.Join(t.TempDir(), "calls")
	fixture := fmt.Sprintf(`def note(text):
 with open(%q, 'a') as f: f.write(text + '\n')
def prepare(repo, **kwargs):
 note('deezer recover=%%s' %% kwargs['refresh'])
 return {'deezer': {'status': %q}}, {}, 10
def command_state(*args):
 note('spotify')
 return {'status': 'authenticated'}
`, log, deezerStatus)
	if e = os.WriteFile(w.s.cfg.AuthHelper, []byte(fixture), 0600); e != nil {
		t.Fatal(e)
	}
	return func() string { b, _ := os.ReadFile(log); return string(b) }
}

// pausedUntil is a run of gofi that the provider answered with "come back at
// this time".
func pausedUntil(provider string, at time.Time) func(*Job, string) fetched {
	return func(*Job, string) fetched {
		return fetched{code: failure.ExitRateLimited, result: &gofiResult{Schema: 1, ExitCode: failure.ExitRateLimited, Provider: provider, RetryAfterAt: &at}}
	}
}

// refused is a run of gofi that the provider answered with "sign in first".
func refused(provider string) fetched {
	return fetched{code: failure.ExitAuthRequired, result: &gofiResult{Schema: 1, ExitCode: failure.ExitAuthRequired, Provider: provider}}
}

// start runs the real worker until the test ends.
func (w *world) start() {
	ctx, cancel := context.WithCancel(context.Background())
	w.s.ctx = ctx
	done := make(chan struct{})
	go func() { w.s.work(); close(done) }()
	w.t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			w.t.Error("the worker did not stop with the service")
		}
	})
}

// until waits, in real time, for the worker to bring a job into a state.
func (w *world) until(j *Job, status string) {
	w.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		w.s.mu.Lock()
		now := j.Status
		w.s.mu.Unlock()
		if now == status {
			return
		}
		if time.Now().After(deadline) {
			w.t.Fatalf("the job is still %s", now)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// onDisk reads the job file, as a restart would.
func (w *world) onDisk() []*Job {
	w.t.Helper()
	b, e := os.ReadFile(filepath.Join(w.s.cfg.StateDir, "jobs.json"))
	var jobs []*Job
	if e != nil || json.Unmarshal(b, &jobs) != nil || len(jobs) == 0 {
		w.t.Fatalf("job file unreadable: %v", e)
	}
	return jobs
}

func states(jobs ...*Job) []string {
	var out []string
	for _, j := range jobs {
		out = append(out, j.Status)
	}
	return out
}

// PB6: an expired Deezer session and ten queued jobs.
func TestTenQueuedJobsWithAnExpiredDeezerSessionAskDeezerOnce(t *testing.T) {
	w := newWorld(t)
	w.answer["deezer"] = map[string]any{"status": "invalid"}
	var jobs []*Job
	for n := 1; n <= 10; n++ {
		jobs = append(jobs, w.add(deezer(n)))
	}
	w.work()
	same(t, "helper runs", w.calls(), []string{"deezer+recover"})
	for _, j := range jobs {
		same(t, "state of "+j.Preview.Title, []string{j.Status, j.Provider, j.Reason}, []string{"needs_auth", "deezer", "auth_required"})
	}
	same(t, "downloads started", len(w.runs), 0)
}

// PB6 with the real helper program: one Python run, one probe, at most one recovery.
func TestPB6TenQueuedJobsCostOneRunOfTheHelperProgram(t *testing.T) {
	w := newWorld(t)
	noted := w.realHelper("invalid")
	var jobs []*Job
	for n := 1; n <= 10; n++ {
		jobs = append(jobs, w.add(deezer(n)))
	}
	start := time.Now()
	w.work()
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("ten jobs took %v to reach needs_auth", took)
	}
	same(t, "helper calls", noted(), "deezer recover=True\n")
	for _, j := range jobs {
		same(t, "state of "+j.Preview.Title, j.Status, "needs_auth")
	}
	same(t, "downloads started", len(w.runs), 0)
}

// The one recovery belongs to one provider. A Spotify link that waits for a
// Deezer sign-in asks about both; Deezer must not be recovered a second time.
func TestASpotifyLinkThatWaitsForADeezerSignInDoesNotRecoverDeezerAgain(t *testing.T) {
	w := newWorld(t)
	noted := w.realHelper("invalid")
	j := w.add(spotifyLink)
	w.work()
	same(t, "state", []string{j.Status, j.Provider}, []string{"needs_auth", "deezer"})
	w.pass(15 * time.Minute)
	w.work()
	same(t, "helper calls", noted(), "deezer recover=True\nspotify\ndeezer recover=False\nspotify\n")
	same(t, "state", []string{j.Status, j.Provider}, []string{"needs_auth", "deezer"})
}

// B18: a network failure is a wait with a retry, not a sign-in problem.
func TestAHelperThatCannotReachDeezerMakesTheJobWaitAndTryAgain(t *testing.T) {
	w := newWorld(t)
	w.answer["deezer"] = map[string]any{"status": "transport_error"}
	j := w.add(deezer(1))
	w.work()
	same(t, "state", []string{j.Status, j.Provider, j.Reason}, []string{"retry_wait", "deezer", "network"})
	same(t, "try", j.Attempt, 1)
	if j.RetryAt == nil || !j.RetryAt.Equal(noon.Add(30*time.Second)) {
		t.Fatalf("next try at %v", j.RetryAt)
	}
	// Nothing asks the provider while its gate is closed.
	w.pass(29 * time.Second)
	w.work()
	same(t, "helper runs before the wait is over", w.calls(), []string{"deezer+recover"})
	// When the wait is over the job tries by itself.
	w.answer["deezer"] = signedIn()
	w.pass(time.Second)
	w.work()
	same(t, "helper runs", w.calls(), []string{"deezer+recover", "deezer+recover"})
	same(t, "state", j.Status, "complete")
	if j.RetryAt != nil || j.Provider != "" || j.Attempt != 0 || j.HeldSince != nil {
		t.Fatalf("a finished job still looks held: %+v", j)
	}
}

func TestWaitsGrow30Seconds2Minutes10MinutesThenHalfHours(t *testing.T) {
	w := newWorld(t)
	w.answer["deezer"] = map[string]any{"status": "transport_error"}
	j := w.add(deezer(1))
	var waits []time.Duration
	for range 5 {
		w.work()
		wait := j.RetryAt.Sub(w.at)
		waits = append(waits, wait)
		w.pass(wait)
	}
	same(t, "waits", waits, []time.Duration{30 * time.Second, 2 * time.Minute, 10 * time.Minute, 30 * time.Minute, 30 * time.Minute})
	same(t, "tries", j.Attempt, 5)
}

func TestJitterStaysWithinTwentyPercentAndNeverShortensTheHalfHour(t *testing.T) {
	for _, tc := range []struct {
		random float64
		want   []time.Duration
	}{
		{0, []time.Duration{24 * time.Second, 96 * time.Second, 8 * time.Minute, 30 * time.Minute, 30 * time.Minute}},
		{0.5, []time.Duration{30 * time.Second, 2 * time.Minute, 10 * time.Minute, 30 * time.Minute, 30 * time.Minute}},
		{1, []time.Duration{36 * time.Second, 144 * time.Second, 12 * time.Minute, 36 * time.Minute, 36 * time.Minute}},
	} {
		var got []time.Duration
		for attempt := 1; attempt <= 5; attempt++ {
			got = append(got, schedule(attempt, tc.random))
		}
		same(t, fmt.Sprintf("waits with random %v", tc.random), got, tc.want)
	}
}

// The jitter a real service uses: anywhere from 0 up to 1, never the same twice.
func TestARealServiceDrawsItsJitterFromTheWholeRange(t *testing.T) {
	s := testServer(t)
	low, high := 1.0, 0.0
	for range 2000 {
		x := s.random()
		if x < 0 || x >= 1 {
			t.Fatalf("jitter %v is outside 0 to 1", x)
		}
		low, high = min(low, x), max(high, x)
	}
	if low > 0.1 || high < 0.9 {
		t.Fatalf("2000 draws stayed between %v and %v", low, high)
	}
}

func TestAfter24HoursOfFailedTriesTheJobIsKeptAsInterrupted(t *testing.T) {
	w := newWorld(t)
	w.answer["deezer"] = map[string]any{"status": "transport_error"}
	j := w.add(deezer(1))
	for w.at.Sub(noon) <= 24*time.Hour {
		w.work()
		if j.Status != "retry_wait" {
			t.Fatalf("after %v the job is %s", w.at.Sub(noon), j.Status)
		}
		w.pass(30 * time.Minute)
	}
	asked := len(w.calls())
	w.work()
	same(t, "state", []string{j.Status, j.Reason}, []string{"interrupted", "retries_exhausted"})
	same(t, "helper runs for the last step", len(w.calls()), asked)
	same(t, "jobs kept", len(w.s.jobs), 1)
	// It is over for the worker, and nothing asks the provider for it again.
	w.pass(time.Hour)
	w.work()
	same(t, "helper runs afterwards", len(w.calls()), asked)
	saved, _ := os.ReadFile(filepath.Join(w.s.cfg.StateDir, "jobs.json"))
	if !strings.Contains(string(saved), `"retries_exhausted"`) {
		t.Fatal("the kept job was not saved")
	}
}

func TestAProviderDeadlineIsWaitedOutInFullAlsoPast24Hours(t *testing.T) {
	w := newWorld(t)
	deadline := noon.Add(30 * time.Hour)
	w.got = pausedUntil("deezer", deadline)
	j := w.add(deezer(1))
	w.work()
	same(t, "state", []string{j.Status, j.Provider, j.Reason}, []string{"retry_wait", "deezer", "rate_limited"})
	if j.RetryAt == nil || !j.RetryAt.Equal(deadline) {
		t.Fatalf("next try at %v, want the provider's deadline", j.RetryAt)
	}
	w.pass(29 * time.Hour) // Past the 24 hours, before the deadline.
	w.work()
	same(t, "state before the deadline", j.Status, "retry_wait")
	same(t, "gofi runs before the deadline", len(w.runs), 1)
	w.got = w.ok
	w.pass(time.Hour)
	w.work()
	same(t, "state after the deadline", j.Status, "complete")
	same(t, "gofi runs", len(w.runs), 2)
	if j.Deadline || j.RetryAt != nil || j.Reason != "" {
		t.Fatalf("a finished job still looks held: %+v", j)
	}
}

// The time the provider named is over. From then on its gate is an ordinary
// one: a session that turns out to be gone closes it for a sign-in.
func TestOnceAProviderDeadlineIsOverASignInProblemHoldsTheJobAgain(t *testing.T) {
	w := newWorld(t)
	w.got = pausedUntil("deezer", noon.Add(time.Hour))
	j := w.add(deezer(1))
	w.work()
	same(t, "state", []any{j.Status, j.Deadline}, []any{"retry_wait", true})
	w.answer["deezer"] = map[string]any{"status": "invalid"}
	w.pass(time.Hour)
	w.work()
	same(t, "state after the deadline", []string{j.Status, j.Reason}, []string{"needs_auth", "auth_required"})
	same(t, "gofi runs", len(w.runs), 1)
}

func TestAnEarlierDeadlineNeverShortensTheBackoff(t *testing.T) {
	w := newWorld(t)
	w.got = pausedUntil("deezer", noon.Add(5*time.Second))
	j := w.add(deezer(1))
	w.work()
	if j.RetryAt == nil || !j.RetryAt.Equal(noon.Add(30*time.Second)) {
		t.Fatalf("next try at %v, want the later of backoff and deadline", j.RetryAt)
	}
}

// A time the provider named that is already over is no pause at all: the
// wait is an ordinary one, and the person's check may end it.
func TestADeadlineThatIsAlreadyOverIsAnOrdinaryWait(t *testing.T) {
	w := newWorld(t)
	w.got = pausedUntil("deezer", noon.Add(-time.Minute))
	j := w.add(deezer(1))
	w.work()
	same(t, "state", []any{j.Status, j.Deadline}, []any{"retry_wait", false})
	w.got = w.ok
	w.check()
	w.work()
	same(t, "state after the check", j.Status, "complete")
}

// Only time ends a wait the provider itself asked for. The person checking
// connections does not, whatever the check finds.
func TestCheckConnectionsNeverCutsAProviderDeadlineShort(t *testing.T) {
	for name, answer := range map[string]map[string]any{
		"signed in":         signedIn(),
		"asked for a pause": {"status": "rate_limited"},
		"not reached":       {"status": "transport_error"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			deadline := noon.Add(time.Hour)
			w.got = pausedUntil("deezer", deadline)
			j := w.add(deezer(1))
			w.work()
			w.pass(time.Minute)
			w.answer["deezer"] = answer
			w.check()
			w.work()
			same(t, "gofi runs before the deadline", len(w.runs), 1)
			same(t, "state", []string{j.Status, j.Reason}, []string{"retry_wait", "rate_limited"})
			if !j.Deadline || j.RetryAt == nil || !j.RetryAt.Equal(deadline) {
				t.Fatalf("next try at %v (the provider's own time: %v), want the deadline", j.RetryAt, j.Deadline)
			}
			w.answer["deezer"] = signedIn()
			w.got = w.ok
			w.pass(time.Hour)
			w.work()
			same(t, "state after the deadline", j.Status, "complete")
		})
	}
}

func TestSavingADeezerSessionNeverCutsAProviderDeadlineShort(t *testing.T) {
	w := newWorld(t)
	deadline := noon.Add(time.Hour)
	w.got = pausedUntil("deezer", deadline)
	j := w.add(deezer(1))
	w.work()
	same(t, "saving a session", w.saveSession("authenticated"), 200)
	w.work()
	same(t, "gofi runs before the deadline", len(w.runs), 1)
	if j.RetryAt == nil || !j.RetryAt.Equal(deadline) {
		t.Fatalf("next try at %v, want the deadline", j.RetryAt)
	}
}

func TestAClosedGateHoldsEveryJobOfThatProviderAndTheOldestTriesAlone(t *testing.T) {
	w := newWorld(t)
	w.got = func(*Job, string) fetched { return fetched{code: failure.ExitNetwork} }
	a, b, c := w.add(deezer(1)), w.add(deezer(2)), w.add(deezer(3))
	w.work()
	same(t, "states", states(a, b, c), []string{"retry_wait", "retry_wait", "retry_wait"})
	same(t, "gofi runs", w.runs, []string{"Song 1"})
	same(t, "what the second job waits for", []string{b.Provider, b.Reason}, []string{"deezer", "network"})
	w.pass(30 * time.Second)
	w.work()
	same(t, "gofi runs when the gate is due", w.runs, []string{"Song 1", "Song 1"})
	w.got = w.ok
	w.pass(2 * time.Minute)
	w.work()
	same(t, "gofi runs once it works", w.runs, []string{"Song 1", "Song 1", "Song 1", "Song 2", "Song 3"})
	same(t, "states", states(a, b, c), []string{"complete", "complete", "complete"})
	same(t, "helper runs", w.calls(), []string{"deezer+recover"})
}

func TestASignInLatchIsProbedEvery15MinutesWithoutASecondRecovery(t *testing.T) {
	w := newWorld(t)
	w.answer["deezer"] = map[string]any{"status": "invalid"}
	a, b := w.add(deezer(1)), w.add(deezer(2))
	w.work()
	w.pass(14 * time.Minute)
	w.work()
	same(t, "helper runs inside 15 minutes", w.calls(), []string{"deezer+recover"})
	w.pass(time.Minute)
	w.work()
	same(t, "helper runs after 15 minutes", w.calls(), []string{"deezer+recover", "deezer"})
	same(t, "states", states(a, b), []string{"needs_auth", "needs_auth"})
	// The person signs in again. The next probe finds it and both jobs run, oldest first.
	w.answer["deezer"] = signedIn()
	w.pass(15 * time.Minute)
	w.work()
	same(t, "helper runs", w.calls(), []string{"deezer+recover", "deezer", "deezer"})
	same(t, "gofi runs", w.runs, []string{"Song 1", "Song 2"})
	same(t, "states", states(a, b), []string{"complete", "complete"})
}

func TestCheckConnectionsReleasesHeldJobsInOrder(t *testing.T) {
	w := newWorld(t)
	w.answer["deezer"] = map[string]any{"status": "invalid"}
	a, b, c := w.add(deezer(1)), w.add(deezer(2)), w.add(deezer(3))
	w.work()
	select {
	case <-w.s.wake:
	default:
	}
	w.answer["deezer"] = signedIn()
	w.check()
	select {
	case <-w.s.wake:
	default:
		t.Fatal("the worker was not woken when sign-in came back")
	}
	w.work()
	same(t, "helper runs", w.calls(), []string{"deezer+recover", "deezer+recover,spotify+recover"})
	same(t, "gofi runs", w.runs, []string{"Song 1", "Song 2", "Song 3"})
	same(t, "states", states(a, b, c), []string{"complete", "complete", "complete"})
}

func TestASignedInVerdictIsReusedForFiveMinutes(t *testing.T) {
	w := newWorld(t)
	w.add(deezer(1))
	w.work()
	w.pass(4 * time.Minute)
	w.add(deezer(2))
	w.work()
	same(t, "helper runs within five minutes", w.calls(), []string{"deezer+recover"})
	w.pass(2 * time.Minute)
	w.add(deezer(3))
	w.work()
	same(t, "helper runs after five minutes", w.calls(), []string{"deezer+recover", "deezer+recover"})
	same(t, "gofi runs", w.runs, []string{"Song 1", "Song 2", "Song 3"})
}

func TestGofiReportingSignInNeededGetsOneRecoveryThenLatches(t *testing.T) {
	w := newWorld(t)
	w.got = func(*Job, string) fetched {
		return refused("deezer")
	}
	a, b := w.add(deezer(1)), w.add(deezer(2))
	w.work()
	// The cached "signed in" was wrong. It is dropped; the helper gets one recovery and gofi one more run.
	same(t, "helper runs", w.calls(), []string{"deezer+recover", "deezer+recover"})
	same(t, "gofi runs", w.runs, []string{"Song 1", "Song 1"})
	same(t, "states", states(a, b), []string{"needs_auth", "needs_auth"})
	same(t, "held by", []string{a.Provider, a.Reason}, []string{"deezer", "auth_required"})
	// Connections shows what gofi found, not the check that was wrong.
	same(t, "answer shown", statusOf(w.status(), "deezer"), "reauth_required")
}

func TestARecoveryThatWorksLetsTheSameJobFinish(t *testing.T) {
	w := newWorld(t)
	first := true
	w.got = func(j *Job, stage string) fetched {
		if first {
			first = false
			return refused("deezer")
		}
		return w.ok(j, stage)
	}
	a := w.add(deezer(1))
	w.work()
	same(t, "helper runs", w.calls(), []string{"deezer+recover", "deezer+recover"})
	same(t, "gofi runs", w.runs, []string{"Song 1", "Song 1"})
	same(t, "state", a.Status, "complete")
}

// The sign-in check and gofi can disagree: the check passes, gofi still says
// "sign in". gofi is the judge, and the one recovery stays one.
func TestWhenTheCheckPassesButGofiStillRefusesRecoveryIsTriedOnlyOnce(t *testing.T) {
	w := newWorld(t)
	w.got = func(*Job, string) fetched {
		return refused("deezer")
	}
	j := w.add(deezer(1))
	w.work()
	for range 2 {
		w.pass(15 * time.Minute)
		w.work()
	}
	// Every 15 minutes: one plain probe and one try. Never a second recovery.
	same(t, "helper runs", w.calls(), []string{"deezer+recover", "deezer+recover", "deezer", "deezer"})
	same(t, "gofi runs", len(w.runs), 4)
	same(t, "state", []string{j.Status, j.Provider}, []string{"needs_auth", "deezer"})
}

// The same disagreement for a network failure: the waits keep growing.
func TestWaitsKeepGrowingWhileTheCheckPassesButDownloadsFail(t *testing.T) {
	w := newWorld(t)
	w.got = func(*Job, string) fetched { return fetched{code: failure.ExitNetwork} }
	j := w.add(deezer(1))
	var waits []time.Duration
	for range 5 {
		w.work()
		wait := j.RetryAt.Sub(w.at)
		waits = append(waits, wait)
		w.pass(wait)
	}
	same(t, "waits", waits, []time.Duration{30 * time.Second, 2 * time.Minute, 10 * time.Minute, 30 * time.Minute, 30 * time.Minute})
	same(t, "gofi runs", len(w.runs), 5)
}

func TestACheckCutShortByACancelClosesNoGate(t *testing.T) {
	w := newWorld(t)
	a := w.add(deezer(1))
	counted := w.s.ask
	w.s.ask = func(ctx context.Context, _, _ []string) map[string]any {
		// The person cancels while the helper runs. A helper that was stopped looks like one that failed.
		if r := request(w.s, "POST", "/api/jobs/"+a.ID+"/cancel", "{}", "Bearer "+w.s.token, "", "1"); r.Code != 200 {
			t.Error(r.Code)
		}
		<-ctx.Done()
		return map[string]any{"deezer": map[string]any{"status": "transport_error"}}
	}
	w.work()
	same(t, "state", a.Status, "canceled")
	w.s.ask = counted
	b := w.add(deezer(2))
	w.work()
	same(t, "state of the next job", b.Status, "complete")
	same(t, "helper runs", w.calls(), []string{"deezer+recover"})
	// gofi was never started for the canceled job.
	same(t, "gofi runs", w.runs, []string{"Song 2"})
}

func TestSavingADeezerSessionLetsHeldJobsRunAtOnce(t *testing.T) {
	w := newWorld(t)
	w.answer["deezer"] = map[string]any{"status": "invalid"}
	a, b := w.add(deezer(1)), w.add(deezer(2))
	w.work()
	woken := func() bool {
		select {
		case <-w.s.wake:
			return true
		default:
			return false
		}
	}
	woken()
	// A session Deezer does not accept changes nothing.
	same(t, "saving a refused session", w.saveSession("invalid"), 200)
	w.work()
	same(t, "states", states(a, b), []string{"needs_auth", "needs_auth"})
	same(t, "helper runs", w.calls(), []string{"deezer+recover"})
	// A good one opens the gate. The jobs run without waiting for the next probe.
	w.answer["deezer"] = signedIn()
	same(t, "saving a good session", w.saveSession("authenticated"), 200)
	if !woken() {
		t.Fatal("the worker was not woken when the session was saved")
	}
	w.work()
	same(t, "gofi runs", w.runs, []string{"Song 1", "Song 2"})
	same(t, "states", states(a, b), []string{"complete", "complete"})
	same(t, "helper runs", w.calls(), []string{"deezer+recover", "deezer+recover"})
}

func TestASpotifySignInProblemDoesNotHoldDeezerLinks(t *testing.T) {
	w := newWorld(t)
	w.answer["spotify"] = map[string]any{"status": "reauth_required"}
	a := w.add("https://open.spotify.com/track/abc1")
	b := w.add(deezer(2))
	w.work()
	same(t, "states", states(a, b), []string{"needs_auth", "complete"})
	same(t, "held by", a.Provider, "spotify")
	same(t, "helper runs", w.calls(), []string{"deezer+recover,spotify+recover"})
	same(t, "gofi runs", w.runs, []string{"Song 2"})
}

func TestADeezerAccountWithoutFlacFailsTheJobAndIsNotASignInProblem(t *testing.T) {
	w := newWorld(t)
	w.answer["deezer"] = map[string]any{"status": "authenticated", "lossless": false}
	a, b := w.add(deezer(1)), w.add(deezer(2))
	w.work()
	same(t, "states", states(a, b), []string{"failed", "failed"})
	same(t, "reason", a.Reason, "account_cannot_stream")
	same(t, "helper runs", w.calls(), []string{"deezer+recover"})
	same(t, "downloads started", len(w.runs), 0)
}

func TestAHelperThatIsNotSetUpFailsTheJob(t *testing.T) {
	w := newWorld(t)
	w.answer["deezer"] = map[string]any{"status": "configuration_error"}
	a := w.add(deezer(1))
	w.work()
	same(t, "state", []string{a.Status, a.Reason}, []string{"failed", "configuration"})
	same(t, "downloads started", len(w.runs), 0)
}

func TestGofiExitCodesBecomeStates(t *testing.T) {
	stopped := func(reason string) fetched {
		return fetched{code: failure.ExitInterrupted, result: &gofiResult{Schema: 1, ExitCode: failure.ExitInterrupted, Reason: reason}}
	}
	for _, tc := range []struct {
		name   string
		got    fetched
		status string
		reason string
		says   string // part of what the person reads
	}{
		{"account cannot stream", fetched{code: failure.ExitCapability}, "failed", "account_cannot_stream", "does not allow FLAC"},
		{"configuration", fetched{code: failure.ExitConfiguration}, "failed", "configuration", "not set up"},
		{"disk full", stopped("disk_full"), "interrupted", "disk_full", "out of disk space"},
		{"interrupted", fetched{code: failure.ExitInterrupted}, "interrupted", "interrupted", "Download interrupted"},
		{"a reason that is not a plain word", stopped("Disk full!"), "interrupted", "interrupted", "Download interrupted"},
		{"stopped", fetched{code: failure.ExitSignal}, "interrupted", "stopped", "Download stopped"},
		{"provider error", fetched{code: failure.ExitProvider}, "retry_wait", "provider_error", "Deezer had a problem."},
		{"no provider named", fetched{code: failure.ExitNetwork, result: &gofiResult{Schema: 1, ExitCode: failure.ExitNetwork}}, "retry_wait", "network", "Deezer could not be reached."},
		{"partial", fetched{code: failure.ExitPartial}, "needs_review", "", "Verified 0 of 1 tracks"},
		{"older build", fetched{code: failure.ExitFailure}, "needs_review", "", "Verified 0 of 1 tracks"},
		{"format unavailable", fetched{code: failure.ExitFailure, text: "Error: FormatUnavailable"}, "needs_review", "", "Requested format unavailable"},
		{"wrong license", fetched{code: failure.ExitFailure, text: "error: WrongLicense"}, "needs_review", "", "Deezer denied the requested format"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			w.got = func(*Job, string) fetched { return tc.got }
			j := w.add(deezer(1))
			w.work()
			same(t, "state", []string{j.Status, j.Reason}, []string{tc.status, tc.reason})
			if !strings.Contains(j.Message, tc.says) {
				t.Fatalf("the person reads %q, want it to say %q", j.Message, tc.says)
			}
		})
	}
}

func TestADownloadThatSavedEverythingButReportedAFailureNeedsAReview(t *testing.T) {
	w := newWorld(t)
	w.got = func(j *Job, stage string) fetched { w.download(j, stage); return fetched{code: failure.ExitPartial} }
	j := w.add(deezer(1))
	w.work()
	same(t, "state", []string{j.Status, j.Message}, []string{"needs_review", "Verified 1 of 1 tracks. Completed files are preserved; review before retrying."})
}

func TestStatusPollsNeverRecoverAndNeverAskAProviderWhoseGateIsClosed(t *testing.T) {
	w := newWorld(t)
	w.answer["deezer"] = map[string]any{"status": "invalid"}
	w.status()
	same(t, "helper runs for the first page load", w.calls(), []string{"deezer,spotify"})
	for range 5 {
		w.pass(30 * time.Second)
		w.status()
	}
	same(t, "helper runs while the latch is closed", w.calls(), []string{"deezer,spotify"})
	// A job gets the one recovery the page load did not make. After that it waits too.
	j := w.add(deezer(1))
	w.work()
	same(t, "helper runs for the job", w.calls(), []string{"deezer,spotify", "deezer+recover"})
	same(t, "state", j.Status, "needs_auth")
	w.pass(time.Minute)
	w.work()
	w.status()
	same(t, "helper runs afterwards", w.calls(), []string{"deezer,spotify", "deezer+recover"})
	// After 15 minutes one probe is due, whoever comes first. (Spotify's five minutes are over too.)
	w.pass(15 * time.Minute)
	w.status()
	w.work()
	same(t, "helper runs when the probe is due", w.calls(), []string{"deezer,spotify", "deezer+recover", "deezer,spotify"})
	same(t, "state", j.Status, "needs_auth")
}

func TestPageLoadsDoNotLengthenTheWaitOfALaterJob(t *testing.T) {
	w := newWorld(t)
	w.answer["deezer"] = map[string]any{"status": "transport_error"}
	for range 5 {
		w.status()
		w.pass(time.Minute)
	}
	w.status()
	j := w.add(deezer(1))
	w.work()
	same(t, "state", []string{j.Status, j.Reason}, []string{"retry_wait", "network"})
	if wait := j.RetryAt.Sub(w.at); wait <= 0 || wait > 30*time.Second {
		t.Fatalf("a new job waits %v behind page loads", wait)
	}
}

func TestHeldJobsCountAsActiveAndCanBeCanceled(t *testing.T) {
	w := newWorld(t)
	w.answer["deezer"] = map[string]any{"status": "invalid"}
	var jobs []*Job
	for n := 1; n <= 10; n++ {
		jobs = append(jobs, w.add(deezer(n)))
	}
	w.work()
	same(t, "an eleventh request", w.post(deezer(11)), 429)
	first := jobs[0]
	if r := request(w.s, "POST", "/api/jobs/"+first.ID+"/cancel", "{}", "Bearer "+w.s.token, "", "1"); r.Code != 200 {
		t.Fatal(r.Code)
	}
	same(t, "state", first.Status, "canceled")
	same(t, "a request after the cancel", w.post(deezer(12)), 202)
	// Sign-in comes back: the canceled job stays canceled.
	w.answer["deezer"] = signedIn()
	w.pass(15 * time.Minute)
	w.work()
	same(t, "state", first.Status, "canceled")
	if len(w.runs) == 0 || w.runs[0] != "Song 2" {
		t.Fatalf("downloads after sign-in: %v", w.runs)
	}
}

func TestHeldJobsStayHeldAcrossARestartWithoutAskingAgain(t *testing.T) {
	w := newWorld(t)
	w.answer["deezer"] = map[string]any{"status": "invalid"}
	w.add(deezer(1))
	w.add(deezer(2))
	w.work()
	w.pass(5 * time.Minute)
	restarted, e := New(context.Background(), w.s.cfg)
	if e != nil {
		t.Fatal(e)
	}
	w.install(restarted)
	w.work()
	same(t, "helper runs after the restart", w.calls(), []string{"deezer+recover"})
	same(t, "states", states(restarted.jobs...), []string{"needs_auth", "needs_auth"})
	// The probe is still due 15 minutes after the first failure, and it does not recover again.
	w.answer["deezer"] = signedIn()
	w.pass(10 * time.Minute)
	w.work()
	same(t, "helper runs", w.calls(), []string{"deezer+recover", "deezer"})
	same(t, "gofi runs", w.runs, []string{"Song 1", "Song 2"})
}

func TestTheWorkerSleepsUntilTheNextTryIsDue(t *testing.T) {
	w := newWorld(t)
	w.answer["deezer"] = map[string]any{"status": "transport_error"}
	held := w.add(deezer(1))
	w.work()
	written := held.UpdatedAt
	w.s.mu.Lock()
	j, wait := w.s.next()
	w.s.mu.Unlock()
	if j != nil || wait != 30*time.Second {
		t.Fatalf("next: job %v, wait %v", j, wait)
	}
	// Looking again changes nothing, so nothing is written again.
	if !held.UpdatedAt.Equal(written) {
		t.Fatal("a waiting job was written again though nothing changed")
	}
}

func TestTheWorkerLooksAgainAfterAMinuteAtTheLatest(t *testing.T) {
	w := newWorld(t)
	w.answer["deezer"] = map[string]any{"status": "invalid"}
	w.add(deezer(1))
	w.work()
	w.s.mu.Lock()
	j, wait := w.s.next()
	w.s.mu.Unlock()
	if j != nil || wait != time.Minute {
		t.Fatalf("next: job %v, wait %v", j, wait)
	}
}

func TestASignInProbeThatCannotReachDeezerLooksAgainLaterWithoutRecovering(t *testing.T) {
	w := newWorld(t)
	w.answer["deezer"] = map[string]any{"status": "invalid"}
	j := w.add(deezer(1))
	w.work()
	// The probe after 15 minutes cannot reach Deezer. Nothing new is known: it is still a sign-in problem.
	w.answer["deezer"] = map[string]any{"status": "transport_error"}
	w.pass(15 * time.Minute)
	w.work()
	same(t, "state", []string{j.Status, j.Reason}, []string{"needs_auth", "auth_required"})
	w.pass(14 * time.Minute)
	w.work()
	same(t, "helper runs before the next probe is due", w.calls(), []string{"deezer+recover", "deezer"})
	w.pass(time.Minute)
	w.work()
	same(t, "helper runs", w.calls(), []string{"deezer+recover", "deezer", "deezer"})
}

// A page load can be the one that looks at a sign-in gate again. The job
// behind the gate then shows the new time, and so does its file: a restart
// reads the time from there.
func TestAPageLoadThatProbesASignInGateMovesTheTimeTheJobShows(t *testing.T) {
	w := newWorld(t)
	w.answer["deezer"] = map[string]any{"status": "invalid"}
	j := w.add(deezer(1))
	w.work()
	w.answer["deezer"] = map[string]any{"status": "transport_error"}
	w.pass(15 * time.Minute)
	w.status()
	w.work()
	same(t, "helper runs", w.calls(), []string{"deezer+recover", "deezer,spotify"})
	again := noon.Add(30 * time.Minute)
	if saved := w.onDisk()[0].RetryAt; j.RetryAt == nil || !j.RetryAt.Equal(again) || saved == nil || !saved.Equal(again) {
		t.Fatalf("the Mac looks again at %v by the job and at %v by its file, want %v", j.RetryAt, saved, again)
	}
}

func TestAfterARealAnswerTheWaitsStartOver(t *testing.T) {
	down := func(*Job, string) fetched { return fetched{code: failure.ExitNetwork} }
	for name, answer := range map[string]func(w *world) func(*Job, string) fetched{
		"a download that works": func(w *world) func(*Job, string) fetched { return w.ok },
		"an account without FLAC": func(*world) func(*Job, string) fetched {
			return func(*Job, string) fetched { return fetched{code: failure.ExitCapability} }
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.got = down
			w.add(deezer(1))
			w.work()
			w.pass(30 * time.Second)
			w.work()
			w.got = answer(w)
			w.pass(2 * time.Minute)
			w.work()
			w.got = down
			b := w.add(deezer(2))
			w.work()
			same(t, "tries", b.Attempt, 1)
			same(t, "wait", b.RetryAt.Sub(w.at), 30*time.Second)
		})
	}
}

func TestARecoveryThatFindsNoSessionHoldsTheJobWithoutAnotherRun(t *testing.T) {
	w := newWorld(t)
	w.got = func(*Job, string) fetched {
		w.mu.Lock()
		w.answer["deezer"] = map[string]any{"status": "invalid"} // By now the helper sees it too.
		w.mu.Unlock()
		return refused("deezer")
	}
	j := w.add(deezer(1))
	w.work()
	same(t, "helper runs", w.calls(), []string{"deezer+recover", "deezer+recover"})
	same(t, "gofi runs", w.runs, []string{"Song 1"})
	same(t, "state", []string{j.Status, j.Provider, j.Reason}, []string{"needs_auth", "deezer", "auth_required"})
}

func TestGofiNamingSpotifyHoldsOnlySpotifyLinks(t *testing.T) {
	w := newWorld(t)
	w.got = func(j *Job, stage string) fetched {
		if j.Preview.Source.Service == "spotify" {
			return refused("spotify")
		}
		return w.ok(j, stage)
	}
	a := w.add(spotifyLink)
	b := w.add(deezer(2))
	w.work()
	same(t, "states", states(a, b), []string{"needs_auth", "complete"})
	same(t, "held by", a.Provider, "spotify")
	// The one recovery asks Spotify alone.
	same(t, "helper runs", w.calls(), []string{"deezer+recover,spotify+recover", "spotify+recover"})
}

func TestAnAccountThatMayNotDoThisFailsTheJob(t *testing.T) {
	w := newWorld(t)
	w.answer["spotify"] = map[string]any{"status": "capability_required"}
	a := w.add(spotifyLink)
	w.work()
	same(t, "state", []string{a.Status, a.Reason}, []string{"failed", "account_cannot_stream"})
	same(t, "downloads started", len(w.runs), 0)
	// Waiting cannot help, so no gate closes: the page asks again as soon as the answer is old.
	w.pass(11 * time.Second)
	w.status()
	same(t, "helper runs", w.calls(), []string{"deezer+recover,spotify+recover", "spotify"})
}

func TestAServiceThatStopsDuringADownloadKeepsTheJobAsInterrupted(t *testing.T) {
	w := newWorld(t)
	ctx, stop := context.WithCancel(context.Background())
	w.s.ctx = ctx
	w.got = func(*Job, string) fetched { stop(); return fetched{code: failure.ExitSignal} }
	j := w.add(deezer(1))
	w.work()
	same(t, "state", []string{j.Status, j.Reason}, []string{"interrupted", "interrupted"})
}

func TestTheWorkerRunsAJobAsSoonAsItIsAdded(t *testing.T) {
	w := newWorld(t)
	w.start()
	w.until(w.add(deezer(1)), "complete")
}

// Nobody is there to wake the worker when a wait is over.
func TestTheWorkerWakesByItselfWhenTheNextTryIsDue(t *testing.T) {
	step := firstSteps[0]
	firstSteps[0] = 50 * time.Millisecond
	t.Cleanup(func() { firstSteps[0] = step })
	w := newWorld(t)
	w.s.now = time.Now
	failed := false
	w.got = func(j *Job, stage string) fetched {
		w.mu.Lock()
		first := !failed
		failed = true
		w.mu.Unlock()
		if first {
			return fetched{code: failure.ExitNetwork}
		}
		return w.ok(j, stage)
	}
	w.start()
	w.until(w.add(deezer(1)), "complete")
	w.mu.Lock()
	defer w.mu.Unlock()
	same(t, "gofi runs", len(w.runs), 2)
}

// The helper program is real Python. It must ask only the providers wanted.
func TestTheHelperProgramAsksOnlyTheProvidersWanted(t *testing.T) {
	python, e := exec.LookPath("python3")
	if e != nil {
		t.Skip("python3 unavailable")
	}
	s := testServer(t)
	s.cfg.Python = python
	s.cfg.AuthHelper = filepath.Join(t.TempDir(), "fixture.py")
	log := filepath.Join(t.TempDir(), "calls")
	fixture := fmt.Sprintf(`LOG = %q
def note(text):
 with open(LOG, 'a') as f: f.write(text + '\n')
def prepare(repo, **kwargs):
 note('deezer refresh=%%s spotify=%%s flac=%%s' %% (kwargs['refresh'], kwargs['spotify'], kwargs['require_lossless']))
 return {'deezer': {'status': 'authenticated', 'lossless': True}, 'spotify': {'status': 'not_requested'}}, {'DEEZER_ARL': 'fixture-only'}, 0
def credentials(repo, environ=None):
 note('credentials')
 return b'', {'DEEZER_ARL': 'fixture-only'}, {}
def command_state(binary, args, cwd, env, runner):
 note('spotify arl=%%s' %% ('DEEZER_ARL' in env))
 return {'status': 'authenticated'}
`, log)
	if e = os.WriteFile(s.cfg.AuthHelper, []byte(fixture), 0600); e != nil {
		t.Fatal(e)
	}
	calls := func() string { b, _ := os.ReadFile(log); _ = os.Remove(log); return string(b) }

	got := s.askHelper(context.Background(), nil, []string{"spotify"})
	same(t, "spotify only", calls(), "credentials\nspotify arl=False\n")
	same(t, "spotify only: answer", got, map[string]any{"spotify": map[string]any{"status": "authenticated"}})

	got = s.askHelper(context.Background(), []string{"deezer"}, []string{"deezer"})
	same(t, "deezer only", calls(), "deezer refresh=True spotify=False flac=True\n")
	same(t, "deezer only: answer", got, map[string]any{"deezer": map[string]any{"status": "authenticated", "lossless": true}})

	// Recovery is for Deezer. Allowing it for Spotify alone recovers nothing.
	s.askHelper(context.Background(), []string{"spotify"}, []string{"deezer", "spotify"})
	same(t, "both", calls(), "deezer refresh=False spotify=False flac=True\nspotify arl=False\n")
}

func TestAHelperProgramThatCannotWorkSaysSoInsteadOfBlamingTheSession(t *testing.T) {
	python, e := exec.LookPath("python3")
	if e != nil {
		t.Skip("python3 unavailable")
	}
	s := testServer(t)
	s.cfg.Python = python
	s.cfg.AuthHelper = filepath.Join(t.TempDir(), "fixture.py")
	write := func(body string) {
		t.Helper()
		if e := os.WriteFile(s.cfg.AuthHelper, []byte(body), 0600); e != nil {
			t.Fatal(e)
		}
	}
	status := func(got map[string]any, name string) any {
		entry, _ := got[name].(map[string]any)
		return entry["status"]
	}
	// GoFi is not where the configuration says: a setup problem.
	write("class AuthError(Exception): pass\ndef prepare(repo, **kwargs): raise AuthError('no gofi here')\n")
	got := s.askHelper(context.Background(), []string{"deezer"}, []string{"deezer", "spotify"})
	same(t, "no gofi", []any{status(got, "deezer"), status(got, "spotify")}, []any{"configuration_error", "configuration_error"})
	// The helper broke for an unknown reason: not a reason to ask for a new sign-in.
	write("class AuthError(Exception): pass\ndef prepare(repo, **kwargs): raise RuntimeError('boom')\n")
	got = s.askHelper(context.Background(), []string{"deezer"}, []string{"deezer"})
	same(t, "a crash", status(got, "deezer"), "transport_error")
	// Python itself is missing: a setup problem.
	s.cfg.Python = filepath.Join(t.TempDir(), "no-python-here")
	got = s.askHelper(context.Background(), []string{"deezer"}, []string{"deezer"})
	same(t, "no python", status(got, "deezer"), "configuration_error")
	// A check that was stopped before it began says nothing about the setup.
	stopped, stop := context.WithCancel(context.Background())
	stop()
	got = s.askHelper(stopped, []string{"deezer"}, []string{"deezer"})
	same(t, "stopped", status(got, "deezer"), "transport_error")
}

// gofiStandIn installs a script in place of gofi. It notes how it was called
// and plays the scripted result.
func gofiStandIn(t *testing.T, s *Server, help string) string {
	t.Helper()
	dir := s.cfg.Repo
	body := `dir=$(dirname "$0")
if [ "$1 $2" = "download --help" ]; then cat "$dir/help.txt"; exit 0; fi
printf '%s\n' "$*" >> "$dir/calls"
[ -n "${DEEZER_ARL+x}" ] && echo "DEEZER_ARL leaked" >> "$dir/calls"
result=""; stage=""
while [ $# -gt 0 ]; do
  case "$1" in
    --result-json) result=$2; shift ;;
    -o) stage=$2; shift ;;
  esac
  shift
done
[ -n "$result" ] && [ -f "$dir/result.json" ] && cp "$dir/result.json" "$result"
[ -f "$dir/track.flac" ] && cp "$dir/track.flac" "$stage/Artist - Song 1.flac"
exit "$(cat "$dir/exit")"
`
	for name, text := range map[string]string{"gofi": "#!/bin/sh\n" + body, "help.txt": help, "exit": "0"} {
		if e := os.WriteFile(filepath.Join(dir, name), []byte(text), 0700); e != nil {
			t.Fatal(e)
		}
	}
	return dir
}

func TestGofiIsStartedWithAResultFileAndItsAnswerDecidesTheState(t *testing.T) {
	const typed = "Flags:\n      --result-json string   Write the result as JSON\n"
	const untyped = "Flags:\n  -h, --help\n"
	for _, tc := range []struct {
		name, help, result, exit string
		flac                     bool
		status, reason           string
		wait                     time.Duration // until the next try, if the job waits
	}{
		{"rate limit with a deadline", typed, `{"schema":1,"exit_code":13,"provider":"deezer","retry_after_at":"2026-12-06T13:00:00Z"}`, "13", false, "retry_wait", "rate_limited", time.Hour},
		{"a result file of another schema", typed, `{"schema":2,"exit_code":13,"provider":"deezer","retry_after_at":"2026-12-06T13:00:00Z"}`, "13", false, "retry_wait", "rate_limited", 30 * time.Second},
		{"a result file about another exit code", typed, `{"schema":1,"exit_code":12,"provider":"deezer","retry_after_at":"2026-12-06T13:00:00Z"}`, "13", false, "retry_wait", "rate_limited", 30 * time.Second},
		{"disk full", typed, `{"schema":1,"exit_code":20,"reason":"disk_full"}`, "20", false, "interrupted", "disk_full", 0},
		{"all tracks present", typed, `{"schema":1,"exit_code":0}`, "0", true, "complete", "", 0},
		{"older build that fails", untyped, "", "1", false, "needs_review", "", 0},
		{"older build that fails after it saved the track", untyped, "", "1", true, "needs_review", "", 0},
		{"older build whose exit code means nothing", untyped, "", "13", false, "needs_review", "", 0},
		{"older build that works", untyped, "", "0", true, "complete", "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("DEEZER_ARL", "must-not-reach-gofi")
			w := newWorld(t)
			w.s.fetch = w.s.runGofi
			dir := gofiStandIn(t, w.s, tc.help)
			put := func(name, text string) {
				t.Helper()
				if e := os.WriteFile(filepath.Join(dir, name), []byte(text), 0600); e != nil {
					t.Fatal(e)
				}
			}
			put("exit", tc.exit)
			if tc.result != "" {
				put("result.json", tc.result)
			}
			if tc.flac {
				put("track.flac", "fLaC fixture")
			}
			j := w.add(deezer(1))
			w.work()
			same(t, "state", []string{j.Status, j.Reason}, []string{tc.status, tc.reason})
			stage := filepath.Join(w.s.cfg.StateDir, "downloads", j.ID)
			line := "download https://www.deezer.com/track/1 -q 9 -c 2 -o " + stage + " --symlink-existing --symlink-search-dir " + w.s.cfg.CloudRoot
			if strings.Contains(tc.help, "--result-json") {
				line += " --result-json " + stage + ".result.json"
			}
			calls, _ := os.ReadFile(filepath.Join(dir, "calls"))
			same(t, "how gofi was called", string(calls), line+"\n")
			if tc.wait != 0 && (j.RetryAt == nil || !j.RetryAt.Equal(noon.Add(tc.wait))) {
				t.Fatalf("next try at %v, want %v from now", j.RetryAt, tc.wait)
			}
		})
	}
}

func TestAResultFileFromAnEarlierRunIsNotRead(t *testing.T) {
	w := newWorld(t)
	w.s.fetch = w.s.runGofi
	dir := gofiStandIn(t, w.s, "Flags:\n      --result-json string\n")
	// This run ends with a rate limit and writes no result file.
	if e := os.WriteFile(filepath.Join(dir, "exit"), []byte("13"), 0600); e != nil {
		t.Fatal(e)
	}
	j := w.add(deezer(1))
	stage := filepath.Join(w.s.cfg.StateDir, "downloads", j.ID)
	if e := os.MkdirAll(filepath.Dir(stage), 0700); e != nil {
		t.Fatal(e)
	}
	// The run before it left a deadline of tomorrow. That deadline is not this run's.
	stale := `{"schema":1,"exit_code":13,"provider":"deezer","retry_after_at":"2026-12-07T12:00:00Z"}`
	if e := os.WriteFile(stage+".result.json", []byte(stale), 0600); e != nil {
		t.Fatal(e)
	}
	w.work()
	same(t, "state", j.Status, "retry_wait")
	if j.RetryAt == nil || !j.RetryAt.Equal(noon.Add(30*time.Second)) {
		t.Fatalf("next try at %v: the old result file was read", j.RetryAt)
	}
}

// gofi says in its result file which account the failure is about. Only that
// account is left alone for a while.
func TestTheProviderNamedInGofisResultFileIsTheOneThatWaits(t *testing.T) {
	w := newWorld(t)
	w.s.fetch = w.s.runGofi
	dir := gofiStandIn(t, w.s, "Flags:\n      --result-json string\n")
	put := func(files map[string]string) {
		t.Helper()
		for name, text := range files {
			if e := os.WriteFile(filepath.Join(dir, name), []byte(text), 0600); e != nil {
				t.Fatal(e)
			}
		}
	}
	put(map[string]string{"exit": "12", "result.json": `{"schema":1,"exit_code":12,"provider":"spotify"}`})
	j := w.add(spotifyLink)
	w.work()
	same(t, "held by", []string{j.Status, j.Reason, j.Provider}, []string{"retry_wait", "network", "spotify"})
	// A Deezer link does not wait for Spotify.
	put(map[string]string{"exit": "0", "result.json": `{"schema":1,"exit_code":0}`, "track.flac": "fLaC fixture"})
	other := w.add(deezer(1))
	w.work()
	same(t, "a Deezer link meanwhile", other.Status, "complete")
}
