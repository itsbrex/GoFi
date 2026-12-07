package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/d-fi/GoFi/internal/models"
	"github.com/d-fi/GoFi/request"
	"github.com/d-fi/GoFi/types"
	"github.com/go-resty/resty/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type spotifyMatchRoundTripFunc func(*http.Request) (*http.Response, error)

func (f spotifyMatchRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func mockSpotifyMatchRequests(t *testing.T, respond func(*http.Request) any) {
	t.Helper()
	t.Setenv("DEEZER_ARL", "")
	previousClient := request.Client
	t.Cleanup(func() { request.Client = previousClient })
	request.Client = resty.New().SetBaseURL("https://api.deezer.com/1.0").SetTransport(
		spotifyMatchRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			body, err := json.Marshal(respond(req))
			if err != nil {
				return nil, err
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(string(body))),
				Request:    req,
			}, nil
		}),
	)
}

func spotifyMatchResponse(result any) any {
	return map[string]any{"error": []any{}, "results": result}
}

func TestSearchTrackOnDeezerUsesISRCResource(t *testing.T) {
	track := &models.Track{Title: "ISRC lookup", ISRC: "ushm81929254"}
	var paths []string
	mockSpotifyMatchRequests(t, func(req *http.Request) any {
		paths = append(paths, req.URL.Path)
		if req.URL.Path == "/track/isrc:USHM81929254" {
			assert.Equal(t, http.MethodGet, req.Method)
			return map[string]any{"id": 1294997952, "isrc": "USHM81929254"}
		}
		if req.URL.Query().Get("method") == "song.getData" {
			var body map[string]string
			require.NoError(t, json.NewDecoder(req.Body).Decode(&body))
			assert.Equal(t, "1294997952", body["sng_id"])
			return spotifyMatchResponse(map[string]any{"SNG_ID": "1294997952", "MD5_ORIGIN": "hydrated"})
		}
		return spotifyMatchResponse(map[string]any{"TRACK": map[string]any{"data": []any{}}})
	})

	matched, err := SearchTrackOnDeezer(track)
	require.NoError(t, err)
	assert.Equal(t, "1294997952", matched.SNG_ID)
	assert.Equal(t, "hydrated", matched.MD5_ORIGIN)
	assert.Equal(t, []string{"/track/isrc:USHM81929254", "/1.0/gateway.php"}, paths)
}

func TestSearchTrackOnDeezerMetadataFallback(t *testing.T) {
	tests := []struct {
		name         string
		isrc         string
		isrcResponse any
		mutate       func(*types.TrackType)
		wantMatch    bool
	}{
		{name: "Shangri La", wantMatch: true},
		{name: "Missing ISRC", isrc: "USAAA2600001", isrcResponse: map[string]any{"error": map[string]any{"type": "DataException", "message": "no data", "code": 800}}, wantMatch: true},
		{name: "Empty ISRC result", isrc: "USAAA2600002", isrcResponse: map[string]any{}, wantMatch: true},
		{name: "Case and punctuation", mutate: func(track *types.TrackType) {
			track.SNG_TITLE = "CASE, AND PUNCTUATION!"
			track.ART_NAME = "PACO VERSAILLES"
		}, wantMatch: true},
		{name: "Wrong artist", mutate: func(track *types.TrackType) { track.ART_NAME = "Another Artist" }},
		{name: "Wrong title", mutate: func(track *types.TrackType) { track.SNG_TITLE = "Another Song" }},
		{name: "Wrong duration", mutate: func(track *types.TrackType) { track.DURATION = 260 }},
		{name: "Missing duration", mutate: func(track *types.TrackType) { track.DURATION = 0 }},
		{name: "Unexpected remix", mutate: func(track *types.TrackType) { version := "(Tone Ranger Remix)"; track.VERSION = &version }},
		{name: "Matching version - Original Mix", mutate: func(track *types.TrackType) {
			track.SNG_TITLE = "Matching version"
			version := "(Original Mix)"
			track.VERSION = &version
		}, wantMatch: true},
		{name: "Included version (Original Mix)", mutate: func(track *types.TrackType) {
			version := "(Original Mix)"
			track.VERSION = &version
		}, wantMatch: true},
		{name: "Missing track ID", mutate: func(track *types.TrackType) { track.SNG_ID = "" }},
	}
	for index, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			track := &models.Track{Title: test.name, Artists: []models.Artist{{Name: "Paco Versailles"}}, DurationMs: 220798, ISRC: test.isrc}
			candidate := types.TrackType{SongType: types.SongType{
				SNG_ID: fmt.Sprint(9000000000 + index), SNG_TITLE: track.Title, ART_NAME: "Paco Versailles", DURATION: 221,
			}}
			if test.mutate != nil {
				test.mutate(&candidate)
			}
			remix := candidate
			remix.SNG_ID = "wrong-remix"
			remix.SNG_TITLE += " (Tone Ranger Remix)"
			remix.DURATION = 233
			var queries []string
			var hydrated []string
			mockSpotifyMatchRequests(t, func(req *http.Request) any {
				if strings.HasPrefix(req.URL.Path, "/track/isrc:") {
					return test.isrcResponse
				}
				var body map[string]any
				require.NoError(t, json.NewDecoder(req.Body).Decode(&body))
				switch req.URL.Query().Get("method") {
				case "mobile_suggest":
					query, _ := body["query"].(string)
					queries = append(queries, query)
					var candidates []types.TrackType
					if query == "Paco Versailles "+track.Title {
						candidates = []types.TrackType{remix, candidate}
					}
					return spotifyMatchResponse(map[string]any{"TRACK": map[string]any{"data": candidates}})
				case "song.getData":
					id, _ := body["sng_id"].(string)
					hydrated = append(hydrated, id)
					return spotifyMatchResponse(map[string]any{"SNG_ID": id, "MD5_ORIGIN": "hydrated"})
				default:
					t.Fatalf("unexpected request method %q", req.URL.Query().Get("method"))
					return nil
				}
			})

			matched, err := SearchTrackOnDeezer(track)
			if test.wantMatch {
				require.NoError(t, err)
				assert.Equal(t, candidate.SNG_ID, matched.SNG_ID)
				assert.Equal(t, "hydrated", matched.MD5_ORIGIN)
				assert.Equal(t, []string{candidate.SNG_ID}, hydrated)
			} else {
				require.ErrorContains(t, err, "no matching tracks found on Deezer")
				assert.Empty(t, hydrated)
			}
			assert.Contains(t, queries, "Paco Versailles "+track.Title)
		})
	}
}

func TestSearchTrackOnDeezerUsesValidatedStructuredMatch(t *testing.T) {
	track := &models.Track{Title: "Structured match", Artists: []models.Artist{{Name: "Test Artist"}}, DurationMs: 180000}
	var queries []string
	mockSpotifyMatchRequests(t, func(req *http.Request) any {
		var body map[string]any
		require.NoError(t, json.NewDecoder(req.Body).Decode(&body))
		if req.URL.Query().Get("method") == "song.getData" {
			assert.Equal(t, "9000000100", body["sng_id"])
			return spotifyMatchResponse(map[string]any{"SNG_ID": "9000000100"})
		}
		query, _ := body["query"].(string)
		queries = append(queries, query)
		return spotifyMatchResponse(map[string]any{"TRACK": map[string]any{"data": []any{
			map[string]any{"SNG_ID": "wrong-artist", "SNG_TITLE": track.Title, "ART_NAME": "Cover Artist", "DURATION": 180},
			map[string]any{"SNG_ID": "9000000100", "SNG_TITLE": track.Title, "ART_NAME": "Test Artist", "DURATION": 180},
		}}})
	})

	matched, err := SearchTrackOnDeezer(track)
	require.NoError(t, err)
	assert.Equal(t, "9000000100", matched.SNG_ID)
	assert.Equal(t, []string{"artist:'Test Artist' track:'Structured match'"}, queries)
}

func TestSearchTrackOnDeezerPreservesSearchError(t *testing.T) {
	mockSpotifyMatchRequests(t, func(req *http.Request) any {
		return map[string]any{"error": "SEARCH_UNAVAILABLE"}
	})

	_, err := SearchTrackOnDeezer(&models.Track{Title: "Search service failure"})
	require.ErrorContains(t, err, "failed to search for track: API error: SEARCH_UNAVAILABLE")
}

// "Deezer does not have it" and "Deezer could not be asked" are different
// answers. Only the first one is ErrNoMatch.
func TestSearchTrackOnDeezerTellsNoMatchFromAFailedSearch(t *testing.T) {
	mockSpotifyMatchRequests(t, func(req *http.Request) any {
		return spotifyMatchResponse(map[string]any{"TRACK": map[string]any{"data": []any{}}})
	})
	_, err := SearchTrackOnDeezer(&models.Track{Title: "Nobody has this", Artists: []models.Artist{{Name: "Nobody"}}})
	require.ErrorIs(t, err, ErrNoMatch)
	require.ErrorContains(t, err, "no matching tracks found on Deezer")

	mockSpotifyMatchRequests(t, func(req *http.Request) any {
		return map[string]any{"error": "SEARCH_UNAVAILABLE"}
	})
	_, err = SearchTrackOnDeezer(&models.Track{Title: "Search service failure"})
	require.Error(t, err)
	require.NotErrorIs(t, err, ErrNoMatch)
}

func TestSearchTrackOnDeezerRejectsNil(t *testing.T) {
	_, err := SearchTrackOnDeezer(nil)
	require.ErrorContains(t, err, "cannot search for nil track")
}
