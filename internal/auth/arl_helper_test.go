package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestValidateDeezerARLResponse(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		wantErr string
	}{
		{
			name: "authenticated user",
			body: `{"error":[],"results":{"USER":{"USER_ID":123,"OPTIONS":{"license_token":"license"}}}}`,
		},
		{
			name:    "anonymous session",
			body:    `{"error":[],"results":{"USER":{"USER_ID":0,"OPTIONS":{}}}}`,
			wantErr: "anonymous",
		},
		{
			name:    "missing license token",
			body:    `{"error":[],"results":{"USER":{"USER_ID":"123","OPTIONS":{}}}}`,
			wantErr: "license token",
		},
		{
			name:    "provider error",
			body:    `{"error":{"VALID_TOKEN_REQUIRED":"Invalid token"},"results":{}}`,
			wantErr: "rejected",
		},
		{
			name:    "malformed response",
			body:    `{`,
			wantErr: "decode",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := validateDeezerARLResponse([]byte(test.body))
			if test.wantErr == "" {
				if err != nil {
					t.Fatalf("validateDeezerARLResponse() error = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("validateDeezerARLResponse() error = %v, want substring %q", err, test.wantErr)
			}
		})
	}
}

func TestValidateDeezerARLWithClientSendsCandidateCookie(t *testing.T) {
	arl := strings.Repeat("a", 192)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		cookie, err := request.Cookie("arl")
		if err != nil || cookie.Value != arl {
			t.Errorf("arl cookie = %v, %v", cookie, err)
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"error":[],"results":{"USER":{"USER_ID":"123","OPTIONS":{"license_token":"license"}}}}`))
	}))
	t.Cleanup(server.Close)

	err := validateDeezerARLWithClient(context.Background(), server.Client(), server.URL, arl)
	if err != nil {
		t.Fatalf("validateDeezerARLWithClient() error = %v", err)
	}
}

func TestFindValidBrowserARLSkipsRejectedCandidate(t *testing.T) {
	read := func(browser BrowserType) ([]string, error) {
		switch browser {
		case Chrome:
			return nil, errors.New("cookie unavailable")
		case Arc:
			return []string{"stale"}, nil
		case Comet:
			return []string{"valid"}, nil
		default:
			return nil, errors.New("cookie unavailable")
		}
	}
	validate := func(arl string) error {
		if arl == "valid" {
			return nil
		}
		return errors.New("anonymous session")
	}

	arl, browser, err := findValidBrowserARL([]BrowserType{Chrome, Arc, Comet}, read, validate)
	if err != nil {
		t.Fatalf("findValidBrowserARL() error = %v", err)
	}
	if arl != "valid" || browser != Comet {
		t.Fatalf("findValidBrowserARL() = (%q, %q), want valid Comet token", arl, browser)
	}
}

func TestFindValidBrowserARLSkipsStaleProfileInSameBrowser(t *testing.T) {
	read := func(browser BrowserType) ([]string, error) {
		return []string{"stale-profile", "valid-profile"}, nil
	}
	validate := func(arl string) error {
		if arl == "valid-profile" {
			return nil
		}
		return errors.New("anonymous session")
	}

	arl, browser, err := findValidBrowserARL([]BrowserType{Comet}, read, validate)
	if err != nil {
		t.Fatalf("findValidBrowserARL() error = %v", err)
	}
	if arl != "valid-profile" || browser != Comet {
		t.Fatalf("findValidBrowserARL() = (%q, %q), want later Comet profile", arl, browser)
	}
}
