package spotify

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"
)

func TestOAuthConfigUsesSpotifyLoopbackRedirect(t *testing.T) {
	config := (&Config{ClientID: "client", ClientSecret: "secret"}).OAuthConfig()

	if config.RedirectURL != "http://127.0.0.1:8888/callback" {
		t.Fatalf("RedirectURL = %q, want IPv4 loopback callback", config.RedirectURL)
	}
	if callbackAddr != "127.0.0.1:8888" {
		t.Fatalf("callbackAddr = %q, want loopback-only listener", callbackAddr)
	}
}

func TestSaveTokenWritesPrivateValidJSON(t *testing.T) {
	tokenPath := filepath.Join(t.TempDir(), "spotify_token.json")
	service := &AuthService{tokenPath: tokenPath}
	want := &oauth2.Token{
		AccessToken:  "access-token",
		RefreshToken: "refresh-token",
		TokenType:    "Bearer",
		Expiry:       time.Now().Add(time.Hour).Round(time.Second),
	}

	if err := service.saveToken(want); err != nil {
		t.Fatalf("saveToken() error = %v", err)
	}

	data, err := os.ReadFile(tokenPath)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	var got oauth2.Token
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("saved token is invalid JSON: %v", err)
	}
	if !sameOAuthToken(want, &got) {
		t.Fatalf("saved token = %#v, want %#v", got, *want)
	}

	if runtime.GOOS != "windows" {
		info, err := os.Stat(tokenPath)
		if err != nil {
			t.Fatalf("Stat() error = %v", err)
		}
		if gotMode := info.Mode().Perm(); gotMode != 0600 {
			t.Fatalf("token permissions = %o, want 600", gotMode)
		}
	}
}

func TestGetClientRefreshesAndPersistsExpiredToken(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Fatalf("parse token request: %v", err)
		}
		if got := r.Form.Get("grant_type"); got != "refresh_token" {
			t.Errorf("grant_type = %q, want refresh_token", got)
		}
		if got := r.Form.Get("refresh_token"); got != "old-refresh" {
			t.Errorf("refresh_token = %q, want old-refresh", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"new-access","token_type":"Bearer","expires_in":3600}`))
	}))
	defer server.Close()

	tokenPath := filepath.Join(t.TempDir(), "spotify_token.json")
	writeTestToken(t, tokenPath, &oauth2.Token{
		AccessToken:  "old-access",
		RefreshToken: "old-refresh",
		TokenType:    "Bearer",
		Expiry:       time.Now().Add(-time.Hour),
	})

	service := &AuthService{
		oauthConfig: &oauth2.Config{
			ClientID:     "client-id",
			ClientSecret: "client-secret",
			Endpoint: oauth2.Endpoint{
				TokenURL: server.URL,
			},
		},
		tokenPath: tokenPath,
	}

	client, err := service.GetClient(context.Background())
	if err != nil {
		t.Fatalf("GetClient() error = %v", err)
	}
	if client == nil {
		t.Fatal("GetClient() returned nil client")
	}

	data, err := os.ReadFile(tokenPath)
	if err != nil {
		t.Fatalf("read refreshed token: %v", err)
	}
	var saved oauth2.Token
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatalf("decode refreshed token: %v", err)
	}
	if saved.AccessToken != "new-access" {
		t.Errorf("saved access token = %q, want new-access", saved.AccessToken)
	}
	if saved.RefreshToken != "old-refresh" {
		t.Errorf("saved refresh token = %q, want old-refresh", saved.RefreshToken)
	}
}

func TestGetClientReportsRefreshFailure(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"refresh token revoked"}`))
	}))
	defer server.Close()

	tokenPath := filepath.Join(t.TempDir(), "spotify_token.json")
	writeTestToken(t, tokenPath, &oauth2.Token{
		AccessToken:  "old-access",
		RefreshToken: "old-refresh",
		TokenType:    "Bearer",
		Expiry:       time.Now().Add(-time.Hour),
	})

	service := &AuthService{
		oauthConfig: &oauth2.Config{
			ClientID:     "client-id",
			ClientSecret: "client-secret",
			Endpoint: oauth2.Endpoint{
				TokenURL: server.URL,
			},
		},
		tokenPath: tokenPath,
	}

	_, err := service.GetClient(context.Background())
	if err == nil {
		t.Fatal("GetClient() error = nil, want refresh failure")
	}
	if !strings.Contains(err.Error(), "spotify token refresh failed") {
		t.Fatalf("GetClient() error = %q, want actionable refresh failure", err)
	}
}

func writeTestToken(t *testing.T, path string, token *oauth2.Token) {
	t.Helper()
	data, err := json.Marshal(token)
	if err != nil {
		t.Fatalf("encode token: %v", err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatalf("write token: %v", err)
	}
}
