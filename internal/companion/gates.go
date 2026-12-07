package companion

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"maps"
	"os/exec"
	"slices"
	"strings"
	"time"
)

// A gate holds every job of one provider while that provider cannot be used.
// Nothing asks the provider before next. When the gate is due, the oldest
// waiting job tries, alone; the others keep waiting for its result.
type gate struct {
	mode      string    // "auth": waiting for a sign-in. "retry": waiting for the provider.
	next      time.Time // the earliest moment of the next try
	attempt   int       // failed tries in a row (retry)
	reason    string    // auth_required, network, rate_limited or provider_error
	deadline  bool      // the provider named a time; a job behind it keeps its 24 hours
	recovered bool      // the one recovery of a saved session was made (auth)
	gofi      bool      // closed by a download: only a download that works, or the person, opens it for good
}

const (
	probeEvery  = 15 * time.Minute // a sign-in gate is probed at most this often
	retryWindow = 24 * time.Hour   // automatic tries end after this long
	signedInFor = 5 * time.Minute  // how long the answer "signed in" is reused
	otherFor    = 10 * time.Second // how long any other answer is reused
	slowStep    = 30 * time.Minute // the wait once the first three are used up
)

var firstSteps = []time.Duration{30 * time.Second, 2 * time.Minute, 10 * time.Minute}

// Who asks for a sign-in check decides how far the check may go.
const (
	checkPoll    = iota // the page: only what is due, never a recovery
	checkJob            // a job about to download: the one recovery if it is unused
	checkRecover        // gofi said "sign in" after the check said "signed in": ask now, same recovery rule
	checkUser           // the person pressed Check connections: ask now, with recovery
	checkPlain          // ask now, without recovery
)

var providers = []string{"deezer", "spotify"}

// schedule is the wait after failed try number attempt: 30 s, 2 min, 10 min,
// each within ±20 %, then 30 min that jitter only makes longer. random is in
// [0, 1]; 0.5 is no jitter.
func schedule(attempt int, random float64) time.Duration {
	if attempt <= len(firstSteps) {
		step := firstSteps[max(attempt, 1)-1]
		return step + time.Duration(float64(step/5)*(2*random-1))
	}
	return slowStep + time.Duration(float64(slowStep/5)*max(0, 2*random-1))
}

func jitter() float64 {
	var b [8]byte
	if _, e := rand.Read(b[:]); e != nil {
		return 0.5
	}
	return float64(binary.BigEndian.Uint64(b[:])>>11) / (1 << 53)
}

func statusOf(a map[string]any, provider string) string {
	entry, _ := a[provider].(map[string]any)
	status, _ := entry["status"].(string)
	return status
}

// An answer that waiting does not change: signed in, or a problem only the
// person can solve.
func settled(status string) bool {
	return status == "authenticated" || status == "capability_required" || status == "configuration_error"
}

// An answer that means the saved session is gone or refused.
func signInNeeded(status string) bool {
	return status == "missing" || status == "invalid" || status == "reauth_required"
}

// Every other answer means "could not tell": the provider or the way to it.
func retryReason(status string) string {
	switch status {
	case "transport_error":
		return "network"
	case "rate_limited":
		return "rate_limited"
	}
	return "provider_error"
}

// holds reports whether the gate keeps a job waiting at this moment. A sign-in
// gate that only a page load found lets one job through: that job makes the
// one recovery a page load never makes.
func (g *gate) holds(now time.Time) bool {
	return g != nil && g.next.After(now) && (g.mode != "auth" || g.recovered)
}

// paused reports whether the provider itself named a time that is not over
// yet. Only that time ends such a wait: no check and no sign-in does.
func (g *gate) paused(now time.Time) bool {
	return g != nil && g.deadline && g.next.After(now)
}

// fresh reports whether the one recovery of this provider's saved session is
// still unused.
func (g *gate) fresh() bool {
	return g == nil || g.mode != "auth" || !g.recovered
}

// usableLocked reports whether the last answer about a provider is recent
// enough to reuse.
func (s *Server) usableLocked(name string, now time.Time) bool {
	at, ok := s.checked[name]
	if !ok {
		return false
	}
	limit := otherFor
	if authenticated(s.auth, name) {
		limit = signedInFor
	}
	return now.Sub(at) < limit
}

// dueLocked reports whether a page load has a provider to ask: its answer is
// too old and no closed gate forbids asking.
func (s *Server) dueLocked(now time.Time) bool {
	for _, name := range providers {
		if g := s.gates[name]; !s.usableLocked(name, now) && (g == nil || !g.next.After(now)) {
			return true
		}
	}
	return false
}

// authStatus returns what is known and whether a check is running. Provider
// checks can outlast the hosting proxy's request deadline, so this never
// waits: a check that is due runs in the background and the page polls.
func (s *Server) authStatus(mode int) (map[string]any, bool) {
	s.authMu.Lock()
	defer s.authMu.Unlock()
	if !s.authRunning && (mode != checkPoll || s.dueLocked(s.now())) {
		s.authRunning = true
		done := make(chan struct{})
		s.authDone = done
		go func() {
			s.checkAuth(s.ctx, providers, mode)
			s.authMu.Lock()
			s.authRunning = false
			s.authMu.Unlock()
			close(done)
		}()
	}
	return s.auth, s.authRunning
}

// waitAuth is for a request that needs the answer itself: it starts a check
// that is due and waits for the running one, but never longer than limit.
func (s *Server) waitAuth(ctx context.Context, limit time.Duration) map[string]any {
	if _, running := s.authStatus(checkPoll); running {
		s.authMu.Lock()
		done := s.authDone
		s.authMu.Unlock()
		timer := time.NewTimer(limit)
		defer timer.Stop()
		select {
		case <-done:
		case <-timer.C:
		case <-ctx.Done():
		}
	}
	s.authMu.Lock()
	defer s.authMu.Unlock()
	return s.auth
}

// checkAuth asks the sign-in helper about the providers that need asking and
// moves their gates. One helper runs at a time. It returns every answer known.
func (s *Server) checkAuth(ctx context.Context, want []string, mode int) map[string]any {
	s.authCheckMu.Lock()
	defer s.authCheckMu.Unlock()
	s.authMu.Lock()
	now := s.now()
	var ask, recover []string
	for _, name := range want {
		g := s.gates[name]
		// The one recovery: the person may always ask for it, a job only
		// while this provider has not had it, a page load never.
		may := mode == checkUser
		switch mode {
		case checkPoll:
			if s.usableLocked(name, now) || (g != nil && g.next.After(now)) {
				continue
			}
		case checkJob:
			if g.holds(now) || (s.usableLocked(name, now) && settled(statusOf(s.auth, name))) {
				continue
			}
			may = g.fresh()
		case checkRecover:
			may = g.fresh()
		}
		ask = append(ask, name)
		if may {
			recover = append(recover, name)
		}
	}
	known := s.auth
	s.authMu.Unlock()
	if len(ask) == 0 {
		return known
	}
	got := s.ask(ctx, recover, ask)
	if ctx.Err() != nil {
		return known // A helper that was stopped says nothing about the provider.
	}
	s.authMu.Lock()
	now = s.now()
	merged := maps.Clone(s.auth)
	if merged == nil {
		merged = map[string]any{}
	}
	for _, name := range ask {
		entry, _ := got[name].(map[string]any)
		if statusOf(got, name) == "" {
			entry = map[string]any{"status": "transport_error"}
		}
		merged[name] = entry
		s.checked[name] = now
		s.settleLocked(name, statusOf(merged, name), mode, slices.Contains(recover, name), now)
	}
	s.auth = merged // Readers keep the map they were given; it is never changed in place.
	s.authMu.Unlock()
	s.poke()
	return merged
}

// settleLocked moves one provider's gate after an answer of the helper.
// recovered says whether this answer came with the one recovery.
func (s *Server) settleLocked(name, status string, mode int, recovered bool, now time.Time) {
	g := s.gates[name]
	if g.paused(now) {
		return // The provider named a time. Whatever the helper says, that time stands.
	}
	switch {
	case settled(status):
		// A gate that a download closed stays: the next download decides,
		// when the gate is due. Only the person's own check opens it at once.
		if g == nil || (g.gofi && mode != checkUser) {
			return
		}
		delete(s.gates, name)
	case signInNeeded(status):
		s.gates[name] = &gate{mode: "auth", next: now.Add(probeEvery), reason: "auth_required",
			recovered: recovered || !g.fresh(), gofi: g != nil && g.gofi}
	case g != nil && g.mode == "auth":
		// Could not tell. The session is as gone as before: look again later.
		g.next = now.Add(probeEvery)
	default:
		attempt := 1
		if g != nil {
			attempt = g.attempt
			if mode != checkPoll {
				attempt++ // A page load never makes a wait longer.
			}
		}
		s.gates[name] = &gate{mode: "retry", next: now.Add(schedule(attempt, s.random())), attempt: attempt,
			reason: retryReason(status), gofi: g != nil && g.gofi}
	}
}

// latchLocked closes the sign-in gate after gofi itself asked for a sign-in
// and the one recovery did not help.
func (s *Server) latchLocked(names []string, now time.Time) {
	merged := maps.Clone(s.auth)
	if merged == nil {
		merged = map[string]any{}
	}
	for _, name := range names {
		s.gates[name] = &gate{mode: "auth", next: now.Add(probeEvery), reason: "auth_required", recovered: true, gofi: true}
		merged[name] = map[string]any{"status": "reauth_required", "reason": "refused_during_download"}
		s.checked[name] = now
	}
	s.auth = merged
}

// backoffLocked closes the retry gate after a download failed for a reason
// that passes. The next try is at the later of our own wait and the time the
// provider named, so jitter never shortens the provider's deadline.
func (s *Server) backoffLocked(names []string, reason string, until, now time.Time) {
	attempt := 0
	for _, name := range names {
		if g := s.gates[name]; g != nil && g.mode == "retry" {
			attempt = max(attempt, g.attempt)
		}
	}
	attempt++
	next := now.Add(schedule(attempt, s.random()))
	if until.After(next) {
		next = until
	}
	for _, name := range names {
		s.gates[name] = &gate{mode: "retry", next: next, attempt: attempt, reason: reason, deadline: until.After(now), gofi: true}
	}
}

// open removes the gates of providers that just answered a download. Only
// the worker calls it; it looks at the waiting jobs again right after.
func (s *Server) open(names []string) {
	s.authMu.Lock()
	defer s.authMu.Unlock()
	for _, name := range names {
		delete(s.gates, name)
	}
}

// mayRecover reports whether the one recovery is still unused for at least
// one of these providers.
func (s *Server) mayRecover(names []string) bool {
	s.authMu.Lock()
	defer s.authMu.Unlock()
	for _, name := range names {
		if s.gates[name].fresh() {
			return true
		}
	}
	return false
}

// poke wakes the worker: a job arrived or a gate moved.
func (s *Server) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// askHelper runs the sign-in helper once for the providers wanted and returns
// one answer for each of them. Only the providers in recover may have a saved
// session recovered.
func (s *Server) askHelper(ctx context.Context, recover, want []string) map[string]any {
	ctx, cancel := context.WithTimeout(ctx, 100*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.cfg.Python, "-c", authCheckProgram, s.cfg.AuthHelper, s.cfg.Repo, strings.Join(recover, ","), strings.Join(want, ","))
	out, e := cmd.Output()
	var result map[string]any
	if json.Unmarshal(out, &result) == nil && result != nil {
		return result
	}
	// No answer. A helper that never started is a setup problem. One that
	// broke or ran out of time says nothing about the session: never ask for
	// a new sign-in on that.
	status := "transport_error"
	if e != nil && cmd.ProcessState == nil && ctx.Err() == nil {
		status = "configuration_error"
	}
	result = map[string]any{}
	for _, name := range want {
		result[name] = map[string]any{"status": status}
	}
	return result
}

// Keep provider checks independent. DEEZER_ARL in a CLI child's inherited
// environment triggers an unrelated, eager Deezer request before Cobra starts.
// The CLI loads its repository .env after package initialization when needed.
// Only the providers named in the last argument are asked. The argument
// before it names those that may recover; the helper has a recovery for
// Deezer only.
const authCheckProgram = `import importlib.util,json,sys,subprocess
from pathlib import Path
spec=importlib.util.spec_from_file_location('gofi_auth',sys.argv[1]);m=importlib.util.module_from_spec(spec);spec.loader.exec_module(m)
repo=sys.argv[2];recover=sys.argv[3].split(',');want=sys.argv[4].split(',');out={}
def bounded_runner(*args,**kwargs):
 kwargs['timeout']=min(kwargs.get('timeout',20),20)
 return subprocess.run(*args,**kwargs)
try:
 if 'deezer' in want:
  report,env,_=m.prepare(repo,refresh='deezer' in recover,spotify=False,require_lossless=True,runner=bounded_runner)
  out['deezer']=report.get('deezer')
 else:
  _,env,_=m.credentials(Path(repo))
 if 'spotify' in want:
  child_env=dict(env);child_env.pop('DEEZER_ARL',None)
  out['spotify']=m.command_state(Path(repo)/'gofi',['auth','spotify','--check'],Path(repo),child_env,bounded_runner)
except Exception as error:
 if not isinstance(error,getattr(m,'AuthError',())): raise
 out={name:{'status':'configuration_error'} for name in want}
print(json.dumps(out))`
