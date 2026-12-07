package safefile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func partFiles(t *testing.T, dir string) []string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(dir, ".*.part"))
	require.NoError(t, err)
	return matches
}

func TestPendingKeepsTheFinalNameEmptyUntilCommit(t *testing.T) {
	final := filepath.Join(t.TempDir(), "Artist - Song.flac")

	pending, err := Create(final)
	require.NoError(t, err)
	_, err = pending.File().WriteString("audio bytes")
	require.NoError(t, err)

	_, err = os.Lstat(final)
	require.ErrorIs(t, err, os.ErrNotExist, "nothing may exist at the final name before Commit")
	require.Len(t, partFiles(t, filepath.Dir(final)), 1)
	assert.Equal(t, filepath.Dir(final), filepath.Dir(pending.Name()), "the temporary file must sit in the destination folder so the rename cannot cross devices")

	require.NoError(t, pending.Commit())

	got, err := os.ReadFile(final)
	require.NoError(t, err)
	assert.Equal(t, "audio bytes", string(got))
	assert.Empty(t, partFiles(t, filepath.Dir(final)))
	// Same permissions as a file written the ordinary way (the umask applies to both).
	reference := filepath.Join(filepath.Dir(final), "reference")
	require.NoError(t, os.WriteFile(reference, nil, 0o644))
	want, err := os.Stat(reference)
	require.NoError(t, err)
	info, err := os.Stat(final)
	require.NoError(t, err)
	assert.Equal(t, want.Mode().Perm(), info.Mode().Perm())
}

func TestCreateWorksForANameNearTheLengthLimit(t *testing.T) {
	final := filepath.Join(t.TempDir(), strings.Repeat("a", 250)+".flac") // 255 bytes: the longest legal name

	pending, err := Create(final)
	require.NoError(t, err)
	_, err = pending.File().WriteString("audio")
	require.NoError(t, err)
	require.NoError(t, pending.Commit())

	got, err := os.ReadFile(final)
	require.NoError(t, err)
	assert.Equal(t, "audio", string(got))
}

func TestPendingDiscardLeavesNothingBehind(t *testing.T) {
	final := filepath.Join(t.TempDir(), "song.flac")
	pending, err := Create(final)
	require.NoError(t, err)
	_, err = pending.File().WriteString("half a song")
	require.NoError(t, err)

	pending.Discard()
	pending.Discard() // safe to call twice

	_, err = os.Lstat(final)
	require.ErrorIs(t, err, os.ErrNotExist)
	assert.Empty(t, partFiles(t, filepath.Dir(final)))
}

func TestDiscardAfterCommitKeepsTheFile(t *testing.T) {
	final := filepath.Join(t.TempDir(), "song.flac")
	pending, err := Create(final)
	require.NoError(t, err)
	_, err = pending.File().WriteString("whole song")
	require.NoError(t, err)
	require.NoError(t, pending.Commit())

	pending.Discard()

	got, err := os.ReadFile(final)
	require.NoError(t, err)
	assert.Equal(t, "whole song", string(got))
}

// A crash between the temporary write and the rename is the same as never
// calling Commit: the final name is either absent or still the old complete file.
func TestUncommittedWriteNeverShortensAnExistingFile(t *testing.T) {
	final := filepath.Join(t.TempDir(), "song.flac")
	require.NoError(t, os.WriteFile(final, []byte("old complete song"), 0o644))

	pending, err := Create(final)
	require.NoError(t, err)
	_, err = pending.File().WriteString("new but unfin")
	require.NoError(t, err)
	// No Commit: the process "crashed" here.

	got, err := os.ReadFile(final)
	require.NoError(t, err)
	assert.Equal(t, "old complete song", string(got))
}

func TestReplaceSwapsTheWholeContentBeforeCommit(t *testing.T) {
	final := filepath.Join(t.TempDir(), "song.flac")
	pending, err := Create(final)
	require.NoError(t, err)
	_, err = pending.File().WriteString("encrypted bytes that are longer than the result")
	require.NoError(t, err)

	require.NoError(t, pending.Replace([]byte("tagged song")))
	require.NoError(t, pending.Commit())

	got, err := os.ReadFile(final)
	require.NoError(t, err)
	assert.Equal(t, "tagged song", string(got))
}

func TestWriteFileReplacesAtomically(t *testing.T) {
	path := filepath.Join(t.TempDir(), "song.flac")
	require.NoError(t, os.WriteFile(path, nil, 0o644))

	require.NoError(t, WriteFile(path, []byte("tagged song")))

	got, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "tagged song", string(got))
	assert.Empty(t, partFiles(t, filepath.Dir(path)))
}

func TestCreateFailsWhenTheFolderIsMissing(t *testing.T) {
	_, err := Create(filepath.Join(t.TempDir(), "missing", "song.flac"))
	require.Error(t, err)
}

func TestSweepStaleRemovesOnlyOldLeftoversOfItsOwn(t *testing.T) {
	dir := t.TempDir()
	old := time.Now().Add(-25 * time.Hour)
	write := func(name string, modified time.Time) string {
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte("x"), 0o644))
		require.NoError(t, os.Chtimes(path, modified, modified))
		return path
	}
	staleOwn := write(".Artist - Song.flac.0123456789ab.part", old)
	freshOwn := write(".Artist - Other.flac.ba9876543210.part", time.Now())
	foreign := write("movie.mkv.part", old)
	hiddenForeign := write(".browser-download.part", old)
	music := write("Artist - Song.flac", old)

	removed, err := SweepStale(dir, 24*time.Hour)
	require.NoError(t, err)

	assert.Equal(t, 1, removed)
	_, err = os.Lstat(staleOwn)
	require.ErrorIs(t, err, os.ErrNotExist)
	for _, kept := range []string{freshOwn, foreign, hiddenForeign, music} {
		_, err = os.Lstat(kept)
		require.NoError(t, err, "%s must be kept", filepath.Base(kept))
	}
}

func TestSweepStaleIgnoresAMissingFolder(t *testing.T) {
	removed, err := SweepStale(filepath.Join(t.TempDir(), "missing"), time.Hour)
	require.NoError(t, err)
	assert.Zero(t, removed)
}

func TestInspect(t *testing.T) {
	dir := t.TempDir()
	complete := filepath.Join(dir, "complete.flac")
	require.NoError(t, os.WriteFile(complete, []byte("audio"), 0o644))
	empty := filepath.Join(dir, "empty.flac")
	require.NoError(t, os.WriteFile(empty, nil, 0o644))
	linkToComplete := filepath.Join(dir, "link-complete.flac")
	require.NoError(t, os.Symlink(complete, linkToComplete))
	dangling := filepath.Join(dir, "dangling.flac")
	require.NoError(t, os.Symlink(filepath.Join(dir, "gone.flac"), dangling))
	linkToEmpty := filepath.Join(dir, "link-empty.flac")
	require.NoError(t, os.Symlink(empty, linkToEmpty))
	folder := filepath.Join(dir, "folder.flac")
	require.NoError(t, os.Mkdir(folder, 0o755))

	tests := map[string]State{
		filepath.Join(dir, "absent.flac"): Absent,
		complete:                          Complete,
		empty:                             Empty,
		linkToComplete:                    Complete,
		dangling:                          Broken,
		linkToEmpty:                       Broken,
		folder:                            Broken,
	}
	for path, want := range tests {
		got, err := Inspect(path)
		require.NoError(t, err, filepath.Base(path))
		assert.Equal(t, want, got, filepath.Base(path))
	}
}

func TestBrokenErrorNamesThePath(t *testing.T) {
	var err error = &BrokenError{Path: "/music/song.flac"}

	var broken *BrokenError
	require.ErrorAs(t, err, &broken)
	assert.Equal(t, "/music/song.flac", broken.Path)
	assert.Contains(t, err.Error(), "/music/song.flac")
}
