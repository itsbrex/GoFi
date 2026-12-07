package companion

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testServer(t *testing.T) *Server {
	t.Helper()
	// The service compares real paths; on macOS the temporary folder is behind a link.
	root, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	token := filepath.Join(root, "token")
	if e := os.WriteFile(token, []byte(strings.Repeat("a", 64)), 0600); e != nil {
		t.Fatal(e)
	}
	c := Config{Repo: root, Addr: "127.0.0.1:8769", Origin: "https://gofi.example.test", TokenFile: token, StateDir: root, AuthHelper: "/helper", Python: "/python", CloudHelper: "/cloud-helper", LocalRoot: filepath.Join(root, "local"), CloudRoot: filepath.Join(root, "cloud"), Metaflac: "/metaflac", Flac: "/flac"}
	s, e := New(context.Background(), c)
	if e != nil {
		t.Fatal(e)
	}
	return s
}
func request(s *Server, method, path, body, auth, origin, marker string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", auth)
	r.Header.Set("Origin", origin)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-GoFi-Request", marker)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}
func TestAPIRequiresBearerAndExactOrigin(t *testing.T) {
	s := testServer(t)
	for _, tc := range []struct {
		name, auth, origin string
		want               int
	}{
		{"anonymous", "", "", 401}, {"bad token", "Bearer wrong", "", 401}, {"raw token", s.token, "", 401}, {"foreign origin", "Bearer " + s.token, "https://evil.example", 403}, {"origin suffix", "Bearer " + s.token, s.cfg.Origin + ".evil.example", 403}, {"authorized proxy", "Bearer " + s.token, "", 200}, {"same origin", "Bearer " + s.token, s.cfg.Origin, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := request(s, "GET", "/api/health", "", tc.auth, tc.origin, "")
			if w.Code != tc.want {
				t.Fatalf("got %d want %d", w.Code, tc.want)
			}
			if strings.Contains(w.Body.String(), s.token) {
				t.Fatal("token leaked")
			}
		})
	}
}
func TestSourceValidation(t *testing.T) {
	for _, raw := range []string{"http://open.spotify.com/track/abc", "https://open.spotify.com.evil.test/track/abc", "https://user@open.spotify.com/track/abc", "https://open.spotify.com:8443/track/abc", "https://127.0.0.1/track/12", "https://www.deezer.com/track/../../etc/passwd", "https://www.deezer.com/%74rack/123", "file:///etc/passwd", "https://open.spotify.com/artist/abc"} {
		if _, e := parseSource(raw); e == nil {
			t.Errorf("accepted %q", raw)
		}
	}
	for _, raw := range []string{"https://open.spotify.com/intl-en/track/abc?si=secret", "https://www.deezer.com/en/playlist/123#fragment"} {
		s, e := parseSource(raw)
		if e != nil {
			t.Fatal(e)
		}
		if strings.ContainsAny(s.URL, "?#") {
			t.Fatal("tracking retained")
		}
	}
}
func TestMutationRequiresJSONAndRequestHeader(t *testing.T) {
	s := testServer(t)
	w := request(s, "POST", "/api/jobs", "{}", "Bearer "+s.token, s.cfg.Origin, "")
	if w.Code != 403 {
		t.Fatal(w.Code)
	}
	w = request(s, "POST", "/api/jobs", `{"url":"x","key":"1234567890123456","command":"rm"}`, "Bearer "+s.token, s.cfg.Origin, "1")
	if w.Code != 400 {
		t.Fatal(w.Code)
	}
	w = request(s, "POST", "/api/jobs", "{} {}", "Bearer "+s.token, s.cfg.Origin, "1")
	if w.Code != 400 {
		t.Fatal(w.Code)
	}
}
func TestQueueIdempotencyAndRestart(t *testing.T) {
	s := testServer(t)
	source, _ := parseSource("https://www.deezer.com/track/123")
	s.previews[source.URL] = Preview{Source: source, Title: "Track", Tracks: []Track{{ID: "123", Title: "Track"}}, Total: 1, At: time.Now()}
	body := `{"url":"https://www.deezer.com/track/123","key":"1234567890123456"}`
	for range 2 {
		w := request(s, "POST", "/api/jobs", body, "Bearer "+s.token, s.cfg.Origin, "1")
		if w.Code != 202 && w.Code != 200 {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
	}
	if len(s.jobs) != 1 || s.jobs[0].Status != "queued" {
		t.Fatal("duplicate job created")
	}
	info, _ := os.Stat(filepath.Join(s.cfg.StateDir, "jobs.json"))
	if info.Mode().Perm() != 0600 {
		t.Fatal("job history not private")
	}
	restarted, e := New(context.Background(), s.cfg)
	if e != nil {
		t.Fatal(e)
	}
	// A job that never started loses nothing by a restart: it stays in the queue.
	if restarted.jobs[0].Status != "queued" {
		t.Fatalf("a queued job is %s after a restart", restarted.jobs[0].Status)
	}
	w := request(s, "POST", "/api/jobs/"+s.jobs[0].ID+"/cancel", "{}", "Bearer "+s.token, s.cfg.Origin, "1")
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
	s.update(s.jobs[0], "complete", "should not overwrite cancellation")
	if s.jobs[0].Status != "canceled" {
		t.Fatal("canceled job resurrected")
	}
}
func TestRejectUnsafeListenerAndTokenPermissions(t *testing.T) {
	s := testServer(t)
	c := s.cfg
	c.Addr = "0.0.0.0:8769"
	if _, e := New(context.Background(), c); e == nil {
		t.Fatal("public listener accepted")
	}
	c = s.cfg
	_ = os.Chmod(c.TokenFile, 0644)
	if _, e := New(context.Background(), c); e == nil {
		t.Fatal("publicly readable token accepted")
	}
}
func TestFileBoundaryAndTrackIdentity(t *testing.T) {
	if within("/music", "/music-other/song.flac") || within("/music", "/music/../../etc/passwd") {
		t.Fatal("escaped root")
	}
	if !within("/music", "/music/artist/song.flac") {
		t.Fatal("valid child rejected")
	}
	want := Track{Title: "Don't", Artist: "Wild Rivers", ISRC: "CAN112201271"}
	if trackMatches(want, File{Title: "Don't", Artist: "Wild Rivers", ISRC: "WRONG"}) {
		t.Fatal("wrong recording accepted")
	}
	if !trackMatches(want, File{Title: "Alternate punctuation", ISRC: "CAN112201271"}) {
		t.Fatal("same recording rejected")
	}
	s := testServer(t)
	w := request(s, "GET", "/api/files/../../etc/passwd", "", "Bearer "+s.token, s.cfg.Origin, "")
	if w.Code != 404 {
		t.Fatal(w.Code)
	}
}
func TestHistoryCannotExecuteArbitraryCommands(t *testing.T) {
	s := testServer(t)
	body := map[string]any{"url": "https://www.deezer.com/track/1;touch", "key": "1234567890123456"}
	b, _ := json.Marshal(body)
	w := request(s, "POST", "/api/jobs", string(b), "Bearer "+s.token, s.cfg.Origin, "1")
	if w.Code != 422 || len(s.jobs) != 0 {
		t.Fatal("unsafe request queued")
	}
}

func TestProviderChecksAreIndependent(t *testing.T) {
	python, e := exec.LookPath("python3")
	if e != nil {
		t.Skip("python3 unavailable")
	}
	s := testServer(t)
	s.cfg.Python = python
	s.cfg.AuthHelper = filepath.Join(t.TempDir(), "fixture.py")
	fixture := `def prepare(repo, **kwargs):
 assert kwargs['spotify'] is False
 return {'deezer': {'status': 'invalid'}}, {'DEEZER_ARL':'fixture-only'}, 12
def command_state(binary, args, cwd, env, runner):
 assert 'DEEZER_ARL' not in env
 assert args == ['auth','spotify','--check']
 return {'status':'authenticated'}
`
	if e = os.WriteFile(s.cfg.AuthHelper, []byte(fixture), 0600); e != nil {
		t.Fatal(e)
	}
	a := s.checkAuth(context.Background(), []string{"deezer", "spotify"}, checkPoll)
	if authenticated(a, "deezer") || !authenticated(a, "spotify") {
		t.Fatalf("checks were coupled: %v", a)
	}
}

func TestLibraryPaginationAndBoundary(t *testing.T) {
	s := testServer(t)
	if e := os.MkdirAll(s.cfg.CloudRoot, 0700); e != nil {
		t.Fatal(e)
	}
	track := filepath.Join(s.cfg.CloudRoot, "Wild Rivers - Don't.flac")
	if e := os.WriteFile(track, []byte("fLaCfixture"), 0600); e != nil {
		t.Fatal(e)
	}
	_ = os.Symlink(track, filepath.Join(s.cfg.CloudRoot, "duplicate.flac"))
	outside := filepath.Join(s.cfg.StateDir, "outside.flac")
	_ = os.WriteFile(outside, []byte("private"), 0600)
	_ = os.Symlink(outside, filepath.Join(s.cfg.CloudRoot, "escape.flac"))
	files, e := s.library()
	if e != nil || len(files) != 1 || files[0].Path != track {
		t.Fatalf("bad library: %v %v", files, e)
	}
	w := request(s, "GET", "/api/library?q=wild&limit=1", "", "Bearer "+s.token, "", "")
	var page struct {
		Total, Matches int
		Files          []File
	}
	if e := json.Unmarshal(w.Body.Bytes(), &page); e != nil || page.Total != 1 || page.Matches != 1 || len(page.Files) != 1 {
		t.Fatalf("bad page: %s", w.Body.String())
	}
	more := libraryPage(append(files, File{Title: "Wild Life"}), url.Values{"limit": {"1"}, "q": {"wild"}})
	if more["has_more"] != true || more["matches"] != 2 {
		t.Fatal(more)
	}
	w = request(s, "GET", "/api/files/"+fileID(outside), "", "Bearer "+s.token, "", "")
	if w.Code != 404 {
		t.Fatal("served outside root")
	}
}

func TestMissingLibraryBlocksJobBeforeProviderAccess(t *testing.T) {
	s := testServer(t)
	w := request(s, "GET", "/api/library", "", "Bearer "+s.token, "", "")
	if w.Code != 503 || !strings.Contains(w.Body.String(), "iCloud") {
		t.Fatalf("missing folder not reported: %d %s", w.Code, w.Body.String())
	}
	j := &Job{ID: "fixture", Status: "queued"}
	s.jobs = append(s.jobs, j)
	s.runJob(j)
	if j.Status != "blocked" || !strings.Contains(j.Message, "file access") {
		t.Fatalf("job did not stop at folder preflight: %s %s", j.Status, j.Message)
	}
	if s.auth != nil {
		t.Fatal("provider check ran despite inaccessible destination")
	}
	if _, e := os.Stat(filepath.Join(s.cfg.StateDir, "downloads")); !os.IsNotExist(e) {
		t.Fatal("download stage created despite inaccessible destination")
	}
}

func TestFileRangesAndChangedSymlinkBoundary(t *testing.T) {
	s := testServer(t)
	if e := os.MkdirAll(s.cfg.CloudRoot, 0700); e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(s.cfg.CloudRoot, "Artist - Track.flac")
	if e := os.WriteFile(path, []byte("fLaCfixture"), 0600); e != nil {
		t.Fatal(e)
	}
	r := httptest.NewRequest("GET", "/api/files/"+fileID(path), nil)
	r.Header.Set("Authorization", "Bearer "+s.token)
	r.Header.Set("Range", "bytes=0-3")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != 206 || w.Body.String() != "fLaC" || w.Header().Get("Content-Range") != "bytes 0-3/11" {
		t.Fatalf("bad range response: %d %v %q", w.Code, w.Header(), w.Body.String())
	}
	if w.Header().Get("Content-Type") != "audio/flac" || !strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment;") {
		t.Fatal("missing download headers")
	}
	outside := filepath.Join(s.cfg.StateDir, "private.flac")
	if e := os.WriteFile(outside, []byte("fLaCprivate"), 0600); e != nil {
		t.Fatal(e)
	}
	if e := os.Remove(path); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink(outside, path); e != nil {
		t.Fatal(e)
	}
	for _, prefix := range []string{"/api/files/", "/api/art/"} {
		w := request(s, "GET", prefix+fileID(path), "", "Bearer "+s.token, "", "")
		if w.Code != 404 {
			t.Fatalf("cached entry escaped root at %s: %d", prefix, w.Code)
		}
	}
}

func TestCanceledQueueCannotBlockNewRequest(t *testing.T) {
	s := testServer(t)
	source, _ := parseSource("https://www.deezer.com/track/123")
	s.previews[source.URL] = Preview{Source: source, Title: "Track", Tracks: []Track{{ID: "123", Title: "Track"}}, Total: 1, At: time.Now()}
	// Ten requests, each canceled at once: none of them is waiting any more.
	for i := range 10 {
		body := fmt.Sprintf(`{"url":%q,"key":"request-number-%04d"}`, source.URL, i)
		w := request(s, "POST", "/api/jobs", body, "Bearer "+s.token, "", "1")
		if w.Code != 202 {
			t.Fatalf("queue failed: %d %s", w.Code, w.Body.String())
		}
		w = request(s, "POST", "/api/jobs/"+s.jobs[0].ID+"/cancel", "{}", "Bearer "+s.token, "", "1")
		if w.Code != 200 {
			t.Fatal(w.Code)
		}
	}
	// Ten more are accepted and wait. The one after that is told to come back, promptly.
	for i := range 10 {
		body := fmt.Sprintf(`{"url":%q,"key":"request-waiting-%04d"}`, source.URL, i)
		if w := request(s, "POST", "/api/jobs", body, "Bearer "+s.token, "", "1"); w.Code != 202 {
			t.Fatalf("canceled jobs filled the queue: %d %s", w.Code, w.Body.String())
		}
	}
	done := make(chan int, 1)
	go func() {
		w := request(s, "POST", "/api/jobs", `{"url":"https://www.deezer.com/track/123","key":"request-over-capacity"}`, "Bearer "+s.token, "", "1")
		done <- w.Code
	}()
	select {
	case code := <-done:
		if code != 429 {
			t.Fatalf("full queue should be retryable: %d", code)
		}
	case <-time.After(time.Second):
		t.Fatal("canceled queue blocked new request")
	}
}

func TestStatusRemainsResponsiveDuringAuthCheck(t *testing.T) {
	python, e := exec.LookPath("python3")
	if e != nil {
		t.Skip("python3 unavailable")
	}
	s := testServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	s.ctx = ctx
	t.Cleanup(cancel)
	s.cfg.Python = python
	s.cfg.AuthHelper = filepath.Join(s.cfg.Repo, "fixture.py")
	marker := filepath.Join(s.cfg.Repo, "checks")
	release := filepath.Join(s.cfg.Repo, "release")
	t.Cleanup(func() { _ = os.WriteFile(release, []byte("ready"), 0600) })
	fixture := fmt.Sprintf(`from pathlib import Path
import time
def prepare(repo, **kwargs):
 with open(%q,'a') as f: f.write('check\n')
 for _ in range(400):
  if Path(%q).exists(): break
  time.sleep(0.01)
 return {'deezer': {'status':'authenticated','lossless':True}}, {}, 0
def command_state(*args):
 return {'status':'authenticated'}
`, marker, release)
	if e = os.WriteFile(s.cfg.AuthHelper, []byte(fixture), 0600); e != nil {
		t.Fatal(e)
	}
	status := func(method, path string) map[string]any {
		t.Helper()
		start := time.Now()
		w := request(s, method, path, "{}", "Bearer "+s.token, "", "1")
		if time.Since(start) > time.Second {
			t.Fatal("HTTP request waited on provider authentication")
		}
		if w.Code != 200 && w.Code != 202 {
			t.Fatalf("unexpected status: %d %s", w.Code, w.Body.String())
		}
		var result map[string]any
		if json.Unmarshal(w.Body.Bytes(), &result) != nil {
			t.Fatal("status response was not JSON")
		}
		return result
	}
	if status("GET", "/api/status")["checking"] != true {
		t.Fatal("initial check was not scheduled")
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, e := os.Stat(marker); e == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("provider check did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if status("POST", "/api/auth/check")["checking"] != true || status("GET", "/api/status")["checking"] != true {
		t.Fatal("pending check disappeared")
	}
	if e = os.WriteFile(release, []byte("ready"), 0600); e != nil {
		t.Fatal(e)
	}
	for {
		result := status("GET", "/api/status")
		if result["checking"] == false {
			auth, _ := result["auth"].(map[string]any)
			if !authenticated(auth, "deezer") || !authenticated(auth, "spotify") {
				t.Fatalf("check result lost: %v", result)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("provider result did not reach the status endpoint")
		}
		time.Sleep(10 * time.Millisecond)
	}
	checks, e := os.ReadFile(marker)
	if e != nil || string(checks) != "check\n" {
		t.Fatalf("overlapping checks started: %q %v", checks, e)
	}
}
