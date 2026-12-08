package redact

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
)

func TestALinkKeepsOnlyWhatIsSafeToShow(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"a Deezer API call keeps its path and loses its query",
			`Get "https://www.deezer.com/ajax/gw-light.php?api_key=K&sid=SESSION": dial tcp: i/o timeout`,
			`Get "https://www.deezer.com/ajax/gw-light.php?…": dial tcp: i/o timeout`},
		{"a media link keeps only its host",
			`Head "https://cdnt-proxy-b.dzcdn.net/api/1/TOKEN?hdnea=exp=1~hmac=SIGNATURE": EOF`,
			`Head "https://cdnt-proxy-b.dzcdn.net/…": EOF`},
		{"a link with nothing to hide stays", "see https://api.deezer.com/1.0/track/3135556 now", "see https://api.deezer.com/1.0/track/3135556 now"},
		{"a bare host stays", "https://media.deezer.com", "https://media.deezer.com"},
		{"a Spotify API call keeps its path", "https://api.spotify.com/v1/tracks/abc?market=US", "https://api.spotify.com/v1/tracks/abc?…"},
		{"any other host keeps only its name", "http://127.0.0.1:8888/callback?code=SECRET&state=S", "http://127.0.0.1:8888/…"},
		{"a name and password in a link go", "https://user:SECRET@www.deezer.com/x", "https://www.deezer.com/x"},
		{"the part after # goes", "https://www.deezer.com/a#SECRET", "https://www.deezer.com/a"},
		{"two links in one text", "a https://x.example/p?q=1 b https://www.deezer.com/a?sid=2 c", "a https://x.example/… b https://www.deezer.com/a?… c"},
		{"a host that only looks like Deezer keeps only its name", "https://deezer.com.example/secret/path", "https://deezer.com.example/…"},
		{"a host that only ends like Deezer keeps only its name", "https://notdeezer.com/secret/path?sid=1", "https://notdeezer.com/…"},
		{"a query alone leaves a mark that something was cut", "https://cdn.example?hdnea=SECRET", "https://cdn.example/…"},
		{"text without a link is not changed", "disk full: 12 of 30 tracks", "disk full: 12 of 30 tracks"},
	} {
		if got := Text(c.in); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, got, c.want)
		}
	}
}

func TestAnErrorLosesTheSecretPartsOfItsLinkAndKeepsItsKind(t *testing.T) {
	failed := &url.Error{Op: "Get", URL: "https://www.deezer.com/ajax/gw-light.php?sid=SESSION", Err: context.DeadlineExceeded}
	if got := Error(failed); got != error(failed) {
		t.Fatal("the error is another value now: callers that compare it would miss it")
	}
	// Whoever wraps it afterwards gets the short link in the text.
	wrapped := fmt.Errorf("could not ask: %w", failed)
	if strings.Contains(wrapped.Error(), "SESSION") || !strings.Contains(wrapped.Error(), "https://www.deezer.com/ajax/gw-light.php") {
		t.Fatalf("text: %s", wrapped)
	}
	var link *url.Error
	if !errors.Is(wrapped, context.DeadlineExceeded) || !errors.As(wrapped, &link) || link.Op != "Get" {
		t.Fatalf("the kind of the error is lost: %#v", wrapped)
	}
	// An error that wraps the failed request is cut down as well.
	inside := &url.Error{Op: "Head", URL: "https://cdnt-proxy-b.dzcdn.net/api/1/TOKEN", Err: context.Canceled}
	_ = Error(&outer{inside})
	if strings.Contains(inside.Error(), "TOKEN") {
		t.Fatalf("text: %s", inside)
	}
	plain := errors.New("plain")
	if Error(nil) != nil || Error(plain) != plain {
		t.Fatal("an error without a link must come back as it is")
	}
}

type outer struct{ err error }

func (o *outer) Error() string { return "outer: " + o.err.Error() }
func (o *outer) Unwrap() error { return o.err }
