package companion

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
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
	cancel    context.CancelFunc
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
		fail(w, "A request ID is required.")
		return
	}
	source, e := parseSource(in.URL)
	if e != nil {
		fail(w, e.Error())
		return
	}
	s.mu.Lock()
	for _, j := range s.jobs {
		if j.Key == in.Key {
			if j.Preview.Source.URL != source.URL {
				s.mu.Unlock()
				fail(w, "Request ID already belongs to another download.")
				return
			}
			respond(w, 200, j)
			s.mu.Unlock()
			return
		}
	}
	p, ok := s.previews[source.URL]
	if !ok || time.Since(p.At) > 30*time.Minute {
		s.mu.Unlock()
		fail(w, "Preview this link again before downloading.")
		return
	}
	active := 0
	for _, j := range s.jobs {
		if j.Status == "queued" || j.Status == "running" {
			active++
		}
	}
	if active >= 10 || len(s.queue) >= cap(s.queue) {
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
	s.queue <- j
	respond(w, 202, j)
	s.mu.Unlock()
}

func (s *Server) cancelJob(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/jobs/"), "/cancel")
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, j := range s.jobs {
		if j.ID == id {
			if j.Status == "queued" || j.Status == "running" {
				j.Status = "canceled"
				j.Message = "Canceled. Completed files are preserved."
				if j.cancel != nil {
					j.cancel()
				}
				_ = s.saveLocked()
			}
			respond(w, 200, j)
			return
		}
	}
	respond(w, 404, map[string]string{"error": "Download not found."})
}

func (s *Server) work() {
	for {
		select {
		case <-s.ctx.Done():
			return
		case j := <-s.queue:
			s.runJob(j)
		}
	}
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
	defer cancel()
	if _, e := s.library(); e != nil {
		s.update(j, "blocked", "Your Mac cannot open the iCloud music folder. Finish macOS file access approval, then retry.")
		return
	}
	s.update(j, "running", "Checking account and FLAC access")
	a := s.checkAuth(ctx, true)
	if ctx.Err() != nil {
		return
	}
	if !authenticated(a, "deezer") || (j.Preview.Source.Service == "spotify" && !authenticated(a, "spotify")) {
		s.update(j, "blocked", "Connection needs attention. Check Connections, then retry.")
		return
	}
	if d, ok := a["deezer"].(map[string]any); !ok || d["lossless"] != true {
		s.update(j, "blocked", "This Deezer session does not confirm FLAC access.")
		return
	}
	stage := filepath.Join(s.cfg.StateDir, "downloads", j.ID)
	if os.MkdirAll(stage, 0700) != nil {
		s.update(j, "failed", "Could not create a download folder.")
		return
	}
	s.update(j, "running", "Downloading FLAC on your Mac")
	args := []string{"-i", filepath.Join(s.cfg.Repo, "gofi"), "download", j.Preview.Source.URL, "-q", "9", "-c", "2", "-o", stage, "--symlink-existing", "--symlink-search-dir", s.cfg.CloudRoot}
	cmd := exec.CommandContext(ctx, "/usr/bin/caffeinate", args...)
	cmd.Dir = s.cfg.Repo
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "DEEZER_ARL=") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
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
	runErr := cmd.Run()
	if ctx.Err() != nil {
		s.mu.Lock()
		canceled := j.Status == "canceled"
		s.mu.Unlock()
		if !canceled {
			s.update(j, "interrupted", "Download interrupted. Completed files are preserved.")
		}
		return
	}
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
	text := strings.ToLower(output.text())
	msg := "Saved to iCloud. FLAC integrity and track identities verified."
	status := "complete"
	switch {
	case strings.Contains(text, "formatunavailable"):
		status = "needs_review"
		msg = "Requested format unavailable for one or more tracks. Verified files are preserved."
	case strings.Contains(text, "wronglicense"):
		status = "needs_review"
		msg = "Deezer denied the requested format. Check account capabilities."
	case runErr != nil || verificationError || matched != len(j.Preview.Tracks):
		status = "needs_review"
		msg = fmt.Sprintf("Verified %d of %d tracks. Completed files are preserved; review before retrying.", matched, len(j.Preview.Tracks))
	}
	s.mu.Lock()
	wasCanceled := j.Status == "canceled"
	s.mu.Unlock()
	if !wasCanceled {
		s.update(j, status, msg)
	}
	s.libraryMu.Lock()
	s.libraryAt = time.Time{}
	s.libraryMu.Unlock()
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
