package spotify

import (
	"fmt"
	"net/http"

	"github.com/d-fi/GoFi/request"
	"github.com/zmb3/spotify/v2"
)

// apiClient makes the Spotify client for an HTTP client that signs its
// requests. Every client of this package is made here, so that each reports a
// pause in the same way.
func apiClient(signed *http.Client) *spotify.Client {
	signed.Transport = pauses{signed.Transport}
	return spotify.New(signed)
}

// pauses reports "too many requests" together with the deadline Spotify
// named. The Spotify library keeps the status and drops the deadline, and a
// caller that does not know the deadline asks again too early.
type pauses struct {
	next http.RoundTripper
}

func (p pauses) RoundTrip(r *http.Request) (*http.Response, error) {
	next := p.next
	if next == nil {
		next = http.DefaultTransport
	}
	resp, err := next.RoundTrip(r)
	if err != nil || resp.StatusCode != http.StatusTooManyRequests {
		return resp, err
	}
	_ = resp.Body.Close()
	// Both kinds stay in the error: Spotify's own, which names the provider,
	// and the pause with its deadline.
	return nil, fmt.Errorf("%w: %w", spotify.Error{Message: "Spotify", Status: resp.StatusCode}, request.Refused(resp.StatusCode, resp.Header))
}
