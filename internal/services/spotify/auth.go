package spotify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"time" // Added for shutdown timeout

	"github.com/google/uuid"
	"github.com/zmb3/spotify/v2"
	spotifyauth "github.com/zmb3/spotify/v2/auth"
	"golang.org/x/oauth2"
)

const (
	// redirectURI is the endpoint Spotify will redirect to after authorization.
	// Needs to match the one registered in the Spotify Developer Dashboard.
	redirectURI  = "http://127.0.0.1:8888/callback"
	callbackAddr = "127.0.0.1:8888"
	// tokenFileName is the name of the file to store OAuth tokens.
	tokenFileName = "spotify_token.json"
)

var (
	// scopes define the permissions the application requests from the user.
	// Adjust these based on the specific Spotify data you need to access.
	scopes = []string{
		spotifyauth.ScopeUserReadPrivate, // Read user's private information
		// Add other scopes as needed, e.g.:
		// spotifyauth.ScopePlaylistReadPrivate,   // Read user's private playlists
		// spotifyauth.ScopePlaylistReadCollaborative, // Read user's collaborative playlists
		// spotifyauth.ScopeUserLibraryRead,       // Read user's saved tracks/albums
		// spotifyauth.ScopeUserReadEmail,         // Read user's email address
	}
	// state is a random string to protect against CSRF attacks.
	state = uuid.NewString()
)

// ErrNoToken means no Spotify sign-in is stored yet.
var ErrNoToken = errors.New("spotify token not found, authentication required")

// defaultRequestTimeout bounds one request to Spotify: a token refresh or an
// API call. A silent provider is a network problem, not a reason to wait forever.
const defaultRequestTimeout = 30 * time.Second

// AuthService handles Spotify OAuth2 authentication.
type AuthService struct {
	authenticator *spotifyauth.Authenticator
	oauthConfig   *oauth2.Config
	ch            chan *spotify.Client // Channel to receive the authenticated client
	server        *http.Server
	configDir     string
	tokenPath     string
	// requestTimeout overrides defaultRequestTimeout when it is not zero.
	requestTimeout time.Duration
}

type persistingTokenSource struct {
	mu      sync.Mutex
	source  oauth2.TokenSource
	current *oauth2.Token
	save    func(*oauth2.Token) error
}

func (s *persistingTokenSource) Token() (*oauth2.Token, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	token, err := s.source.Token()
	if err != nil {
		return nil, err
	}
	if sameOAuthToken(s.current, token) {
		return token, nil
	}
	if err := s.save(token); err != nil {
		return nil, fmt.Errorf("persist refreshed spotify token: %w", err)
	}
	s.current = token
	return token, nil
}

func sameOAuthToken(left, right *oauth2.Token) bool {
	if left == nil || right == nil {
		return left == right
	}
	return left.AccessToken == right.AccessToken &&
		left.RefreshToken == right.RefreshToken &&
		left.TokenType == right.TokenType &&
		left.Expiry.Equal(right.Expiry)
}

// Config holds Spotify API credentials.
// 🔄 TODO: Load these securely, e.g., from environment variables or a config file.
type Config struct {
	ClientID     string
	ClientSecret string
}

// OAuthConfig returns the OAuth2 config for Spotify authentication.
func (c *Config) OAuthConfig() *oauth2.Config {
	return &oauth2.Config{
		ClientID:     c.ClientID,
		ClientSecret: c.ClientSecret,
		Endpoint: oauth2.Endpoint{
			AuthURL:  spotifyauth.AuthURL,
			TokenURL: spotifyauth.TokenURL,
		},
		RedirectURL: redirectURI,
		Scopes:      scopes,
	}
}

// NewAuthService creates a new Spotify authentication service.
func NewAuthService(cfg Config) (*AuthService, error) {
	configDir, err := getConfigDir()
	if err != nil {
		return nil, fmt.Errorf("failed to get config directory: %w", err)
	}
	tokenPath := filepath.Join(configDir, tokenFileName)

	auth := spotifyauth.New(
		spotifyauth.WithRedirectURL(redirectURI),
		spotifyauth.WithScopes(scopes...),
		spotifyauth.WithClientID(cfg.ClientID),
		spotifyauth.WithClientSecret(cfg.ClientSecret),
	)
	oauthConfig := cfg.OAuthConfig()

	return &AuthService{
		authenticator: auth,
		oauthConfig:   oauthConfig,
		ch:            make(chan *spotify.Client),
		configDir:     configDir,
		tokenPath:     tokenPath,
	}, nil
}

func (s *AuthService) clientFromToken(ctx context.Context, token *oauth2.Token) (*spotify.Client, error) {
	if s.oauthConfig == nil {
		return nil, fmt.Errorf("spotify OAuth configuration is missing")
	}

	// Every request to Spotify gets a time limit. The limit travels with the
	// HTTP client, so it also covers refreshes made long after this call.
	timeout := s.requestTimeout
	if timeout == 0 {
		timeout = defaultRequestTimeout
	}
	ctx = context.WithValue(ctx, oauth2.HTTPClient, &http.Client{Timeout: timeout})

	source := &persistingTokenSource{
		source:  s.oauthConfig.TokenSource(ctx, token),
		current: token,
		save:    s.saveToken,
	}
	refreshed, err := source.Token()
	if err != nil {
		// The caller decides what to advise: only a rejected grant needs a new
		// sign-in. A timeout or a server error does not.
		return nil, fmt.Errorf("spotify token refresh failed: %w", err)
	}

	httpClient := oauth2.NewClient(ctx, oauth2.ReuseTokenSource(refreshed, source))
	return spotify.New(httpClient), nil
}

// GetAuthURL generates the Spotify authorization URL for the user to visit.
func (s *AuthService) GetAuthURL() string {
	return s.authenticator.AuthURL(state)
}

// getConfigDir finds or creates the application's configuration directory.
func getConfigDir() (string, error) {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("failed to get user home directory: %w", err)
	}
	configDir := filepath.Join(homeDir, ".config", "gofi")
	if err := os.MkdirAll(configDir, 0700); err != nil {
		return "", fmt.Errorf("failed to create config directory '%s': %w", configDir, err)
	}
	return configDir, nil
}

// saveToken saves the OAuth2 token to the configuration file.
func (s *AuthService) saveToken(token *oauth2.Token) error {
	data, err := json.MarshalIndent(token, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal token: %w", err)
	}

	tokenDir := filepath.Dir(s.tokenPath)
	if err := os.MkdirAll(tokenDir, 0700); err != nil {
		return fmt.Errorf("failed to create token directory '%s': %w", tokenDir, err)
	}
	tempFile, err := os.CreateTemp(tokenDir, ".spotify-token-*")
	if err != nil {
		return fmt.Errorf("failed to create temporary token file: %w", err)
	}
	tempPath := tempFile.Name()
	defer func() { _ = os.Remove(tempPath) }()

	if err := tempFile.Chmod(0600); err != nil {
		_ = tempFile.Close()
		return fmt.Errorf("failed to secure temporary token file: %w", err)
	}
	if _, err := tempFile.Write(data); err != nil {
		_ = tempFile.Close()
		return fmt.Errorf("failed to write temporary token file: %w", err)
	}
	if err := tempFile.Sync(); err != nil {
		_ = tempFile.Close()
		return fmt.Errorf("failed to sync temporary token file: %w", err)
	}
	if err := tempFile.Close(); err != nil {
		return fmt.Errorf("failed to close temporary token file: %w", err)
	}
	if err := os.Rename(tempPath, s.tokenPath); err != nil {
		return fmt.Errorf("failed to replace token file '%s': %w", s.tokenPath, err)
	}
	log.Printf("Token saved to %s\n", s.tokenPath)
	return nil
}

// loadToken loads the OAuth2 token from the configuration file.
func (s *AuthService) loadToken() (*oauth2.Token, error) {
	data, err := os.ReadFile(s.tokenPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil // No token file exists yet
		}
		return nil, fmt.Errorf("failed to read token file '%s': %w", s.tokenPath, err)
	}

	var token oauth2.Token
	if err := json.Unmarshal(data, &token); err != nil {
		return nil, fmt.Errorf("failed to unmarshal token from '%s': %w", s.tokenPath, err)
	}
	return &token, nil
}

// StartAuthentication reuses valid stored authentication before starting OAuth.
func (s *AuthService) StartAuthentication(ctx context.Context) (*spotify.Client, error) {
	return s.startAuthentication(ctx, false)
}

// ForceAuthentication starts OAuth without attempting to reuse stored authentication.
// Existing token data remains available unless a successful callback replaces it.
func (s *AuthService) ForceAuthentication(ctx context.Context) (*spotify.Client, error) {
	return s.startAuthentication(ctx, true)
}

func (s *AuthService) startAuthentication(ctx context.Context, force bool) (*spotify.Client, error) {
	if force {
		log.Println("Forced Spotify authentication requested. Ignoring stored token.")
	} else {
		token, err := s.loadToken()
		if err != nil {
			log.Printf("Warning: could not load existing token: %v", err)
		}

		if token != nil {
			client, refreshErr := s.clientFromToken(ctx, token)
			if refreshErr == nil {
				if _, validationErr := client.CurrentUser(ctx); validationErr == nil {
					log.Println("Using validated Spotify token.")
					return client, nil
				} else {
					refreshErr = fmt.Errorf("spotify token validation failed: %w", validationErr)
				}
			}
			log.Printf("Existing Spotify token is unusable: %v. Starting authentication flow.", refreshErr)
		}
	}

	log.Println("No valid Spotify token found. Starting authentication flow...")
	if err := s.startCallbackServer(); err != nil {
		return nil, err
	}
	defer s.stopCallbackServer(ctx)

	authURL := s.GetAuthURL()

	fmt.Printf(`GoFi needs permission to access your Spotify account.
`)

	// Try to open the browser automatically
	if err := openBrowser(authURL); err != nil {
		// If automatic opening fails, show the URL for manual copying
		fmt.Printf(`Please open the following URL in your browser:

%s

`, authURL)
	} else {
		fmt.Println("Opening browser for authentication...")
		fmt.Printf(`If your browser doesn't open automatically, please visit:
%s

`, authURL)
	}

	fmt.Println("Waiting for authorization...")

	// Wait for the callback handler to send the authenticated client
	select {
	case client := <-s.ch:
		if client == nil {
			return nil, fmt.Errorf("authentication failed during callback")
		}
		log.Println("Spotify authentication successful.")
		return client, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("authentication timed out or was cancelled: %w", ctx.Err())
	}
}

// startCallbackServer starts the local HTTP server to listen for the Spotify callback.
func (s *AuthService) startCallbackServer() error {
	mux := http.NewServeMux()
	mux.HandleFunc("/callback", s.handleCallback)
	s.server = &http.Server{
		Addr:              callbackAddr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	listener, err := net.Listen("tcp", callbackAddr)
	if err != nil {
		return fmt.Errorf("start Spotify callback listener on %s: %w", callbackAddr, err)
	}

	go func() {
		if serveErr := s.server.Serve(listener); serveErr != nil && serveErr != http.ErrServerClosed {
			log.Printf("Spotify callback server error: %v", serveErr)
			select {
			case s.ch <- nil:
			default:
			}
		}
	}()

	log.Printf("Spotify callback server listening on %s", redirectURI)
	return nil
}

// stopCallbackServer gracefully shuts down the callback server.
func (s *AuthService) stopCallbackServer(ctx context.Context) {
	if s.server != nil {
		log.Println("Shutting down callback server...")
		// Shut down under the caller's context while it is alive. If it is
		// already done, use a fresh one so shutdown still gets its five seconds.
		parent := ctx
		if ctx.Err() != nil {
			parent = context.Background()
		}
		shutdownCtx, cancel := context.WithTimeout(parent, 5*time.Second)
		defer cancel()

		if err := s.server.Shutdown(shutdownCtx); err != nil {
			log.Printf("Callback server shutdown error: %v", err)
		} else {
			log.Println("Callback server stopped.")
		}
		s.server = nil
		close(s.ch) // Close channel after server stops
	}
}

// handleCallback is the HTTP handler for the Spotify redirect URI.
func (s *AuthService) handleCallback(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context() // Use request context

	// Verify the state matches to prevent CSRF
	receivedState := r.FormValue("state")
	if receivedState != state {
		http.Error(w, "State mismatch", http.StatusBadRequest)
		log.Print("Spotify callback rejected: state mismatch")
		// Don't send nil to channel here, let the main flow time out or handle missing client
		return
	}

	// Exchange the authorization code for a token
	token, err := s.authenticator.Token(ctx, state, r) // Pass received state back for validation by library? check docs
	if err != nil {
		http.Error(w, "Couldn't get token: "+err.Error(), http.StatusForbidden)
		log.Printf("Error getting token: %v", err)
		// Don't send nil to channel here
		return
	}

	// Save the token
	if err := s.saveToken(token); err != nil {
		log.Printf("Critical Error: Failed to save token: %v", err)
		// This is more critical, maybe return error to user?
		http.Error(w, "Failed to save token", http.StatusInternalServerError)
		// Don't send nil to channel here
		return
	}

	// Create a client using the new token
	client := spotify.New(s.authenticator.Client(ctx, token))

	// Send success message to browser
	w.Header().Set("Content-Type", "text/html")
	fmt.Fprintf(w, `<html><body><h1>Authentication successful!</h1><p>You can close this window now.</p></body></html>`)
	log.Println("Callback handled successfully.")

	// Send the authenticated client back to the main flow
	// Use non-blocking send in case receiver is gone (e.g., timeout)
	select {
	case s.ch <- client:
		log.Println("Authenticated client sent to channel.")
	default:
		log.Println("Warning: Failed to send authenticated client to channel (receiver not ready or channel closed).")
	}
}

// GetClient provides an authenticated Spotify client.
// It attempts to load a token, refresh it if necessary.
// It does NOT initiate the full authentication flow here; that's handled by StartAuthentication.
func (s *AuthService) GetClient(ctx context.Context) (*spotify.Client, error) {
	token, err := s.loadToken()
	if err != nil {
		// Don't wrap os.IsNotExist, let caller handle that if needed
		return nil, err
	}

	if token == nil {
		// No token exists, authentication is required.
		return nil, fmt.Errorf("%w (run 'gofi auth spotify')", ErrNoToken)
	}

	client, err := s.clientFromToken(ctx, token)
	if err != nil {
		return nil, err
	}

	// 🚀 TODO (OPTIMIZATION): Optional: Verify token validity with a lightweight API call.
	// _, err = client.CurrentUser(ctx)
	// if err != nil {
	//     log.Printf("Warning: Spotify token validation check failed: %v. Token might be expired or invalid.", err)
	//     // Depending on the error, could indicate need for re-auth
	//     return nil, fmt.Errorf("spotify token may be invalid, re-run 'gofi auth spotify': %w", err)
	// }

	log.Println("Using authenticated Spotify client from validated token.")
	return client, nil
}

// openBrowser tries to open the URL in the default browser
func openBrowser(url string) error {
	var cmd string
	var args []string

	switch runtime.GOOS {
	case "darwin":
		cmd = "open"
		args = []string{url}
	case "windows":
		cmd = "cmd"
		args = []string{"/c", "start", url}
	case "linux":
		// Try xdg-open first, then fallback to other options
		cmd = "xdg-open"
		args = []string{url}
	default:
		return fmt.Errorf("unsupported platform")
	}

	return exec.Command(cmd, args...).Start()
}
