package cmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/d-fi/GoFi/internal/auth"
	"github.com/d-fi/GoFi/internal/failure"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Where a refreshed session is saved. The old code always wrote ./.env, so
// running `gofi auth deezer` from another folder left the real file stale.
func TestResolveEnvTarget(t *testing.T) {
	dir := t.TempDir()
	here := filepath.Join(dir, "here", ".env")
	repo := filepath.Join(dir, "repo", ".env")
	for _, path := range []string{here, repo} {
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	}
	write := func(path string) { require.NoError(t, os.WriteFile(path, []byte("X=1\n"), 0o600)) }
	candidates := []string{here, repo}
	explicit := filepath.Join(dir, "elsewhere", "session.env")

	t.Run("an explicit flag wins over everything", func(t *testing.T) {
		assert.Equal(t, explicit, resolveEnvTarget(explicit, filepath.Join(dir, "from-env"), repo, candidates))
	})
	t.Run("then GOFI_ENV_FILE", func(t *testing.T) {
		assert.Equal(t, filepath.Join(dir, "from-env"), resolveEnvTarget("", filepath.Join(dir, "from-env"), repo, candidates))
	})
	t.Run("then the file the session was loaded from", func(t *testing.T) {
		assert.Equal(t, repo, resolveEnvTarget("", "", repo, candidates), "running from another folder must still update the file that is used")
	})
	t.Run("then the first environment file that exists", func(t *testing.T) {
		write(repo)
		assert.Equal(t, repo, resolveEnvTarget("", "", "", candidates))
		write(here)
		assert.Equal(t, here, resolveEnvTarget("", "", "", candidates))
	})
	t.Run("and a new file in the current folder when there is none", func(t *testing.T) {
		empty := []string{filepath.Join(dir, "new", ".env"), filepath.Join(dir, "other", ".env")}
		assert.Equal(t, empty[0], resolveEnvTarget("", "", "", empty))
	})
	t.Run("relative paths become absolute", func(t *testing.T) {
		got := resolveEnvTarget("session.env", "", "", candidates)
		assert.True(t, filepath.IsAbs(got), got)
		assert.Equal(t, "session.env", filepath.Base(got))
	})
}

func TestLoadEnvFileAtRecordsWhereAValueCameFrom(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	require.NoError(t, os.WriteFile(path, []byte("GOFI_TEST_SOURCE_A=from-file\nGOFI_TEST_SOURCE_B=from-file\n"), 0o600))
	t.Setenv("GOFI_TEST_SOURCE_B", "from-the-caller")
	require.NoError(t, os.Unsetenv("GOFI_TEST_SOURCE_A"))
	t.Cleanup(func() {
		_ = os.Unsetenv("GOFI_TEST_SOURCE_A")
		delete(envSources, "GOFI_TEST_SOURCE_A")
	})

	require.NoError(t, loadEnvFileAt(path))

	assert.Equal(t, path, envSources["GOFI_TEST_SOURCE_A"])
	assert.NotContains(t, envSources, "GOFI_TEST_SOURCE_B", "a value the caller exported did not come from the file")
}

func TestAuthDeezerOffersTheEnvFileFlag(t *testing.T) {
	require.NotNil(t, authDeezerCmd.Flags().Lookup("env-file"), "wrappers detect this flag in `gofi auth deezer --help`")
}

func TestAKeychainThatNeedsAPersonIsNotANetworkError(t *testing.T) {
	assert.Equal(t, failure.Interactive, failure.Classify(auth.ErrInteractiveRequired))
	assert.Equal(t, failure.ExitAuthRequired, exitCodeFor(auth.ErrInteractiveRequired), "it needs a person, like a sign-in does")
}
