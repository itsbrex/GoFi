package spotify

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"
)

func expiredTokenService(t *testing.T, tokenURL string) (*AuthService, string, []byte) {
	t.Helper()
	tokenPath := filepath.Join(t.TempDir(), "spotify_token.json")
	writeTestToken(t, tokenPath, &oauth2.Token{
		AccessToken:  "old-access",
		RefreshToken: "old-refresh",
		TokenType:    "Bearer",
		Expiry:       time.Now().Add(-time.Hour),
	})
	before, err := os.ReadFile(tokenPath)
	if err != nil {
		t.Fatalf("read token: %v", err)
	}
	service := &AuthService{
		oauthConfig: &oauth2.Config{ClientID: "client-id", ClientSecret: "client-secret", Endpoint: oauth2.Endpoint{TokenURL: tokenURL}},
		tokenPath:   tokenPath,
	}
	return service, tokenPath, before
}

func assertTokenFileUnchanged(t *testing.T, tokenPath string, before []byte) {
	t.Helper()
	after, err := os.ReadFile(tokenPath)
	if err != nil {
		t.Fatalf("read token: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("the stored token changed although no new token was obtained")
	}
}

// A token endpoint that never answers is a network problem. The refresh must
// give up on its own, leave the stored token alone, and not send the person to
// sign in again.
func TestGetClientGivesUpOnASilentTokenEndpoint(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) })
	service, tokenPath, before := expiredTokenService(t, server.URL)
	service.requestTimeout = 100 * time.Millisecond

	done := make(chan error, 1)
	go func() {
		_, err := service.GetClient(context.Background())
		done <- err
	}()

	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("GetClient() error = %v, want a timeout", err)
		}
		if strings.Contains(err.Error(), "gofi auth spotify") {
			t.Fatalf("GetClient() error = %q; a timeout must not tell the person to sign in again", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("GetClient() did not give up on a silent token endpoint")
	}
	assertTokenFileUnchanged(t, tokenPath, before)
}

func TestGetClientRevokedGrantIsRecognisableAndKeepsTheFile(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"refresh token revoked"}`))
	}))
	t.Cleanup(server.Close)
	service, tokenPath, before := expiredTokenService(t, server.URL)

	_, err := service.GetClient(context.Background())

	var retrieve *oauth2.RetrieveError
	if !errors.As(err, &retrieve) || retrieve.ErrorCode != "invalid_grant" {
		t.Fatalf("GetClient() error = %v, want the provider's invalid_grant to stay readable", err)
	}
	assertTokenFileUnchanged(t, tokenPath, before)
}

func TestGetClientWithoutAStoredTokenIsErrNoToken(t *testing.T) {
	t.Parallel()
	service := &AuthService{
		oauthConfig: &oauth2.Config{ClientID: "client-id", ClientSecret: "client-secret"},
		tokenPath:   filepath.Join(t.TempDir(), "spotify_token.json"),
	}

	_, err := service.GetClient(context.Background())

	if !errors.Is(err, ErrNoToken) {
		t.Fatalf("GetClient() error = %v, want ErrNoToken", err)
	}
}
