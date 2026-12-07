// Package livetest decides whether a test may contact a real music provider.
//
// Tests are offline by default. Set GOFI_LIVE_TESTS=1 to opt in. A Deezer
// session is then read from DEEZER_ARL only: nothing here reads browser data,
// and an exported session alone never makes a test go live.
package livetest

import (
	"os"
	"strings"
	"testing"
)

// EnvVar is the switch that turns live provider tests on.
const EnvVar = "GOFI_LIVE_TESTS"

// Enabled reports whether live provider tests were requested.
func Enabled() bool {
	return os.Getenv(EnvVar) == "1"
}

// DeezerARL returns the Deezer session for live tests, or "" when live tests
// are off or no session is set.
func DeezerARL() string {
	if !Enabled() {
		return ""
	}
	return strings.TrimSpace(os.Getenv("DEEZER_ARL"))
}

// Require skips the test unless live provider tests are enabled.
func Require(t testing.TB) {
	t.Helper()
	if !Enabled() {
		t.Skip("live provider test; set " + EnvVar + "=1 to run it")
	}
}

// RequireDeezer skips the test unless live tests are enabled and a Deezer
// session is set.
func RequireDeezer(t testing.TB) {
	t.Helper()
	Require(t)
	if DeezerARL() == "" {
		t.Skip("live Deezer test; set DEEZER_ARL to run it")
	}
}
