// Package companion exposes a small, authenticated API around the existing CLI.
// Provider credentials, native commands, and destination paths stay on the host.
package companion

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

type Config struct {
	Repo        string `json:"repo"`
	Addr        string `json:"addr"`
	Origin      string `json:"origin"`
	TokenFile   string `json:"token_file"`
	StateDir    string `json:"state_dir"`
	AuthHelper  string `json:"auth_helper"`
	Python      string `json:"python"`
	CloudHelper string `json:"cloud_helper"`
	LocalRoot   string `json:"local_root"`
	CloudRoot   string `json:"cloud_root"`
	Metaflac    string `json:"metaflac"`
	Flac        string `json:"flac"`
}

// Server is the companion service. Lock order: mu, then authMu. authCheckMu
// is taken before both and never while holding either.
type Server struct {
	cfg          Config
	token        string
	mu           sync.Mutex // jobs, previews
	authMu       sync.Mutex // auth, checked, gates, authRunning, authDone
	authCheckMu  sync.Mutex // one sign-in helper at a time
	authRunning  bool
	authDone     chan struct{}
	libraryMu    sync.Mutex
	libraryFiles []File
	libraryAt    time.Time
	libraryScan  chan struct{}
	libraryErr   error
	jobs         []*Job
	previews     map[string]Preview
	auth         map[string]any       // the last answer about each provider; replaced, never changed in place
	checked      map[string]time.Time // when that answer was given
	gates        map[string]*gate     // the providers that cannot be used now
	wake         chan struct{}        // tells the worker that a job arrived or a gate moved
	ctx          context.Context

	// The outside world, so tests can stand in for it.
	now    func() time.Time
	random func() float64 // jitter for the waits, in [0, 1]
	// ask runs the sign-in helper for the providers wanted. Only those in
	// recover may have a saved session recovered.
	ask     func(ctx context.Context, recover, want []string) map[string]any
	fetch   func(ctx context.Context, j *Job, stage string) fetched // one run of gofi
	getJSON func(ctx context.Context, target, token string) (map[string]any, error)
}

func Run(ctx context.Context, configPath string) error {
	data, err := os.ReadFile(configPath)
	if err != nil {
		return errors.New("read companion config: file unavailable")
	}
	var cfg Config
	if json.Unmarshal(data, &cfg) != nil {
		return errors.New("invalid companion config")
	}
	s, err := New(ctx, cfg)
	if err != nil {
		return err
	}
	h := &http.Server{Addr: cfg.Addr, Handler: s, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16384}
	go s.work()
	go func() {
		<-ctx.Done()
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		_ = h.Shutdown(c)
	}()
	log.Printf("GoFi companion listening on %s", cfg.Addr)
	err = h.ListenAndServe()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func New(ctx context.Context, cfg Config) (*Server, error) {
	host, _, err := net.SplitHostPort(cfg.Addr)
	if err != nil || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() {
		return nil, errors.New("companion must bind to a loopback IP")
	}
	u, err := url.Parse(cfg.Origin)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("exact HTTPS site origin required")
	}
	for _, p := range []string{cfg.Repo, cfg.TokenFile, cfg.StateDir, cfg.AuthHelper, cfg.Python, cfg.CloudHelper, cfg.LocalRoot, cfg.CloudRoot, cfg.Metaflac, cfg.Flac} {
		if !filepath.IsAbs(p) {
			return nil, errors.New("companion paths must be absolute")
		}
	}
	info, err := os.Lstat(cfg.TokenFile)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("proxy token must be a private regular file")
	}
	secret, err := os.ReadFile(cfg.TokenFile)
	token := strings.TrimSpace(string(secret))
	if err != nil || !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(token) {
		return nil, errors.New("proxy token must contain 32 random bytes encoded as hex")
	}
	if err := os.MkdirAll(cfg.StateDir, 0700); err != nil {
		return nil, err
	}
	s := &Server{cfg: cfg, token: token, ctx: ctx, wake: make(chan struct{}, 1), previews: map[string]Preview{}, jobs: []*Job{},
		checked: map[string]time.Time{}, gates: map[string]*gate{}, now: time.Now, random: jitter, getJSON: curlJSON}
	s.ask, s.fetch = s.askHelper, s.runGofi
	if b, e := os.ReadFile(filepath.Join(cfg.StateDir, "jobs.json")); e == nil {
		if json.Unmarshal(b, &s.jobs) != nil {
			return nil, errors.New("job history is invalid; recover it before starting")
		}
		for _, j := range s.jobs {
			// A queued job never started: it stays in the queue and the
			// worker takes it up. The one that was running is kept for the
			// person: what it had finished is still in its folder.
			switch j.Status {
			case "running":
				j.rest("interrupted", "service_restarted", "GoFi on your Mac restarted during this download. "+keptNote+" Retry to continue.")
			case "retry_wait", "needs_auth":
				s.regate(j)
			}
		}
	}
	return s, nil
}

// regate closes a gate again for a job that was waiting behind it when the
// service stopped, so a restart never makes the provider hear from us sooner.
// The one recovery counts as made.
func (s *Server) regate(j *Job) {
	if j.Provider == "" || j.RetryAt == nil {
		return
	}
	if g := s.gates[j.Provider]; g != nil && !j.RetryAt.After(g.next) {
		return
	}
	mode := "retry"
	if j.Status == "needs_auth" {
		mode = "auth"
	}
	s.gates[j.Provider] = &gate{mode: mode, next: *j.RetryAt, attempt: j.Attempt, reason: j.Reason, deadline: j.Deadline, recovered: true, gofi: true}
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") || subtle.ConstantTimeCompare([]byte(got), []byte(s.token)) != 1 {
		respond(w, 401, map[string]string{"error": "Private GoFi connection required."})
		return
	}
	if o := r.Header.Get("Origin"); o != "" && o != s.cfg.Origin {
		respond(w, 403, map[string]string{"error": "Origin not allowed."})
		return
	}
	if r.Method != "GET" && r.Method != "HEAD" {
		if r.Header.Get("X-GoFi-Request") != "1" || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			respond(w, 403, map[string]string{"error": "Use the GoFi app to make changes."})
			return
		}
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16*1024)
	switch {
	case r.Method == "GET" && r.URL.Path == "/api/health":
		respond(w, 200, map[string]any{"online": true, "version": "1.0.0"})
	case r.Method == "GET" && r.URL.Path == "/api/status":
		a, checking := s.authStatus(checkPoll)
		respond(w, 200, map[string]any{"online": true, "auth": a, "checking": checking, "quality": "FLAC", "destination": "iCloud Drive / Music / d-fi-music / FLAC", "origin": s.cfg.Origin})
	case r.Method == "POST" && r.URL.Path == "/api/auth/check":
		a, checking := s.authStatus(checkUser)
		respond(w, 202, map[string]any{"auth": a, "checking": checking})
	case r.Method == "POST" && r.URL.Path == "/api/auth/deezer":
		s.importARL(w, r)
	case r.Method == "POST" && r.URL.Path == "/api/auth/open-deezer":
		if exec.CommandContext(r.Context(), "/usr/bin/open", "https://www.deezer.com/login").Run() != nil {
			fail(w, "Could not open Deezer on your Mac.")
			return
		}
		respond(w, 200, map[string]string{"message": "Deezer opened on your Mac. Sign in there, then check connections."})
	case r.Method == "POST" && r.URL.Path == "/api/preview":
		var input struct {
			URL string `json:"url"`
		}
		if !decode(w, r, &input) {
			return
		}
		if _, e := parseSource(input.URL); e != nil {
			reject(w, e.Error())
			return
		}
		p, e := s.preview(r.Context(), input.URL)
		var wait *providerWait
		var item never
		switch {
		case errors.As(e, &wait):
			respond(w, 429, map[string]any{"error": wait.text, "code": "provider_wait", "retry_at": wait.until})
		case errors.As(e, &item):
			reject(w, e.Error())
		case e != nil:
			fail(w, e.Error())
		default:
			respond(w, 200, p)
		}
	case r.Method == "POST" && r.URL.Path == "/api/jobs":
		s.enqueue(w, r)
	case r.Method == "GET" && r.URL.Path == "/api/jobs":
		s.listJobs(w, r)
	case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/api/jobs/"):
		s.showJob(w, r)
	case r.Method == "POST" && strings.HasPrefix(r.URL.Path, "/api/jobs/") && strings.HasSuffix(r.URL.Path, "/cancel"):
		s.cancelJob(w, r)
	case r.Method == "POST" && strings.HasPrefix(r.URL.Path, "/api/jobs/") && strings.HasSuffix(r.URL.Path, "/retry"):
		s.retryJob(w, r)
	case r.Method == "GET" && r.URL.Path == "/api/library":
		files, e := s.library()
		if e != nil {
			respond(w, 503, map[string]string{"error": "Your Mac has not opened the iCloud music folder. Check macOS file access and iCloud availability, then refresh."})
			return
		}
		respond(w, 200, libraryPage(files, r.URL.Query()))
	case (r.Method == "GET" || r.Method == "HEAD") && strings.HasPrefix(r.URL.Path, "/api/files/"):
		s.serveFile(w, r)
	case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/api/art/"):
		s.serveArt(w, r)
	default:
		respond(w, 404, map[string]string{"error": "Not found."})
	}
}

func respond(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
func fail(w http.ResponseWriter, message string) {
	respond(w, 422, map[string]string{"error": message})
}

// reject refuses a request that can never be taken as it is. The code tells
// the page not to keep it for a later try.
func reject(w http.ResponseWriter, message string) {
	respond(w, 422, map[string]string{"error": message, "code": "rejected"})
}
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if d.Decode(v) != nil {
		respond(w, 400, map[string]string{"error": "Invalid request."})
		return false
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		respond(w, 400, map[string]string{"error": "Invalid request."})
		return false
	}
	return true
}
func newID() string {
	b := make([]byte, 16)
	if _, e := rand.Read(b); e != nil {
		panic(e)
	}
	return hex.EncodeToString(b)
}
func atomicJSON(path string, v any) error {
	b, e := json.MarshalIndent(v, "", "  ")
	if e != nil {
		return e
	}
	f, e := os.CreateTemp(filepath.Dir(path), ".gofi-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	if e = f.Chmod(0600); e == nil {
		_, e = f.Write(b)
	}
	if e == nil {
		e = f.Sync()
	}
	ce := f.Close()
	if e != nil {
		return e
	}
	if ce != nil {
		return ce
	}
	return os.Rename(f.Name(), path)
}

func authenticated(a map[string]any, provider string) bool {
	p, ok := a[provider].(map[string]any)
	return ok && p["status"] == "authenticated"
}

func (s *Server) importARL(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token string `json:"token"`
	}
	if !decode(w, r, &in) {
		return
	}
	if !regexp.MustCompile(`^[A-Za-z0-9._~+/=-]{100,512}$`).MatchString(in.Token) {
		fail(w, "Paste the complete Deezer ARL token.")
		return
	}
	if !s.authCheckMu.TryLock() {
		respond(w, 409, map[string]string{"error": "An account check is running. Wait for it to finish, then connect this token."})
		return
	}
	defer s.authCheckMu.Unlock()
	// Only this fixed program receives the token on stdin. It never enters argv or logs.
	code := `import importlib.util,json,sys,pathlib
spec=importlib.util.spec_from_file_location('gofi_auth',sys.argv[1]);m=importlib.util.module_from_spec(spec);spec.loader.exec_module(m)
token=sys.stdin.read();result=m.probe(token)
if result.get('status')=='authenticated':
 p=pathlib.Path(sys.argv[2])/'.env';original,_=m.read_env(p);m.replace_arl(p,token,original)
print(json.dumps(result))`
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.cfg.Python, "-c", code, s.cfg.AuthHelper, s.cfg.Repo)
	cmd.Stdin = strings.NewReader(in.Token)
	out, e := cmd.Output()
	var result map[string]any
	if e != nil || json.Unmarshal(out, &result) != nil {
		fail(w, "Could not validate and save this session.")
		return
	}
	if result["status"] == "authenticated" {
		// The person signed in: the next check asks afresh, and the Deezer
		// gate opens unless Deezer itself named a time to wait for.
		s.authMu.Lock()
		if !s.gates["deezer"].paused(s.now()) {
			delete(s.gates, "deezer")
		}
		delete(s.checked, "deezer")
		s.authMu.Unlock()
		s.poke()
	}
	respond(w, 200, result)
}

func (s *Server) saveLocked() error {
	return atomicJSON(filepath.Join(s.cfg.StateDir, "jobs.json"), s.jobs)
}

// update says what a running job is doing.
func (s *Server) update(j *Job, status, message string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if j.Status == "canceled" {
		return
	}
	j.Status = status
	j.Message = message
	j.UpdatedAt = time.Now()
	if e := s.saveLocked(); e != nil {
		log.Print("Job history write failed")
	}
}

// end puts a job into a state it stays in until someone acts. A canceled job
// stays canceled.
func (s *Server) end(j *Job, status, reason, message string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if j.Status == "canceled" {
		return
	}
	j.rest(status, reason, message)
	if e := s.saveLocked(); e != nil {
		log.Print("Job history write failed")
	}
}

var errProvider = errors.New("Provider unavailable. Check connections, then try again.")

// errUnauthorized is a provider's 401. For Spotify it usually means the
// short-lived access token ran out, not that the session is gone.
var errUnauthorized = errors.New("Account session expired. Check connections.")

func providerError(status int) error {
	switch status {
	case 401:
		return errUnauthorized
	case 403:
		return errors.New("Provider denied this item or permission. Check account access.")
	case 404:
		return errors.New("This item is unavailable for the connected account.")
	case 429:
		return errors.New("Provider rate limit reached. Wait before retrying.")
	}
	return fmt.Errorf("Provider request failed (HTTP %d).", status)
}
