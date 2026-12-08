package companion

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type Source struct {
	Service string `json:"service"`
	Kind    string `json:"kind"`
	ID      string `json:"id"`
	URL     string `json:"url"`
}
type Track struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Artist   string `json:"artist"`
	ISRC     string `json:"isrc,omitempty"`
	Duration int    `json:"duration"`
}
type Preview struct {
	Source Source    `json:"source"`
	Title  string    `json:"title"`
	Artist string    `json:"artist"`
	Cover  string    `json:"cover,omitempty"`
	Tracks []Track   `json:"tracks"`
	Total  int       `json:"total"`
	At     time.Time `json:"at"`
}

func parseSource(raw string) (Source, error) {
	u, e := url.Parse(strings.TrimSpace(raw))
	if e != nil || u.Scheme != "https" || u.User != nil || (u.Port() != "" && u.Port() != "443") || u.RawPath != "" {
		return Source{}, errors.New("Paste a full HTTPS Spotify or Deezer track, album, or playlist link.")
	}
	var service string
	var re *regexp.Regexp
	switch u.Hostname() {
	case "open.spotify.com":
		service = "spotify"
		re = regexp.MustCompile(`^/(?:intl-[a-z]{2}/)?(track|album|playlist)/([A-Za-z0-9]+)$`)
	case "www.deezer.com", "deezer.com":
		service = "deezer"
		re = regexp.MustCompile(`^/(?:[a-z]{2}/)?(track|album|playlist)/([0-9]+)$`)
	default:
		return Source{}, errors.New("Use a link from open.spotify.com or deezer.com.")
	}
	m := re.FindStringSubmatch(strings.TrimSuffix(u.Path, "/"))
	if m == nil {
		return Source{}, errors.New("This link is not a supported track, album, or playlist.")
	}
	u.RawQuery = ""
	u.Fragment = ""
	u.Host = u.Hostname()
	u.Path = "/" + m[1] + "/" + m[2]
	return Source{service, m[1], m[2], u.String()}, nil
}

func curlJSON(ctx context.Context, target, token string) (map[string]any, error) {
	u, e := url.Parse(target)
	if e != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || (u.Host != "api.spotify.com" && u.Host != "api.deezer.com") {
		return nil, errProvider
	}
	if strings.ContainsAny(token, "\r\n\"") {
		return nil, errProvider
	}
	cmd := exec.CommandContext(ctx, "/usr/bin/curl", "--disable", "--silent", "--show-error", "--connect-timeout", "5", "--max-time", "20", "--max-filesize", "8388608", "--proto", "=https", "--config", "-", "--write-out", "\n%{http_code}", target)
	config := ""
	if token != "" {
		config = "header = \"Authorization: Bearer " + token + "\"\n"
	}
	cmd.Stdin = strings.NewReader(config)
	b, e := cmd.Output()
	if e != nil {
		return nil, errProvider
	}
	i := strings.LastIndexByte(string(b), '\n')
	if i < 0 {
		return nil, errProvider
	}
	status, _ := strconv.Atoi(string(b[i+1:]))
	if status < 200 || status >= 300 {
		return nil, providerError(status)
	}
	var data map[string]any
	if json.Unmarshal(b[:i], &data) != nil {
		return nil, errProvider
	}
	if data["error"] != nil {
		return nil, errors.New("Provider could not return this item. It may be private or unavailable.")
	}
	return data, nil
}
func str(m map[string]any, k string) string         { v, _ := m[k].(string); return v }
func obj(m map[string]any, k string) map[string]any { v, _ := m[k].(map[string]any); return v }
func arr(m map[string]any, k string) []any          { v, _ := m[k].([]any); return v }
func number(m map[string]any, k string) int         { v, _ := m[k].(float64); return int(v) }
func itemID(m map[string]any) string {
	if x := str(m, "id"); x != "" {
		return x
	}
	return strconv.Itoa(number(m, "id"))
}
func imageURL(m map[string]any) string {
	a := arr(m, "images")
	if len(a) > 0 {
		if v, ok := a[0].(map[string]any); ok {
			return safeCover(str(v, "url"))
		}
	}
	for _, k := range []string{"cover_xl", "cover_big", "picture_xl", "picture_big"} {
		if v := str(m, k); v != "" {
			return safeCover(v)
		}
	}
	return ""
}
func safeCover(raw string) string {
	u, e := url.Parse(raw)
	if e != nil || u.Scheme != "https" || u.User != nil {
		return ""
	}
	if u.Host == "i.scdn.co" || u.Host == "cdn-images.dzcdn.net" || u.Host == "e-cdns-images.dzcdn.net" {
		return raw
	}
	return ""
}
func artists(m map[string]any) string {
	var names []string
	for _, v := range arr(m, "artists") {
		if a, ok := v.(map[string]any); ok {
			names = append(names, str(a, "name"))
		}
	}
	return strings.Join(names, ", ")
}
func spotifyTrack(m map[string]any) Track {
	return Track{itemID(m), str(m, "name"), artists(m), str(obj(m, "external_ids"), "isrc"), number(m, "duration_ms") / 1000}
}
func deezerTrack(m map[string]any) Track {
	return Track{itemID(m), str(m, "title"), str(obj(m, "artist"), "name"), str(m, "isrc"), number(m, "duration")}
}

// spotifyAccess reads the access token gofi keeps for Spotify.
func spotifyAccess() (string, error) {
	home, _ := os.UserHomeDir()
	b, e := os.ReadFile(filepath.Join(home, ".config/gofi/spotify_token.json"))
	var t struct {
		Access string `json:"access_token"`
	}
	if e != nil || json.Unmarshal(b, &t) != nil || t.Access == "" {
		return "", errProvider
	}
	return t.Access, nil
}

// providerWait refuses a preview while the wait for its provider runs. It
// says why the provider waits and when the wait is over.
// never is the refusal of an item that this service does not take as it is:
// looking it up again gives the same answer.
type never string

func (e never) Error() string { return string(e) }

type providerWait struct {
	text  string
	until time.Time
}

func (e *providerWait) Error() string { return e.text }

// waitOf returns the wait that runs for a provider at this moment, or nil. A
// missing sign-in is no such wait: Spotify previews say so themselves, and
// Deezer's catalogue is read without a session.
func (s *Server) waitOf(name string) *providerWait {
	s.authMu.Lock()
	defer s.authMu.Unlock()
	g := s.gates[name]
	if g == nil || g.mode != "retry" || !g.next.After(s.now()) {
		return nil
	}
	return &providerWait{heldMessage(g, name), g.next}
}

func (s *Server) preview(ctx context.Context, raw string) (Preview, error) {
	source, e := parseSource(raw)
	if e != nil {
		return Preview{}, e
	}
	s.mu.Lock()
	cached, ok := s.previews[source.URL]
	s.mu.Unlock()
	if ok && time.Since(cached.At) < 10*time.Minute {
		return cached, nil
	}
	p := Preview{Source: source, Tracks: []Track{}, At: time.Now()}
	// While this provider's wait runs, nothing asks it. The page previews by
	// itself for a download it holds, so this is asked for without the person.
	if wait := s.waitOf(source.Service); wait != nil {
		return p, wait
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	if source.Service == "spotify" {
		// Right after a start the first sign-in check has not answered yet:
		// wait for it instead of reporting a problem that is not one.
		if !authenticated(s.waitAuth(ctx, 8*time.Second), "spotify") {
			return p, errors.New("Spotify needs attention. Open Connections and check your session.")
		}
		access, e := spotifyAccess()
		if e != nil {
			return p, e
		}
		renewed := false
		get := func(target string) (map[string]any, error) {
			d, e := s.getJSON(ctx, target, access)
			if !errors.Is(e, errUnauthorized) || renewed {
				return d, e
			}
			// The short-lived access token ran out. One check renews the
			// stored token; then the request is made once more.
			renewed = true
			s.checkAuth(ctx, []string{"spotify"}, checkPlain)
			if fresh, e := spotifyAccess(); e == nil {
				access = fresh
			}
			return s.getJSON(ctx, target, access)
		}
		d, e := get("https://api.spotify.com/v1/" + source.Kind + "s/" + source.ID)
		if e != nil {
			return p, e
		}
		p.Title = str(d, "name")
		p.Cover = imageURL(d)
		p.Artist = artists(d)
		if source.Kind == "track" {
			p.Tracks = []Track{spotifyTrack(d)}
			p.Cover = imageURL(obj(d, "album"))
			p.Total = 1
		} else {
			page := obj(d, "tracks")
			if source.Kind == "playlist" {
				p.Artist = str(obj(d, "owner"), "display_name")
			}
			p.Total = number(page, "total")
			for page != nil {
				for _, v := range arr(page, "items") {
					m, ok := v.(map[string]any)
					if !ok {
						continue
					}
					if source.Kind == "playlist" {
						m = obj(m, "track")
						if m == nil {
							m = obj(v.(map[string]any), "item")
						}
					}
					if m == nil || str(m, "type") == "episode" || m["is_local"] == true {
						continue
					}
					p.Tracks = append(p.Tracks, spotifyTrack(m))
				}
				if len(p.Tracks) > 2000 {
					return p, never("Use a collection with at most 2,000 tracks.")
				}
				next := str(page, "next")
				if next == "" {
					break
				}
				page, e = get(next)
				if e != nil {
					return p, e
				}
			}
		}
	} else {
		d, e := s.getJSON(ctx, "https://api.deezer.com/"+source.Kind+"/"+source.ID, "")
		if e != nil {
			return p, e
		}
		p.Title = str(d, "title")
		p.Artist = str(obj(d, "artist"), "name")
		p.Cover = imageURL(d)
		if source.Kind == "track" {
			p.Tracks = []Track{deezerTrack(d)}
			p.Cover = imageURL(obj(d, "album"))
			p.Total = 1
		} else {
			if source.Kind == "playlist" {
				p.Artist = str(obj(d, "creator"), "name")
			}
			p.Total = number(d, "nb_tracks")
			page := obj(d, "tracks")
			for page != nil {
				for _, v := range arr(page, "data") {
					if m, ok := v.(map[string]any); ok {
						p.Tracks = append(p.Tracks, deezerTrack(m))
					}
				}
				if len(p.Tracks) > 2000 {
					return p, never("Use a collection with at most 2,000 tracks.")
				}
				next := str(page, "next")
				if next == "" {
					break
				}
				next = strings.Replace(next, "http://api.deezer.com/", "https://api.deezer.com/", 1)
				page, e = s.getJSON(ctx, next, "")
				if e != nil {
					return p, e
				}
			}
		}
	}
	if len(p.Tracks) == 0 {
		return p, never("No downloadable tracks found in this item.")
	}
	if p.Total == 0 {
		p.Total = len(p.Tracks)
	}
	if p.Total != len(p.Tracks) {
		return p, never("Provider returned an incomplete collection or unsupported items. Use individual track links.")
	}
	s.mu.Lock()
	if len(s.previews) > 100 {
		s.previews = map[string]Preview{}
	}
	s.previews[source.URL] = p
	s.mu.Unlock()
	return p, nil
}
