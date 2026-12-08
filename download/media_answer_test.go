package download

import (
	"context"
	"net/http"
	"testing"

	"github.com/d-fi/GoFi/request"
	"github.com/stretchr/testify/require"
)

// askMediaService asks for the link of one track and gives the media service's
// part of the talk to the test.
func askMediaService(t *testing.T, status int, body string, header ...string) (string, error) {
	t.Helper()
	mockProvider(t, "https://audio.invalid", func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/get_url" {
			return answer(r, status, body, header...), nil
		}
		return nil, nil
	})
	userDataMu.Lock()
	userData.Country = "CA"
	userDataMu.Unlock()

	var link string
	var err error
	require.NotPanics(t, func() {
		link, err = GetTrackUrlFromServer(context.Background(), "token", "FLAC")
	}, "an answer of another shape must be an error, not a crash of the worker")
	return link, err
}

func TestAMediaAnswerOfAnotherShapeIsAnErrorNotACrash(t *testing.T) {
	for name, body := range map[string]string{
		"nothing at all":               ``,
		"a page, not data":             `<html><body>Service Unavailable</body></html>`,
		"no data":                      `{}`,
		"data that is null":            `{"data":null}`,
		"data that is a text":          `{"data":"soon"}`,
		"an entry that is null":        `{"data":[null]}`,
		"an entry that is a text":      `{"data":["soon"]}`,
		"an entry that says nothing":   `{"data":[{}]}`,
		"errors that are a text":       `{"data":[{"errors":"denied"}]}`,
		"an empty list of errors":      `{"data":[{"errors":[]}]}`,
		"an error code that is a text": `{"data":[{"errors":[{"code":"2002"}]}]}`,
		"media that is null":           `{"data":[{"media":null}]}`,
		"media that is a text":         `{"data":[{"media":"soon"}]}`,
		"media without sources":        `{"data":[{"media":[{}]}]}`,
		"an empty list of sources":     `{"data":[{"media":[{"sources":[]}]}]}`,
		"a source without a link":      `{"data":[{"media":[{"sources":[{}]}]}]}`,
		"a source with an empty link":  `{"data":[{"media":[{"sources":[{"url":""}]}]}]}`,
		"a link that is a number":      `{"data":[{"media":[{"sources":[{"url":7}]}]}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			link, err := askMediaService(t, http.StatusOK, body)

			require.ErrorIs(t, err, request.ErrBadAnswer)
			require.Empty(t, link)
		})
	}
}

func TestAMediaAnswerIsReadAsBefore(t *testing.T) {
	t.Run("a link", func(t *testing.T) {
		link, err := askMediaService(t, http.StatusOK, `{"data":[{"media":[{"sources":[{"url":"https://audio.invalid/a"},{"url":"https://audio.invalid/b"}]}]}]}`)

		require.NoError(t, err)
		require.Equal(t, "https://audio.invalid/a", link)
	})

	for name, body := range map[string]string{
		"an empty list of media": `{"data":[{"media":[]}]}`,
		"no entry for the track": `{"data":[]}`,
	} {
		t.Run("no file in this format: "+name, func(t *testing.T) {
			_, err := askMediaService(t, http.StatusOK, body)

			var missing *FormatUnavailable
			require.ErrorAs(t, err, &missing)
			require.Equal(t, "FLAC", missing.Format)
		})
	}

	t.Run("not in this country", func(t *testing.T) {
		_, err := askMediaService(t, http.StatusOK, `{"data":[{"errors":[{"code":2002,"message":"Track token has no sufficient rights on requested media"}]}]}`)

		var blocked *GeoBlocked
		require.ErrorAs(t, err, &blocked)
		require.Equal(t, "CA", blocked.Country)
	})

	t.Run("refused for another reason", func(t *testing.T) {
		_, err := askMediaService(t, http.StatusOK, `{"data":[{"errors":[{"code":2003,"message":"License token has no sufficient rights"}],"media":[]}]}`)

		require.ErrorContains(t, err, "2003")
		require.ErrorContains(t, err, "License token has no sufficient rights")
		var blocked *GeoBlocked
		require.NotErrorAs(t, err, &blocked)
		var missing *FormatUnavailable
		require.NotErrorAs(t, err, &missing, "a refusal is not a missing format: no lower quality is tried")
		require.NotErrorIs(t, err, request.ErrBadAnswer)
	})
}
