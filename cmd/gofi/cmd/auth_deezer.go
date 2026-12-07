package cmd

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/d-fi/GoFi/internal/auth"
	"github.com/d-fi/GoFi/internal/failure"
	"github.com/d-fi/GoFi/internal/ui"
	"github.com/spf13/cobra"
)

var (
	deezerAuthForce bool
	deezerEnvFile   string
)

func resolveDeezerARL(
	force bool,
	existingARL string,
	validate func(string) error,
	fromBrowser func() (string, string, error),
) (string, string, bool, error) {
	if !force && existingARL != "" {
		err := validate(existingARL)
		if err == nil {
			return existingARL, "configured .env", true, nil
		}
		// Only an answer from Deezer may call the saved session invalid. When
		// the check could not reach Deezer the session may be perfectly good:
		// leave it alone and do not search browsers for a replacement.
		if !errors.Is(err, auth.ErrSessionInvalid) {
			return "", "", false, fmt.Errorf("could not check the saved Deezer session; it was left unchanged: %w", err)
		}
	}

	browserARL, source, err := fromBrowser()
	if err != nil {
		if !force && existingARL != "" {
			return "", "", false, fmt.Errorf("configured Deezer ARL is invalid and browser refresh failed: %w", err)
		}
		return "", "", false, err
	}
	return browserARL, source, false, nil
}

func persistDeezerARL(
	arl string,
	save func(string) error,
	setEnvironment func(string, string) error,
) error {
	if err := save(arl); err != nil {
		return fmt.Errorf("save Deezer ARL: %w", err)
	}
	if err := setEnvironment("DEEZER_ARL", arl); err != nil {
		return fmt.Errorf("set Deezer ARL environment: %w", err)
	}
	return nil
}

// shellSessionNotice returns what to tell the person when the session that
// was just saved will not be used. That is so when the environment this
// command was started from sets DEEZER_ARL itself (source, the file it was
// read from, is empty) to another session: what the environment sets wins
// over every file. It returns "" when the saved session is the one in use.
func shellSessionNotice(existing, source, saved string) string {
	inShell := strings.TrimSpace(printable(existing))
	if inShell == "" || source != "" || inShell == strings.TrimSpace(saved) {
		return ""
	}
	return "DEEZER_ARL is also set in the environment this command was started from, with another session. " +
		"It wins over the saved file: the next run uses it, not the session saved now. " +
		"Remove it there (unset DEEZER_ARL, and the line that sets it in your shell setup), then run this command again."
}

// printable returns text without control characters and without anything
// outside plain ASCII. A session is made of such characters only.
func printable(text string) string {
	var clean strings.Builder
	for _, r := range text {
		if r >= 32 && r <= 126 {
			clean.WriteRune(r)
		}
	}
	return clean.String()
}

var authDeezerCmd = &cobra.Command{
	Use:   "deezer",
	Short: "Authenticate with Deezer using browser cookies",
	Long: `Authenticate with Deezer by reading the ARL cookie from your browser.
This command will automatically check Chrome, Firefox, Edge, Arc, and Comet
for the Deezer ARL cookie and save it to your environment.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		dm := ui.NewDisplayManager()

		dm.PrintHeader("Deezer Authentication")

		dm.PrintInfo("Searching for Deezer ARL cookie in your browsers...")
		if deezerAuthForce {
			dm.PrintInfo("Forced reauthentication enabled; cached ARL fallback is disabled.")
		}

		existingARL := os.Getenv("DEEZER_ARL")
		arl, source, usedExisting, err := resolveDeezerARL(
			deezerAuthForce,
			existingARL,
			func(candidate string) error {
				return auth.ValidateARLSession(cmd.Context(), candidate)
			},
			func() (string, string, error) {
				candidate, browser, browserErr := auth.GetValidARLFromAnyBrowser(cmd.Context())
				return candidate, string(browser), browserErr
			},
		)
		if err != nil {
			switch failure.Classify(err) {
			case failure.Interactive:
				// The keychain is showing a dialog that nobody answered.
				dm.PrintError("The Mac keychain is waiting for approval.")
				dm.PrintInfo("Approve the request at the Mac, or run 'gofi auth deezer' there. Nothing was changed.")
				return fmt.Errorf("deezer browser authentication needs a person at the Mac: %w", err)
			case failure.Network, failure.RateLimited, failure.Provider:
				// Deezer could not be asked. This is not a sign-in problem.
				dm.PrintError("Could not reach Deezer: %v", err)
				dm.PrintInfo("Your saved session was not changed. Try again in a moment.")
				return fmt.Errorf("deezer authentication check failed: %w", err)
			}
			dm.PrintError("Failed to find an authenticated Deezer ARL cookie: %v", err)
			fmt.Println()
			dm.PrintInfo("Please make sure you are logged into Deezer in one of the following browsers:")
			dm.PrintInfo("  • Chrome")
			dm.PrintInfo("  • Firefox")
			dm.PrintInfo("  • Edge")
			dm.PrintInfo("  • Arc")
			dm.PrintInfo("  • Comet")
			fmt.Println()
			dm.PrintInfo("Alternatively, set DEEZER_ARL manually and run without --force.")
			return &failure.Error{Class: failure.AuthRequired, Provider: "deezer",
				Err: fmt.Errorf("deezer browser authentication failed: %w", err)}
		}

		if usedExisting {
			fmt.Println()
			dm.PrintSuccess("Configured ARL is authenticated with Deezer")
		} else {
			if existingARL != "" {
				dm.PrintSuccess("Found authenticated ARL in %s (replacing invalid configured token)", source)
			} else {
				dm.PrintSuccess("Found authenticated ARL in %s", source)
			}
		}

		// Clean the ARL token before using it
		cleanARL := printable(arl)

		// Save to the file the session came from, not blindly to ./.env: running
		// this command from another folder must still update the file in use.
		target := resolveEnvTarget(deezerEnvFile, os.Getenv("GOFI_ENV_FILE"), envSources["DEEZER_ARL"], envFileCandidates())
		save := func(arl string) error { return auth.SaveARLToFile(target, arl) }
		if err := persistDeezerARL(cleanARL, save, os.Setenv); err != nil {
			dm.PrintError("Failed to persist authenticated ARL to %s: %v", target, err)
			return err
		}
		dm.PrintSuccess("ARL token saved to %s", target)
		if notice := shellSessionNotice(existingARL, envSources["DEEZER_ARL"], cleanARL); notice != "" {
			fmt.Println()
			dm.PrintWarning("%s", notice)
		}

		fmt.Println()
		dm.PrintSuccess("Successfully authenticated with Deezer!")
		dm.PrintInfo("You can now download music from Deezer.")

		return nil
	},
}

func init() {
	authDeezerCmd.Flags().BoolVar(&deezerAuthForce, "force", false, "Require a Deezer ARL from browser cookies and disable cached fallback")
	authDeezerCmd.Flags().StringVar(&deezerEnvFile, "env-file", "", "Environment file to save the session to (env: GOFI_ENV_FILE; default: the file it was loaded from)")
	authCmd.AddCommand(authDeezerCmd)
}
