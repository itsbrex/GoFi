package failure

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"syscall"
	"testing"
	"time"

	"github.com/d-fi/GoFi/download"
	"github.com/d-fi/GoFi/internal/auth"
	"github.com/d-fi/GoFi/internal/safefile"
	"github.com/d-fi/GoFi/internal/services/spotify"
	"github.com/d-fi/GoFi/request"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	spotifyapi "github.com/zmb3/spotify/v2"
	"golang.org/x/oauth2"
)

// tokenEndpointError asks a real OAuth client to refresh against a fixture
// token endpoint and returns the error it produces.
func tokenEndpointError(t *testing.T, handler http.HandlerFunc) error {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	config := &oauth2.Config{ClientID: "id", ClientSecret: "secret", Endpoint: oauth2.Endpoint{TokenURL: server.URL}}
	expired := &oauth2.Token{AccessToken: "old", RefreshToken: "refresh", Expiry: time.Now().Add(-time.Hour)}
	_, err := config.TokenSource(context.Background(), expired).Token()
	require.Error(t, err)
	return fmt.Errorf("spotify token refresh failed: %w", err)
}

func TestClassifyOAuthRefreshFailures(t *testing.T) {
	revoked := tokenEndpointError(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":"invalid_grant","error_description":"Refresh token revoked"}`)
	})
	assert.Equal(t, AuthRequired, Classify(revoked), "a revoked grant needs a new sign-in")

	badClient := tokenEndpointError(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":"invalid_client"}`)
	})
	assert.Equal(t, Configuration, Classify(badClient), "wrong client credentials are a setup problem, not a sign-in problem")

	down := tokenEndpointError(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "upstream unavailable", http.StatusServiceUnavailable)
	})
	assert.Equal(t, Provider, Classify(down))

	limited := tokenEndpointError(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "120")
		http.Error(w, "slow down", http.StatusTooManyRequests)
	})
	assert.Equal(t, RateLimited, Classify(limited))
	assert.WithinDuration(t, time.Now().Add(2*time.Minute), RetryAfter(limited), 5*time.Second)
}

func TestClassifyUnreachableTokenEndpointIsNetwork(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	address := listener.Addr().String()
	require.NoError(t, listener.Close()) // nothing listens here any more

	config := &oauth2.Config{ClientID: "id", ClientSecret: "secret", Endpoint: oauth2.Endpoint{TokenURL: "http://" + address}}
	expired := &oauth2.Token{AccessToken: "old", RefreshToken: "refresh", Expiry: time.Now().Add(-time.Hour)}
	_, err = config.TokenSource(context.Background(), expired).Token()
	require.Error(t, err)

	assert.Equal(t, Network, Classify(fmt.Errorf("spotify token refresh failed: %w", err)),
		"a refused connection is a network problem; it must never be reported as sign in again")
}

func TestClassifyTable(t *testing.T) {
	deadline := time.Date(2026, 12, 6, 13, 0, 0, 0, time.UTC)
	wrap := func(err error) error { return fmt.Errorf("download failed: %w", err) }
	tests := []struct {
		name string
		err  error
		want Class
	}{
		{"nothing", nil, None},
		{"deezer sign-in", wrap(request.ErrAuthRequired), AuthRequired},
		{"rate limit", wrap(&request.RateLimitError{RetryAfter: deadline}), RateLimited},
		{"wrong license", wrap(&download.WrongLicense{Format: "FLAC"}), Capability},
		{"no such format", wrap(&download.FormatUnavailable{Format: "FLAC"}), Capability},
		{"geo block", wrap(&download.GeoBlocked{Country: "US"}), Capability},
		{"deadline", wrap(context.DeadlineExceeded), Network},
		{"dns", wrap(&net.DNSError{Err: "no such host", Name: "api.deezer.com", IsNotFound: true}), Network},
		{"refused", wrap(&net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}), Network},
		{"reset", wrap(syscall.ECONNRESET), Network},
		{"short read", wrap(io.ErrUnexpectedEOF), Network},
		{"canceled", wrap(context.Canceled), Canceled},
		{"handshake timeout", wrap(timeoutError{}), Network},
		{"dial without a known cause", wrap(&net.OpError{Op: "dial", Net: "tcp", Err: errors.New("no route to host")}), Network},
		{"bad URL is not a network problem", wrap(&url.Error{Op: "Get", URL: "ftp://x", Err: errors.New("unsupported protocol scheme")}), Other},
		{"disk full", wrap(&net.OpError{Op: "write", Err: syscall.ENOSPC}), Interrupted},
		{"broken link", wrap(&safefile.BrokenError{Path: "/music/a.flac"}), Other},
		{"spotify 401", wrap(spotifyapi.Error{Message: "The access token expired", Status: 401}), AuthRequired},
		{"spotify 403", wrap(spotifyapi.Error{Message: "Forbidden", Status: 403}), Capability},
		{"spotify 429", wrap(spotifyapi.Error{Message: "API rate limit exceeded", Status: 429}), RateLimited},
		{"spotify 503", wrap(spotifyapi.Error{Message: "Service unavailable", Status: 503}), Provider},
		{"deezer says the session is invalid", wrap(fmt.Errorf("%w: anonymous session", auth.ErrSessionInvalid)), AuthRequired},
		{"deezer check: server error", wrap(&auth.CheckStatusError{Status: 503}), Provider},
		{"deezer check: firewall page", wrap(&auth.CheckStatusError{Status: 403}), Provider},
		{"deezer check: rate limit", wrap(&auth.CheckStatusError{Status: 429, RetryAfter: "600"}), RateLimited},
		{"no stored spotify sign-in", wrap(fmt.Errorf("%w (run 'gofi auth spotify')", spotify.ErrNoToken)), AuthRequired},
		{"deezer server error", wrap(&request.StatusError{Status: 503}), Provider},
		{"deezer firewall page", wrap(&request.StatusError{Status: 403}), Provider},
		{"an answer that cannot be read", wrap(fmt.Errorf("%w: media service: no data", request.ErrBadAnswer)), Provider},
		{"a sign-in demand beside an error status", wrap(fmt.Errorf("%w (NEED_USER_AUTH_REQUIRED): %w", request.ErrAuthRequired, &request.StatusError{Status: 403})), AuthRequired},
		{"anything else", errors.New("something odd"), Other},
		{"explicit class wins", wrap(&Error{Class: Configuration, Err: context.DeadlineExceeded}), Configuration},
	}
	for _, test := range tests {
		assert.Equal(t, test.want, Classify(test.err), test.name)
	}
	assert.Equal(t, deadline, RetryAfter(wrap(&request.RateLimitError{RetryAfter: deadline})))
	assert.True(t, RetryAfter(errors.New("plain")).IsZero())
	assert.WithinDuration(t, time.Now().Add(10*time.Minute), RetryAfter(wrap(&auth.CheckStatusError{Status: 429, RetryAfter: "600"})), 5*time.Second)
}

type timeoutError struct{}

func (timeoutError) Error() string   { return "net/http: TLS handshake timeout" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

func TestProviderIsReadFromTheError(t *testing.T) {
	assert.Equal(t, "deezer", ProviderOf(fmt.Errorf("x: %w", request.ErrAuthRequired)))
	assert.Equal(t, "spotify", ProviderOf(fmt.Errorf("x: %w", spotifyapi.Error{Status: 401})))
	assert.Equal(t, "spotify", ProviderOf(&Error{Class: AuthRequired, Provider: "spotify", Err: errors.New("no token")}))
	assert.Equal(t, "deezer", ProviderOf(fmt.Errorf("x: %w", auth.ErrSessionInvalid)))
	assert.Equal(t, "deezer", ProviderOf(fmt.Errorf("x: %w", &auth.CheckStatusError{Status: 503})))
	assert.Equal(t, "spotify", ProviderOf(fmt.Errorf("x: %w", spotify.ErrNoToken)))
	assert.Empty(t, ProviderOf(errors.New("plain")))
}

func TestAPauseNamesTheProviderThatAskedForIt(t *testing.T) {
	deadline := time.Date(2026, 12, 7, 13, 0, 0, 0, time.UTC)

	// Every call of the request package goes to Deezer.
	assert.Equal(t, "deezer", ProviderOf(fmt.Errorf("x: %w", &request.RateLimitError{RetryAfter: deadline})))

	// Spotify's pause carries the same deadline type, beside Spotify's own error.
	spotifyPause := fmt.Errorf("x: %w", fmt.Errorf("%w: %w", spotifyapi.Error{Message: "Spotify", Status: 429}, &request.RateLimitError{RetryAfter: deadline}))
	assert.Equal(t, "spotify", ProviderOf(spotifyPause))
	assert.Equal(t, RateLimited, Classify(spotifyPause))
	assert.Equal(t, deadline, RetryAfter(spotifyPause))
}

func TestExitCodes(t *testing.T) {
	want := map[Class]int{
		None: 0, AuthRequired: 10, Capability: 11, Network: 12, RateLimited: 13, Provider: 14,
		Configuration: 15, Interrupted: 20, Canceled: 130, Other: 1,
	}
	for class, code := range want {
		assert.Equal(t, code, ExitCode(class), string(class))
	}
	assert.Equal(t, 21, ExitPartial)
}

func TestErrorKeepsItsCause(t *testing.T) {
	cause := errors.New("token file missing")
	err := &Error{Class: AuthRequired, Provider: "spotify", Err: cause}

	require.ErrorIs(t, err, cause)
	assert.Contains(t, err.Error(), "token file missing")
}
