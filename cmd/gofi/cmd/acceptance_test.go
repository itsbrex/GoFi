package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/d-fi/GoFi/internal/failure"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// FI-11, where it starts: the disk fills up in the middle of a batch. The run
// stops, and its result file says why in a word the wrappers read.
func TestFI11ABatchStopsOnAFullDiskAndTheResultFileSaysSo(t *testing.T) {
	for name, full := range map[string]error{"no space left": syscall.ENOSPC, "over the quota": syscall.EDQUOT} {
		t.Run(name, func(t *testing.T) {
			fake := &fakeBatch{fetch: func(_ context.Context, id string) (string, error) {
				if id == "3" {
					return "", fmt.Errorf("audio transfer failed: %w", &os.PathError{Op: "write", Path: "/music/3.flac.part", Err: full})
				}
				return outcomeDownloaded, nil
			}}
			r := newRun("https://www.deezer.com/playlist/1", 9)

			r.downloadBatch(context.Background(), fake.jobs(20), t.TempDir(), "", 9, 1, fake.fetchTrack)
			code := r.finish(nil, false)
			path := filepath.Join(t.TempDir(), "result.json")
			require.NoError(t, r.write(path))

			assert.Equal(t, []string{"1", "2", "3"}, fake.fetched, "no track may start on a full disk")
			assert.Equal(t, map[string]int{outcomeDownloaded: 2, outcomeInterrupted: 18}, outcomes(r), "what is saved stays; the rest is kept for the next run")
			assert.Equal(t, failure.ExitInterrupted, code)
			require.Len(t, r.notices, 1, "the person gets one message, not one per remaining track")
			assert.Contains(t, r.notices[0], "disk is full")
			data, err := os.ReadFile(path)
			require.NoError(t, err)
			var got map[string]any
			require.NoError(t, json.Unmarshal(data, &got))
			assert.Equal(t, "disk_full", got["reason"], "a wrapper must be able to tell a full disk from any other stop")
			assert.Equal(t, "interrupted", got["status"])
			assert.EqualValues(t, failure.ExitInterrupted, got["exit_code"])
		})
	}
}

// Only a full disk is called one.
func TestResultFileNamesNoReasonForAStopThatIsNotAFullDisk(t *testing.T) {
	r := newRun("https://www.deezer.com/track/1", 9)
	r.finish(errNetwork, false)
	path := filepath.Join(t.TempDir(), "result.json")
	require.NoError(t, r.write(path))

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	var got map[string]any
	require.NoError(t, json.Unmarshal(data, &got))
	assert.NotContains(t, got, "reason")
}
