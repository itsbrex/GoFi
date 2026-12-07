package metadata

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/d-fi/GoFi/request"
	"github.com/go-resty/resty/v2"
	"github.com/hashicorp/golang-lru/v2/expirable"
	"github.com/stretchr/testify/require"
)

// coverServerAnswers puts one answer in place of the image host.
func coverServerAnswers(t *testing.T, status int, header http.Header) {
	t.Helper()
	previousClient, previousCache := request.Client, albumCoverCache
	t.Cleanup(func() { request.Client, albumCoverCache = previousClient, previousCache })
	albumCoverCache = expirable.NewLRU[string, []byte](cacheSize, nil, cacheTTL)
	request.Client = resty.New().SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if header == nil {
			header = http.Header{}
		}
		return &http.Response{StatusCode: status, Status: http.StatusText(status), Header: header, Body: io.NopCloser(strings.NewReader("refused")), Request: r}, nil
	}))
}

func TestACoverThatTheServerRefusesSaysWhy(t *testing.T) {
	t.Run("a broken server", func(t *testing.T) {
		coverServerAnswers(t, http.StatusServiceUnavailable, nil)

		_, err := DownloadAlbumCover(ALB_PICTURE, 500)

		var status *request.StatusError
		require.ErrorAs(t, err, &status)
		require.Equal(t, http.StatusServiceUnavailable, status.Status)
	})

	t.Run("a pause", func(t *testing.T) {
		coverServerAnswers(t, http.StatusTooManyRequests, http.Header{"Retry-After": {"600"}})

		_, err := DownloadAlbumCover(ALB_PICTURE, 500)

		var limited *request.RateLimitError
		require.ErrorAs(t, err, &limited)
		require.WithinDuration(t, time.Now().Add(10*time.Minute), limited.RetryAfter, 10*time.Second)
	})

	t.Run("an answer that is not a picture", func(t *testing.T) {
		coverServerAnswers(t, http.StatusNotModified, nil)

		_, err := DownloadAlbumCover(ALB_PICTURE, 500)

		var status *request.StatusError
		require.ErrorAs(t, err, &status)
		require.Equal(t, http.StatusNotModified, status.Status)
	})
}
