// Package redact cuts web links down to what is safe to show. The address of
// a Deezer call carries the session id, and the address of an audio file is
// signed: who has it can fetch the file. Neither belongs in a log line, on the
// screen or in a result file.
package redact

import (
	"errors"
	"net/url"
	"regexp"
	"strings"
)

var link = regexp.MustCompile(`https?://[^\s"'<>]+`)

// Text returns text with every link in it cut down. The query, the part
// after "#" and a name or password go. The path stays only for a provider's
// own API host, where it says which call was made and holds no secret.
func Text(text string) string {
	return link.ReplaceAllStringFunc(text, func(found string) string {
		parsed, err := url.Parse(found)
		if err != nil || parsed.Host == "" {
			return "[link]"
		}
		short := parsed.Scheme + "://" + parsed.Host
		if !api(parsed.Hostname()) {
			if parsed.Path != "" && parsed.Path != "/" || parsed.RawQuery != "" {
				short += "/…"
			}
			return short
		}
		short += parsed.EscapedPath()
		if parsed.RawQuery != "" {
			short += "?…"
		}
		return short
	})
}

// api reports whether host is a Deezer or Spotify API host.
func api(host string) bool {
	for _, provider := range []string{"deezer.com", "spotify.com"} {
		if host == provider || strings.HasSuffix(host, "."+provider) {
			return true
		}
	}
	return false
}

// Error cuts down the link that a failed web request carries in its error.
// The error stays the same value, with the same kind: only its text changes.
// Call it where the request failed: an error that was wrapped with a text of
// its own before has that text already.
func Error(err error) error {
	var failed *url.Error
	if errors.As(err, &failed) {
		failed.URL = Text(failed.URL)
	}
	return err
}
