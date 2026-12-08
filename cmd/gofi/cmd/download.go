package cmd

import (
	"fmt"

	"github.com/spf13/cobra"
)

// resultJSONPath is where --result-json writes the machine-readable result.
var resultJSONPath string

// downloadCmd represents the download command
var downloadCmd = &cobra.Command{
	Use:   "download [url]",
	Short: "Download music from a URL",
	Long: `Download music from Deezer or Spotify URL.
Supports tracks, albums, and playlists from both services.

For Spotify URLs, content will be searched on Deezer and downloaded.
For Deezer URLs, content will be downloaded directly.

Examples:
  gofi download https://open.spotify.com/track/2YarjDYjBJuH63dUIh9OWv
  gofi download https://open.spotify.com/album/1DFixLWuPkv3KT3TnV35m3
  gofi download https://open.spotify.com/playlist/37i9dQZF1DXcBWIGoYBM5M
  gofi download https://www.deezer.com/track/1234567
  gofi download https://www.deezer.com/album/1234567
  gofi download https://www.deezer.com/playlist/1234567890

Exit codes: 0 every track is present; 10 sign-in required; 11 format or account
capability unavailable; 12 network; 13 rate limited; 14 provider error;
15 configuration; 20 interrupted (for example a full disk); 21 some tracks
failed; 130 stopped by a signal.`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		url := args[0]

		// Use the improved download handler with better UI
		if err := downloadHandlerImproved(cmd, url, downloadPath, quality, concurrency); err != nil {
			return fmt.Errorf("download failed: %w", err)
		}
		return nil
	},
}

func init() {
	downloadCmd.Flags().StringVar(&resultJSONPath, "result-json", "",
		"Write a machine-readable result (one outcome per track, exit code, provider deadline) to this file")
}
