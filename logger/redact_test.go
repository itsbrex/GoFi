package logger

import (
	"bytes"
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

// A link can carry a session id or a signature. No log line shows that part.
func TestNoLogLineShowsTheSecretPartOfALink(t *testing.T) {
	failed := &url.Error{Op: "Get", URL: "https://www.deezer.com/ajax/gw-light.php?api_key=K&sid=SECRET", Err: errors.New("EOF")}
	for name, write := range map[string]func(string, ...any){"debug": Debug, "info": Info, "warn": Warn, "error": Error} {
		var out bytes.Buffer
		saved := log.Logger
		log.Logger = zerolog.New(&out).Level(zerolog.DebugLevel)
		write("media %s failed: %v", "https://cdnt-proxy-b.dzcdn.net/api/1/SECRET?hdnea=SECRET", failed)
		log.Logger = saved
		text := out.String()
		if strings.Contains(text, "SECRET") || !strings.Contains(text, "cdnt-proxy-b.dzcdn.net") || !strings.Contains(text, "gw-light.php") {
			t.Errorf("%s: %s", name, text)
		}
	}
}

// A level that is off formats nothing.
func TestALogLineThatIsNotWrittenIsNotFormatted(t *testing.T) {
	saved := log.Logger
	log.Logger = zerolog.New(&bytes.Buffer{}).Level(zerolog.InfoLevel)
	defer func() { log.Logger = saved }()
	Debug("%v", formatted{t})
}

type formatted struct{ t *testing.T }

func (f formatted) String() string {
	f.t.Error("a debug line was formatted although debug is off")
	return ""
}
