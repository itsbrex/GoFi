package companion

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/d-fi/GoFi/internal/failure"
)

// The job list the page polls, and how long the history and the download
// folders are kept.

const week = 7 * 24 * time.Hour

// ago is the time that long before now. A job's change time is a real time.
func ago(d time.Duration) time.Time { return time.Now().Add(-d) }

func hexID(n int) string { return fmt.Sprintf("%032x", n) }

func exists(path string) bool { _, e := os.Lstat(path); return e == nil }

// list reads the job list as the page does, saying which list it already has.
func (w *world) list(have string) *httptest.ResponseRecorder {
	w.t.Helper()
	r := httptest.NewRequest("GET", "/api/jobs", nil)
	r.Header.Set("Authorization", "Bearer "+w.s.token)
	if have != "" {
		r.Header.Set("If-None-Match", have)
	}
	out := httptest.NewRecorder()
	w.s.ServeHTTP(out, r)
	return out
}

// listed decodes a job list.
func listed(t *testing.T, r *httptest.ResponseRecorder) []map[string]any {
	t.Helper()
	var out []map[string]any
	if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &out) != nil {
		t.Fatalf("job list: %d %.200s", r.Code, r.Body.String())
	}
	return out
}

func ids(jobs []map[string]any) map[any]bool {
	out := map[any]bool{}
	for _, entry := range jobs {
		out[entry["id"]] = true
	}
	return out
}

// past puts a job into the history that came into this state at that time: a
// playlist of so many tracks, older than every job already there. A complete
// one has its files. The job file gets the history with keep.
func (w *world) past(id, status string, tracks int, at time.Time) *Job {
	w.t.Helper()
	source, e := parseSource(fmt.Sprintf("https://www.deezer.com/playlist/%d", len(w.s.jobs)+1))
	if e != nil {
		w.t.Fatal(e)
	}
	j := &Job{ID: id, Key: fmt.Sprintf("request-from-the-past-%04d", len(w.s.jobs)+1), Status: status, Message: "Saved to iCloud. FLAC integrity and track identities verified.",
		Total: tracks, CreatedAt: at, UpdatedAt: at, Files: []File{},
		Preview: Preview{Source: source, Title: "Playlist " + source.ID, Artist: "Various Artists", Cover: "https://cdn-images.dzcdn.net/images/cover/0123456789abcdef0123456789abcdef/1000x1000-000000-80-0-0.jpg", Total: tracks, At: at}}
	for n := range tracks {
		title := fmt.Sprintf("A track with a title of ordinary length, number %d", n)
		j.Preview.Tracks = append(j.Preview.Tracks, Track{ID: fmt.Sprint(n), Title: title, Artist: "An Artist With A Name", ISRC: fmt.Sprintf("GB%010d", n), Duration: 200})
		if status == "complete" {
			path := filepath.Join(w.s.cfg.CloudRoot, "Playlist", "An Artist With A Name - "+title+".flac")
			j.Files = append(j.Files, File{ID: fileID(path), Name: filepath.Base(path), Path: path, Title: title, Artist: "An Artist With A Name", Size: 30 << 20, Modified: at})
			j.Matched++
		}
	}
	w.s.mu.Lock()
	defer w.s.mu.Unlock()
	w.s.jobs = append(w.s.jobs, j)
	return j
}

// keep writes the history to the job file, as the service does after every
// change.
func (w *world) keep() {
	w.t.Helper()
	w.s.mu.Lock()
	defer w.s.mu.Unlock()
	if e := w.s.saveLocked(); e != nil {
		w.t.Fatal(e)
	}
}

// aged makes a job one that last changed that long ago.
func (w *world) aged(j *Job, d time.Duration) {
	w.s.mu.Lock()
	defer w.s.mu.Unlock()
	j.UpdatedAt = ago(d)
}

// stageOf makes a job's download folder with half a download in it, and the
// result file gofi leaves beside it.
func (w *world) stageOf(j *Job) string {
	w.t.Helper()
	stage := filepath.Join(w.s.cfg.StateDir, "downloads", j.ID)
	if e := os.MkdirAll(stage, 0700); e != nil {
		w.t.Fatal(e)
	}
	for _, path := range []string{filepath.Join(stage, "Artist - Half.flac.part"), stage + ".result.json"} {
		if e := os.WriteFile(path, []byte("fixture"), 0600); e != nil {
			w.t.Fatal(e)
		}
	}
	return stage
}

// left says whether the half download and the result file are still there.
func left(stage string) []bool {
	return []bool{exists(filepath.Join(stage, "Artist - Half.flac.part")), exists(stage + ".result.json")}
}

// PB5: the page asks for the job list every few seconds. A 2,000-track job in
// the history must not make that answer big, and a list the page already has
// is not sent again.
func TestPB5TheJobListStaysSmallAndAnUnchangedListIsNotSentAgain(t *testing.T) {
	w := newWorld(t)
	big := w.past(hexID(1), "complete", 2000, noon)
	for n := 2; n <= 20; n++ {
		w.past(hexID(n), "complete", 12, noon)
	}
	full, _ := json.Marshal(big)
	first := w.list("")
	jobs := listed(t, first)
	t.Logf("job list with a 2,000-track job and 19 others: %d bytes (that one job in full: %d bytes)", first.Body.Len(), len(full))
	if first.Body.Len() > 20*1024 {
		t.Fatalf("the job list is %d bytes", first.Body.Len())
	}
	same(t, "jobs", len(jobs), 20)
	entry := jobs[0]
	same(t, "the big job in the list", []any{entry["id"], entry["key"], entry["status"], entry["message"], entry["matched"], entry["total"], entry["file_count"], entry["created_at"]},
		[]any{big.ID, big.Key, "complete", big.Message, float64(2000), float64(2000), float64(2000), "2026-12-06T12:00:00Z"})
	preview, _ := entry["preview"].(map[string]any)
	same(t, "what the card shows", []any{preview["title"], preview["artist"], preview["cover"], preview["total"]}, []any{big.Preview.Title, big.Preview.Artist, big.Preview.Cover, float64(2000)})
	// An older page asks for a retry with the link.
	source, _ := preview["source"].(map[string]any)
	same(t, "the link", source["url"], big.Preview.Source.URL)
	for _, long := range []string{"files", "tracks"} {
		if _, sent := entry[long]; sent {
			t.Fatalf("the list carries the job's %s", long)
		}
		if _, sent := preview[long]; sent {
			t.Fatalf("the list carries the preview's %s", long)
		}
	}
	same(t, "kind of answer", first.Header().Get("Content-Type"), "application/json")
	tag := first.Header().Get("ETag")
	if len(tag) < 18 || !strings.HasPrefix(tag, `"`) || !strings.HasSuffix(tag, `"`) {
		t.Fatalf("no usable ETag: %q", tag)
	}
	// Unchanged: no body. A proxy that compresses hands the tag back as a weak
	// one, and a client may name several lists it has.
	for _, have := range []string{tag, "W/" + tag, `"another-list", ` + tag} {
		again := w.list(have)
		same(t, "answer for "+have, []any{again.Code, again.Body.Len(), again.Header().Get("ETag")}, []any{304, 0, tag})
	}
	other := w.list(`"another-list"`)
	same(t, "answer for a list the Mac does not have", []any{other.Code, other.Body.Len()}, []any{200, first.Body.Len()})
	// Changed: the new list, with a new tag.
	w.add(deezer(1))
	changed := w.list(tag)
	same(t, "jobs after one was added", len(listed(t, changed)), 21)
	if changed.Header().Get("ETag") == tag {
		t.Fatal("a changed list kept its tag")
	}
}

// The list says how many files a job saved, also when it saved none.
func TestTheListCountsTheFilesOfEveryJob(t *testing.T) {
	w := newWorld(t)
	w.past(hexID(1), "complete", 3, noon)
	w.past(hexID(2), "interrupted", 3, noon)
	jobs := listed(t, w.list(""))
	same(t, "file counts", []any{jobs[0]["file_count"], jobs[1]["file_count"]}, []any{float64(3), float64(0)})
}

// What the list leaves out is there for the asking, one job at a time.
func TestOneJobIsServedInFullWhenAskedFor(t *testing.T) {
	w := newWorld(t)
	w.past(hexID(1), "complete", 2, noon)
	j := w.past(hexID(2), "complete", 3, noon)
	r := request(w.s, "GET", "/api/jobs/"+j.ID, "", "Bearer "+w.s.token, "", "")
	var out struct {
		ID      string
		Files   []File
		Preview Preview
	}
	if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &out) != nil {
		t.Fatalf("%d %.200s", r.Code, r.Body.String())
	}
	same(t, "the job in full", []any{out.ID, len(out.Files), len(out.Preview.Tracks), out.Files[0].Name}, []any{j.ID, 3, 3, j.Files[0].Name})
	same(t, "a job that does not exist", request(w.s, "GET", "/api/jobs/"+hexID(3), "", "Bearer "+w.s.token, "", "").Code, 404)
	same(t, "a caller without the private connection", request(w.s, "GET", "/api/jobs/"+j.ID, "", "", "", "").Code, 401)
}

// stalled is a phone that takes nothing of an answer until it is let go.
type stalled struct {
	*httptest.ResponseRecorder
	started chan struct{} // closed when the answer is on its way
	free    chan struct{} // closed to let the answer through
	once    sync.Once
}

func (s *stalled) Write(b []byte) (int, error) {
	s.once.Do(func() { close(s.started) })
	<-s.free
	return s.ResponseRecorder.Write(b)
}

// A long job goes to a phone that reads slowly. That holds nothing up: the
// job list is answered meanwhile.
func TestASlowReaderOfOneJobHoldsNothingUp(t *testing.T) {
	w := newWorld(t)
	j := w.past(hexID(1), "complete", 2, noon)
	phone := &stalled{ResponseRecorder: httptest.NewRecorder(), started: make(chan struct{}), free: make(chan struct{})}
	done := make(chan struct{})
	go func() {
		defer close(done)
		r := httptest.NewRequest("GET", "/api/jobs/"+j.ID, nil)
		r.Header.Set("Authorization", "Bearer "+w.s.token)
		w.s.ServeHTTP(phone, r)
	}()
	wait(t, "the answer never started", phone.started)
	list := make(chan int, 1)
	go func() { list <- w.list("").Code }()
	select {
	case code := <-list:
		same(t, "the list while the phone still reads", code, 200)
	case <-time.After(2 * time.Second):
		t.Error("the list waits for the phone that reads slowly")
	}
	close(phone.free)
	wait(t, "the slow answer never ended", done)
	same(t, "the slow answer", []any{phone.Code, phone.Header().Get("Content-Type")}, []any{200, "application/json"})
}

// A request that makes or changes a job is answered with that job as the list
// carries it. Asking for a 2,000-track playlist does not send 2,000 tracks
// back to the phone.
func TestARequestIsAnsweredWithTheJobAsTheListCarriesIt(t *testing.T) {
	w := newWorld(t)
	w.answer["deezer"] = map[string]any{"status": "invalid"} // Nothing can run.
	source, e := parseSource("https://www.deezer.com/playlist/9")
	if e != nil {
		t.Fatal(e)
	}
	p := Preview{Source: source, Title: "Playlist 9", Artist: "Various Artists", Total: 2000, At: time.Now()}
	for n := range 2000 {
		p.Tracks = append(p.Tracks, Track{ID: fmt.Sprint(n), Title: fmt.Sprintf("A track with a title of ordinary length, number %d", n), Artist: "An Artist With A Name", Duration: 200})
	}
	w.s.mu.Lock()
	w.s.previews[source.URL] = p
	w.s.mu.Unlock()
	const key = "request-for-a-long-playlist"
	var id any
	asked := func(what, path, body string, code int, status string) {
		t.Helper()
		r := request(w.s, "POST", path, body, "Bearer "+w.s.token, "", "1")
		var entry map[string]any
		if json.Unmarshal(r.Body.Bytes(), &entry) != nil {
			t.Fatalf("%s: %d %.200s", what, r.Code, r.Body.String())
		}
		if id == nil {
			id = entry["id"]
		}
		preview, _ := entry["preview"].(map[string]any)
		_, files := entry["files"]
		_, tracks := preview["tracks"]
		same(t, what, []any{r.Code, entry["id"], entry["key"], entry["status"], entry["total"], entry["file_count"], preview["title"], preview["total"], files, tracks, r.Body.Len() < 2048},
			[]any{code, id, key, status, float64(2000), float64(0), "Playlist 9", float64(2000), false, false, true})
	}
	download := fmt.Sprintf(`{"url":%q,"key":%q}`, source.URL, key)
	asked("the request", "/api/jobs", download, 202, "queued")
	asked("the same request again", "/api/jobs", download, 200, "queued")
	job := fmt.Sprintf("/api/jobs/%v/", id)
	asked("cancel", job+"cancel", "{}", 200, "canceled")
	asked("cancel again", job+"cancel", "{}", 200, "canceled")
	asked("retry", job+"retry", "{}", 200, "queued")
	asked("retry again", job+"retry", "{}", 200, "queued")
	same(t, "the job itself keeps its tracks", len(w.job(fmt.Sprint(id)).Preview.Tracks), 2000)
}

// The list still says everything a card shows about a waiting job, and the
// request ID the page matches its own pending requests with.
func TestTheListKeepsWhatTheCardsAndThePendingRequestsNeed(t *testing.T) {
	w := newWorld(t)
	w.got = unreachedRun
	j := w.add(deezer(1))
	w.work()
	entry := listed(t, w.list(""))[0]
	same(t, "the waiting job", []any{entry["id"], entry["key"], entry["status"], entry["reason"], entry["provider"], entry["attempt"], entry["retry_at"], entry["message"], entry["file_count"]},
		[]any{j.ID, j.Key, "retry_wait", "network", "deezer", float64(1), "2026-12-06T12:00:30Z", "Deezer could not be reached.", float64(0)})
}

// A finished download needs its folder no more: its tracks are in the music
// folder.
func TestTheFolderOfAFinishedDownloadGoesAtOnce(t *testing.T) {
	w := newWorld(t)
	var stage string
	w.got = func(j *Job, folder string) fetched {
		stage = folder
		// gofi leaves its result file beside the folder.
		if e := os.WriteFile(folder+".result.json", []byte("{}"), 0600); e != nil {
			t.Error(e)
		}
		return w.ok(j, folder)
	}
	done := w.add(deezer(1))
	w.work()
	same(t, "state", done.Status, "complete")
	same(t, "the folder and the result file", []bool{exists(stage), exists(stage + ".result.json")}, []bool{false, false})
	if len(done.Files) != 1 {
		t.Fatalf("saved files: %v", done.Files)
	}
	// The track itself is a file of its own in the music folder.
	if info, e := os.Stat(done.Files[0].Path); e != nil || !info.Mode().IsRegular() || !within(w.s.cfg.CloudRoot, done.Files[0].Path) {
		t.Fatalf("the saved track is gone: %v", e)
	}
}

// A folder that outlived its finished download, because the service stopped
// in between, goes the next time the worker looks.
func TestTheLeftoverFolderOfAFinishedDownloadGoesAfterARestart(t *testing.T) {
	w := newWorld(t)
	j := w.past(hexID(1), "complete", 1, ago(time.Minute))
	w.keep()
	stage := w.stageOf(j)
	restart(t, w)
	w.work()
	same(t, "folder and result file", left(stage), []bool{false, false})
}

// A stopped download keeps its folder for seven days: Retry continues there.
// Then the folder goes. The job stays in the history.
func TestAStoppedDownloadKeepsItsFolderForSevenDays(t *testing.T) {
	w := newWorld(t)
	type stopped struct {
		j     *Job
		stage string
		stays bool
	}
	var all []stopped
	for _, status := range []string{"interrupted", "canceled", "failed", "needs_review", "blocked"} {
		for _, stays := range []bool{true, false} {
			since := week - time.Minute
			if !stays {
				since = week + time.Minute
			}
			j := w.past(hexID(len(all)+1), status, 1, ago(since))
			all = append(all, stopped{j, w.stageOf(j), stays})
		}
	}
	w.keep()
	w.work()
	for _, each := range all {
		same(t, fmt.Sprintf("%s job, kept=%v: folder and result file", each.j.Status, each.stays), left(each.stage), []bool{each.stays, each.stays})
	}
	same(t, "history", len(listed(t, w.list(""))), len(all))
	same(t, "history in the job file", len(w.onDisk()), len(all))
}

// The seven days count from when the download stopped, not from when it was
// asked for.
func TestTheSevenDaysCountFromWhenTheDownloadStopped(t *testing.T) {
	w := newWorld(t)
	j := w.past(hexID(1), "interrupted", 1, ago(30*24*time.Hour))
	w.aged(j, time.Hour)
	stage := w.stageOf(j)
	w.work()
	same(t, "folder and result file", left(stage), []bool{true, true})
}

// A download that is still to be done keeps its folder however long it waits.
func TestADownloadThatIsStillToBeDoneKeepsItsFolderHoweverLongItWaits(t *testing.T) {
	for want, arrange := range map[string]func(w *world){
		"needs_auth": func(w *world) { w.answer["deezer"] = map[string]any{"status": "invalid"} },
		"retry_wait": func(w *world) { w.got = unreachedRun },
	} {
		w := newWorld(t)
		arrange(w)
		j := w.add(deezer(1))
		w.work()
		same(t, "state", j.Status, want)
		stage := w.stageOf(j)
		w.aged(j, 365*24*time.Hour)
		w.work()
		same(t, want+": state, folder and result file", []any{j.Status, left(stage)}, []any{want, []bool{true, true}})
	}
}

// After the seven days Retry still works: it starts the download over.
func TestARetryAfterTheFolderIsGoneStartsOver(t *testing.T) {
	w := newWorld(t)
	var stage string
	w.got = func(_ *Job, folder string) fetched {
		stage = folder
		if e := os.WriteFile(filepath.Join(folder, "Artist - First.flac"), []byte("fLaC fixture"), 0600); e != nil {
			t.Error(e)
		}
		w.saved = append(w.saved, "First")
		return fetched{code: failure.ExitInterrupted}
	}
	album := w.add("https://www.deezer.com/album/77", "First", "Second")
	w.work()
	same(t, "state and the first track", []any{album.Status, exists(filepath.Join(stage, "Artist - First.flac"))}, []any{"interrupted", true})
	w.aged(album, week+time.Minute)
	w.work()
	same(t, "the folder after seven days", exists(stage), false)
	w.got = w.ok
	same(t, "retry", w.retry(album).Code, 200)
	w.work()
	same(t, "the album", []any{album.Status, album.Matched}, []any{"complete", 2})
	same(t, "downloaded tracks", w.saved, []string{"First", "First", "Second"})
}

// The history holds 200 jobs. The oldest job that is at rest makes room, with
// its folder. A job that is still to be done never does.
func TestTheHistoryHolds200JobsAndTheOldestAtRestMakesRoom(t *testing.T) {
	w := newWorld(t)
	w.answer["deezer"] = map[string]any{"status": "invalid"} // Nothing can run: every job waits for a sign-in.
	for n := 1; n <= 199; n++ {
		w.past(hexID(n), "interrupted", 1, ago(time.Hour))
	}
	waiting := w.past(hexID(200), "queued", 1, ago(time.Hour)) // The oldest of all, and still to be done.
	w.keep()
	oldest, second := w.job(hexID(199)), w.job(hexID(198))
	stages := []string{w.stageOf(waiting), w.stageOf(oldest), w.stageOf(second)}
	w.work()
	same(t, "history at 200", []any{len(listed(t, w.list(""))), left(stages[1])}, []any{200, []bool{true, true}})
	same(t, "one more request", w.post(deezer(1)), 202)
	w.work()
	jobs := listed(t, w.list(""))
	has := ids(jobs)
	same(t, "history", []any{len(jobs), len(w.onDisk())}, []any{200, 200})
	same(t, "kept: the new job, the waiting job and the second oldest at rest; gone: the oldest at rest",
		[]bool{jobs[0]["key"] == "request-number-0001", has[waiting.ID], has[second.ID], has[oldest.ID]}, []bool{true, true, true, false})
	same(t, "folders: the waiting job's, the one that made room, the second oldest", [][]bool{left(stages[0]), left(stages[1]), left(stages[2])},
		[][]bool{{true, true}, {false, false}, {true, true}})
}

// A history that is too long by more than one, as an older version of the
// service may leave it, is cut to 200 in one go.
func TestALongerHistoryIsCutTo200(t *testing.T) {
	w := newWorld(t)
	for n := 1; n <= 205; n++ {
		w.past(hexID(n), "complete", 1, ago(time.Hour))
	}
	w.keep()
	same(t, "history in the job file before", len(w.onDisk()), 205)
	w.work()
	has := ids(listed(t, w.list("")))
	same(t, "history", []any{len(has), len(w.onDisk()), has[hexID(1)], has[hexID(200)], has[hexID(201)], has[hexID(205)]}, []any{200, 200, true, true, false, false})
}

// A job leaves the history only when its folder is gone. One whose folder
// cannot be removed stays, and the next oldest makes room.
func TestAJobWhoseFolderCannotBeRemovedStaysInTheHistory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can remove any folder")
	}
	w := newWorld(t)
	for n := 1; n <= 201; n++ {
		w.past(hexID(n), "interrupted", 1, ago(time.Hour))
	}
	w.keep()
	oldest, second := w.job(hexID(201)), w.job(hexID(200))
	stuck, free := w.stageOf(oldest), w.stageOf(second)
	// Nothing can be taken out of the oldest job's folder.
	if e := os.Chmod(stuck, 0500); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = os.Chmod(stuck, 0700) })
	w.work()
	has := ids(listed(t, w.list("")))
	same(t, "history: size, the job whose folder is stuck, the next oldest", []any{len(has), len(w.onDisk()), has[oldest.ID], has[second.ID]}, []any{200, 200, true, false})
	same(t, "folders: the stuck one, the one that made room", [][]bool{left(stuck), left(free)}, [][]bool{{true, true}, {false, false}})
}

// The job file is only data. An ID in it that this service did not make names
// no folder: nothing is removed for it and nothing is made for it.
func TestAJobWhoseIDIsNotOursNamesNoFolder(t *testing.T) {
	w := newWorld(t)
	root := w.s.cfg.StateDir
	short, upper := strings.Repeat("a", 31), strings.Repeat("A", 32)
	stays := []string{filepath.Join(root, "precious", "file"), filepath.Join(root, "downloads", short, "file"), filepath.Join(root, "downloads", upper, "file")}
	for _, path := range stays {
		if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
			t.Fatal(e)
		}
		if e := os.WriteFile(path, []byte("fixture"), 0600); e != nil {
			t.Fatal(e)
		}
	}
	// The folder of a download that can still be retried sits beside them.
	recent := w.past(hexID(1), "interrupted", 1, ago(time.Hour))
	stays = append(stays, filepath.Join(w.stageOf(recent), "Artist - Half.flac.part"), w.s.cfg.TokenFile, filepath.Join(root, "jobs.json"))
	foreign := []string{"", ".", "..", "../precious", hexID(2) + "/../../precious", short, upper}
	for _, id := range foreign {
		w.past(id, "complete", 1, ago(time.Hour)) // Complete: its folder would go at once.
	}
	w.keep()
	w.work()
	for _, path := range stays {
		if !exists(path) {
			t.Fatalf("%s was removed", strings.TrimPrefix(path, root))
		}
	}
	same(t, "history", len(listed(t, w.list(""))), 1+len(foreign))
	// Such a job cannot run either.
	bad := w.past("../made", "queued", 1, ago(time.Minute))
	w.work()
	same(t, "state and gofi runs", []any{bad.Status, bad.Message, len(w.runs)}, []any{"failed", "Could not create a download folder.", 0})
	same(t, "a folder outside the downloads", exists(filepath.Join(root, "made")), false)
}

// Such a job still leaves a full history: there is nothing to remove for it.
func TestAJobWhoseIDIsNotOursStillLeavesAFullHistory(t *testing.T) {
	w := newWorld(t)
	for n := 1; n <= 200; n++ {
		w.past(hexID(n), "interrupted", 1, ago(time.Hour))
	}
	w.past("made-by-hand", "interrupted", 1, ago(time.Hour))
	w.keep()
	w.work()
	has := ids(listed(t, w.list("")))
	same(t, "history: size, the job made by hand, the oldest of ours", []any{len(has), has["made-by-hand"], has[hexID(200)]}, []any{200, false, true})
}

// A stopped download says how long its tracks are kept.
func TestEveryStoppedDownloadSaysHowLongItsTracksAreKept(t *testing.T) {
	ran := func(got func(*Job, string) fetched) func(w *world) *Job {
		return func(w *world) *Job {
			w.got = got
			j := w.add(deezer(1))
			w.work()
			return j
		}
	}
	for name, stop := range map[string]func(w *world) *Job{
		"canceled":            func(w *world) *Job { j := w.add(deezer(1)); w.cancel(j); return j },
		"interrupted":         ran(interruptedRun),
		"stopped by a signal": ran(func(*Job, string) fetched { return fetched{code: failure.ExitSignal} }),
		"out of disk space": ran(func(*Job, string) fetched {
			return fetched{code: failure.ExitInterrupted, result: &gofiResult{Schema: 1, ExitCode: failure.ExitInterrupted, Reason: "disk_full"}}
		}),
		"cut off with the service": func(w *world) *Job {
			ctx, stop := context.WithCancel(context.Background())
			w.s.ctx = ctx
			return ran(func(*Job, string) fetched { stop(); return fetched{} })(w)
		},
		"running when the service restarted": func(w *world) *Job {
			file := filepath.Join(w.s.cfg.StateDir, "jobs.json")
			var during []byte
			j := ran(func(*Job, string) fetched { during, _ = os.ReadFile(file); return fetched{code: failure.ExitSignal} })(w)
			if e := os.WriteFile(file, during, 0600); e != nil {
				t.Fatal(e)
			}
			restart(t, w)
			return w.job(j.ID)
		},
		"out of automatic tries": func(w *world) *Job {
			w.answer["deezer"] = map[string]any{"status": "transport_error"}
			j := w.add(deezer(1))
			w.work()
			w.pass(25 * time.Hour) // The Mac slept through a day of tries.
			w.work()
			return j
		},
	} {
		if j := stop(newWorld(t)); !strings.Contains(j.Message, "Completed files are kept for 7 days.") {
			t.Errorf("%s (%s, %s): %q", name, j.Status, j.Reason, j.Message)
		}
	}
}
