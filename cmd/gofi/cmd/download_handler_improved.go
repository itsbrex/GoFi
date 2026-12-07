package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/d-fi/GoFi/api"
	"github.com/d-fi/GoFi/download"
	"github.com/d-fi/GoFi/internal/failure"
	"github.com/d-fi/GoFi/internal/models"
	"github.com/d-fi/GoFi/internal/services/spotify"
	"github.com/d-fi/GoFi/internal/ui"
	internalutils "github.com/d-fi/GoFi/internal/utils"
	"github.com/d-fi/GoFi/request"
	"github.com/d-fi/GoFi/types"
	"github.com/d-fi/GoFi/utils"
	"github.com/spf13/cobra"
	"github.com/vbauerster/mpb/v8"
)

// downloadHandlerImproved processes downloads with improved UI.
//
// One root context covers the whole command: a single Ctrl-C or SIGTERM stops
// every worker and transfer. The exit code and, when asked for, the result
// file describe what happened to every requested track.
func downloadHandlerImproved(cmd *cobra.Command, url string, downloadPath string, quality int, concurrency int) error {
	ctx, stop := rootContext()
	defer stop()
	// A signal also ends an API call that is waiting on a silent provider.
	request.SetBaseContext(ctx)

	r := newRun(url, quality)
	fatal := r.dispatch(ctx, cmd, url, downloadPath, quality, concurrency)
	signaled := ctx.Err() != nil
	code := r.finish(fatal, signaled)

	if resultJSONPath != "" {
		if err := r.write(resultJSONPath); err != nil {
			ui.ErrorWithIcon("Could not write the result file: %v", err)
			if code == failure.ExitOK {
				code = failure.ExitFailure
			}
		}
	}
	if code == failure.ExitOK {
		return nil
	}
	return &exitError{code: code, err: r.failureMessage(fatal, signaled)}
}

// failureMessage is the one line a failed command ends with.
func (r *run) failureMessage(fatal error, signaled bool) error {
	present, failed, interrupted := r.counts()
	switch {
	case signaled:
		return fmt.Errorf("stopped by signal: %d track(s) saved, %d not finished", present, interrupted+failed)
	case fatal != nil:
		return fatal
	case r.stopErr != nil:
		return fmt.Errorf("%d track(s) saved, %d failed, %d not started: %w", present, failed, interrupted, r.stopErr)
	}
	return fmt.Errorf("%d out of %d tracks failed to download", failed+interrupted, present+failed+interrupted)
}

func (r *run) dispatch(ctx context.Context, cmd *cobra.Command, url string, downloadPath string, quality int, concurrency int) error {
	// Parse the URL to identify its type
	parsedInfo, err := internalutils.ParseMusicURL(url)
	if err != nil {
		ui.ErrorWithIcon("Failed to parse URL: %v", err)
		return &failure.Error{Class: failure.Configuration, Err: fmt.Errorf("failed to parse URL: %w", err)}
	}
	r.setKind(kindOf(parsedInfo.Type))

	downloadPath, err = resolveDownloadPath(cmd, parsedInfo.Type, downloadPath)
	if err != nil {
		ui.ErrorWithIcon("%v", err)
		return &failure.Error{Class: failure.Configuration, Err: err}
	}
	printResolvedDownloadPath(downloadPath)

	switch parsedInfo.Source {
	case "spotify":
		return r.handleSpotifyDownload(ctx, parsedInfo, downloadPath, quality, concurrency)
	case "deezer":
		return r.handleDeezerDownload(ctx, parsedInfo, downloadPath, quality, concurrency)
	}
	ui.ErrorWithIcon("Unsupported URL source: %s", parsedInfo.Source)
	return &failure.Error{Class: failure.Configuration, Err: fmt.Errorf("unsupported URL source: %s", parsedInfo.Source)}
}

func kindOf(contentType internalutils.ParsedURLType) string {
	switch contentType {
	case internalutils.SpotifyTrack, internalutils.DeezerTrack:
		return "track"
	case internalutils.SpotifyAlbum, internalutils.DeezerAlbum:
		return "album"
	case internalutils.SpotifyPlaylist, internalutils.DeezerPlaylist:
		return "playlist"
	}
	return ""
}

// handleSpotifyDownload processes Spotify URLs.
func (r *run) handleSpotifyDownload(ctx context.Context, parsedInfo *internalutils.ParsedURLInfo, downloadPath string, quality int, concurrency int) error {
	client, err := authenticatedSpotifyClient(ctx)
	if err != nil {
		// Only a missing or rejected sign-in is answered with "sign in again".
		// A timeout or a server error says so instead.
		switch failure.Classify(err) {
		case failure.AuthRequired:
			ui.ErrorWithIcon("Spotify sign-in required: %v", err)
			ui.InfoWithIcon("Run 'gofi auth spotify' to authenticate first")
		case failure.Configuration:
			ui.ErrorWithIcon("Spotify is not set up: %v", err)
		default:
			ui.ErrorWithIcon("Could not reach Spotify: %v", err)
			ui.InfoWithIcon("Your saved Spotify sign-in was not changed. Try again in a moment.")
		}
		return err
	}

	spotifyService := spotify.NewSpotifyService(client)
	if spotifyService == nil {
		ui.ErrorWithIcon("Failed to initialize Spotify service")
		return fmt.Errorf("failed to initialize Spotify service")
	}

	switch parsedInfo.Type {
	case internalutils.SpotifyTrack:
		return r.handleSpotifyTrack(ctx, spotifyService, parsedInfo.ID, downloadPath, quality)
	case internalutils.SpotifyAlbum:
		return r.handleSpotifyAlbum(ctx, spotifyService, parsedInfo.ID, downloadPath, quality, concurrency)
	case internalutils.SpotifyPlaylist:
		return r.handleSpotifyPlaylist(ctx, spotifyService, parsedInfo.ID, downloadPath, quality, concurrency)
	}
	ui.ErrorWithIcon("Unsupported Spotify content type: %s", parsedInfo.Type)
	return &failure.Error{Class: failure.Configuration, Err: fmt.Errorf("unsupported Spotify content type: %s", parsedInfo.Type)}
}

// handleDeezerDownload processes Deezer URLs.
func (r *run) handleDeezerDownload(ctx context.Context, parsedInfo *internalutils.ParsedURLInfo, downloadPath string, quality int, concurrency int) error {
	switch parsedInfo.Type {
	case internalutils.DeezerTrack:
		return r.handleDeezerTrack(ctx, parsedInfo.ID, downloadPath, quality)
	case internalutils.DeezerAlbum:
		return r.handleDeezerAlbum(ctx, parsedInfo.ID, downloadPath, quality, concurrency)
	case internalutils.DeezerPlaylist:
		return r.handleDeezerPlaylist(ctx, parsedInfo.ID, downloadPath, quality, concurrency)
	}
	ui.ErrorWithIcon("Unsupported Deezer content type: %s", parsedInfo.Type)
	return &failure.Error{Class: failure.Configuration, Err: fmt.Errorf("unsupported Deezer content type: %s", parsedInfo.Type)}
}

func printQuality(quality int) {
	fmt.Print("  ♫ Quality: ")
	switch quality {
	case 9:
		ui.Success("FLAC (Lossless)")
	case 3:
		ui.Info("MP3 320kbps")
	case 1:
		ui.Warning("MP3 128kbps")
	default:
		fmt.Printf("Quality %d\n", quality)
	}
}

func printTrackDetails(track types.TrackType, quality int) {
	fmt.Println()
	ui.InfoBold("Track Details:")
	fmt.Printf("  ♫ Title:   %s\n", track.SNG_TITLE)
	fmt.Printf("  ♫ Artist:  %s\n", track.ART_NAME)
	fmt.Printf("  ♫ Album:   %s\n", track.ALB_TITLE)
	printQuality(quality)
	fmt.Println()
}

// downloadResolvedTrack saves one already looked-up track in its artist folder.
func (r *run) downloadResolvedTrack(ctx context.Context, track types.TrackType, downloadPath string, quality int) {
	job := batchJob{
		label:   trackFilename(track),
		seed:    trackResultFor(track),
		resolve: func(context.Context) (types.TrackType, error) { return track, nil },
	}
	r.downloadBatch(ctx, []batchJob{job}, downloadPath, track.ART_NAME, quality, 1, r.fetchTrack)
}

// handleSpotifyTrack handles downloading a single Spotify track.
func (r *run) handleSpotifyTrack(ctx context.Context, spotifyService *spotify.SpotifyService, id string, downloadPath string, quality int) error {
	ui.Header("═══ ♫ Spotify Track Download ═══")
	fmt.Println()

	fmt.Print(ui.InfoString("🔍 Searching Spotify for track info... "))
	track, err := spotifyService.FetchTrack(ctx, id)
	if err != nil {
		fmt.Println(ui.ErrorString("✗"))
		return fmt.Errorf("failed to fetch track from Spotify: %w", err)
	}
	fmt.Println(ui.SuccessString("✓"))

	fmt.Print(ui.InfoString("🔍 Searching Deezer for matching track... "))
	deezerTrack, err := api.SearchTrackOnDeezer(track)
	if err != nil {
		fmt.Println(ui.ErrorString("✗"))
		seed := spotifySeed(*track)
		if errors.Is(err, api.ErrNoMatch) {
			// Deezer answered: it does not have this track. That is a result, not a crash.
			seed.Outcome, seed.Message, seed.class = outcomeNotFound, err.Error(), failure.Other
			r.record(seed)
			ui.ErrorWithIcon("Not found on Deezer: %s", spotifyLabel(*track))
			return nil
		}
		return fmt.Errorf("failed to find track on Deezer: %w", err)
	}
	fmt.Println(ui.SuccessString("✓"))

	printTrackDetails(deezerTrack, quality)
	r.downloadResolvedTrack(ctx, deezerTrack, downloadPath, quality)
	return nil
}

// handleDeezerTrack handles downloading a single Deezer track.
func (r *run) handleDeezerTrack(ctx context.Context, id string, downloadPath string, quality int) error {
	ui.Header("═══ ♫ Deezer Track Download ═══")
	fmt.Println()

	fmt.Print(ui.InfoString("🔍 Searching Deezer for track info... "))
	track, err := api.GetTrackInfo(id)
	if err != nil {
		fmt.Println(ui.ErrorString("✗"))
		return fmt.Errorf("failed to get track info from Deezer: %w", err)
	}
	fmt.Println(ui.SuccessString("✓"))

	printTrackDetails(track, quality)
	r.downloadResolvedTrack(ctx, track, downloadPath, quality)
	return nil
}

// handleSpotifyAlbum handles downloading a Spotify album.
func (r *run) handleSpotifyAlbum(ctx context.Context, spotifyService *spotify.SpotifyService, id string, downloadPath string, quality int, concurrency int) error {
	ui.Header("═══ ♫ Spotify Album Download ═══")
	fmt.Println()

	fmt.Print(ui.InfoString("🔍 Searching Spotify for album info... "))
	album, tracks, err := spotifyService.FetchAlbum(ctx, id)
	if err != nil {
		fmt.Println(ui.ErrorString("✗"))
		return fmt.Errorf("failed to fetch album from Spotify: %w", err)
	}
	fmt.Println(ui.SuccessString("✓"))

	fmt.Println()
	ui.InfoBold("Album Details:")
	fmt.Printf("  ♫ Title:   %s\n", album.Title)
	fmt.Printf("  ♫ Artist:  %s\n", joinArtistNames(album.Artists))
	fmt.Printf("  ♫ Tracks:  %d\n", len(tracks))
	printQuality(quality)
	fmt.Println()

	fmt.Print(ui.InfoString("🔍 Searching Deezer for matching album... "))
	deezerAlbum, err := api.SearchAlbumOnDeezer(album)
	if err != nil {
		fmt.Println(ui.ErrorString("✗"))
		if !errors.Is(err, api.ErrNoMatch) {
			return fmt.Errorf("failed to search Deezer for the album: %w", err)
		}
		ui.WarningWithIcon("Could not find album on Deezer. Trying to match individual tracks...")
		r.downloadSpotifyTracks(ctx, tracks, downloadPath, "", quality, concurrency)
		return nil
	}
	fmt.Println(ui.SuccessString("✓"))

	albumTracks, err := api.GetAlbumTracks(fmt.Sprint(deezerAlbum.ALB_ID))
	if err != nil {
		ui.ErrorWithIcon("Failed to get album tracks from Deezer: %v", err)
		return fmt.Errorf("failed to get album tracks from Deezer: %w", err)
	}
	r.downloadDeezerTracks(ctx, albumTracks.Data, downloadPath, deezerAlbum.ALB_TITLE, quality, concurrency)
	return nil
}

// handleDeezerAlbum handles downloading a Deezer album.
func (r *run) handleDeezerAlbum(ctx context.Context, id string, downloadPath string, quality int, concurrency int) error {
	ui.Header("═══ ♫ Deezer Album Download ═══")
	fmt.Println()

	fmt.Print(ui.InfoString("🔍 Searching Deezer for album info... "))
	album, err := api.GetAlbumInfo(id)
	if err != nil {
		fmt.Println(ui.ErrorString("✗"))
		return fmt.Errorf("failed to get album info from Deezer: %w", err)
	}
	fmt.Println(ui.SuccessString("✓"))

	albumTracks, err := api.GetAlbumTracks(id)
	if err != nil {
		ui.ErrorWithIcon("Failed to get album tracks from Deezer: %v", err)
		return fmt.Errorf("failed to get album tracks from Deezer: %w", err)
	}

	fmt.Println()
	ui.InfoBold("Album Details:")
	fmt.Printf("  ♫ Title:   %s\n", album.ALB_TITLE)
	fmt.Printf("  ♫ Artist:  %s\n", album.ART_NAME)
	fmt.Printf("  ♫ Tracks:  %d\n", len(albumTracks.Data))
	printQuality(quality)
	fmt.Println()

	r.downloadDeezerTracks(ctx, albumTracks.Data, downloadPath, album.ALB_TITLE, quality, concurrency)
	return nil
}

// handleSpotifyPlaylist handles downloading a Spotify playlist.
func (r *run) handleSpotifyPlaylist(ctx context.Context, spotifyService *spotify.SpotifyService, id string, downloadPath string, quality int, concurrency int) error {
	ui.Header("═══ ♫ Spotify Playlist Download ═══")
	fmt.Println()

	fmt.Print(ui.InfoString("🔍 Searching Spotify for playlist info... "))
	playlist, tracks, err := spotifyService.FetchPlaylist(ctx, id)
	if err != nil {
		fmt.Println(ui.ErrorString("✗"))
		return fmt.Errorf("failed to fetch playlist from Spotify: %w", err)
	}
	fmt.Println(ui.SuccessString("✓"))

	fmt.Println()
	ui.InfoBold("Playlist Details:")
	fmt.Printf("  ♫ Title:   %s\n", playlist.Title)
	if playlist.OwnerName != "" {
		fmt.Printf("  ♫ Owner:   %s\n", playlist.OwnerName)
	}
	fmt.Printf("  ♫ Tracks:  %d\n", len(tracks))
	printQuality(quality)
	fmt.Println()

	r.downloadSpotifyTracks(ctx, tracks, downloadPath, playlist.Title, quality, concurrency)
	return nil
}

// handleDeezerPlaylist handles downloading a Deezer playlist.
func (r *run) handleDeezerPlaylist(ctx context.Context, id string, downloadPath string, quality int, concurrency int) error {
	ui.Header("═══ ♫ Deezer Playlist Download ═══")
	fmt.Println()

	fmt.Print(ui.InfoString("🔍 Searching Deezer for playlist info... "))
	playlist, err := api.GetPlaylistInfo(id)
	if err != nil {
		fmt.Println(ui.ErrorString("✗"))
		return fmt.Errorf("failed to get playlist info from Deezer: %w", err)
	}
	fmt.Println(ui.SuccessString("✓"))

	tracks, err := api.GetPlaylistTracks(id)
	if err != nil {
		ui.ErrorWithIcon("Failed to get playlist tracks from Deezer: %v", err)
		return fmt.Errorf("failed to get playlist tracks from Deezer: %w", err)
	}

	fmt.Println()
	ui.InfoBold("Playlist Details:")
	fmt.Printf("  ♫ Title:   %s\n", playlist.Title)
	fmt.Printf("  ♫ Tracks:  %d\n", len(tracks.Data))
	printQuality(quality)
	fmt.Println()

	r.downloadDeezerTracks(ctx, tracks.Data, downloadPath, playlist.Title, quality, concurrency)
	return nil
}

// downloadDeezerTracks downloads a list of Deezer tracks into the folder for
// name inside base. The full track info is looked up inside the workers, so the
// first transfer starts at once and a failed lookup is a failed track, never a
// dropped one.
func (r *run) downloadDeezerTracks(ctx context.Context, tracks []types.TrackType, base, name string, quality int, concurrency int) {
	ui.InfoWithIcon("Starting download of %d tracks with %d concurrent downloads...", len(tracks), concurrency)
	fmt.Println()

	jobs := make([]batchJob, 0, len(tracks))
	for _, track := range tracks {
		id := fmt.Sprint(track.SNG_ID)
		jobs = append(jobs, batchJob{
			label:   trackFilename(track),
			seed:    trackResultFor(track),
			resolve: func(context.Context) (types.TrackType, error) { return api.GetTrackInfo(id) },
		})
	}
	r.downloadBatch(ctx, jobs, base, name, quality, concurrency, r.fetchTrack)
	r.printSummary()
}

// downloadSpotifyTracks matches each Spotify track on Deezer and downloads it
// into the folder for name inside base.
func (r *run) downloadSpotifyTracks(ctx context.Context, tracks []models.Track, base, name string, quality int, concurrency int) {
	ui.InfoWithIcon("Matching %d tracks from Spotify to Deezer with %d concurrent downloads...", len(tracks), concurrency)
	fmt.Println()

	jobs := make([]batchJob, 0, len(tracks))
	for _, track := range tracks {
		jobs = append(jobs, batchJob{
			label: spotifyLabel(track),
			seed:  spotifySeed(track),
			resolve: func(ctx context.Context) (types.TrackType, error) {
				// A short pause keeps a long playlist from flooding the search API.
				select {
				case <-ctx.Done():
					return types.TrackType{}, ctx.Err()
				case <-time.After(300 * time.Millisecond):
				}
				return api.SearchTrackOnDeezer(&track)
			},
		})
	}
	r.downloadBatch(ctx, jobs, base, name, quality, concurrency, r.fetchTrack)
	r.printSummary()
}

func spotifyLabel(track models.Track) string {
	return fmt.Sprintf("%s by %s", track.Title, joinArtistNames(track.Artists))
}

func spotifySeed(track models.Track) trackResult {
	seed := trackResult{Title: track.Title, Artist: joinArtistNames(track.Artists), ISRC: track.ISRC}
	if track.ID != "" {
		seed.ID = "spotify:" + track.ID
	}
	return seed
}

// trackFilename is the file name, without extension, a track is saved under.
func trackFilename(track types.TrackType) string {
	return fmt.Sprintf("%s - %s", track.ART_NAME, track.SNG_TITLE)
}

// printSummary prints the totals of a batch.
func (r *run) printSummary() {
	present, failed, interrupted := r.counts()

	fmt.Println()
	fmt.Println(strings.Repeat("─", 50))
	ui.InfoBold("Download Summary")
	fmt.Println(strings.Repeat("─", 50))
	if present > 0 {
		ui.SuccessWithIcon("Succeeded: %d", present)
	}
	if failed > 0 {
		ui.ErrorWithIcon("Failed:    %d", failed)
	}
	if interrupted > 0 {
		ui.WarningWithIcon("Not finished: %d", interrupted)
	}
	fmt.Printf("  Total:     %d\n", present+failed+interrupted)

	fmt.Println()
	switch {
	case failed == 0 && interrupted == 0:
		ui.SuccessWithIcon("All downloads completed successfully!")
	case interrupted > 0:
		ui.WarningWithIcon("The run stopped early. Run the same command again to finish it.")
	case present == 0:
		ui.ErrorWithIcon("All downloads failed.")
	default:
		ui.WarningWithIcon("Some downloads failed. Check the errors above.")
	}
	fmt.Println(strings.Repeat("─", 50))
}

// fetchTrack makes one track present in dir: it links a copy that already
// exists elsewhere when that is switched on, and downloads otherwise.
func (r *run) fetchTrack(ctx context.Context, track types.TrackType, dir string, quality int, bar *mpb.Bar) (trackResult, error) {
	result := trackResultFor(track)
	filename := trackFilename(track)

	// Determine cover size based on quality
	coverSize := 500
	if quality == 9 {
		coverSize = 1000
	}

	if err := os.MkdirAll(dir, 0755); err != nil {
		return result, fmt.Errorf("failed to create download directory: %w", err)
	}

	match, linked, err := linkExistingTrack(r.index, dir, filename, quality)
	if err != nil {
		return result, err
	}
	if match != nil {
		result.Path, result.Quality = match.LinkPath, quality
		if linked {
			result.Outcome = outcomeLinked
			ui.SuccessWithIcon("Found existing track, skipping download -> symlinking instead: %s -> %s", match.LinkPath, match.SourcePath)
		} else {
			result.Outcome = outcomeExists
			ui.SuccessWithIcon("Track already exists, skipping download: %s", match.LinkPath)
		}
		return result, nil
	}

	var onProgress func(progress float64, downloaded, total int64)
	if bar != nil {
		callback := ui.CreateBarCallback(bar)
		onProgress = func(_ float64, downloaded, total int64) { callback(downloaded, total) }
	}
	downloaded, err := download.DownloadTrackWithResult(ctx, download.DownloadTrackOptions{
		SngID:      fmt.Sprint(track.SNG_ID),
		Quality:    quality,
		CoverSize:  coverSize,
		SaveToDir:  dir,
		Filename:   utils.SanitizeFileName(filename),
		OnProgress: onProgress,
	})
	if err != nil {
		return result, err
	}

	result.Path, result.Quality = downloaded.Path, downloaded.Quality
	switch {
	case downloaded.Existing:
		result.Outcome = outcomeExists
	case downloaded.Quality != quality:
		result.Outcome = outcomeFormatFallback
	default:
		result.Outcome = outcomeDownloaded
	}
	return result, nil
}
