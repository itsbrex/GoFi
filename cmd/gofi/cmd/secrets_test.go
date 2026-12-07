package cmd

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The reason a track failed goes to the screen and into the result file,
// which other programs read and keep. Whatever the error says, the secret
// part of a link in it is shown in neither place.
func TestAFailedTrackShowsNoSecretPartOfALink(t *testing.T) {
	fake := &fakeBatch{fetch: func(context.Context, string) (string, error) {
		return "", errors.New(`media URL did not verify: Head "https://cdnt-proxy-b.dzcdn.net/api/1/SECRET?hdnea=SECRET": EOF after Get "https://www.deezer.com/ajax/gw-light.php?sid=SECRET": EOF`)
	}}
	r := newRun("https://www.deezer.com/track/1", 9)

	read, write, err := os.Pipe()
	require.NoError(t, err)
	out, errOut := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = write, write
	shown := make(chan []byte)
	go func() { text, _ := io.ReadAll(read); shown <- text }()
	r.downloadBatch(context.Background(), fake.jobs(1), t.TempDir(), 9, 1, fake.fetchTrack)
	os.Stdout, os.Stderr = out, errOut
	write.Close()
	screen := string(<-shown)

	r.finish(nil, false)
	path := filepath.Join(t.TempDir(), "result.json")
	require.NoError(t, r.write(path))
	file, err := os.ReadFile(path)
	require.NoError(t, err)

	for place, text := range map[string]string{"the screen": screen, "the result file": string(file)} {
		assert.NotContains(t, text, "SECRET", place)
		assert.Contains(t, text, "cdnt-proxy-b.dzcdn.net", place+" still says which host failed")
		assert.Contains(t, text, "gw-light.php", place+" still says which call failed")
	}
}
