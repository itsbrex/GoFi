package companion

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"mime"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/d-fi/GoFi/internal/failure"
)

type File struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Path     string    `json:"path"`
	Title    string    `json:"title"`
	Artist   string    `json:"artist"`
	ISRC     string    `json:"isrc,omitempty"`
	Size     int64     `json:"size"`
	Modified time.Time `json:"modified"`
}

// Job is one requested download. It waits as queued, retry_wait (the provider
// could not be used; it tries again by itself) or needs_auth (a sign-in is
// missing; it continues when the sign-in is back). It runs as running. Every
// other state is kept until someone acts.
type Job struct {
	ID        string    `json:"id"`
	Key       string    `json:"key"`
	Preview   Preview   `json:"preview"`
	Status    string    `json:"status"`
	Message   string    `json:"message"`
	Files     []File    `json:"files"`
	Matched   int       `json:"matched"`
	Total     int       `json:"total"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	// Why the job waits or ended, as a fixed word: auth_required, network,
	// rate_limited, provider_error, retries_exhausted, account_cannot_stream,
	// configuration, disk_full, interrupted, stopped.
	Reason string `json:"reason,omitempty"`
	// While the job waits behind a gate: whose gate, the failed tries so far,
	// the next try, whether that time is the provider's own deadline, and
	// since when the tries have been failing.
	Provider  string             `json:"provider,omitempty"`
	Attempt   int                `json:"attempt,omitempty"`
	RetryAt   *time.Time         `json:"retry_at,omitempty"`
	Deadline  bool               `json:"deadline,omitempty"`
	HeldSince *time.Time         `json:"held_since,omitempty"`
	cancel    context.CancelFunc // set while a run of this job is under way
	retried   time.Time          // the last retry by hand
}

// At most this many jobs are still to be done at one time.
const queueLimit = 10

// The history holds this many jobs. When it is over, the oldest jobs at rest
// make room.
const historyLimit = 200

// A stopped download keeps its folder this long, so that Retry continues
// where the download stopped. Then the folder goes. The job stays in the
// history, and a later Retry starts over.
const stageRetention = 7 * 24 * time.Hour

// keptNote tells the person how long the tracks of a stopped download stay.
var keptNote = fmt.Sprintf("Completed files are kept for %d days.", stageRetention/(24*time.Hour))

func waiting(status string) bool {
	return status == "queued" || status == "retry_wait" || status == "needs_auth"
}

// active reports whether a job is still to be done: it runs or it waits.
func active(status string) bool { return status == "running" || waiting(status) }

// providers names the accounts a job needs: Deezer for the audio, and Spotify
// too when the link is a Spotify link.
func (j *Job) providers() []string {
	if j.Preview.Source.Service == "spotify" {
		return providers
	}
	return providers[:1]
}

// rest puts the job into a state it stays in until someone acts.
func (j *Job) rest(status, reason, message string) {
	j.Status, j.Reason, j.Message = status, reason, message
	j.Provider, j.Attempt, j.RetryAt, j.Deadline, j.HeldSince = "", 0, nil, false, nil
	j.UpdatedAt = time.Now()
}

var providerNames = map[string]string{"deezer": "Deezer", "spotify": "Spotify"}

// heldMessage says in one sentence what a waiting job waits for. The page
// adds the time of the next try.
func heldMessage(g *gate, provider string) string {
	name := providerNames[provider]
	switch {
	case g.mode == "auth":
		return name + " sign-in needed. Open Connections and sign in. This download then continues by itself."
	case g.reason == "network":
		return name + " could not be reached."
	case g.reason == "rate_limited":
		return name + " asked for a pause."
	}
	return name + " had a problem."
}

// heldBy marks the job as waiting behind a closed gate. It reports whether
// that changed anything.
func (j *Job) heldBy(g *gate, provider string, now time.Time) bool {
	status, since := "retry_wait", j.HeldSince
	if g.mode == "auth" {
		// Waiting for the person is not a failed try: the 24 hours start afresh.
		status, since = "needs_auth", nil
	} else if since == nil {
		since = &now
	}
	if j.Status == status && j.Provider == provider && j.Reason == g.reason && j.Attempt == g.attempt && j.Deadline == g.deadline &&
		j.RetryAt != nil && j.RetryAt.Equal(g.next) && (j.HeldSince == nil) == (since == nil) {
		return false
	}
	next := g.next
	j.Status, j.Provider, j.Reason, j.Attempt, j.Deadline, j.RetryAt, j.HeldSince = status, provider, g.reason, g.attempt, g.deadline, &next, since
	j.Message = heldMessage(g, provider)
	j.UpdatedAt = time.Now()
	return true
}

// release takes the waiting mark off a job that no closed gate holds any
// more: it is in the queue again. The time of its first failed try stays, so
// its 24 hours go on if the next try fails too.
func (j *Job) release() {
	j.Status, j.Reason, j.Message = "queued", "", "Waiting for your Mac"
	j.Provider, j.Attempt, j.RetryAt, j.Deadline = "", 0, nil, false
	j.UpdatedAt = time.Now()
}

func (s *Server) enqueue(w http.ResponseWriter, r *http.Request) {
	var in struct {
		URL string `json:"url"`
		Key string `json:"key"`
	}
	if !decode(w, r, &in) {
		return
	}
	if !regexp.MustCompile(`^[A-Za-z0-9-]{16,80}$`).MatchString(in.Key) {
		reject(w, "A request ID is required.")
		return
	}
	source, e := parseSource(in.URL)
	if e != nil {
		reject(w, e.Error())
		return
	}
	s.mu.Lock()
	for _, j := range s.jobs {
		if j.Key == in.Key {
			if j.Preview.Source.URL != source.URL {
				s.mu.Unlock()
				reject(w, "Request ID already belongs to another download.")
				return
			}
			respond(w, 200, brief(j))
			s.mu.Unlock()
			return
		}
	}
	p, ok := s.previews[source.URL]
	if !ok || time.Since(p.At) > 30*time.Minute {
		s.mu.Unlock()
		// The code lets the page preview again by itself and send the same request.
		respond(w, 422, map[string]string{"error": "Preview this link again before downloading.", "code": "preview_required"})
		return
	}
	if s.activeLocked() >= queueLimit {
		s.mu.Unlock()
		respond(w, 429, map[string]string{"error": "Queue is full. Wait for a download to finish."})
		return
	}
	now := time.Now()
	j := &Job{ID: newID(), Key: in.Key, Preview: p, Status: "queued", Message: "Waiting for your Mac", Files: []File{}, Total: len(p.Tracks), CreatedAt: now, UpdatedAt: now}
	s.jobs = append([]*Job{j}, s.jobs...)
	if e := s.saveLocked(); e != nil {
		s.jobs = s.jobs[1:]
		s.mu.Unlock()
		fail(w, "Could not save this job. Nothing was started.")
		return
	}
	respond(w, 202, brief(j))
	s.mu.Unlock()
	s.poke()
}

// summary is a job as the job list carries it: all that a card shows. The
// tracks and the saved files are left out, and the files are counted. They
// can be thousands, and the page asks for the list every few seconds.
type summary struct {
	*Job
	Preview   summaryPreview `json:"preview"`
	Files     *struct{}      `json:"files,omitempty"` // takes the place of the job's files, and is never set
	FileCount int            `json:"file_count"`
}

type summaryPreview struct {
	Preview
	Tracks *struct{} `json:"tracks,omitempty"` // takes the place of the preview's tracks, and is never set
}

// brief is a job as the job list carries it. It is also the answer to a
// request that makes or changes a job: the page asked for no tracks.
func brief(j *Job) summary {
	return summary{Job: j, Preview: summaryPreview{Preview: j.Preview}, FileCount: len(j.Files)}
}

// listJobs answers the job list. The answer names itself with a tag. A page
// that sends the tag of the list it has gets 304 and no list while nothing
// changed.
func (s *Server) listJobs(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	list := make([]summary, len(s.jobs))
	for n, j := range s.jobs {
		list[n] = brief(j)
	}
	body, e := json.Marshal(list)
	s.mu.Unlock()
	if e != nil {
		respond(w, 500, map[string]string{"error": "Could not read the job list."})
		return
	}
	sum := sha256.Sum256(body)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("ETag", `"`+hex.EncodeToString(sum[:16])+`"`)
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(body))
}

// showJob answers one job in full: with its tracks and its saved files. That
// can be a megabyte, so it is sent after the lock is given back: a phone that
// reads slowly holds nothing up.
func (s *Server) showJob(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/api/jobs/")
	var body []byte
	s.mu.Lock()
	for _, j := range s.jobs {
		if j.ID == id {
			body, _ = json.Marshal(j)
			break
		}
	}
	s.mu.Unlock()
	if body == nil {
		respond(w, 404, map[string]string{"error": "Download not found."})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}

// activeLocked counts the jobs that are still to be done. One that waits for
// a sign-in or for its next try is among them.
func (s *Server) activeLocked() int {
	count := 0
	for _, j := range s.jobs {
		if active(j.Status) {
			count++
		}
	}
	return count
}

// retryJob puts a stopped job back in the queue: the same job and the same
// folder, so what is already downloaded is not fetched again. A job that is
// still to be done, or done, is answered as it is: a second tap, or a tap
// whose answer was lost, changes nothing. No gate is touched: the job waits
// for its provider like every other job.
func (s *Server) retryJob(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/jobs/"), "/retry")
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	var j *Job
	for _, each := range s.jobs {
		if each.ID == id {
			j = each
		}
	}
	switch {
	case j == nil:
		respond(w, 404, map[string]string{"error": "Download not found."})
	case active(j.Status) || j.Status == "complete":
		respond(w, 200, brief(j))
	case j.cancel != nil:
		// A canceled run takes a moment to stop, and would end the new one.
		respond(w, 409, map[string]string{"error": "This download is still stopping. Retry in a moment."})
	case now.Sub(j.retried) < time.Minute:
		respond(w, 429, map[string]string{"error": "This download was retried less than a minute ago. Wait a minute, then retry."})
	case s.activeLocked() >= queueLimit:
		respond(w, 429, map[string]string{"error": "Queue is full. Wait for a download to finish."})
	default:
		before := *j
		j.rest("queued", "", "Waiting for your Mac")
		j.retried = now
		if e := s.saveLocked(); e != nil {
			*j = before
			fail(w, "Could not save this retry. Nothing was started.")
			return
		}
		respond(w, 200, brief(j))
		s.poke()
	}
}

func (s *Server) cancelJob(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/jobs/"), "/cancel")
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, j := range s.jobs {
		if j.ID == id {
			if active(j.Status) {
				j.rest("canceled", "", "Canceled. "+keptNote)
				if j.cancel != nil {
					j.cancel()
				}
				_ = s.saveLocked()
			}
			respond(w, 200, brief(j))
			return
		}
	}
	respond(w, 404, map[string]string{"error": "Download not found."})
}

// work is the one worker. It runs the oldest job that no gate holds, then the
// next, and sleeps until a job arrives, a gate moves or a gate is due.
func (s *Server) work() {
	for s.ctx.Err() == nil {
		ran, wait := s.advance()
		if ran {
			continue
		}
		timer := time.NewTimer(wait)
		select {
		case <-s.ctx.Done():
		case <-s.wake:
		case <-timer.C:
		}
		timer.Stop()
	}
}

// step runs one job if one is ready. It reports whether it did.
func (s *Server) step() bool {
	ran, _ := s.advance()
	return ran
}

func (s *Server) advance() (bool, time.Duration) {
	s.tidy()
	s.mu.Lock()
	j, wait := s.next()
	s.mu.Unlock()
	if j == nil {
		return false, wait
	}
	s.runJob(j)
	return true, 0
}

// tidy keeps the history and the download folders from growing forever. Only
// the worker calls it, between two runs, so no run is under way.
//
// The folder of a complete job goes: its tracks are in the music folder. A
// job at rest loses its folder after stageRetention and stays in the history.
// When the history is over its limit, the oldest jobs at rest leave it, each
// one only when its folder is gone. A job that is still to be done keeps its
// place and its folder.
func (s *Server) tidy() {
	s.mu.Lock()
	over := len(s.jobs) - historyLimit
	kept := make([]*Job, 0, len(s.jobs))
	var stale []string
	stuck := false
	for _, j := range slices.Backward(s.jobs) { // Oldest first.
		switch {
		case active(j.Status):
		case over > 0:
			// The folder goes while the job cannot be retried: under the lock.
			if s.clear(j.ID) {
				over--
				continue
			}
			stuck = true
		case j.Status == "complete" || time.Since(j.UpdatedAt) > stageRetention:
			stale = append(stale, j.ID)
		}
		kept = append(kept, j)
	}
	if len(kept) < len(s.jobs) {
		slices.Reverse(kept)
		s.jobs = kept
		if e := s.saveLocked(); e != nil {
			log.Print("Job history write failed")
		}
	}
	s.mu.Unlock()
	for _, id := range stale {
		if !s.clear(id) {
			stuck = true
		}
	}
	if stuck {
		log.Print("Download folder cleanup failed")
	}
}

// A job ID this service made: 16 random bytes as hex.
var madeID = regexp.MustCompile(`^[a-f0-9]{32}$`)

// stage names the download folder of a job. Only an ID this service made
// names one: the job file is data, and no path is built from it unchecked.
func (s *Server) stage(id string) (string, bool) {
	if !madeID.MatchString(id) {
		return "", false
	}
	return filepath.Join(s.cfg.StateDir, "downloads", id), true
}

// clear removes a job's download folder and the result file gofi leaves
// beside it. It reports whether nothing of them is left. Links in the folder
// are removed as links: the tracks they point to, in the music folder, stay.
func (s *Server) clear(id string) bool {
	stage, ours := s.stage(id)
	if !ours {
		return true // Such a job has no folder.
	}
	return os.RemoveAll(stage) == nil && os.RemoveAll(stage+".result.json") == nil
}

// next finds the oldest waiting job that no closed gate holds. On the way it
// marks the jobs behind a closed gate as waiting, puts those whose gate has
// opened back into the queue, and keeps as interrupted every job that is out
// of automatic tries. It also says how long until a gate is due, at most a
// minute. The caller holds s.mu.
func (s *Server) next() (*Job, time.Duration) {
	now := s.now()
	wait := time.Minute
	var ready *Job
	changed := false
	s.authMu.Lock()
	for _, j := range slices.Backward(s.jobs) { // Oldest first.
		if !waiting(j.Status) {
			continue
		}
		if s.spentLocked(j, now) {
			j.rest("interrupted", "retries_exhausted", "Tried for 24 hours without luck. "+keptNote+" Retry when you are ready.")
			changed = true
			continue
		}
		g, name := s.holderLocked(j, now)
		if g == nil {
			// A waiting mark says that a closed gate holds the job now.
			if j.Status != "queued" {
				j.release()
				changed = true
			}
			if ready == nil {
				ready = j
			}
			continue
		}
		if j.heldBy(g, name, now) {
			changed = true
		}
		wait = min(wait, g.next.Sub(now))
	}
	s.authMu.Unlock()
	if changed {
		if e := s.saveLocked(); e != nil {
			log.Print("Job history write failed")
		}
	}
	return ready, wait
}

// holderLocked returns the closed gate a job waits behind. A sign-in gate
// comes before a retry gate: that one needs the person.
func (s *Server) holderLocked(j *Job, now time.Time) (*gate, string) {
	var found *gate
	var of string
	for _, name := range j.providers() {
		g := s.gates[name]
		if !g.holds(now) {
			continue
		}
		if found == nil || (g.mode == "auth" && found.mode != "auth") || (g.mode == found.mode && g.next.After(found.next)) {
			found, of = g, name
		}
	}
	return found, of
}

// spentLocked reports whether a job is out of automatic tries: 24 hours of
// failed ones, and nothing but plain retry gates in its way. A time the
// provider named and a missing sign-in are waited out, however long.
func (s *Server) spentLocked(j *Job, now time.Time) bool {
	if j.HeldSince == nil || now.Sub(*j.HeldSince) <= retryWindow {
		return false
	}
	gated := false
	for _, name := range j.providers() {
		g := s.gates[name]
		if g == nil {
			continue
		}
		if g.mode != "retry" || g.deadline {
			return false
		}
		gated = true
	}
	return gated
}

// hold makes a job wait if one of its gates is closed. It reports whether the
// job waits now.
func (s *Server) hold(j *Job) bool {
	return s.holdAfter(j, func(time.Time) {})
}

// holdAfter moves gates and marks the job as waiting behind them in one step,
// so nothing can open the gate in between and leave the job stranded.
func (s *Server) holdAfter(j *Job, move func(now time.Time)) bool {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.authMu.Lock()
	defer s.authMu.Unlock()
	move(now)
	g, name := s.holderLocked(j, now)
	if g == nil {
		return false
	}
	if j.Status != "canceled" && j.heldBy(g, name, now) {
		if e := s.saveLocked(); e != nil {
			log.Print("Job history write failed")
		}
	}
	return true
}

type tailBuffer struct {
	mu sync.Mutex
	b  []byte
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(p)
	b.b = append(b.b, p...)
	if len(b.b) > 65536 {
		b.b = b.b[len(b.b)-65536:]
	}
	return n, nil
}
func (b *tailBuffer) text() string { b.mu.Lock(); defer b.mu.Unlock(); return string(b.b) }

func (s *Server) runJob(j *Job) {
	s.mu.Lock()
	if j.Status == "canceled" {
		s.mu.Unlock()
		return
	}
	ctx, cancel := context.WithTimeout(s.ctx, 2*time.Hour)
	j.cancel = cancel
	j.Status = "running"
	j.Message = "Checking iCloud folder access"
	_ = s.saveLocked()
	s.mu.Unlock()
	defer func() {
		cancel()
		// The run is over: from now on the job can be started again.
		s.mu.Lock()
		j.cancel = nil
		s.mu.Unlock()
	}()
	// Only folder access "blocks" a job: nothing but the person can lift it.
	if _, e := s.library(); e != nil {
		s.end(j, "blocked", "", "Your Mac cannot open the iCloud music folder. Finish macOS file access approval, then retry.")
		return
	}
	names := j.providers()
	if !s.signedIn(ctx, j, names, checkJob) {
		return
	}
	stage, ours := s.stage(j.ID)
	if !ours || os.MkdirAll(stage, 0700) != nil {
		s.end(j, "failed", "", "Could not create a download folder.")
		return
	}
	s.update(j, "running", "Downloading FLAC on your Mac")
	got := s.fetch(ctx, j, stage)
	if ctx.Err() != nil {
		s.cut(j)
		return
	}
	if got.code == failure.ExitAuthRequired {
		if blamed := got.blamed(names); s.mayRecover(blamed) {
			// The check said "signed in" and gofi says otherwise. gofi is the
			// judge: one recovery, then one more run.
			if !s.signedIn(ctx, j, blamed, checkRecover) {
				return
			}
			s.update(j, "running", "Downloading FLAC on your Mac")
			got = s.fetch(ctx, j, stage)
			if ctx.Err() != nil {
				s.cut(j)
				return
			}
		}
		if got.code == failure.ExitAuthRequired {
			blamed := got.blamed(names)
			s.holdAfter(j, func(now time.Time) { s.latchLocked(blamed, now) })
			return
		}
	}
	if reason, passes := map[int]string{failure.ExitNetwork: "network", failure.ExitRateLimited: "rate_limited", failure.ExitProvider: "provider_error"}[got.code]; passes {
		blamed, until := got.blamed(names), got.deadline()
		s.holdAfter(j, func(now time.Time) { s.backoffLocked(blamed, reason, until, now) })
		return
	}
	switch got.code {
	case failure.ExitCapability:
		s.open(names)
		s.end(j, "failed", "account_cannot_stream", "This Deezer account does not allow FLAC downloads.")
		return
	case failure.ExitConfiguration:
		s.end(j, "failed", "configuration", "GoFi on your Mac is not set up for this download. Check its setup, then retry.")
		return
	case failure.ExitInterrupted:
		if got.reason() == "disk_full" {
			s.end(j, "interrupted", "disk_full", "Your Mac is out of disk space. Free some space, then retry. "+keptNote)
			return
		}
		s.end(j, "interrupted", got.reason(), "Download interrupted. "+keptNote)
		return
	case failure.ExitSignal:
		s.end(j, "interrupted", "stopped", "Download stopped. "+keptNote)
		return
	}
	// gofi got a real answer from its providers: they can be used again.
	s.open(names)
	s.update(j, "running", "Verifying FLAC and saving to iCloud")
	var files []File
	var verificationError bool
	err := filepath.WalkDir(stage, func(path string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if d.IsDir() || strings.ToLower(filepath.Ext(path)) != ".flac" {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		real, e := filepath.EvalSymlinks(path)
		if e != nil || (!within(stage, real) && !within(s.cfg.CloudRoot, real)) {
			verificationError = true
			return nil
		}
		vctx, vcancel := context.WithTimeout(ctx, 60*time.Second)
		defer vcancel()
		if exec.CommandContext(vctx, s.cfg.Flac, "--test", "--silent", real).Run() != nil {
			verificationError = true
			return nil
		}
		folder := map[string]string{"track": "Tracks", "album": "Albums", "playlist": "Playlist"}[j.Preview.Source.Kind]
		cloud := filepath.Join(s.cfg.CloudRoot, folder)
		final := exec.CommandContext(vctx, "/bin/bash", s.cfg.CloudHelper, "finalize", path, stage, cloud)
		final.Env = append(os.Environ(), "GOFI_CLOUD_CONFLICT_POLICY=fail")
		if final.Run() != nil {
			verificationError = true
			return nil
		}
		real, e = filepath.EvalSymlinks(path)
		if e != nil || !within(s.cfg.CloudRoot, real) {
			verificationError = true
			return nil
		}
		rel, e := filepath.Rel(s.cfg.CloudRoot, real)
		if e != nil {
			verificationError = true
			return nil
		}
		local := filepath.Join(s.cfg.LocalRoot, rel)
		if _, e = os.Lstat(local); os.IsNotExist(e) {
			if os.MkdirAll(filepath.Dir(local), 0755) != nil || os.Symlink(real, local) != nil {
				verificationError = true
			}
		}
		f, e := s.describeFile(vctx, real, true)
		if e != nil {
			verificationError = true
			return nil
		}
		files = append(files, f)
		return nil
	})
	if err != nil {
		verificationError = true
	}
	matched := 0
	for _, want := range j.Preview.Tracks {
		for _, have := range files {
			if trackMatches(want, have) {
				matched++
				break
			}
		}
	}
	s.mu.Lock()
	j.Files = files
	j.Matched = matched
	s.mu.Unlock()
	text := strings.ToLower(got.text)
	msg := "Saved to iCloud. FLAC integrity and track identities verified."
	status := "complete"
	switch {
	case strings.Contains(text, "formatunavailable"):
		status = "needs_review"
		msg = "Requested format unavailable for one or more tracks. Verified files are preserved."
	case strings.Contains(text, "wronglicense"):
		status = "needs_review"
		msg = "Deezer denied the requested format. Check account capabilities."
	case got.code != failure.ExitOK || verificationError || matched != len(j.Preview.Tracks):
		status = "needs_review"
		msg = fmt.Sprintf("Verified %d of %d tracks. Completed files are preserved; review before retrying.", matched, len(j.Preview.Tracks))
	}
	s.end(j, status, "", msg)
	s.libraryMu.Lock()
	s.libraryAt = time.Time{}
	s.libraryMu.Unlock()
}

// signedIn checks the accounts a job needs. It reports whether the download
// may start; if not, it has put the job where it belongs: waiting behind a
// gate, or failed when waiting cannot help.
func (s *Server) signedIn(ctx context.Context, j *Job, names []string, mode int) bool {
	s.update(j, "running", "Checking account and FLAC access")
	a := s.checkAuth(ctx, names, mode)
	if ctx.Err() != nil {
		s.cut(j)
		return false
	}
	for _, name := range names {
		entry, _ := a[name].(map[string]any)
		switch status := statusOf(a, name); {
		case status == "configuration_error":
			s.end(j, "failed", "configuration", "GoFi on your Mac is not set up for this download. Check its setup, then retry.")
			return false
		case status == "capability_required":
			s.end(j, "failed", "account_cannot_stream", "This "+providerNames[name]+" account does not allow this download.")
			return false
		case status == "authenticated" && name == "deezer" && entry["lossless"] != true:
			s.end(j, "failed", "account_cannot_stream", "This Deezer session does not confirm FLAC access.")
			return false
		}
	}
	return !s.hold(j)
}

// cut ends a run that was stopped: by the person, who canceled the job, or
// together with the service.
func (s *Server) cut(j *Job) {
	s.end(j, "interrupted", "interrupted", "Download interrupted. "+keptNote)
}

// fetched is how one run of gofi ended.
type fetched struct {
	code   int         // gofi's exit code; a build without typed codes gives 0 or 1
	result *gofiResult // what gofi wrote with --result-json, if it did
	text   string      // the end of what gofi printed
}

// gofiResult is the part of gofi's result file (schema 1) the service acts on.
type gofiResult struct {
	Schema       int        `json:"schema"`
	ExitCode     int        `json:"exit_code"`
	Reason       string     `json:"reason"`
	Provider     string     `json:"provider"`
	RetryAfterAt *time.Time `json:"retry_after_at"`
}

// blamed names the providers a failure is about: the one gofi named, or all
// the job uses when gofi named none.
func (f fetched) blamed(names []string) []string {
	if f.result != nil && slices.Contains(names, f.result.Provider) {
		return []string{f.result.Provider}
	}
	return names
}

// deadline is the time the provider asked us to wait until, if it named one.
func (f fetched) deadline() time.Time {
	if f.result == nil || f.result.RetryAfterAt == nil {
		return time.Time{}
	}
	return *f.result.RetryAfterAt
}

// reason is gofi's own word for why it stopped, when it is a plain word.
func (f fetched) reason() string {
	if f.result != nil && regexp.MustCompile(`^[a-z_]{1,40}$`).MatchString(f.result.Reason) {
		return f.result.Reason
	}
	return "interrupted"
}

// runGofi downloads one job into its stage folder and reports how gofi ended.
func (s *Server) runGofi(ctx context.Context, j *Job, stage string) fetched {
	gofi := filepath.Join(s.cfg.Repo, "gofi")
	var env []string
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "DEEZER_ARL=") {
			env = append(env, entry)
		}
	}
	args := []string{gofi, "download", j.Preview.Source.URL, "-q", "9", "-c", "2", "-o", stage, "--symlink-existing", "--symlink-search-dir", s.cfg.CloudRoot}
	// A build that writes a result file also gives typed exit codes. A file
	// left by an earlier run is not this run's answer.
	report := stage + ".result.json"
	_ = os.Remove(report)
	hctx, hcancel := context.WithTimeout(ctx, 10*time.Second)
	help := exec.CommandContext(hctx, gofi, "download", "--help")
	help.Dir, help.Env = s.cfg.Repo, env
	usage, _ := help.CombinedOutput()
	hcancel()
	typed := strings.Contains(string(usage), "--result-json")
	if typed {
		args = append(args, "--result-json", report)
	}
	// Keep the Mac awake while gofi runs, where the system has the tool for it.
	const awake = "/usr/bin/caffeinate"
	if _, e := os.Stat(awake); e == nil {
		args = append([]string{awake, "-i"}, args...)
	}
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Dir, cmd.Env = s.cfg.Repo, env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 3 * time.Second
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	}
	var output tailBuffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	e := cmd.Run()
	got := fetched{text: output.text()}
	if e != nil {
		got.code = failure.ExitFailure
	}
	if !typed {
		return got
	}
	var exit *exec.ExitError
	if errors.As(e, &exit) && exit.ExitCode() > 0 {
		got.code = exit.ExitCode()
	}
	var result gofiResult
	if b, e := os.ReadFile(report); e == nil && json.Unmarshal(b, &result) == nil && result.Schema == 1 && result.ExitCode == got.code {
		got.result = &result
	}
	return got
}

func normalized(s string) string {
	return strings.Join(strings.Fields(strings.ToLower(strings.ReplaceAll(s, "’", "'"))), " ")
}
func trackMatches(t Track, f File) bool {
	if t.ISRC != "" && f.ISRC != "" {
		return strings.EqualFold(t.ISRC, f.ISRC)
	}
	return normalized(t.Title) == normalized(f.Title) && normalized(t.Artist) == normalized(f.Artist)
}
func within(root, path string) bool {
	r, e := filepath.Rel(filepath.Clean(root), filepath.Clean(path))
	return e == nil && r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator)) && !filepath.IsAbs(r)
}
func fileID(path string) string {
	sum := sha256.Sum256([]byte(path))
	return hex.EncodeToString(sum[:16])
}

func (s *Server) describeFile(ctx context.Context, path string, tags bool) (File, error) {
	info, e := os.Stat(path)
	if e != nil || !info.Mode().IsRegular() {
		return File{}, errors.New("file unavailable")
	}
	f := File{ID: fileID(path), Name: filepath.Base(path), Path: path, Size: info.Size(), Modified: info.ModTime()}
	name := strings.TrimSuffix(f.Name, filepath.Ext(f.Name))
	f.Artist, f.Title, _ = strings.Cut(name, " - ")
	if f.Title == "" {
		f.Title = name
		f.Artist = ""
	}
	if tags {
		cmd := exec.CommandContext(ctx, s.cfg.Metaflac, "--show-tag=TITLE", "--show-tag=ARTIST", "--show-tag=ISRC", path)
		b, e := cmd.Output()
		if e != nil {
			return f, e
		}
		for l := range strings.SplitSeq(string(b), "\n") {
			k, v, ok := strings.Cut(l, "=")
			if !ok {
				continue
			}
			switch k {
			case "TITLE":
				f.Title = v
			case "ARTIST":
				f.Artist = v
			case "ISRC":
				f.ISRC = v
			}
		}
	}
	return f, nil
}

func (s *Server) library() ([]File, error) {
	s.libraryMu.Lock()
	if !s.libraryAt.IsZero() && time.Since(s.libraryAt) < time.Minute {
		files := s.libraryFiles
		s.libraryMu.Unlock()
		return files, nil
	}
	if s.libraryScan == nil {
		done := make(chan struct{})
		s.libraryScan = done
		go func() {
			files, err := s.scanLibrary()
			s.libraryMu.Lock()
			defer s.libraryMu.Unlock()
			s.libraryErr = err
			if err == nil {
				s.libraryFiles = files
				s.libraryAt = time.Now()
			}
			s.libraryScan = nil
			close(done)
		}()
	}
	done := s.libraryScan
	s.libraryMu.Unlock()
	// macOS may hold a filesystem syscall while awaiting a privacy decision.
	// Keep only one scan in flight; HTTP requests must still finish promptly.
	timer := time.NewTimer(8 * time.Second)
	defer timer.Stop()
	select {
	case <-done:
		s.libraryMu.Lock()
		defer s.libraryMu.Unlock()
		return s.libraryFiles, s.libraryErr
	case <-timer.C:
		return nil, errors.New("iCloud folder access has not responded")
	case <-s.ctx.Done():
		return nil, s.ctx.Err()
	}
}

func (s *Server) scanLibrary() ([]File, error) {
	files := []File{}
	seen := map[string]bool{}
	e := filepath.WalkDir(s.cfg.CloudRoot, func(path string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.ToLower(filepath.Ext(path)) != ".flac" {
			return nil
		}
		real := path
		if d.Type()&os.ModeSymlink != 0 {
			real, e = filepath.EvalSymlinks(path)
			if e != nil || !within(s.cfg.CloudRoot, real) {
				return nil
			}
		}
		if seen[real] {
			return nil
		}
		f, e := s.describeFile(s.ctx, real, false)
		if e == nil {
			files = append(files, f)
			seen[real] = true
		}
		return nil
	})
	sort.Slice(files, func(i, j int) bool { return files[i].Modified.After(files[j].Modified) })
	return files, e
}

func libraryPage(files []File, query url.Values) map[string]any {
	limit, _ := strconv.Atoi(query.Get("limit"))
	if limit < 1 {
		limit = 50
	}
	if limit > 10000 {
		limit = 10000
	}
	needle := strings.ToLower(strings.TrimSpace(query.Get("q")))
	page := []File{}
	matches := 0
	for _, f := range files {
		if needle != "" && !strings.Contains(strings.ToLower(f.Title+" "+f.Artist+" "+f.Name), needle) {
			continue
		}
		matches++
		if len(page) < limit {
			page = append(page, f)
		}
	}
	return map[string]any{"files": page, "total": len(files), "matches": matches, "has_more": matches > len(page)}
}

func (s *Server) findFile(id string) (File, error) {
	if !regexp.MustCompile(`^[a-f0-9]{32}$`).MatchString(id) {
		return File{}, os.ErrNotExist
	}
	files, e := s.library()
	if e != nil {
		return File{}, e
	}
	for _, f := range files {
		if f.ID == id {
			// Cached entries may have been replaced since the last scan.
			real, err := filepath.EvalSymlinks(f.Path)
			root, rootErr := filepath.EvalSymlinks(s.cfg.CloudRoot)
			if err != nil || rootErr != nil || !within(root, real) {
				return File{}, os.ErrNotExist
			}
			f.Path = real
			return f, nil
		}
	}
	return File{}, os.ErrNotExist
}
func (s *Server) serveFile(w http.ResponseWriter, r *http.Request) {
	f, e := s.findFile(strings.TrimPrefix(r.URL.Path, "/api/files/"))
	if e != nil {
		http.NotFound(w, r)
		return
	}
	fd, e := os.Open(f.Path)
	if e != nil {
		http.NotFound(w, r)
		return
	}
	defer fd.Close()
	head := make([]byte, 4)
	if _, e = io.ReadFull(fd, head); e != nil || string(head) != "fLaC" {
		http.NotFound(w, r)
		return
	}
	_, _ = fd.Seek(0, 0)
	w.Header().Set("Content-Type", "audio/flac")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": f.Name}))
	http.ServeContent(w, r, f.Name, f.Modified, fd)
}
func (s *Server) serveArt(w http.ResponseWriter, r *http.Request) {
	f, e := s.findFile(strings.TrimPrefix(r.URL.Path, "/api/art/"))
	if e != nil {
		http.NotFound(w, r)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	b, e := exec.CommandContext(ctx, s.cfg.Metaflac, "--export-picture-to=-", f.Path).Output()
	if e != nil || len(b) > 5*1024*1024 {
		http.NotFound(w, r)
		return
	}
	ct := http.DetectContentType(b)
	if ct != "image/jpeg" && ct != "image/png" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "private, max-age=300")
	_, _ = w.Write(b)
}
