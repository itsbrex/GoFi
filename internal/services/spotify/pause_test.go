package spotify

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/d-fi/GoFi/request"
	"github.com/stretchr/testify/require"
	spotifyapi "github.com/zmb3/spotify/v2"
	spotifyauth "github.com/zmb3/spotify/v2/auth"
	"golang.org/x/oauth2"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// spotifyAsksForAPause stands in for the network: the sign-in host hands out a
// token, and the API answers every call with "too many requests" and a
// deadline two minutes away.
func spotifyAsksForAPause(t *testing.T) {
	t.Helper()
	previous := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = previous })
	http.DefaultTransport = roundTrip(func(r *http.Request) (*http.Response, error) {
		reply := func(status int, body string, header http.Header) (*http.Response, error) {
			if header == nil {
				header = http.Header{}
			}
			header.Set("Content-Type", "application/json")
			return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
		}
		if r.URL.Host != "api.spotify.com" {
			return reply(http.StatusOK, `{"access_token":"fresh","token_type":"Bearer","refresh_token":"again","expires_in":3600}`, nil)
		}
		return reply(http.StatusTooManyRequests, `{"error":{"status":429,"message":"API rate limit exceeded"}}`, http.Header{"Retry-After": {"120"}})
	})
}

func requireAPauseWithItsDeadline(t *testing.T, client *spotifyapi.Client) {
	t.Helper()
	_, err := client.GetTrack(context.Background(), "4uLU6hMCjMI75M1A2tKUQC")

	var limited *request.RateLimitError
	require.ErrorAs(t, err, &limited, "the deadline Spotify named must reach the caller: %v", err)
	require.WithinDuration(t, time.Now().Add(2*time.Minute), limited.RetryAfter, 10*time.Second)
	var api spotifyapi.Error
	require.ErrorAs(t, err, &api, "the error must still be one of Spotify")
	require.Equal(t, http.StatusTooManyRequests, api.Status)
}

func validToken() *oauth2.Token {
	return &oauth2.Token{AccessToken: "valid", RefreshToken: "refresh", TokenType: "Bearer", Expiry: time.Now().Add(time.Hour)}
}

func TestASpotifyPauseCarriesItsDeadline(t *testing.T) {
	t.Run("with the stored sign-in", func(t *testing.T) {
		spotifyAsksForAPause(t)
		config := Config{ClientID: "client-id", ClientSecret: "client-secret"}
		service := &AuthService{oauthConfig: config.OAuthConfig(), tokenPath: filepath.Join(t.TempDir(), "spotify_token.json")}

		client, err := service.clientFromToken(context.Background(), validToken())

		require.NoError(t, err)
		requireAPauseWithItsDeadline(t, client)
	})

	t.Run("right after a new sign-in", func(t *testing.T) {
		spotifyAsksForAPause(t)
		service := &AuthService{
			authenticator: spotifyauth.New(spotifyauth.WithRedirectURL(redirectURI), spotifyauth.WithClientID("client-id"), spotifyauth.WithClientSecret("client-secret")),
			ch:            make(chan *spotifyapi.Client, 1),
			tokenPath:     filepath.Join(t.TempDir(), "spotify_token.json"),
		}

		service.handleCallback(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/callback?code=abc&state="+state, nil))

		select {
		case client := <-service.ch:
			requireAPauseWithItsDeadline(t, client)
		default:
			t.Fatal("the sign-in gave no client")
		}
	})

	t.Run("with a token the caller holds", func(t *testing.T) {
		spotifyAsksForAPause(t)

		client, err := GetClientFromToken(context.Background(), validToken(), &Config{ClientID: "client-id", ClientSecret: "client-secret"})

		require.NoError(t, err)
		requireAPauseWithItsDeadline(t, client)
	})
}

func TestOtherSpotifyAnswersPassUnchanged(t *testing.T) {
	previous := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = previous })
	http.DefaultTransport = roundTrip(func(r *http.Request) (*http.Response, error) {
		status, body := http.StatusOK, `{"id":"4uLU6hMCjMI75M1A2tKUQC","name":"Fixture"}`
		if strings.HasSuffix(r.URL.Path, "/missing") {
			status, body = http.StatusNotFound, `{"error":{"status":404,"message":"Non existing id"}}`
		}
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})
	client, err := GetClientFromToken(context.Background(), validToken(), &Config{ClientID: "client-id", ClientSecret: "client-secret"})
	require.NoError(t, err)

	track, err := client.GetTrack(context.Background(), "4uLU6hMCjMI75M1A2tKUQC")
	require.NoError(t, err)
	require.Equal(t, "Fixture", track.Name)

	_, err = client.GetTrack(context.Background(), "missing")
	var api spotifyapi.Error
	require.ErrorAs(t, err, &api)
	require.Equal(t, http.StatusNotFound, api.Status)
	require.Equal(t, "Non existing id", api.Message, "what Spotify said must reach the caller in its own words")
	var limited *request.RateLimitError
	require.NotErrorAs(t, err, &limited)
}

// A plain HTTP client has no transport of its own: it means the default one.
func TestAClientWithoutATransportOfItsOwnUsesTheDefaultOne(t *testing.T) {
	previous := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = previous })
	http.DefaultTransport = roundTrip(func(r *http.Request) (*http.Response, error) {
		body := `{"id":"4uLU6hMCjMI75M1A2tKUQC","name":"Fixture"}`
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})

	track, err := apiClient(&http.Client{}).GetTrack(context.Background(), "4uLU6hMCjMI75M1A2tKUQC")

	require.NoError(t, err)
	require.Equal(t, "Fixture", track.Name)
}
