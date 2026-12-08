package cmd

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/d-fi/GoFi/types"
	"github.com/stretchr/testify/require"
	"github.com/vbauerster/mpb/v8"
)

// The folder of a download is named after an artist, an album or a playlist.
// That name comes from the provider, and anyone can name a public playlist.
func TestANameFromTheProviderNeverLeadsOutOfTheChosenFolder(t *testing.T) {
	base := filepath.Join(t.TempDir(), "Music")
	for name, want := range map[string]string{
		"Abbey Road":                 filepath.Join(base, "Abbey Road"),
		"AC/DC":                      filepath.Join(base, "AC", "DC"), // As before: a folder in a folder.
		"":                           base,
		"..":                         base,
		"../../Library/LaunchAgents": filepath.Join(base, "_.._Library_LaunchAgents"),
		"up/../../and out":           filepath.Join(base, "up_.._.._and out"),
	} {
		t.Run(name, func(t *testing.T) {
			var dir string
			fake := &fakeBatch{}
			fetch := func(ctx context.Context, track types.TrackType, into string, quality int, bar *mpb.Bar) (trackResult, error) {
				dir = into
				return fake.fetchTrack(ctx, track, into, quality, bar)
			}

			newRun("https://www.deezer.com/playlist/1", 9).downloadBatch(context.Background(), fake.jobs(1), base, name, 9, 1, fetch)

			require.Equal(t, want, dir)
			require.True(t, dir == base || strings.HasPrefix(dir, base+string(filepath.Separator)), "it leads to %s", dir)
		})
	}
}
