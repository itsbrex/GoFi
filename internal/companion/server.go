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

type Server struct {
	cfg          Config
	token        string
	mu           sync.Mutex
	authMu       sync.Mutex
	authCheckMu  sync.Mutex
	authRunning  bool
	libraryMu    sync.Mutex
	libraryFiles []File
	libraryAt    time.Time
	libraryScan  chan struct{}
	libraryErr   error
	jobs         []*Job
	previews     map[string]Preview
	auth         map[string]any
	authAt       time.Time
	queue        chan *Job
	ctx          context.Context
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
	s := &Server{cfg: cfg, token: token, ctx: ctx, queue: make(chan *Job, 10), previews: map[string]Preview{}, jobs: []*Job{}}
	if b, e := os.ReadFile(filepath.Join(cfg.StateDir, "jobs.json")); e == nil {
		if json.Unmarshal(b, &s.jobs) != nil {
			return nil, errors.New("job history is invalid; recover it before starting")
		}
		for _, j := range s.jobs {
			if j.Status == "queued" || j.Status == "running" {
				j.Status = "interrupted"
				j.Message = "Mac service restarted. Review files, then retry."
			}
		}
	}
	return s, nil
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
		a, checking := s.authStatus(false)
		respond(w, 200, map[string]any{"online": true, "auth": a, "checking": checking, "quality": "FLAC", "destination": "iCloud Drive / Music / d-fi-music / FLAC", "origin": s.cfg.Origin})
	case r.Method == "POST" && r.URL.Path == "/api/auth/check":
		a, checking := s.authStatus(true)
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
		p, e := s.preview(r.Context(), input.URL)
		if e != nil {
			fail(w, e.Error())
			return
		}
		respond(w, 200, p)
	case r.Method == "POST" && r.URL.Path == "/api/jobs":
		s.enqueue(w, r)
	case r.Method == "GET" && r.URL.Path == "/api/jobs":
		s.mu.Lock()
		respond(w, 200, s.jobs)
		s.mu.Unlock()
	case r.Method == "POST" && strings.HasPrefix(r.URL.Path, "/api/jobs/") && strings.HasSuffix(r.URL.Path, "/cancel"):
		s.cancelJob(w, r)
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

func (s *Server) authFreshLocked() bool {
	ttl := 10 * time.Second
	if authenticated(s.auth, "deezer") && authenticated(s.auth, "spotify") {
		ttl = 5 * time.Minute
	}
	return s.auth != nil && time.Since(s.authAt) < ttl
}

// Provider checks can outlast the hosting proxy's request deadline. Keep the
// HTTP status route fast and let the browser poll one background check.
func (s *Server) authStatus(refresh bool) (map[string]any, bool) {
	s.authMu.Lock()
	defer s.authMu.Unlock()
	if !s.authRunning && (refresh || !s.authFreshLocked()) {
		s.authRunning = true
		go func() {
			s.checkAuth(s.ctx, refresh)
			s.authMu.Lock()
			s.authRunning = false
			s.authMu.Unlock()
		}()
	}
	return s.auth, s.authRunning
}

func (s *Server) checkAuth(ctx context.Context, refresh bool) map[string]any {
	s.authCheckMu.Lock()
	defer s.authCheckMu.Unlock()
	s.authMu.Lock()
	if !refresh && s.authFreshLocked() {
		result := s.auth
		s.authMu.Unlock()
		return result
	}
	s.authMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 100*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.cfg.Python, "-c", authCheckProgram, s.cfg.AuthHelper, s.cfg.Repo, fmt.Sprint(refresh))
	out, _ := cmd.Output()
	var result map[string]any
	if json.Unmarshal(out, &result) != nil {
		result = map[string]any{"deezer": map[string]string{"status": "transport_error"}, "spotify": map[string]string{"status": "unknown"}}
	}
	s.authMu.Lock()
	s.auth = result
	s.authAt = time.Now()
	s.authMu.Unlock()
	return result
}

// Keep provider checks independent. DEEZER_ARL in a CLI child's inherited
// environment triggers an unrelated, eager Deezer request before Cobra starts.
// The CLI loads its repository .env after package initialization when needed.
const authCheckProgram = `import importlib.util,json,sys,subprocess
from pathlib import Path
spec=importlib.util.spec_from_file_location('gofi_auth',sys.argv[1]);m=importlib.util.module_from_spec(spec);spec.loader.exec_module(m)
def bounded_runner(*args,**kwargs):
 kwargs['timeout']=min(kwargs.get('timeout',20),20)
 return subprocess.run(*args,**kwargs)
report,env,_=m.prepare(sys.argv[2],refresh=sys.argv[3]=='true',spotify=False,require_lossless=True,runner=bounded_runner)
child_env=dict(env);child_env.pop('DEEZER_ARL',None)
report['spotify']=m.command_state(Path(sys.argv[2])/'gofi',['auth','spotify','--check'],Path(sys.argv[2]),child_env,bounded_runner)
print(json.dumps(report))`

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
	s.authMu.Lock()
	s.authAt = time.Time{}
	s.authMu.Unlock()
	respond(w, 200, result)
}

func (s *Server) saveLocked() error {
	return atomicJSON(filepath.Join(s.cfg.StateDir, "jobs.json"), s.jobs)
}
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

var errProvider = errors.New("Provider unavailable. Check connections, then try again.")

func providerError(status int) error {
	switch status {
	case 401:
		return errors.New("Account session expired. Check connections.")
	case 403:
		return errors.New("Provider denied this item or permission. Check account access.")
	case 404:
		return errors.New("This item is unavailable for the connected account.")
	case 429:
		return errors.New("Provider rate limit reached. Wait before retrying.")
	}
	return fmt.Errorf("Provider request failed (HTTP %d).", status)
}
