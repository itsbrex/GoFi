package request

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A caller tries a broken server again later, and tells a person to sign in
// only when the provider asks for it. So each call says which of the two it met.

var asks = map[string]func() ([]byte, error){
	"gateway, post": func() ([]byte, error) { return call(0) },
	"gateway, get":  func() ([]byte, error) { return RequestGet("song.getData", map[string]any{"sng_id": "1"}) },
	"public":        func() ([]byte, error) { return RequestPublicApi("/album/1") },
}

func TestAnErrorStatusIsReportedWithItsNumber(t *testing.T) {
	for name, ask := range asks {
		t.Run(name, func(t *testing.T) {
			newFixture(t, "", func(r *http.Request) (*http.Response, error) {
				return reply(r, 503, `<html>Service Unavailable</html>`), nil
			})

			_, err := ask()

			var status *StatusError
			require.ErrorAs(t, err, &status)
			assert.Equal(t, 503, status.Status)
			assert.Contains(t, err.Error(), "503 Service Unavailable")
		})
	}
}

func TestAGoodStatusWithAPageInsteadOfDataIsABadAnswer(t *testing.T) {
	for name, ask := range map[string]func() ([]byte, error){"gateway, post": asks["gateway, post"], "gateway, get": asks["gateway, get"]} {
		t.Run(name, func(t *testing.T) {
			newFixture(t, "", func(r *http.Request) (*http.Response, error) {
				return reply(r, 200, `<html>Please wait</html>`), nil
			})

			_, err := ask()

			require.ErrorIs(t, err, ErrBadAnswer)
			var status *StatusError
			require.NotErrorAs(t, err, &status)
		})
	}
}

func TestWhatTheAnswerSaysWinsOverItsStatus(t *testing.T) {
	t.Run("a demand to sign in", func(t *testing.T) {
		f := newFixture(t, "", func(r *http.Request) (*http.Response, error) {
			return reply(r, 403, `{"error":{"NEED_USER_AUTH_REQUIRED":"User authentication required"},"results":{}}`), nil
		})

		_, err := call(0)
		require.ErrorIs(t, err, ErrAuthRequired)

		_, err = call(1)
		require.ErrorIs(t, err, ErrAuthRequired)
		assert.Equal(t, 1, f.count(isGateway), "the demand is remembered: no second call")
	})

	t.Run("the public quota", func(t *testing.T) {
		newFixture(t, "", func(r *http.Request) (*http.Response, error) {
			return reply(r, 403, `{"error":{"type":"Exception","message":"Quota limit exceeded","code":4}}`), nil
		})

		_, err := RequestPublicApi("/track/1")

		var limited *RateLimitError
		require.ErrorAs(t, err, &limited)
	})

	t.Run("any other word of the gateway does not", func(t *testing.T) {
		newFixture(t, "", func(r *http.Request) (*http.Response, error) {
			return reply(r, 500, `{"error":{"DATA_ERROR":"song.getData: internal error"},"results":{}}`), nil
		})

		_, err := call(0)

		var status *StatusError
		require.ErrorAs(t, err, &status)
		assert.Equal(t, 500, status.Status)
	})
}

func TestASessionStartSaysWhatItMet(t *testing.T) {
	start := func(t *testing.T, status int, body string, headers ...string) (*fixture, error) {
		t.Helper()
		f := newFixture(t, fixtureARL, func(r *http.Request) (*http.Response, error) {
			if isPing(r) {
				return reply(r, status, body, headers...), nil
			}
			return healthy(r)
		})
		_, err := call(0)
		assert.Zero(t, f.count(isGateway), "without a session no gateway call is made")
		return f, err
	}

	t.Run("a server error", func(t *testing.T) {
		_, err := start(t, 502, `<html>Bad Gateway</html>`)

		var status *StatusError
		require.ErrorAs(t, err, &status)
		assert.Equal(t, 502, status.Status)
		require.NotErrorIs(t, err, ErrAuthRequired)
	})

	t.Run("a pause with a deadline", func(t *testing.T) {
		f, err := start(t, 429, `too many requests`, "Retry-After", "600")

		var limited *RateLimitError
		require.ErrorAs(t, err, &limited)
		assert.Equal(t, f.clock.Add(10*time.Minute), limited.RetryAfter)
	})

	t.Run("a page instead of data", func(t *testing.T) {
		_, err := start(t, 200, `<html>Please wait</html>`)

		require.ErrorIs(t, err, ErrBadAnswer)
	})

	t.Run("data without a session", func(t *testing.T) {
		_, err := start(t, 200, `{"error":[],"results":{}}`)

		require.ErrorIs(t, err, ErrBadAnswer)
	})
}

func TestASavedSessionThatIsTooShortIsASignInProblem(t *testing.T) {
	f := newFixture(t, "not-a-session", healthy)

	_, err := call(0)

	require.ErrorIs(t, err, ErrAuthRequired)
	assert.Zero(t, f.count(func(*http.Request) bool { return true }), "nothing is sent for a session that cannot be one")
	assert.NotContains(t, err.Error(), "not-a-session")
}

func TestRefusedReadsAStatus(t *testing.T) {
	f := newFixture(t, "", healthy)
	for _, status := range []int{200, 204, 206, 302, 304} {
		require.NoError(t, Refused(status, http.Header{}), "status %d", status)
	}
	for _, status := range []int{400, 401, 403, 404, 408, 500, 502, 503, 504} {
		var refused *StatusError
		require.ErrorAs(t, Refused(status, http.Header{}), &refused, "status %d", status)
		assert.Equal(t, status, refused.Status)
	}

	var limited *RateLimitError
	require.ErrorAs(t, Refused(429, http.Header{}), &limited)
	assert.True(t, limited.RetryAfter.IsZero(), "no deadline was named")

	require.ErrorAs(t, Refused(429, http.Header{"Retry-After": {"90"}}), &limited)
	assert.Equal(t, f.clock.Add(90*time.Second), limited.RetryAfter)
}
