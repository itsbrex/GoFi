package livetest

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestDisabledByDefaultEvenWithASessionExported(t *testing.T) {
	t.Setenv(EnvVar, "")
	t.Setenv("DEEZER_ARL", "session-from-the-shell")

	assert.False(t, Enabled())
	assert.Empty(t, DeezerARL())
}

func TestOnlyTheExactValueOneEnables(t *testing.T) {
	for value, want := range map[string]bool{"1": true, "0": false, "true": false, "yes": false, " 1": false} {
		t.Setenv(EnvVar, value)
		assert.Equal(t, want, Enabled(), "GOFI_LIVE_TESTS=%q", value)
	}
}

func TestDeezerARLIsTrimmedWhenEnabled(t *testing.T) {
	t.Setenv(EnvVar, "1")
	t.Setenv("DEEZER_ARL", "  session-value\n")

	assert.Equal(t, "session-value", DeezerARL())
}

func TestRequireSkipsWhenDisabled(t *testing.T) {
	t.Setenv(EnvVar, "")

	assert.True(t, skips(t, Require))
	assert.True(t, skips(t, RequireDeezer))
}

func TestRequireRunsWhenEnabled(t *testing.T) {
	t.Setenv(EnvVar, "1")
	t.Setenv("DEEZER_ARL", "session-value")

	assert.False(t, skips(t, Require))
	assert.False(t, skips(t, RequireDeezer))
}

func TestRequireDeezerSkipsWithoutASession(t *testing.T) {
	t.Setenv(EnvVar, "1")
	t.Setenv("DEEZER_ARL", "")

	assert.False(t, skips(t, Require))
	assert.True(t, skips(t, RequireDeezer))
}

// skips runs gate in a subtest and reports whether the gate skipped it.
func skips(t *testing.T, gate func(testing.TB)) bool {
	t.Helper()
	skipped := false
	t.Run("gate", func(t *testing.T) {
		defer func() { skipped = t.Skipped() }()
		gate(t)
	})
	return skipped
}
