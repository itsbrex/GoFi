package download

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/d-fi/GoFi/request"
	"github.com/go-resty/resty/v2"
	"github.com/stretchr/testify/require"
)

// Every call to the provider says what it met: a demand to sign in, a pause
// with its deadline, a broken server, or an answer that is not one.

const (
	signedInUser  = `{"results":{"COUNTRY":"CA","USER":{"USER_ID":4242,"OPTIONS":{"license_token":"token","web_lossless":true,"web_hq":false}}}}`
	signedOutUser = `{"results":{"COUNTRY":"CA","USER":{"USER_ID":0,"OPTIONS":{"license_token":"anonymous","web_lossless":false,"web_hq":false}}}}`
)

func isUserCall(r *http.Request) bool { return r.URL.Query().Get("method") == "deezer.getUserData" }

// nobodyIsKnown makes the next download ask Deezer who the session belongs to.
func nobodyIsKnown() {
	userDataMu.Lock()
	userData = nil
	userDataMu.Unlock()
}

// askForUser gives Deezer's part of the "who am I" call to the test.
func askForUser(t *testing.T, status int, body string, header ...string) (*UserData, error) {
	t.Helper()
	mockProvider(t, "https://audio.invalid", func(r *http.Request) (*http.Response, error) {
		if isUserCall(r) {
			return answer(r, status, body, header...), nil
		}
		return nil, nil
	})
	nobodyIsKnown()
	return DzAuthenticate(context.Background())
}

func TestASignedInUserIsKnown(t *testing.T) {
	user, err := askForUser(t, http.StatusOK, signedInUser)

	require.NoError(t, err)
	require.Equal(t, &UserData{LicenseToken: "token", CanStreamLossless: true, CanStreamHQ: false, Country: "CA"}, user)
}

func TestASessionThatDeezerSignedOutIsASignInProblem(t *testing.T) {
	for name, id := range map[string]string{"zero": `0`, "zero as a text": `"0"`, "an empty text": `""`, "null": `null`} {
		t.Run("user id "+name, func(t *testing.T) {
			user, err := askForUser(t, http.StatusOK, strings.Replace(signedOutUser, `"USER_ID":0`, `"USER_ID":`+id, 1))

			require.ErrorIs(t, err, request.ErrAuthRequired)
			require.Nil(t, user)
			userDataMu.Lock()
			defer userDataMu.Unlock()
			require.Nil(t, userData, "a signed-out answer must not be kept as the user")
		})
	}
}

func TestADownloadWithASignedOutSessionAsksForSignIn(t *testing.T) {
	server, transfers := countingAudioServer(t, fixtureAudio(t))
	var linkCalls atomic.Int32
	id := mockProvider(t, server.URL, func(r *http.Request) (*http.Response, error) {
		switch {
		case isUserCall(r):
			return answer(r, http.StatusOK, signedOutUser), nil
		case r.URL.Path == "/v1/get_url":
			linkCalls.Add(1)
		}
		return nil, nil
	})
	nobodyIsKnown()

	_, err := DownloadTrack(context.Background(), DownloadTrackOptions{SngID: id, Quality: 9, CoverMode: "none", SavePath: filepath.Join(t.TempDir(), "track.flac")})

	require.ErrorIs(t, err, request.ErrAuthRequired)
	var license *WrongLicense
	require.NotErrorAs(t, err, &license, "the cause is the sign-in, not what the account may play")
	require.Zero(t, linkCalls.Load(), "no link is asked for with a session that is signed out")
	require.Zero(t, transfers.Load())
}

func TestTheUserCallSaysWhatItMet(t *testing.T) {
	t.Run("a broken server", func(t *testing.T) {
		_, err := askForUser(t, http.StatusServiceUnavailable, `<html>Service Unavailable</html>`)

		var status *request.StatusError
		require.ErrorAs(t, err, &status)
		require.Equal(t, http.StatusServiceUnavailable, status.Status)
		require.NotErrorIs(t, err, request.ErrAuthRequired)
	})

	t.Run("a pause", func(t *testing.T) {
		_, err := askForUser(t, http.StatusTooManyRequests, `too many requests`, "Retry-After", "600")

		var limited *request.RateLimitError
		require.ErrorAs(t, err, &limited)
		require.WithinDuration(t, time.Now().Add(10*time.Minute), limited.RetryAfter, 10*time.Second)
	})

	t.Run("a page instead of data", func(t *testing.T) {
		_, err := askForUser(t, http.StatusOK, `<html>Please wait</html>`)

		require.ErrorIs(t, err, request.ErrBadAnswer)
	})

	t.Run("a user without a license", func(t *testing.T) {
		_, err := askForUser(t, http.StatusOK, `{"results":{"USER":{"USER_ID":4242,"OPTIONS":{}}}}`)

		require.ErrorIs(t, err, request.ErrBadAnswer)
		require.ErrorContains(t, err, "missing license token")
		require.NotErrorIs(t, err, request.ErrAuthRequired)
	})
}

func TestTheMediaServiceSaysWhatItMet(t *testing.T) {
	const link = `{"data":[{"media":[{"sources":[{"url":"https://audio.invalid/a"}]}]}]}`

	t.Run("a broken server", func(t *testing.T) {
		_, err := askMediaService(t, http.StatusBadGateway, `<html>Bad Gateway</html>`)

		var status *request.StatusError
		require.ErrorAs(t, err, &status)
		require.Equal(t, http.StatusBadGateway, status.Status)
	})

	t.Run("a pause", func(t *testing.T) {
		_, err := askMediaService(t, http.StatusTooManyRequests, link, "Retry-After", "600")

		var limited *request.RateLimitError
		require.ErrorAs(t, err, &limited)
		require.WithinDuration(t, time.Now().Add(10*time.Minute), limited.RetryAfter, 10*time.Second)
	})

	t.Run("a pause comes before a refusal in the same answer", func(t *testing.T) {
		_, err := askMediaService(t, http.StatusTooManyRequests, `{"data":[{"errors":[{"code":2002,"message":"no rights"}]}]}`, "Retry-After", "600")

		var limited *request.RateLimitError
		require.ErrorAs(t, err, &limited, "the provider asked for a pause: nothing else in the answer counts before it")
		require.WithinDuration(t, time.Now().Add(10*time.Minute), limited.RetryAfter, 10*time.Second)
	})

	t.Run("a refusal keeps its meaning beside an error status", func(t *testing.T) {
		_, err := askMediaService(t, http.StatusForbidden, `{"data":[{"errors":[{"code":2002,"message":"no rights"}]}]}`)

		var blocked *GeoBlocked
		require.ErrorAs(t, err, &blocked)
	})

	t.Run("a missing format keeps its meaning beside an error status", func(t *testing.T) {
		_, err := askMediaService(t, http.StatusNotFound, `{"data":[{"media":[]}]}`)

		var missing *FormatUnavailable
		require.ErrorAs(t, err, &missing)
	})

	t.Run("a link beside an error status is not used", func(t *testing.T) {
		got, err := askMediaService(t, http.StatusForbidden, link)

		var status *request.StatusError
		require.ErrorAs(t, err, &status)
		require.Equal(t, http.StatusForbidden, status.Status)
		require.Empty(t, got)
	})
}

// audioServerAnswers puts the given statuses, one per call, in place of the
// audio host. The last one repeats. A good status sends the word "complete".
func audioServerAnswers(t *testing.T, statuses []int, header ...string) *atomic.Int32 {
	t.Helper()
	previousClient, previousPause := request.Client, transferRetryPause
	t.Cleanup(func() { request.Client, transferRetryPause = previousClient, previousPause })
	transferRetryPause = time.Millisecond
	var calls atomic.Int32
	request.Client = resty.New().SetTransport(downloadRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		status := statuses[min(int(calls.Add(1)), len(statuses))-1]
		if status == http.StatusOK {
			return &http.Response{StatusCode: status, Header: make(http.Header), ContentLength: 8, Body: io.NopCloser(strings.NewReader("complete")), Request: r}, nil
		}
		return answer(r, status, `refused`, header...), nil
	}))
	return &calls
}

func transferAudio(t *testing.T) error {
	t.Helper()
	out, err := os.Create(filepath.Join(t.TempDir(), "audio"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = out.Close() })
	return downloadAudio(context.Background(), &TrackDownloadUrl{TrackUrl: "https://audio.invalid/track"}, out, nil)
}

func TestAPauseOfTheAudioServerIsKeptNotHammered(t *testing.T) {
	t.Run("a far deadline ends the transfer and travels with it", func(t *testing.T) {
		calls := audioServerAnswers(t, []int{http.StatusTooManyRequests}, "Retry-After", "3600")

		err := transferAudio(t)

		var limited *request.RateLimitError
		require.ErrorAs(t, err, &limited)
		require.WithinDuration(t, time.Now().Add(time.Hour), limited.RetryAfter, 10*time.Second)
		require.EqualValues(t, 1, calls.Load(), "a server that asked for an hour is not asked again")
	})

	t.Run("a pause without a deadline ends the transfer at once", func(t *testing.T) {
		calls := audioServerAnswers(t, []int{http.StatusTooManyRequests})

		err := transferAudio(t)

		var limited *request.RateLimitError
		require.ErrorAs(t, err, &limited)
		require.True(t, limited.RetryAfter.IsZero())
		require.EqualValues(t, 1, calls.Load())
	})

	t.Run("a deadline that is near is waited out, then the transfer goes on", func(t *testing.T) {
		calls := audioServerAnswers(t, []int{http.StatusTooManyRequests, http.StatusOK}, "Retry-After", "1")
		start := time.Now()

		err := transferAudio(t)

		require.NoError(t, err)
		require.EqualValues(t, 2, calls.Load())
		require.GreaterOrEqual(t, time.Since(start), 900*time.Millisecond, "the next try waits for the deadline the server named")
	})

	t.Run("a deadline that is now is no reason to wait", func(t *testing.T) {
		calls := audioServerAnswers(t, []int{http.StatusTooManyRequests, http.StatusOK}, "Retry-After", "0")
		transferRetryPause = time.Second // the usual pause between two tries
		start := time.Now()

		err := transferAudio(t)

		require.NoError(t, err)
		require.EqualValues(t, 2, calls.Load())
		require.Less(t, time.Since(start), 500*time.Millisecond)
	})
}

func TestAnErrorOfTheAudioServerKeepsItsStatus(t *testing.T) {
	for status, tries := range map[int]int32{
		http.StatusRequestTimeout:      3,
		http.StatusInternalServerError: 3,
		http.StatusBadGateway:          3,
		http.StatusServiceUnavailable:  3,
		http.StatusGatewayTimeout:      3,
		http.StatusBadRequest:          1,
		http.StatusUnauthorized:        1,
		http.StatusForbidden:           1,
		http.StatusNotFound:            1,
		http.StatusGone:                1,
		http.StatusNoContent:           1, // not an error status, and not the file either
		http.StatusPartialContent:      1,
	} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			calls := audioServerAnswers(t, []int{status})

			err := transferAudio(t)

			var refused *request.StatusError
			require.ErrorAs(t, err, &refused)
			require.Equal(t, status, refused.Status)
			require.Equal(t, tries, calls.Load())
		})
	}

	t.Run("a server that recovers gives the file", func(t *testing.T) {
		calls := audioServerAnswers(t, []int{http.StatusServiceUnavailable, http.StatusOK})

		require.NoError(t, transferAudio(t))
		require.EqualValues(t, 2, calls.Load())
	})
}
