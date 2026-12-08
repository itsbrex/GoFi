package cmd

import (
	"context"
	"errors"
	"fmt"
	"net"
	"testing"

	"github.com/d-fi/GoFi/internal/auth"
)

func TestAuthCommandsExposeForceFlags(t *testing.T) {
	tests := []struct {
		name string
		has  bool
	}{
		{name: "spotify", has: spotifyAuthCmd.Flags().Lookup("force") != nil},
		{name: "deezer", has: authDeezerCmd.Flags().Lookup("force") != nil},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if !test.has {
				t.Fatalf("%s auth command is missing --force", test.name)
			}
		})
	}
}

func TestValidateSpotifyAuthFlags(t *testing.T) {
	if err := validateSpotifyAuthFlags(false, false); err != nil {
		t.Fatalf("default flags returned error: %v", err)
	}
	if err := validateSpotifyAuthFlags(true, false); err != nil {
		t.Fatalf("check flag returned error: %v", err)
	}
	if err := validateSpotifyAuthFlags(false, true); err != nil {
		t.Fatalf("force flag returned error: %v", err)
	}
	if err := validateSpotifyAuthFlags(true, true); err == nil {
		t.Fatal("expected --check and --force conflict")
	}
}

func TestResolveDeezerARLUsesOnlyValidatedCredentials(t *testing.T) {
	t.Run("keeps valid configured token", func(t *testing.T) {
		browserCalls := 0
		arl, source, usedExisting, err := resolveDeezerARL(
			false,
			"existing",
			func(candidate string) error { return nil },
			func() (string, string, error) {
				browserCalls++
				return "browser", "comet", nil
			},
		)
		if err != nil || arl != "existing" || source != "configured .env" || !usedExisting {
			t.Fatalf("resolveDeezerARL() = (%q, %q, %t, %v)", arl, source, usedExisting, err)
		}
		if browserCalls != 0 {
			t.Fatalf("browser called %d times, want 0", browserCalls)
		}
	})

	t.Run("replaces rejected configured token", func(t *testing.T) {
		arl, source, usedExisting, err := resolveDeezerARL(
			false,
			"existing",
			func(candidate string) error { return fmt.Errorf("%w: anonymous session", auth.ErrSessionInvalid) },
			func() (string, string, error) { return "browser", "comet", nil },
		)
		if err != nil || arl != "browser" || source != "comet" || usedExisting {
			t.Fatalf("resolveDeezerARL() = (%q, %q, %t, %v)", arl, source, usedExisting, err)
		}
	})

	// A check that could not reach Deezer says nothing about the saved
	// session. It must not trigger a browser search that could replace it.
	unreachable := map[string]error{
		"network down":   &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("network is unreachable")},
		"timeout":        context.DeadlineExceeded,
		"server error":   &auth.CheckStatusError{Status: 503},
		"rate limited":   &auth.CheckStatusError{Status: 429, RetryAfter: "600"},
		"not JSON":       errors.New("decode Deezer ARL validation response: unexpected end of JSON input"),
		"firewall block": errors.New("validate Deezer ARL: operation not permitted"),
	}
	for name, checkErr := range unreachable {
		t.Run("keeps the saved session when the check fails: "+name, func(t *testing.T) {
			browserCalls := 0
			arl, _, usedExisting, err := resolveDeezerARL(
				false,
				"existing",
				func(candidate string) error { return checkErr },
				func() (string, string, error) {
					browserCalls++
					return "browser", "comet", nil
				},
			)
			if !errors.Is(err, checkErr) {
				t.Fatalf("error = %v, want it to wrap %v", err, checkErr)
			}
			if errors.Is(err, auth.ErrSessionInvalid) {
				t.Fatalf("error = %v must not call the session invalid", err)
			}
			if arl != "" || usedExisting {
				t.Fatalf("resolveDeezerARL() returned (%q, %t); nothing may be offered for saving", arl, usedExisting)
			}
			if browserCalls != 0 {
				t.Fatalf("browser searched %d times; a good session could have been replaced", browserCalls)
			}
		})
	}

	t.Run("force bypasses configured token", func(t *testing.T) {
		validationCalls := 0
		arl, source, usedExisting, err := resolveDeezerARL(
			true,
			"existing",
			func(candidate string) error {
				validationCalls++
				return nil
			},
			func() (string, string, error) { return "browser", "arc", nil },
		)
		if err != nil || arl != "browser" || source != "arc" || usedExisting {
			t.Fatalf("resolveDeezerARL() = (%q, %q, %t, %v)", arl, source, usedExisting, err)
		}
		if validationCalls != 0 {
			t.Fatalf("configured token validated %d times, want 0", validationCalls)
		}
	})
}

func TestPersistDeezerARLReturnsSaveErrorBeforeSettingEnvironment(t *testing.T) {
	saveErr := errors.New("permission denied")
	setCalls := 0
	err := persistDeezerARL(
		"candidate",
		func(string) error { return saveErr },
		func(string, string) error {
			setCalls++
			return nil
		},
	)
	if !errors.Is(err, saveErr) {
		t.Fatalf("persistDeezerARL() error = %v, want %v", err, saveErr)
	}
	if setCalls != 0 {
		t.Fatalf("environment setter called %d times, want 0", setCalls)
	}
}

func TestPersistDeezerARLSavesThenSetsEnvironment(t *testing.T) {
	var saved string
	var key, value string
	err := persistDeezerARL(
		"candidate",
		func(arl string) error {
			saved = arl
			return nil
		},
		func(gotKey, gotValue string) error {
			key, value = gotKey, gotValue
			return nil
		},
	)
	if err != nil {
		t.Fatalf("persistDeezerARL() error = %v", err)
	}
	if saved != "candidate" || key != "DEEZER_ARL" || value != "candidate" {
		t.Fatalf("persistDeezerARL() saved=%q env=(%q,%q)", saved, key, value)
	}
}
