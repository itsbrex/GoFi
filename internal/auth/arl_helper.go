package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/d-fi/GoFi/internal/safefile"
)

const deezerUserDataURL = "https://www.deezer.com/ajax/gw-light.php"

// ErrSessionInvalid means Deezer answered and does not accept the session, or
// the token is malformed. Only this error justifies replacing a saved session.
// Any other failure of a check means "could not ask": the saved session may be
// fine and must be left unchanged.
var ErrSessionInvalid = errors.New("deezer session is not valid")

// CheckStatusError reports that the check got an HTTP error instead of an
// answer, for example a server error, a rate limit or a firewall page.
type CheckStatusError struct {
	Status int
	// RetryAfter is the raw Retry-After header, when the provider sent one.
	RetryAfter string
}

func (e *CheckStatusError) Error() string {
	return fmt.Sprintf("validate Deezer ARL: unexpected HTTP status %d %s", e.Status, http.StatusText(e.Status))
}

type deezerARLValidationResponse struct {
	Error   json.RawMessage `json:"error"`
	Results struct {
		User struct {
			UserID  json.RawMessage `json:"USER_ID"`
			Options struct {
				LicenseToken string `json:"license_token"`
			} `json:"OPTIONS"`
		} `json:"USER"`
	} `json:"results"`
}

// GetARLToken attempts to get the ARL token from various sources
// Priority: 1. Environment variable, 2. Browser cookies, 3. Config file
func GetARLToken() (string, error) {
	// First, check environment variable
	if arl := os.Getenv("DEEZER_ARL"); arl != "" {
		return cleanARLToken(arl), nil
	}

	// Try to get from browser cookies
	arl, err := GetARLFromAnyBrowser()
	if err == nil && arl != "" {
		return cleanARLToken(arl), nil
	}

	// Return error if no ARL found
	return "", fmt.Errorf("ARL token not found in environment or browser cookies: %w", err)
}

// cleanARLToken removes any control characters from the ARL token
func cleanARLToken(arl string) string {
	// Clean the ARL token - remove any control characters
	var cleanARL strings.Builder
	for _, r := range arl {
		if r >= 32 && r <= 126 {
			cleanARL.WriteRune(r)
		}
	}
	return strings.TrimSpace(cleanARL.String())
}

// ValidateARLToken performs basic validation on an ARL token
func ValidateARLToken(arl string) error {
	// Remove any whitespace
	arl = strings.TrimSpace(arl)

	// Basic validation: ARL tokens are typically long strings
	if len(arl) < 100 {
		return fmt.Errorf("ARL token appears to be invalid (too short)")
	}

	// More lenient validation - just check if it has mostly valid characters
	validChars := 0
	for _, char := range arl {
		if isValidARLChar(char) {
			validChars++
		}
	}

	// If at least 90% of characters are valid, accept it
	if float64(validChars)/float64(len(arl)) < 0.9 {
		return fmt.Errorf("ARL token contains too many invalid characters")
	}

	return nil
}

// ValidateARLSession confirms that Deezer recognizes the ARL as an authenticated user.
func ValidateARLSession(ctx context.Context, arl string) error {
	validationCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	return validateDeezerARLWithClient(validationCtx, http.DefaultClient, deezerUserDataURL, arl)
}

func validateDeezerARLWithClient(ctx context.Context, client *http.Client, endpoint, arl string) error {
	arl = cleanARLToken(arl)
	if err := ValidateARLToken(arl); err != nil {
		return fmt.Errorf("%w: %v", ErrSessionInvalid, err)
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return fmt.Errorf("create Deezer ARL validation request: %w", err)
	}
	query := request.URL.Query()
	query.Set("method", "deezer.getUserData")
	query.Set("api_version", "1.0")
	query.Set("api_token", "null")
	request.URL.RawQuery = query.Encode()
	request.AddCookie(&http.Cookie{Name: "arl", Value: arl})
	request.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X) GoFi/DeezerAuth")

	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("validate Deezer ARL: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return &CheckStatusError{Status: response.StatusCode, RetryAfter: response.Header.Get("Retry-After")}
	}

	body, err := io.ReadAll(io.LimitReader(response.Body, 2<<20))
	if err != nil {
		return fmt.Errorf("read Deezer ARL validation response: %w", err)
	}
	return validateDeezerARLResponse(body)
}

func validateDeezerARLResponse(body []byte) error {
	var response deezerARLValidationResponse
	if err := json.Unmarshal(body, &response); err != nil {
		return fmt.Errorf("decode Deezer ARL validation response: %w", err)
	}

	providerError := strings.TrimSpace(string(response.Error))
	if providerError != "" && providerError != "null" && providerError != "[]" && providerError != "{}" {
		return fmt.Errorf("%w: deezer rejected ARL: %s", ErrSessionInvalid, providerError)
	}

	userID := strings.Trim(strings.TrimSpace(string(response.Results.User.UserID)), `"`)
	if userID == "" || userID == "0" || userID == "null" {
		return fmt.Errorf("%w: deezer ARL resolved to an anonymous session", ErrSessionInvalid)
	}
	if strings.TrimSpace(response.Results.User.Options.LicenseToken) == "" {
		return fmt.Errorf("%w: deezer authenticated session is missing a license token", ErrSessionInvalid)
	}
	return nil
}

func isValidARLChar(r rune) bool {
	// ARL tokens are base64-like strings that can contain:
	// - Letters (a-z, A-Z)
	// - Numbers (0-9)
	// - Special characters used in base64 and URL encoding
	return (r >= 'a' && r <= 'z') ||
		(r >= 'A' && r <= 'Z') ||
		(r >= '0' && r <= '9') ||
		r == '_' || r == '-' || r == '.' || r == '~' ||
		r == '+' || r == '/' || r == '='
}

// sessionLine matches the line of an environment file that sets the session.
var sessionLine = regexp.MustCompile(`^\s*(?:export\s+)?DEEZER_ARL\s*=`)

// SaveARLToFile saves the session in the environment file at path. Only the
// DEEZER_ARL line changes. The file is replaced in one step and can be read by
// its owner only. A link is written through, so the link itself stays.
func SaveARLToFile(path, arl string) error {
	target := path
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		target = resolved
	}
	content, err := os.ReadFile(target)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("read environment file: %w", err)
	}

	line := "DEEZER_ARL=" + cleanARLToken(arl)
	var lines []string
	if trimmed := strings.TrimRight(string(content), "\n"); trimmed != "" {
		lines = strings.Split(trimmed, "\n")
	}
	replaced := false
	for i, existing := range lines {
		if sessionLine.MatchString(existing) {
			lines[i] = line
			replaced = true
			break
		}
	}
	if !replaced {
		lines = append(lines, line)
	}
	if err := safefile.WritePrivateFile(target, []byte(strings.Join(lines, "\n")+"\n")); err != nil {
		return fmt.Errorf("write environment file: %w", err)
	}
	return nil
}

// SaveARLToEnv saves the ARL token to the .env file in the current folder.
// Prefer SaveARLToFile with the file the session was loaded from.
func SaveARLToEnv(arl string) error {
	return SaveARLToFile(".env", arl)
}
