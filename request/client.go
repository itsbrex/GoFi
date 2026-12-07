package request

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/d-fi/GoFi/internal/redact"
	"github.com/d-fi/GoFi/logger"
	"github.com/go-resty/resty/v2"
)

const (
	pingURL = "https://www.deezer.com/ajax/gw-light.php"
	// startBackOff is how long a failed automatic session start is remembered,
	// so that a burst of requests does not repeat it.
	startBackOff = 30 * time.Second
	// maxInlineWait is the longest provider deadline a call waits out itself.
	maxInlineWait = 30 * time.Second
)

var (
	Client        *resty.Client
	refreshTicker *time.Ticker

	// apiTimeout bounds one API call, including its retries. Audio transfers
	// use the same client but set their own limits.
	apiTimeout = 30 * time.Second

	now  = time.Now
	wait = func(ctx context.Context, d time.Duration) error {
		timer := time.NewTimer(d)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return nil
		}
	}
)

// session is the process-wide Deezer session.
var session struct {
	mu  sync.Mutex // guards every field below
	id  string
	arl string
	// signInRequired is set once Deezer has demanded a sign-in. Gateway calls
	// then fail at once instead of asking again for every track.
	signInRequired error
	// The last failed start, remembered for startBackOff.
	failedAt  time.Time
	failedARL string
	failure   error
}

// startMu lets only one session start run at a time, so that concurrent first
// calls share a single ping.
var startMu sync.Mutex

// gatewayParams identify this client to Deezer's API. They are sent to Deezer
// hosts only.
var gatewayParams = map[string]string{
	"version":      "8.32.0",
	"api_key":      "ZAIVAHCEISOHWAICUQUEXAEPICENGUAFAEZAIPHAELEEVAHPHUCUFONGUAPASUAY",
	"output":       "3",
	"input":        "3",
	"buildId":      "ios12_universal",
	"screenHeight": "480",
	"screenWidth":  "320",
	"lang":         "en",
}

// Loading this package performs no I/O. A session is started on first use.
func init() {
	Client = newClient()
}

func newClient() *resty.Client {
	return resty.New().
		SetBaseURL("https://api.deezer.com/1.0").
		SetHeader("Accept", "*/*").
		SetHeader("Accept-Encoding", "gzip, deflate").
		SetHeader("Accept-Language", "en-US").
		SetHeader("Cache-Control", "no-cache").
		SetHeader("Content-Type", "application/json; charset=UTF-8").
		SetHeader("User-Agent", "Deezer/8.32.0.2 (iOS; 14.4; Mobile; en; iPhone10_5)").
		SetTLSClientConfig(&tls.Config{InsecureSkipVerify: false}).
		SetRetryCount(3).
		SetRetryWaitTime(2 * time.Second).
		SetRetryMaxWaitTime(5 * time.Second).
		SetPreRequestHook(addDeezerCredentials).
		SetLogger(libraryLog{}).
		OnError(func(_ *resty.Request, err error) { redact.Error(err) })
}

// libraryLog takes what the HTTP library says about a call, such as each
// failed try with the full address. It goes to the debug log, where links are
// cut down; by itself the library would print it to the screen.
type libraryLog struct{}

func (libraryLog) Errorf(format string, v ...any) { logger.Debug(format, v...) }
func (libraryLog) Warnf(format string, v ...any)  { logger.Debug(format, v...) }
func (libraryLog) Debugf(format string, v ...any) { logger.Debug(format, v...) }

// APIContext returns a context for one provider API call: it ends with
// parent, or when the API time limit runs out, whichever comes first.
func APIContext(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, apiTimeout)
}

// baseContext is the parent of every API call made through this package.
var baseContext atomic.Pointer[context.Context]

// SetBaseContext makes every later API call end when ctx ends. A command
// calls it once with its signal context, so that stopping the command also
// stops a call that is waiting on a silent provider.
func SetBaseContext(ctx context.Context) {
	baseContext.Store(&ctx)
}

// BaseContext returns the context set with SetBaseContext, or a background
// context when none was set.
func BaseContext() context.Context { return base() }

func base() context.Context {
	if ctx := baseContext.Load(); ctx != nil {
		return *ctx
	}
	return context.Background()
}

// isDeezerHost reports whether host is deezer.com or one of its subdomains.
func isDeezerHost(host string) bool {
	return host == "deezer.com" || strings.HasSuffix(host, ".deezer.com")
}

// addDeezerCredentials attaches the API parameters, the session id and the
// session cookie to requests for Deezer hosts. Every other host, such as a
// media CDN or another provider's API, receives none of them.
func addDeezerCredentials(_ *resty.Client, r *http.Request) error {
	if !isDeezerHost(r.URL.Hostname()) {
		return nil
	}
	id, arl := currentSession()
	query := r.URL.Query()
	for name, value := range gatewayParams {
		if !query.Has(name) {
			query.Set(name, value)
		}
	}
	if id != "" && !query.Has("sid") {
		query.Set("sid", id)
	}
	r.URL.RawQuery = query.Encode()
	if arl != "" && r.Header.Get("Cookie") == "" {
		r.Header.Set("Cookie", "arl="+arl)
	}
	return nil
}

func currentSession() (id, arl string) {
	session.mu.Lock()
	defer session.mu.Unlock()
	return session.id, session.arl
}

// InitDeezerAPI starts a Deezer session with the given ARL and sets up an
// hourly refresh. It always contacts Deezer; a success clears an earlier
// sign-in block.
func InitDeezerAPI(arl string) (string, error) {
	startMu.Lock()
	defer startMu.Unlock()
	return start(arl)
}

// start pings Deezer and records the outcome. The caller holds startMu.
func start(arl string) (string, error) {
	logger.Debug("Initializing Deezer API with ARL length: %d", len(arl))
	id, err := ping(arl)

	session.mu.Lock()
	defer session.mu.Unlock()
	if err != nil {
		logger.Debug("Failed to initialize Deezer API: %v", err)
		session.failedAt, session.failedARL, session.failure = now(), arl, err
		return "", err
	}
	session.id, session.arl = id, arl
	session.signInRequired = nil
	session.failedAt, session.failedARL, session.failure = time.Time{}, "", nil
	logger.Debug("Deezer API initialized successfully")

	// Start the session refresh ticker if not already running
	if refreshTicker == nil {
		refreshTicker = time.NewTicker(1 * time.Hour)
		go func() {
			for range refreshTicker.C {
				logger.Debug("Refreshing session ID...")
				if _, err := refreshSession(); err != nil {
					logger.Error("Failed to refresh session: %v", err)
				} else {
					logger.Debug("Session refreshed successfully.")
				}
			}
		}()
	}
	return id, nil
}

// ping asks Deezer for a session id.
func ping(arl string) (string, error) {
	if len(arl) < 100 {
		logger.Debug("Invalid ARL length: %d", len(arl))
		return "", fmt.Errorf("invalid arl, length should be long enough; you have provided %d characters", len(arl))
	}

	ctx, cancel := APIContext(base())
	defer cancel()
	resp, err := Client.R().
		SetContext(ctx).
		SetHeader("Cookie", "arl="+arl).
		SetQueryParam("method", "deezer.ping").
		SetQueryParam("api_version", "1.0").
		SetQueryParam("api_token", "").
		Get(pingURL)
	if err != nil {
		return "", fmt.Errorf("failed to initialize Deezer API: %w", err)
	}
	if resp.IsError() {
		return "", fmt.Errorf("received error response from Deezer: %v", resp.Status())
	}

	var data UserData
	if err := json.Unmarshal(resp.Body(), &data); err != nil {
		return "", fmt.Errorf("failed to parse Deezer API response: %v", err)
	}
	if data.Results.Session == "" {
		return "", fmt.Errorf("failed to retrieve session from API response")
	}
	return data.Results.Session, nil
}

// ensureSession starts a session from DEEZER_ARL when none is running. Many
// callers may arrive together: one of them pings and the rest reuse the
// result. A failed start is not repeated until startBackOff has passed.
func ensureSession() error {
	if IsInitialized() {
		return nil
	}
	arl := os.Getenv("DEEZER_ARL")
	if arl == "" {
		return nil
	}

	startMu.Lock()
	defer startMu.Unlock()
	if IsInitialized() {
		return nil
	}
	session.mu.Lock()
	failure := session.failure
	recent := failure != nil && session.failedARL == arl && now().Sub(session.failedAt) < startBackOff
	session.mu.Unlock()
	if recent {
		return fmt.Errorf("the Deezer session could not be started a moment ago; not asking again yet: %w", failure)
	}

	logger.Debug("Starting a Deezer session with the ARL from the environment")
	if _, err := start(arl); err != nil {
		return fmt.Errorf("the Deezer session could not be started: %w", err)
	}
	return nil
}

// signInBlock returns ErrAuthRequired once Deezer has demanded a sign-in.
func signInBlock() error {
	session.mu.Lock()
	defer session.mu.Unlock()
	return session.signInRequired
}

// requireSignIn records that Deezer demanded a sign-in and returns the error
// every later gateway call will get.
func requireSignIn(code string) error {
	err := fmt.Errorf("%w (%s)", ErrAuthRequired, code)
	session.mu.Lock()
	session.signInRequired = err
	session.mu.Unlock()
	return err
}

// GetCurrentARL returns the ARL currently being used
func GetCurrentARL() string {
	_, arl := currentSession()
	return arl
}

// IsInitialized returns whether the Deezer API has been initialized
func IsInitialized() bool {
	id, arl := currentSession()
	return id != "" && arl != ""
}

// refreshSession refreshes the Deezer session using the ARL
func refreshSession() (string, error) {
	startMu.Lock()
	defer startMu.Unlock()
	_, arl := currentSession()
	logger.Debug("Refreshing Deezer session with ARL")
	id, err := ping(arl)
	if err != nil {
		return "", fmt.Errorf("failed to refresh Deezer session: %w", err)
	}
	session.mu.Lock()
	session.id = id
	session.mu.Unlock()
	return id, nil
}
