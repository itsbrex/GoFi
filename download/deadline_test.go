package download

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"sync"
	"testing"

	"github.com/d-fi/GoFi/request"
	"github.com/go-resty/resty/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A caller may pass a context that never ends. Calls to the provider must
// still carry their own time limit, so that a silent provider cannot hang a run.
func TestProviderCallsCarryATimeLimit(t *testing.T) {
	t.Setenv("DEEZER_ARL", "")
	previousClient := request.Client
	userDataMu.Lock()
	previousUser := userData
	userData = nil
	userDataMu.Unlock()
	t.Cleanup(func() {
		request.Client = previousClient
		userDataMu.Lock()
		userData = previousUser
		userDataMu.Unlock()
	})

	var mu sync.Mutex
	limited := map[string]bool{}
	request.Client = resty.New().SetTransport(downloadRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		_, hasDeadline := r.Context().Deadline()
		mu.Lock()
		limited[r.URL.Host+r.URL.Path] = hasDeadline
		mu.Unlock()
		body := `{"data":[{"media":[{"sources":[{"url":"https://cdn.fixture.invalid/audio"}]}]}]}`
		if r.URL.Query().Get("method") == "deezer.getUserData" {
			body = `{"results":{"COUNTRY":"US","USER":{"USER_ID":7,"OPTIONS":{"license_token":"fixture","web_lossless":true}}}}`
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader([]byte(body))), Request: r}, nil
	}))

	url, err := GetTrackUrlFromServer(context.Background(), "track-token", "FLAC")
	require.NoError(t, err)
	require.Equal(t, "https://cdn.fixture.invalid/audio", url)

	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, map[string]bool{
		"www.deezer.com/ajax/gw-light.php": true,
		"media.deezer.com/v1/get_url":      true,
	}, limited)
}
