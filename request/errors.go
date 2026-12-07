package request

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// ErrAuthRequired reports that Deezer refused a call because the session is
// missing, expired or revoked. Check for it with errors.Is. Once it has been
// returned, further gateway calls fail at once, without contacting Deezer,
// until InitDeezerAPI succeeds again.
var ErrAuthRequired = errors.New("sign-in to Deezer required")

// RateLimitError reports that the provider asked the caller to slow down.
type RateLimitError struct {
	// RetryAfter is the provider's deadline: no new call before this time.
	// It is zero when the provider named none.
	RetryAfter time.Time
}

func (e *RateLimitError) Error() string {
	if e.RetryAfter.IsZero() {
		return "provider rate limit reached"
	}
	return "provider rate limit reached; retry after " + e.RetryAfter.UTC().Format(time.RFC3339)
}

// ParseRetryAfter reads a Retry-After header in either form the standard
// allows: a number of seconds or an HTTP date. from is the time the response
// was received.
func ParseRetryAfter(header string, from time.Time) (time.Time, bool) {
	header = strings.TrimSpace(header)
	if header == "" {
		return time.Time{}, false
	}
	if seconds, err := strconv.Atoi(header); err == nil {
		if seconds < 0 {
			return time.Time{}, false
		}
		return from.Add(time.Duration(seconds) * time.Second), true
	}
	if date, err := http.ParseTime(header); err == nil {
		return date, true
	}
	return time.Time{}, false
}
