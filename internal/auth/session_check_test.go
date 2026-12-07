package auth

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

var checkARL = strings.Repeat("a", 192)

// Only an answer from Deezer may call a session invalid. Everything else
// means "could not check", and the saved session must be left alone.
func TestSessionCheckSeparatesInvalidFromUnreachable(t *testing.T) {
	answers := map[string]struct {
		handler     http.HandlerFunc
		wantInvalid bool
		wantStatus  int
	}{
		"anonymous session": {
			handler: func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"error":[],"results":{"USER":{"USER_ID":0,"OPTIONS":{}}}}`))
			},
			wantInvalid: true,
		},
		"rejected by the provider": {
			handler: func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"error":{"VALID_TOKEN_REQUIRED":"Invalid token"},"results":{}}`))
			},
			wantInvalid: true,
		},
		"no license token": {
			handler: func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"error":[],"results":{"USER":{"USER_ID":"123","OPTIONS":{}}}}`))
			},
			wantInvalid: true,
		},
		"server error": {
			handler:    func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "down", http.StatusServiceUnavailable) },
			wantStatus: http.StatusServiceUnavailable,
		},
		"rate limited": {
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Retry-After", "600")
				http.Error(w, "slow down", http.StatusTooManyRequests)
			},
			wantStatus: http.StatusTooManyRequests,
		},
		"blocked by a firewall page": {
			handler: func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, "<html>blocked</html>", http.StatusForbidden)
			},
			wantStatus: http.StatusForbidden,
		},
		"answer that is not JSON": {
			handler: func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`<html>maintenance</html>`)) },
		},
	}
	for name, answer := range answers {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(answer.handler)
			t.Cleanup(server.Close)

			err := validateDeezerARLWithClient(context.Background(), server.Client(), server.URL, checkARL)

			if err == nil {
				t.Fatal("expected an error")
			}
			if got := errors.Is(err, ErrSessionInvalid); got != answer.wantInvalid {
				t.Fatalf("errors.Is(err, ErrSessionInvalid) = %t, want %t (err: %v)", got, answer.wantInvalid, err)
			}
			var status *CheckStatusError
			if answer.wantStatus != 0 {
				if !errors.As(err, &status) || status.Status != answer.wantStatus {
					t.Fatalf("error = %v, want a CheckStatusError with status %d", err, answer.wantStatus)
				}
			}
		})
	}
}

func TestSessionCheckKeepsTheProviderDeadline(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "600")
		http.Error(w, "slow down", http.StatusTooManyRequests)
	}))
	t.Cleanup(server.Close)

	err := validateDeezerARLWithClient(context.Background(), server.Client(), server.URL, checkARL)

	var status *CheckStatusError
	if !errors.As(err, &status) || status.RetryAfter != "600" {
		t.Fatalf("error = %v, want the Retry-After value to be kept", err)
	}
}

func TestSessionCheckUnreachableProviderIsNotInvalid(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	_ = listener.Close() // nothing listens here any more

	err = validateDeezerARLWithClient(context.Background(), http.DefaultClient, "http://"+address, checkARL)

	if err == nil || errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("error = %v; an unreachable provider must not make the session look invalid", err)
	}
	var operation *net.OpError
	if !errors.As(err, &operation) {
		t.Fatalf("error = %v; the network cause must stay reachable for callers", err)
	}
}

func TestMalformedTokenIsInvalidWithoutAskingTheProvider(t *testing.T) {
	asked := false
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked = true }))
	t.Cleanup(server.Close)

	err := validateDeezerARLWithClient(context.Background(), server.Client(), server.URL, "too-short")

	if !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("error = %v, want ErrSessionInvalid", err)
	}
	if asked {
		t.Fatal("a malformed token must be rejected locally")
	}
}
