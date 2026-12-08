package request

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/golang-lru/v2/expirable"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var fixtureARL = strings.Repeat("0123456789abcdef", 12)

// fixture replaces the shared client's network with a stub, and gives every
// test a clean session, a clean cache and a clock it controls.
type fixture struct {
	mu       sync.Mutex
	requests []*http.Request
	respond  func(r *http.Request) (*http.Response, error)
	clock    time.Time
	waits    []time.Duration
}

func newFixture(t *testing.T, arl string, respond func(r *http.Request) (*http.Response, error)) *fixture {
	t.Helper()
	t.Setenv("DEEZER_ARL", arl) // never inherit a session from the developer's shell
	f := &fixture{respond: respond, clock: time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)}
	previousClient, previousCache, previousNow, previousWait := Client, cache, now, wait
	t.Cleanup(func() {
		Client, cache, now, wait = previousClient, previousCache, previousNow, previousWait
		resetSession()
	})
	Client = newClient().SetTransport(f).SetRetryCount(0)
	cache = expirable.NewLRU[string, []byte](cacheSize, nil, cacheTTL)
	now = func() time.Time { f.mu.Lock(); defer f.mu.Unlock(); return f.clock }
	wait = func(_ context.Context, d time.Duration) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.waits = append(f.waits, d)
		f.clock = f.clock.Add(d)
		return nil
	}
	resetSession()
	return f
}

func (f *fixture) RoundTrip(r *http.Request) (*http.Response, error) {
	f.mu.Lock()
	f.requests = append(f.requests, r)
	f.mu.Unlock()
	return f.respond(r)
}

func (f *fixture) advance(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.clock = f.clock.Add(d)
}

func (f *fixture) count(match func(*http.Request) bool) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.requests {
		if match(r) {
			n++
		}
	}
	return n
}

func isPing(r *http.Request) bool { return r.URL.Query().Get("method") == "deezer.ping" }
func isGateway(r *http.Request) bool {
	return strings.HasSuffix(r.URL.Path, "/gateway.php")
}

func reply(r *http.Request, status int, body string, headers ...string) *http.Response {
	header := http.Header{"Content-Type": {"application/json"}}
	for i := 0; i+1 < len(headers); i += 2 {
		header.Set(headers[i], headers[i+1])
	}
	return &http.Response{StatusCode: status, Status: fmt.Sprintf("%d %s", status, http.StatusText(status)), Header: header, Body: io.NopCloser(bytes.NewReader([]byte(body))), Request: r}
}

const (
	sessionReply = `{"error":[],"results":{"SESSION":"fixture-session"}}`
	okReply      = `{"error":[],"results":{"ok":true}}`
)

// healthy answers the session ping and every gateway call successfully.
func healthy(r *http.Request) (*http.Response, error) {
	if isPing(r) {
		return reply(r, 200, sessionReply), nil
	}
	return reply(r, 200, okReply), nil
}

func call(i int) ([]byte, error) {
	return Request(map[string]any{"sng_id": fmt.Sprint(i)}, "song.getData")
}

func TestFiveConcurrentFirstCallsShareOnePing(t *testing.T) {
	f := newFixture(t, fixtureARL, func(r *http.Request) (*http.Response, error) {
		if isPing(r) {
			time.Sleep(30 * time.Millisecond) // keep the first ping in flight while the others arrive
		}
		return healthy(r)
	})

	var group sync.WaitGroup
	for i := range 5 {
		group.Go(func() {
			_, err := call(i)
			assert.NoError(t, err)
		})
	}
	group.Wait()

	assert.Equal(t, 1, f.count(isPing))
	assert.Equal(t, 5, f.count(isGateway))
}

func TestFailedAutomaticStartIsNotRetriedForThirtySeconds(t *testing.T) {
	f := newFixture(t, fixtureARL, func(r *http.Request) (*http.Response, error) {
		if isPing(r) {
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("network is unreachable")}
		}
		return healthy(r)
	})

	for i := range 3 {
		_, err := call(i)
		require.Error(t, err)
		require.NotErrorIs(t, err, ErrAuthRequired, "an unreachable provider is not a sign-in problem")
	}
	assert.Equal(t, 1, f.count(isPing), "a failed start must not be repeated by every request")
	assert.Zero(t, f.count(isGateway))

	f.advance(31 * time.Second)
	_, err := call(4)
	require.Error(t, err)
	assert.Equal(t, 2, f.count(isPing), "after the back-off one new attempt is allowed")
}

func TestExplicitStartIgnoresTheBackOffAndClearsIt(t *testing.T) {
	var reachable atomic.Bool
	f := newFixture(t, fixtureARL, func(r *http.Request) (*http.Response, error) {
		if isPing(r) && !reachable.Load() {
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("network is unreachable")}
		}
		return healthy(r)
	})
	_, err := call(1)
	require.Error(t, err)

	reachable.Store(true)
	session, err := InitDeezerAPI(fixtureARL)
	require.NoError(t, err)
	assert.Equal(t, "fixture-session", session)

	_, err = call(2)
	require.NoError(t, err)
	assert.Equal(t, 2, f.count(isPing))
	assert.Equal(t, 1, f.count(isGateway))
}

func TestSignInRequiredIsTypedAndStopsFurtherProviderCalls(t *testing.T) {
	shapes := map[string]string{
		"code as text":   `{"error":"NEED_API_AUTH_REQUIRED","results":{}}`,
		"code as a key":  `{"error":{"NEED_API_AUTH_REQUIRED":"You need to be logged in"},"results":{}}`,
		"user auth code": `{"error":{"NEED_USER_AUTH_REQUIRED":"User authentication required"},"results":{}}`,
	}
	for name, body := range shapes {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, fixtureARL, func(r *http.Request) (*http.Response, error) {
				if isPing(r) {
					return reply(r, 200, sessionReply), nil
				}
				return reply(r, 200, body), nil
			})

			_, err := call(0)
			require.ErrorIs(t, err, ErrAuthRequired)

			for i := 1; i < 20; i++ {
				_, err := call(i)
				require.ErrorIs(t, err, ErrAuthRequired)
			}
			assert.Equal(t, 1, f.count(isGateway), "after the first sign-in error no further provider call may be made")
			assert.Equal(t, 1, f.count(isPing))
		})
	}
}

func TestOtherProviderErrorsAreNotSignInErrors(t *testing.T) {
	f := newFixture(t, fixtureARL, func(r *http.Request) (*http.Response, error) {
		if isPing(r) {
			return reply(r, 200, sessionReply), nil
		}
		return reply(r, 200, `{"error":{"DATA_ERROR":"song.getData: track not found"},"results":{}}`), nil
	})

	_, err := call(0)
	require.Error(t, err)
	require.NotErrorIs(t, err, ErrAuthRequired)
	_, err = call(1)
	require.Error(t, err)
	assert.Equal(t, 2, f.count(isGateway), "an ordinary error must not block later calls")
}

func TestExplicitStartClearsTheSignInBlock(t *testing.T) {
	var signedIn atomic.Bool
	f := newFixture(t, fixtureARL, func(r *http.Request) (*http.Response, error) {
		if isPing(r) {
			return reply(r, 200, sessionReply), nil
		}
		if !signedIn.Load() {
			return reply(r, 200, `{"error":{"NEED_API_AUTH_REQUIRED":"x"},"results":{}}`), nil
		}
		return reply(r, 200, okReply), nil
	})
	_, err := call(0)
	require.ErrorIs(t, err, ErrAuthRequired)

	signedIn.Store(true)
	_, err = InitDeezerAPI(fixtureARL)
	require.NoError(t, err)
	_, err = call(1)
	require.NoError(t, err)
	assert.Equal(t, 2, f.count(isGateway))
}

func TestPublicCallsAreNotBlockedBySignInState(t *testing.T) {
	f := newFixture(t, fixtureARL, func(r *http.Request) (*http.Response, error) {
		switch {
		case isPing(r):
			return reply(r, 200, sessionReply), nil
		case isGateway(r):
			return reply(r, 200, `{"error":{"NEED_API_AUTH_REQUIRED":"x"},"results":{}}`), nil
		}
		return reply(r, 200, `{"id":1}`), nil
	})
	_, err := call(0)
	require.ErrorIs(t, err, ErrAuthRequired)

	body, err := RequestPublicApi("/album/1")
	require.NoError(t, err)
	assert.JSONEq(t, `{"id":1}`, string(body))
	assert.Equal(t, 1, f.count(func(r *http.Request) bool { return r.URL.Path == "/album/1" }))
}

func TestRateLimitCarriesTheProviderDeadline(t *testing.T) {
	start := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	forms := map[string]string{
		"seconds": "3600",
		"date":    start.Add(time.Hour).Format(http.TimeFormat),
	}
	for name, header := range forms {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, "", func(r *http.Request) (*http.Response, error) {
				return reply(r, 429, `too many requests`, "Retry-After", header), nil
			})

			_, err := call(0)

			var limited *RateLimitError
			require.ErrorAs(t, err, &limited)
			assert.Equal(t, start.Add(time.Hour), limited.RetryAfter.UTC())
			assert.Equal(t, 1, f.count(isGateway), "a long deadline must not be retried inside the program")
			assert.Empty(t, f.waits)
		})
	}
}

func TestRateLimitWithoutADeadlineIsReportedAtOnce(t *testing.T) {
	f := newFixture(t, "", func(r *http.Request) (*http.Response, error) {
		return reply(r, 429, `too many requests`), nil
	})

	_, err := call(0)

	var limited *RateLimitError
	require.ErrorAs(t, err, &limited)
	assert.True(t, limited.RetryAfter.IsZero())
	assert.Equal(t, 1, f.count(isGateway))
}

func TestShortRateLimitDeadlineIsWaitedOutOnce(t *testing.T) {
	var calls atomic.Int32
	f := newFixture(t, "", func(r *http.Request) (*http.Response, error) {
		if calls.Add(1) == 1 {
			return reply(r, 429, `too many requests`, "Retry-After", "2"), nil
		}
		return reply(r, 200, okReply), nil
	})

	body, err := call(0)

	require.NoError(t, err)
	assert.JSONEq(t, `{"ok":true}`, string(body))
	assert.Equal(t, []time.Duration{2 * time.Second}, f.waits)
	assert.Equal(t, 2, f.count(isGateway))
}

func TestSecondShortRateLimitIsNotWaitedAgain(t *testing.T) {
	f := newFixture(t, "", func(r *http.Request) (*http.Response, error) {
		return reply(r, 429, `too many requests`, "Retry-After", "2"), nil
	})

	_, err := call(0)

	var limited *RateLimitError
	require.ErrorAs(t, err, &limited)
	assert.Len(t, f.waits, 1)
	assert.Equal(t, 2, f.count(isGateway))
}

func TestPublicQuotaErrorIsARateLimit(t *testing.T) {
	newFixture(t, "", func(r *http.Request) (*http.Response, error) {
		return reply(r, 200, `{"error":{"type":"Exception","message":"Quota limit exceeded","code":4}}`), nil
	})

	_, err := RequestPublicApi("/track/1")

	var limited *RateLimitError
	require.ErrorAs(t, err, &limited)
}

func TestParseRetryAfter(t *testing.T) {
	base := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		header string
		want   time.Time
		ok     bool
	}{
		{"120", base.Add(2 * time.Minute), true},
		{" 5 ", base.Add(5 * time.Second), true},
		{base.Add(2 * time.Hour).Format(http.TimeFormat), base.Add(2 * time.Hour), true},
		{"0", base, true},
		{"", time.Time{}, false},
		{"soon", time.Time{}, false},
		{"-5", time.Time{}, false},
	}
	for _, test := range tests {
		got, ok := ParseRetryAfter(test.header, base)
		assert.Equal(t, test.ok, ok, "header %q", test.header)
		assert.True(t, test.want.Equal(got), "header %q: got %s, want %s", test.header, got, test.want)
	}
}

func TestCallsGiveUpAfterTheTimeout(t *testing.T) {
	f := newFixture(t, "", func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done() // a provider that never answers
		return nil, r.Context().Err()
	})
	previous := apiTimeout
	apiTimeout = 50 * time.Millisecond
	t.Cleanup(func() { apiTimeout = previous })

	done := make(chan error, 1)
	go func() {
		_, err := call(0)
		done <- err
	}()

	select {
	case err := <-done:
		require.ErrorIs(t, err, context.DeadlineExceeded)
	case <-time.After(5 * time.Second):
		t.Fatal("a call to a silent provider must not wait forever")
	}
	assert.Equal(t, 1, f.count(isGateway))
}

// A command binds every API call to its signal context, so that Ctrl-C also
// ends a call that is waiting on a silent provider.
func TestCallsEndWhenTheBaseContextEnds(t *testing.T) {
	waiting := make(chan struct{})
	var once sync.Once
	f := newFixture(t, "", func(r *http.Request) (*http.Response, error) {
		once.Do(func() { close(waiting) })
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	SetBaseContext(ctx)
	t.Cleanup(func() { SetBaseContext(context.Background()) })

	done := make(chan error, 1)
	go func() {
		_, err := call(0)
		done <- err
	}()
	<-waiting
	cancel()

	select {
	case err := <-done:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(5 * time.Second):
		t.Fatal("a call must end as soon as the command is told to stop")
	}
	assert.Equal(t, 1, f.count(isGateway))
}

func TestSessionCredentialsGoOnlyToDeezerHosts(t *testing.T) {
	f := newFixture(t, "", healthy)
	_, err := InitDeezerAPI(fixtureARL)
	require.NoError(t, err)

	_, err = Client.R().Get("https://api.tidal.example/v1/tracks/1")
	require.NoError(t, err)
	_, err = Client.R().Get("https://cdn.dzcdn.example/media/track.flac?token=signed")
	require.NoError(t, err)
	_, err = call(0)
	require.NoError(t, err)

	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.requests {
		hasCookie := strings.Contains(r.Header.Get("Cookie"), "arl=")
		hasSession := r.URL.Query().Get("sid") != ""
		hasKey := r.URL.Query().Get("api_key") != ""
		switch r.URL.Hostname() {
		case "api.tidal.example", "cdn.dzcdn.example":
			assert.False(t, hasCookie, "%s must not receive the session cookie", r.URL.Host)
			assert.False(t, hasSession, "%s must not receive the session id", r.URL.Host)
			assert.False(t, hasKey, "%s must not receive the API key", r.URL.Host)
		case "api.deezer.com":
			assert.True(t, hasCookie, "the gateway needs the session cookie")
			assert.True(t, hasSession, "the gateway needs the session id")
			assert.True(t, hasKey, "the gateway needs the API key")
		}
	}
	assert.Equal(t, "signed", f.requests[2].URL.Query().Get("token"), "a signed URL must keep its own query")
}

func TestIsDeezerHost(t *testing.T) {
	for host, want := range map[string]bool{
		"deezer.com": true, "www.deezer.com": true, "api.deezer.com": true, "media.deezer.com": true,
		"deezer.com.attacker.example": false, "notdeezer.com": false, "e-cdns-images.dzcdn.net": false, "api.tidal.com": false, "": false,
	} {
		assert.Equal(t, want, isDeezerHost(host), host)
	}
}

// TestHelperProcessIdle is not a test of its own. TestStartingTheProgramMakesNoRequest
// re-runs this test binary with it to observe what merely loading the package does.
func TestHelperProcessIdle(t *testing.T) {
	if os.Getenv("GOFI_HELPER_IDLE") == "" {
		t.Skip("helper process only")
	}
}

func TestStartingTheProgramMakesNoRequest(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	var connections atomic.Int32
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			connections.Add(1)
			_, _ = conn.Write([]byte("HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"))
			_ = conn.Close()
		}
	}()
	t.Cleanup(func() { _ = listener.Close() })
	proxy := "http://" + listener.Addr().String()

	helper := exec.Command(os.Args[0], "-test.run=^TestHelperProcessIdle$")
	helper.Env = append(os.Environ(), "GOFI_HELPER_IDLE=1", "DEEZER_ARL="+fixtureARL,
		"HTTP_PROXY="+proxy, "HTTPS_PROXY="+proxy, "http_proxy="+proxy, "https_proxy="+proxy, "NO_PROXY=", "no_proxy=")
	output, err := helper.CombinedOutput()
	require.NoError(t, err, string(output))

	assert.Zero(t, connections.Load(), "loading the package with a session exported must not contact the provider")
}

func resetSession() {
	session.mu.Lock()
	defer session.mu.Unlock()
	session.id, session.arl = "", ""
	session.signInRequired = nil
	session.failedAt, session.failedARL, session.failure = time.Time{}, "", nil
}
