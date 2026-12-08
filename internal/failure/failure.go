// Package failure sorts errors into the few classes a caller can act on, and
// maps each class to a process exit code.
//
// The point is to keep "sign in again" apart from "the network is down". A
// timeout must never be reported as an expired session, and a wrapper must be
// able to tell which failures are worth retrying.
package failure

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"syscall"
	"time"

	"github.com/d-fi/GoFi/download"
	"github.com/d-fi/GoFi/internal/auth"
	"github.com/d-fi/GoFi/internal/services/spotify"
	"github.com/d-fi/GoFi/request"
	spotifyapi "github.com/zmb3/spotify/v2"
	"golang.org/x/oauth2"
)

// Class is what kind of failure an error is.
type Class string

const (
	// None: no error.
	None Class = ""
	// AuthRequired: the provider wants a new sign-in. Never retried automatically.
	AuthRequired Class = "auth_required"
	// Interactive: the machine is waiting for a person, for example a keychain
	// dialog on an unattended Mac. Like a sign-in, it is never retried automatically.
	Interactive Class = "interactive_required"
	// Capability: the account may not have this, or the format does not exist.
	Capability Class = "capability"
	// Network: the provider could not be reached. Worth retrying.
	Network Class = "network"
	// RateLimited: the provider asked for a pause. Retry after its deadline.
	RateLimited Class = "rate_limited"
	// Provider: the provider answered with a server error. Worth retrying.
	Provider Class = "provider_error"
	// Configuration: the local setup is wrong. Never retried.
	Configuration Class = "configuration"
	// Interrupted: the run was cut short by the machine, for example a full disk.
	Interrupted Class = "interrupted"
	// Canceled: the run was stopped on purpose.
	Canceled Class = "canceled"
	// Other: a failure with no better class.
	Other Class = "failed"
)

// Exit codes. Non-zero always means failure, so older callers keep working.
const (
	ExitOK            = 0
	ExitFailure       = 1
	ExitAuthRequired  = 10
	ExitCapability    = 11
	ExitNetwork       = 12
	ExitRateLimited   = 13
	ExitProvider      = 14
	ExitConfiguration = 15
	ExitInterrupted   = 20
	ExitPartial       = 21 // some tracks failed or need review
	ExitSignal        = 130
)

// ExitCode returns the process exit code for a class.
func ExitCode(class Class) int {
	switch class {
	case None:
		return ExitOK
	case AuthRequired, Interactive:
		return ExitAuthRequired
	case Capability:
		return ExitCapability
	case Network:
		return ExitNetwork
	case RateLimited:
		return ExitRateLimited
	case Provider:
		return ExitProvider
	case Configuration:
		return ExitConfiguration
	case Interrupted:
		return ExitInterrupted
	case Canceled:
		return ExitSignal
	}
	return ExitFailure
}

// Error gives an error an explicit class, and optionally names the provider
// involved. An explicit class wins over anything Classify would work out.
type Error struct {
	Class    Class
	Provider string
	Err      error
}

func (e *Error) Error() string {
	if e.Err == nil {
		return string(e.Class)
	}
	return e.Err.Error()
}

func (e *Error) Unwrap() error { return e.Err }

// Classify returns the class of err.
func Classify(err error) Class {
	if err == nil {
		return None
	}
	var explicit *Error
	if errors.As(err, &explicit) {
		return explicit.Class
	}
	if errors.Is(err, auth.ErrInteractiveRequired) {
		return Interactive
	}
	if errors.Is(err, request.ErrAuthRequired) || errors.Is(err, auth.ErrSessionInvalid) || errors.Is(err, spotify.ErrNoToken) {
		return AuthRequired
	}
	var limited *request.RateLimitError
	if errors.As(err, &limited) {
		return RateLimited
	}
	// A Deezer session check that got an HTTP error could not ask at all.
	// That is never a sign-in problem, whatever the status.
	var check *auth.CheckStatusError
	if errors.As(err, &check) {
		if check.Status == http.StatusTooManyRequests {
			return RateLimited
		}
		return Provider
	}
	// Deezer answered with an error status, or with something that is not an
	// answer. It may work later, and it is never a sign-in problem.
	var status *request.StatusError
	if errors.As(err, &status) || errors.Is(err, request.ErrBadAnswer) {
		return Provider
	}
	if class, ok := classifyOAuth(err); ok {
		return class
	}
	if class, ok := classifySpotify(err); ok {
		return class
	}
	var wrongLicense *download.WrongLicense
	var noFormat *download.FormatUnavailable
	var geoBlocked *download.GeoBlocked
	if errors.As(err, &wrongLicense) || errors.As(err, &noFormat) || errors.As(err, &geoBlocked) {
		return Capability
	}
	if errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) {
		return Interrupted
	}
	if errors.Is(err, context.Canceled) {
		return Canceled
	}
	if isNetwork(err) {
		return Network
	}
	return Other
}

func classifyOAuth(err error) (Class, bool) {
	var retrieve *oauth2.RetrieveError
	if !errors.As(err, &retrieve) {
		return None, false
	}
	switch retrieve.ErrorCode {
	case "invalid_grant":
		return AuthRequired, true
	case "invalid_client", "unauthorized_client":
		return Configuration, true
	}
	if retrieve.Response != nil {
		return classifyStatus(retrieve.Response.StatusCode), true
	}
	return Provider, true
}

func classifySpotify(err error) (Class, bool) {
	var api spotifyapi.Error
	if !errors.As(err, &api) {
		return None, false
	}
	return classifyStatus(api.Status), true
}

func classifyStatus(status int) Class {
	switch {
	case status == http.StatusUnauthorized:
		return AuthRequired
	case status == http.StatusForbidden:
		return Capability
	case status == http.StatusTooManyRequests:
		return RateLimited
	case status >= 500:
		return Provider
	}
	return Other
}

func isNetwork(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	for _, code := range []syscall.Errno{syscall.ECONNRESET, syscall.ECONNREFUSED, syscall.ECONNABORTED, syscall.ETIMEDOUT, syscall.EPIPE, syscall.ENETUNREACH, syscall.EHOSTUNREACH, syscall.ENETDOWN} {
		if errors.Is(err, code) {
			return true
		}
	}
	var dns *net.DNSError
	var operation *net.OpError
	if errors.As(err, &dns) || errors.As(err, &operation) {
		return true
	}
	// Any other error counts only when it says it timed out. A *url.Error
	// satisfies net.Error too, and wraps failures that are not network trouble.
	var network net.Error
	return errors.As(err, &network) && network.Timeout()
}

// ProviderOf names the provider an error came from, when that is known.
func ProviderOf(err error) string {
	var explicit *Error
	if errors.As(err, &explicit) && explicit.Provider != "" {
		return explicit.Provider
	}
	var check *auth.CheckStatusError
	if errors.Is(err, request.ErrAuthRequired) || errors.Is(err, auth.ErrSessionInvalid) || errors.As(err, &check) || errors.Is(err, auth.ErrInteractiveRequired) {
		return "deezer"
	}
	var api spotifyapi.Error
	var retrieve *oauth2.RetrieveError
	if errors.As(err, &api) || errors.As(err, &retrieve) || errors.Is(err, spotify.ErrNoToken) {
		return "spotify"
	}
	// A pause that Spotify did not ask for came from a call of the request
	// package, and all of those go to Deezer.
	var limited *request.RateLimitError
	if errors.As(err, &limited) {
		return "deezer"
	}
	return ""
}

// RetryAfter returns the provider's deadline carried by err, or the zero time.
func RetryAfter(err error) time.Time {
	var limited *request.RateLimitError
	if errors.As(err, &limited) {
		return limited.RetryAfter
	}
	var check *auth.CheckStatusError
	if errors.As(err, &check) {
		if deadline, ok := request.ParseRetryAfter(check.RetryAfter, time.Now()); ok {
			return deadline
		}
	}
	var retrieve *oauth2.RetrieveError
	if errors.As(err, &retrieve) && retrieve.Response != nil && retrieve.Response.StatusCode == http.StatusTooManyRequests {
		if deadline, ok := request.ParseRetryAfter(retrieve.Response.Header.Get("Retry-After"), time.Now()); ok {
			return deadline
		}
	}
	return time.Time{}
}
