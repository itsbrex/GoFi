package download

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/d-fi/GoFi/decrypt"
	"github.com/d-fi/GoFi/logger"
	"github.com/d-fi/GoFi/request"
	"github.com/d-fi/GoFi/types"
	"github.com/d-fi/GoFi/utils"
)

// WrongLicense error for when the user's license doesn't allow streaming certain formats.
type WrongLicense struct {
	Format string
}

func (e *WrongLicense) Error() string {
	return fmt.Sprintf("Your account can't stream %s tracks", e.Format)
}

// GeoBlocked error for when the track is not available in the user's country.
type GeoBlocked struct {
	Country string
}

func (e *GeoBlocked) Error() string {
	return fmt.Sprintf("This track is not available in your country (%s)", e.Country)
}

// FormatUnavailable error for when Deezer has no file in the requested format for a track
// (for example a release that only exists as MP3). The media API answers with an empty
// media list rather than an error code.
type FormatUnavailable struct {
	Format string
}

func (e *FormatUnavailable) Error() string {
	return fmt.Sprintf("Deezer has no %s file for this track", e.Format)
}

// formatName maps a quality level (1, 3, 9) to Deezer's media format name.
func formatName(quality int) (string, error) {
	switch quality {
	case 9:
		return "FLAC", nil
	case 3:
		return "MP3_320", nil
	case 1:
		return "MP3_128", nil
	default:
		return "", fmt.Errorf("unknown quality %d", quality)
	}
}

// lowerQuality returns the next quality to try when the requested one is not obtainable.
func lowerQuality(quality int) (int, bool) {
	switch quality {
	case 9:
		return 3, true
	case 3:
		return 1, true
	default:
		return 0, false
	}
}

var userData *UserData
var userDataMu sync.Mutex

type deezerUserDataResponse struct {
	Results struct {
		Country string `json:"COUNTRY"`
		User    struct {
			ID      json.RawMessage `json:"USER_ID"`
			Options struct {
				LicenseToken  string     `json:"license_token"`
				WebLossless   deezerBool `json:"web_lossless"`
				MobileLosless deezerBool `json:"mobile_loseless"`
				WebHQ         deezerBool `json:"web_hq"`
				MobileHQ      deezerBool `json:"mobile_hq"`
			} `json:"OPTIONS"`
		} `json:"USER"`
	} `json:"results"`
}

type deezerBool bool

func (b *deezerBool) UnmarshalJSON(data []byte) error {
	var value any
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	switch value := value.(type) {
	case bool:
		*b = deezerBool(value)
	case string:
		*b = deezerBool(value == "true" || value == "1")
	case float64:
		*b = deezerBool(value != 0)
	default:
		*b = false
	}
	return nil
}

// DzAuthenticate authenticates with Deezer and retrieves user data.
func DzAuthenticate(ctx context.Context) (*UserData, error) {
	userDataMu.Lock()
	defer userDataMu.Unlock()
	if userData != nil {
		logger.Debug("Using cached user data.")
		return userData, nil
	}

	logger.Debug("Authenticating with Deezer to retrieve user data.")
	ctx, cancel := request.APIContext(ctx)
	defer cancel()
	resp, err := request.Client.R().
		SetContext(ctx).
		SetQueryParams(map[string]string{
			"method":      "deezer.getUserData",
			"api_version": "1.0",
			"api_token":   "null",
		}).
		Get("https://www.deezer.com/ajax/gw-light.php")

	if err != nil {
		logger.Debug("Failed to authenticate with Deezer: %v", err)
		return nil, err
	}
	if refused := request.Refused(resp.StatusCode(), resp.Header()); refused != nil {
		logger.Debug("Deezer refused the user data call: %v", refused)
		return nil, refused
	}

	parsed, err := parseDeezerUserData(resp.Body())
	if err != nil {
		logger.Debug("Failed to parse Deezer user data response: %v", err)
		return nil, err
	}

	userData = parsed
	logger.Debug("Deezer authentication successful. User country: %s", userData.Country)

	return userData, nil
}

func parseDeezerUserData(body []byte) (*UserData, error) {
	var data deezerUserDataResponse
	if err := json.Unmarshal(body, &data); err != nil {
		return nil, fmt.Errorf("%w: user data: %v", request.ErrBadAnswer, err)
	}
	// Deezer answers a session it no longer accepts like a visitor who never
	// signed in: with user id 0. Such a visitor has a license token too, so
	// without this check the failure would show up later as "your account
	// can't stream this", for every track.
	if id := data.Results.User.ID; id != nil {
		switch strings.Trim(string(id), `"`) {
		case "", "0", "null":
			return nil, fmt.Errorf("%w: Deezer no longer accepts the saved session", request.ErrAuthRequired)
		}
	}
	options := data.Results.User.Options
	if options.LicenseToken == "" {
		return nil, fmt.Errorf("%w: user data: missing license token", request.ErrBadAnswer)
	}
	return &UserData{
		LicenseToken:      options.LicenseToken,
		CanStreamLossless: bool(options.WebLossless) || bool(options.MobileLosless),
		CanStreamHQ:       bool(options.WebHQ) || bool(options.MobileHQ),
		Country:           data.Results.Country,
	}, nil
}

// GetTrackUrlFromServer fetches the track URL from the server based on the track token and format.
func GetTrackUrlFromServer(ctx context.Context, trackToken, format string) (string, error) {
	logger.Debug("Fetching track URL from server for format: %s", format)
	user, err := DzAuthenticate(ctx)
	if err != nil {
		logger.Debug("Error during Deezer authentication: %v", err)
		return "", err
	}

	// Check if the user license allows streaming the requested format.
	if (format == "FLAC" && !user.CanStreamLossless) || (format == "MP3_320" && !user.CanStreamHQ) {
		logger.Debug("User license does not allow streaming format: %s", format)
		return "", &WrongLicense{Format: format}
	}

	ctx, cancel := request.APIContext(ctx)
	defer cancel()
	resp, err := request.Client.R().
		SetContext(ctx).
		SetBody(map[string]any{
			"license_token": user.LicenseToken,
			"media": []map[string]any{
				{
					"type":    "FULL",
					"formats": []map[string]string{{"format": format, "cipher": "BF_CBC_STRIPE"}},
				},
			},
			"track_tokens": []string{trackToken},
		}).
		Post("https://media.deezer.com/v1/get_url")

	if err != nil {
		logger.Debug("Failed to fetch track URL from server: %v", err)
		return "", err
	}

	// A pause counts before anything else. After that, what the answer says
	// counts for more than its status: a refusal of this track stays a
	// refusal. A link, or no readable answer, beside an error status is the
	// failure that the status names.
	refused := request.Refused(resp.StatusCode(), resp.Header())
	var limited *request.RateLimitError
	if errors.As(refused, &limited) {
		return "", refused
	}
	trackURL, err := mediaLink(resp.Body(), format, user.Country)
	if refused != nil && (err == nil || errors.Is(err, request.ErrBadAnswer)) {
		err = refused
	}
	if err != nil {
		logger.Debug("No track URL for format %s: %v", format, err)
		return "", err
	}
	logger.Debug("Track URL fetched successfully: %s", trackURL)
	return trackURL, nil
}

// mediaAnswer is what the media service says to a request for one track.
type mediaAnswer struct {
	Data []mediaTrack `json:"data"`
}

type mediaTrack struct {
	Errors []mediaRefusal `json:"errors"`
	Media  []mediaFile    `json:"media"`
}

type mediaRefusal struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type mediaFile struct {
	Sources []mediaSource `json:"sources"`
}

type mediaSource struct {
	URL string `json:"url"`
}

// geoBlockedCode is the media service's refusal of a track for the country
// of the account.
const geoBlockedCode = 2002

// mediaLink reads the link of the track out of the media service's answer.
// An answer of another shape is an error, never a crash: workers run many
// tracks, and one strange answer must not end them all.
func mediaLink(body []byte, format, country string) (string, error) {
	var answer mediaAnswer
	if err := json.Unmarshal(body, &answer); err != nil {
		return "", fmt.Errorf("%w: media service: %v", request.ErrBadAnswer, err)
	}
	if answer.Data == nil {
		return "", fmt.Errorf("%w: media service: no data", request.ErrBadAnswer)
	}
	if len(answer.Data) == 0 {
		return "", &FormatUnavailable{Format: format}
	}
	track := answer.Data[0]
	if len(track.Errors) > 0 {
		refusal := track.Errors[0]
		if refusal.Code == geoBlockedCode {
			return "", &GeoBlocked{Country: country}
		}
		return "", fmt.Errorf("the media service refused the track: %s (code %d)", refusal.Message, refusal.Code)
	}
	if track.Media == nil {
		return "", fmt.Errorf("%w: media service: neither media nor a refusal", request.ErrBadAnswer)
	}
	// An empty list is how the service says that it has no file in this format.
	if len(track.Media) == 0 {
		return "", &FormatUnavailable{Format: format}
	}
	sources := track.Media[0].Sources
	if len(sources) == 0 || sources[0].URL == "" {
		return "", fmt.Errorf("%w: media service: media without a link", request.ErrBadAnswer)
	}
	return sources[0].URL, nil
}

// GetTrackDownloadUrl retrieves the download URL of a track based on quality.
func GetTrackDownloadUrl(ctx context.Context, track types.TrackType, quality int) (*TrackDownloadUrl, error) {
	format, err := formatName(quality)
	if err != nil {
		logger.Debug("Unknown quality specified: %d", quality)
		return nil, err
	}

	logger.Debug("Attempting to get track download URL for format: %s", format)
	var wrongLicense *WrongLicense
	var geoBlocked *GeoBlocked
	var primaryErr error

	// Attempt to get the URL with the official API.
	url, err := GetTrackUrlFromServer(ctx, track.TRACK_TOKEN, format)
	if err == nil && url != "" {
		fileSize, err := mediaSize(ctx, url)
		if err == nil && fileSize > 0 {
			logger.Debug("Track URL obtained and verified successfully. File size: %d bytes", fileSize)
			return &TrackDownloadUrl{
				TrackUrl:    url,
				IsEncrypted: strings.Contains(url, "/mobile/") || strings.Contains(url, "/media/"),
				FileSize:    fileSize,
			}, nil
		}
		logger.Debug("Failed to verify track URL or file size: %v", err)
		if err == nil {
			err = errors.New("the media file is empty")
		}
		primaryErr = fmt.Errorf("media URL did not verify: %w", err)
	} else if err != nil {
		switch typed := err.(type) {
		case *WrongLicense:
			wrongLicense = typed
		case *GeoBlocked:
			geoBlocked = typed
		case *FormatUnavailable:
			// Deezer itself has no file in this format, so the legacy CDN cannot have one either.
			return nil, err
		default:
			logger.Debug("Error while fetching track URL: %v", err)
			return nil, err
		}
	}

	// Fallback to the old method.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	logger.Debug("Falling back to old method for track URL.")
	legacy, legacyErr := legacyTrackDownloadUrl(ctx, track, quality)
	if legacyErr == nil {
		return legacy, nil
	}

	// The legacy e-cdns-proxy hosts no longer resolve, so their failure is noise;
	// surface whatever stopped the official media API instead.
	logger.Debug("Legacy CDN fallback failed: %v", legacyErr)
	switch {
	case wrongLicense != nil:
		logger.Debug("Track URL fetch failed due to license restrictions: %v", wrongLicense)
		return nil, wrongLicense
	case geoBlocked != nil:
		logger.Debug("Track URL fetch failed due to geo-blocking: %v", geoBlocked)
		return nil, geoBlocked
	case primaryErr != nil:
		return nil, primaryErr
	}
	return nil, legacyErr
}

// mediaSize asks the audio host how large the file behind link is. It is the
// first call a track makes to that host, so a refusal is read like any other
// answer of a provider: a pause keeps its deadline, an error status its number.
func mediaSize(ctx context.Context, link string) (int64, error) {
	size, err := utils.CheckURLFileSize(ctx, link, nil)
	var refused *utils.StatusError
	if errors.As(err, &refused) {
		if typed := request.Refused(refused.Status, refused.Header); typed != nil {
			err = typed
		}
	}
	return size, err
}

// legacyTrackDownloadUrl builds the pre-media-API CDN URL and verifies it with a HEAD request.
func legacyTrackDownloadUrl(ctx context.Context, track types.TrackType, quality int) (*TrackDownloadUrl, error) {
	// Check if MD5_ORIGIN is empty (usually means authentication failed)
	if len(track.MD5_ORIGIN) == 0 {
		return nil, fmt.Errorf("track data incomplete - MD5_ORIGIN is empty. This usually means the Deezer ARL token is invalid or expired. Please run 'gofi auth deezer' to refresh your authentication")
	}

	filename := decrypt.GetSongFileName(&decrypt.TrackType{
		MD5_ORIGIN:    track.MD5_ORIGIN,
		SNG_ID:        track.SNG_ID,
		MEDIA_VERSION: track.MEDIA_VERSION,
	}, quality)
	fallbackURL := fmt.Sprintf("https://e-cdns-proxy-%s.dzcdn.net/mobile/1/%s", string(track.MD5_ORIGIN[0]), filename)
	fileSize, err := mediaSize(ctx, fallbackURL)
	if err != nil {
		return nil, err
	}
	if fileSize == 0 {
		return nil, fmt.Errorf("legacy CDN reported an empty file")
	}
	logger.Debug("Fallback URL obtained and verified successfully. File size: %d bytes", fileSize)
	return &TrackDownloadUrl{
		TrackUrl:    fallbackURL,
		IsEncrypted: strings.Contains(fallbackURL, "/mobile/") || strings.Contains(fallbackURL, "/media/"),
		FileSize:    fileSize,
	}, nil
}

// GetTrackDownloadUrlWithFallback resolves a download URL, stepping down 9 → 3 → 1 when
// Deezer has no file in the requested format or the account's license excludes it.
// It returns the quality that actually resolved so callers can pick the right extension.
func GetTrackDownloadUrlWithFallback(ctx context.Context, track types.TrackType, quality int) (*TrackDownloadUrl, int, error) {
	for {
		trackData, err := GetTrackDownloadUrl(ctx, track, quality)
		if err == nil {
			return trackData, quality, nil
		}
		var unavailable *FormatUnavailable
		var wrongLicense *WrongLicense
		if !errors.As(err, &unavailable) && !errors.As(err, &wrongLicense) {
			return nil, quality, err
		}
		lower, ok := lowerQuality(quality)
		if !ok {
			return nil, quality, err
		}
		lowerName, _ := formatName(lower)
		logger.Warn("%v; falling back to %s for %s - %s", err, lowerName, track.ART_NAME, track.SNG_TITLE)
		quality = lower
	}
}
