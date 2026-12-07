package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/d-fi/GoFi/internal/failure"
	"github.com/d-fi/GoFi/internal/services/spotify"
	"github.com/d-fi/GoFi/logger"
	spotifyClient "github.com/zmb3/spotify/v2"
)

// authenticatedSpotifyClient returns a Spotify client for the stored sign-in.
// It never opens a browser. The error keeps its cause, so the caller can tell
// a missing or rejected sign-in from a provider that could not be reached.
func authenticatedSpotifyClient(ctx context.Context) (*spotifyClient.Client, error) {
	clientID := os.Getenv("SPOTIFY_CLIENT_ID")
	clientSecret := os.Getenv("SPOTIFY_CLIENT_SECRET")
	if clientID == "" || clientSecret == "" {
		return nil, &failure.Error{Class: failure.Configuration, Provider: "spotify",
			Err: errors.New("SPOTIFY_CLIENT_ID and SPOTIFY_CLIENT_SECRET are not set")}
	}
	authService, err := spotify.NewAuthService(spotify.Config{ClientID: clientID, ClientSecret: clientSecret})
	if err != nil {
		return nil, &failure.Error{Class: failure.Configuration, Provider: "spotify",
			Err: fmt.Errorf("create Spotify auth service: %w", err)}
	}

	client, err := authService.GetClient(ctx) // loads the stored token and refreshes it when needed
	if err != nil {
		return nil, err
	}
	logger.Debug("Successfully obtained authenticated Spotify client.")
	return client, nil
}
