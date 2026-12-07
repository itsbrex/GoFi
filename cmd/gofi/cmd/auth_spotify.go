// cmd/gofi/cmd/auth_spotify.go
package cmd

import (
	"errors"
	"fmt"
	"os"

	"github.com/d-fi/GoFi/internal/failure"
	"github.com/d-fi/GoFi/internal/services/spotify"
	"github.com/d-fi/GoFi/internal/ui"
	"github.com/spf13/cobra"
)

var (
	spotifyAuthCheck bool
	spotifyAuthForce bool
)

func validateSpotifyAuthFlags(check, force bool) error {
	if check && force {
		return fmt.Errorf("--check and --force cannot be used together")
	}
	return nil
}

var spotifyAuthCmd = &cobra.Command{
	Use:   "spotify",
	Short: "Authenticate GoFi with your Spotify account",
	Long: `Starts the OAuth2 flow to authorize GoFi to access your Spotify account.
You will be prompted to open a URL in your browser to grant permission.
Requires SPOTIFY_CLIENT_ID and SPOTIFY_CLIENT_SECRET in the environment or repository .env file.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := validateSpotifyAuthFlags(spotifyAuthCheck, spotifyAuthForce); err != nil {
			return err
		}

		dm := ui.NewDisplayManager()
		dm.PrintHeader("Spotify Authentication")

		clientID := os.Getenv("SPOTIFY_CLIENT_ID")
		clientSecret := os.Getenv("SPOTIFY_CLIENT_SECRET")

		if clientID == "" || clientSecret == "" {
			dm.PrintError("SPOTIFY_CLIENT_ID and SPOTIFY_CLIENT_SECRET environment variables must be set.")
			fmt.Println()
			dm.PrintInfo("To get these credentials:")
			dm.PrintInfo("1. Visit https://developer.spotify.com/dashboard")
			dm.PrintInfo("2. Create a new app or use an existing one")
			dm.PrintInfo("3. Copy the Client ID and Client Secret")
			dm.PrintInfo("4. Set them as environment variables:")
			dm.PrintInfo("   export SPOTIFY_CLIENT_ID='your-client-id'")
			dm.PrintInfo("   export SPOTIFY_CLIENT_SECRET='your-client-secret'")
			return &failure.Error{Class: failure.Configuration, Provider: "spotify",
				Err: errors.New("missing SPOTIFY_CLIENT_ID or SPOTIFY_CLIENT_SECRET")}
		}

		cfg := spotify.Config{
			ClientID:     clientID,
			ClientSecret: clientSecret,
		}

		authService, err := spotify.NewAuthService(cfg)
		if err != nil {
			dm.PrintError("Error creating Spotify auth service: %v", err)
			return fmt.Errorf("create Spotify auth service: %w", err)
		}

		if spotifyAuthCheck {
			client, err := authService.GetClient(cmd.Context())
			if err != nil {
				return spotifyCheckError(err)
			}
			user, err := client.CurrentUser(cmd.Context())
			if err != nil {
				return spotifyCheckError(err)
			}
			dm.PrintSuccess("Spotify authentication is valid for %s (%s).", user.DisplayName, user.ID)
			return nil
		}

		dm.PrintInfo("Starting Spotify authentication process...")
		if spotifyAuthForce {
			dm.PrintInfo("Forced reauthentication enabled; stored authentication will not be reused.")
		} else {
			dm.PrintInfo("Browser opens only when stored authentication cannot be reused.")
		}
		fmt.Println()

		startAuthentication := authService.StartAuthentication
		if spotifyAuthForce {
			startAuthentication = authService.ForceAuthentication
		}
		client, err := startAuthentication(cmd.Context())
		if err != nil {
			dm.PrintError("Spotify authentication failed: %v", err)
			return fmt.Errorf("spotify authentication failed: %w", err)
		}

		if client == nil {
			return fmt.Errorf("spotify authentication completed without a client")
		}

		user, err := client.CurrentUser(cmd.Context())
		if err != nil {
			return fmt.Errorf("verify Spotify authentication: %w", err)
		}
		fmt.Println()
		dm.PrintSuccess("Successfully authenticated with Spotify!")
		dm.PrintInfo("Logged in as: %s (%s)", user.DisplayName, user.ID)
		dm.PrintSuccess("Authentication token saved to private GoFi configuration.")
		return nil
	},
}

// spotifyCheckError words a failed --check by its cause. Only a missing or
// rejected sign-in is answered with "sign in again"; a timeout is not.
func spotifyCheckError(err error) error {
	if failure.Classify(err) == failure.AuthRequired {
		return fmt.Errorf("spotify authentication check failed; run 'gofi auth spotify': %w", err)
	}
	return fmt.Errorf("spotify authentication check could not be completed; the stored sign-in was not changed: %w", err)
}

func init() {
	spotifyAuthCmd.Flags().BoolVar(&spotifyAuthCheck, "check", false, "Validate stored Spotify authentication without opening a browser")
	spotifyAuthCmd.Flags().BoolVar(&spotifyAuthForce, "force", false, "Ignore stored authentication and start a fresh Spotify OAuth flow")
}
