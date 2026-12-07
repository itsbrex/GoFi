package cmd

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// What the environment sets wins over every file. A session that is saved to
// a file is therefore not used while the shell still exports another one, and
// the command that saved it has to say so.
func TestASessionSetInTheShellIsNamedWhenItWinsOverTheSavedOne(t *testing.T) {
	old, fresh := strings.Repeat("a", 120), strings.Repeat("b", 120)

	notice := shellSessionNotice(old, "", fresh)

	require.Contains(t, notice, "DEEZER_ARL")
	require.Contains(t, notice, "unset DEEZER_ARL", "the notice says what to do")
	assert.NotContains(t, notice, old, "a session is a secret")
	assert.NotContains(t, notice, fresh, "a session is a secret")
}

func TestNothingIsSaidWhenTheSavedSessionIsTheOneInUse(t *testing.T) {
	old, fresh := strings.Repeat("a", 120), strings.Repeat("b", 120)

	assert.Empty(t, shellSessionNotice("", "", fresh), "no session was set before")
	assert.Empty(t, shellSessionNotice(old, "/music/.env", fresh), "the old session came from a file, and the file was just written")
	assert.Empty(t, shellSessionNotice(fresh, "", fresh), "the shell exports the same session")
	assert.Empty(t, shellSessionNotice(" "+fresh+"\r\n", "", fresh), "a space or a line end around the same session is no difference")
}
