package cmd

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/d-fi/GoFi/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeTrackFile(t *testing.T, path, content string) string {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
	return path
}

// library builds a music folder with count tracks spread over nested folders.
func library(t *testing.T, root string, count int) {
	t.Helper()
	for i := range count {
		writeTrackFile(t, filepath.Join(root, fmt.Sprintf("Artist %02d", i%20), fmt.Sprintf("Album %d", i%7), fmt.Sprintf("Artist %02d - Track %04d.flac", i%20, i)), "audio")
	}
}

// PB4: the old code walked every search root once per track.
func TestExistingIndexWalksEachRootOnceForManyLookups(t *testing.T) {
	rootA, rootB := filepath.Join(t.TempDir(), "a"), filepath.Join(t.TempDir(), "b")
	library(t, rootA, 300)
	library(t, rootB, 50)
	roots := []string{rootA, rootB}
	destination := filepath.Join(t.TempDir(), "playlist")
	index := newExistingIndex()

	for i := range 100 {
		filename := fmt.Sprintf("Artist %02d - Track %04d.flac", i%20, i*4) // some exist, some do not
		got, err := index.find(filepath.Join(destination, filename), filename, roots)
		require.NoError(t, err)
		want, err := findExistingTrackFile(filepath.Join(destination, filename), filename, roots)
		require.NoError(t, err)
		require.Equal(t, want, got, "the index must answer exactly like a fresh walk for %s", filename)
	}

	assert.Equal(t, len(roots), index.walks(), "100 lookups must cost one walk per root, not one per track")
}

func TestExistingIndexMatchesNamesWithoutRegardToCase(t *testing.T) {
	root := t.TempDir()
	stored := writeTrackFile(t, filepath.Join(root, "Tracks", "Björk - Jóga.flac"), "audio")
	index := newExistingIndex()

	found, err := index.find(filepath.Join(t.TempDir(), "x.flac"), "BJÖRK - JÓGA.FLAC", []string{root})

	require.NoError(t, err)
	assert.Equal(t, stored, found)
}

func TestExistingIndexChecksACandidateWhenItIsUsed(t *testing.T) {
	root := t.TempDir()
	filename := "Artist - Track.flac"
	removed := writeTrackFile(t, filepath.Join(root, "a", filename), "audio")
	writeTrackFile(t, filepath.Join(root, "b", filename), "") // empty: not a track
	valid := writeTrackFile(t, filepath.Join(root, "c", filename), "audio")
	destination := writeTrackFile(t, filepath.Join(root, "d", filename), "audio")
	index := newExistingIndex()
	_, err := index.find(destination, "warm-up.flac", []string{root}) // builds the index
	require.NoError(t, err)
	require.NoError(t, os.Remove(removed)) // changed after the walk

	found, err := index.find(destination, filename, []string{root})

	require.NoError(t, err)
	assert.Equal(t, valid, found, "a vanished file, an empty file and the destination itself are skipped")
	assert.Equal(t, 1, index.walks())
}

func TestExistingIndexSkipsARootThatIsNotAFolder(t *testing.T) {
	root := t.TempDir()
	valid := writeTrackFile(t, filepath.Join(root, "Artist - Track.flac"), "audio")
	notAFolder := writeTrackFile(t, filepath.Join(t.TempDir(), "file"), "x")
	index := newExistingIndex()

	found, err := index.find(filepath.Join(t.TempDir(), "x.flac"), "Artist - Track.flac", []string{filepath.Join(root, "missing"), notAFolder, root})

	require.NoError(t, err)
	assert.Equal(t, valid, found)
}

func TestExistingIndexIsSharedSafelyByWorkers(t *testing.T) {
	root := t.TempDir()
	library(t, root, 200)
	index := newExistingIndex()
	destination := t.TempDir()

	var group sync.WaitGroup
	for worker := range 10 {
		group.Go(func() {
			for i := range 20 {
				filename := fmt.Sprintf("Artist %02d - Track %04d.flac", (worker*20+i)%20, worker*20+i)
				found, err := index.find(filepath.Join(destination, filename), filename, []string{root})
				if err != nil || found == "" {
					t.Errorf("find(%s) = %q, %v", filename, found, err)
				}
			}
		})
	}
	group.Wait()

	assert.Equal(t, 1, index.walks())
}

func TestRunLinksEveryTrackThroughOneIndex(t *testing.T) {
	withSymlinkGlobals(t, func(tmp string) {
		symlinkExisting = true
		trackOutputPath = filepath.Join(tmp, "tracks")
		library(t, trackOutputPath, 40)
		destination := filepath.Join(tmp, "playlist")
		r := newRun("https://www.deezer.com/playlist/1", 9)

		walksAfterFirstTrack := 0
		for i := range 10 {
			track := types.TrackType{SongType: types.SongType{SNG_ID: fmt.Sprint(i), SNG_TITLE: fmt.Sprintf("Track %04d", i), ART_NAME: fmt.Sprintf("Artist %02d", i%20)}}
			result, err := r.fetchTrack(context.Background(), track, destination, 9, nil)
			require.NoError(t, err)
			require.Equal(t, outcomeLinked, result.Outcome)
			if i == 0 {
				walksAfterFirstTrack = r.index.walks()
			}
		}

		// The search covers the destination folder and the track folder: two walks in all.
		assert.LessOrEqual(t, walksAfterFirstTrack, len(defaultOutputSearchRoots(destination)))
		assert.Equal(t, walksAfterFirstTrack, r.index.walks(), "the nine later tracks must not walk any folder again")
	})
}

// A measurement, not a routine test: 100 new tracks against a 40,000-file
// library, the old way (one walk per track) and through the index. Run it with
//
//	GOFI_MEASURE=1 go test -run TestMeasureIndexAgainstRepeatedWalks -v ./cmd/gofi/cmd/
func TestMeasureIndexAgainstRepeatedWalks(t *testing.T) {
	if os.Getenv("GOFI_MEASURE") != "1" {
		t.Skip("measurement only; set GOFI_MEASURE=1 to run it")
	}
	root := t.TempDir()
	for i := range 40000 {
		dir := filepath.Join(root, fmt.Sprintf("Artist %03d", i%400), fmt.Sprintf("Album %d", i%9))
		if i < 3600 {
			require.NoError(t, os.MkdirAll(dir, 0o755))
		}
		require.NoError(t, os.WriteFile(filepath.Join(dir, fmt.Sprintf("Artist %03d - Track %05d.flac", i%400, i)), []byte("a"), 0o644))
	}
	destination := t.TempDir()
	names := make([]string, 100)
	for i := range names {
		names[i] = fmt.Sprintf("Artist 000 - New Track %03d.flac", i) // not in the library: the worst case, a full scan
	}

	started := time.Now()
	for _, name := range names {
		_, err := findExistingTrackFile(filepath.Join(destination, name), name, []string{root})
		require.NoError(t, err)
	}
	repeated := time.Since(started)

	index := newExistingIndex()
	started = time.Now()
	for _, name := range names {
		_, err := index.find(filepath.Join(destination, name), name, []string{root})
		require.NoError(t, err)
	}
	indexed := time.Since(started)

	t.Logf("PB4: 100 lookups in a 40,000-file root: one walk per track %s (100 walks), shared index %s (%d walk): %.0fx faster",
		repeated.Round(time.Millisecond), indexed.Round(time.Millisecond), index.walks(), float64(repeated)/float64(indexed))
	assert.Equal(t, 1, index.walks())
	assert.Greater(t, float64(repeated)/float64(indexed), 20.0, "the target is at least 20 times less wall time")
}

// PB3: the first transfer must not wait for every lookup of the album.
func TestBatchStartsTransferringBeforeAllLookupsAreDone(t *testing.T) {
	const tracks, lookupDelay = 50, 100 * time.Millisecond
	started := time.Now()
	var mu sync.Mutex
	var firstTransfer time.Duration
	lookupsBeforeFirstTransfer := -1
	fake := &fakeBatch{lookup: func(context.Context, string) error {
		time.Sleep(lookupDelay)
		return nil
	}}
	fake.fetch = func(context.Context, string) (string, error) {
		mu.Lock()
		if lookupsBeforeFirstTransfer < 0 {
			firstTransfer = time.Since(started)
			fake.mu.Lock()
			lookupsBeforeFirstTransfer = len(fake.resolved)
			fake.mu.Unlock()
		}
		mu.Unlock()
		return outcomeDownloaded, nil
	}
	r := newRun("https://www.deezer.com/album/1", 9)

	r.downloadBatch(context.Background(), fake.jobs(tracks), t.TempDir(), "", 9, 5, fake.fetchTrack)

	assert.Less(t, firstTransfer, 500*time.Millisecond, "sequential lookups would take %s before the first byte", tracks*lookupDelay)
	assert.LessOrEqual(t, lookupsBeforeFirstTransfer, 5, "only the workers' own lookups may come before the first transfer")
	assert.Len(t, r.result.Tracks, tracks)
}
