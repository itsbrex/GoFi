package auth

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeSecurityTool writes a stand-in for the macOS `security` program and
// points the lookup at it. Each call appends a line to the returned log file.
func fakeSecurityTool(t *testing.T, script string, timeout time.Duration) string {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "calls.log")
	tool := filepath.Join(dir, "security")
	body := "#!/bin/sh\necho called >> '" + log + "'\n" + script + "\n"
	if err := os.WriteFile(tool, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	oldTool, oldTimeout := securityTool, keychainTimeout
	securityTool, keychainTimeout = tool, timeout
	t.Cleanup(func() { securityTool, keychainTimeout = oldTool, oldTimeout })
	return log
}

func callCount(t *testing.T, log string) int {
	t.Helper()
	data, err := os.ReadFile(log)
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(data), "called")
}

// On an unattended Mac the keychain may show a dialog and wait for a person.
// The lookup must give up and say so, not hang until something kills it.
func TestKeychainLookupGivesUpWhenItNeedsAPerson(t *testing.T) {
	fakeSecurityTool(t, "sleep 30", 200*time.Millisecond)
	reader := &CookieReader{browser: Chrome, os: "darwin"}

	started := time.Now()
	_, err := reader.getChromePassword()

	if !errors.Is(err, ErrInteractiveRequired) {
		t.Fatalf("getChromePassword() error = %v, want ErrInteractiveRequired", err)
	}
	if took := time.Since(started); took > 5*time.Second {
		t.Fatalf("the lookup took %s; it must end at its time limit", took)
	}
}

func TestKeychainIsAskedOncePerBrowser(t *testing.T) {
	log := fakeSecurityTool(t, "echo safe-storage-password", 5*time.Second)
	reader := &CookieReader{browser: Chrome, os: "darwin"}

	for range 3 {
		password, err := reader.getChromePassword()
		if err != nil || password != "safe-storage-password" {
			t.Fatalf("getChromePassword() = %q, %v", password, err)
		}
	}

	if got := callCount(t, log); got != 1 {
		t.Fatalf("the keychain was asked %d times for one browser, want 1", got)
	}
}

func TestKeychainRefusalStillFallsBackWithoutWaiting(t *testing.T) {
	fakeSecurityTool(t, "exit 44", 5*time.Second)
	reader := &CookieReader{browser: Chrome, os: "darwin"}

	password, err := reader.getChromePassword()

	if err != nil || password != "Chrome Safe Storage" {
		t.Fatalf("getChromePassword() = %q, %v; a quick refusal keeps the old fallback", password, err)
	}
}

// encryptedCookieDB builds a cookie database whose arl cookie needs the
// keychain password to be read.
func encryptedCookieDB(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "Cookies")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`CREATE TABLE cookies (host_key TEXT, name TEXT, encrypted_value BLOB, value TEXT)`); err != nil {
		t.Fatal(err)
	}
	encrypted := append([]byte("v10"), make([]byte, 32)...)
	for _, host := range []string{".deezer.com", "deezer.com", "www.deezer.com"} {
		if _, err := db.Exec(`INSERT INTO cookies VALUES (?, 'arl', ?, '')`, host, encrypted); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func TestCookieReadStopsAtTheFirstKeychainTimeout(t *testing.T) {
	log := fakeSecurityTool(t, "sleep 30", 200*time.Millisecond)
	reader := &CookieReader{browser: Chrome, os: "darwin"}
	db := encryptedCookieDB(t)

	started := time.Now()
	var err error
	for _, domain := range []string{".deezer.com", "deezer.com", "www.deezer.com"} {
		if _, err = reader.getChromiumCookie(db, "arl", domain); !errors.Is(err, ErrInteractiveRequired) {
			t.Fatalf("getChromiumCookie(%s) error = %v, want ErrInteractiveRequired", domain, err)
		}
	}

	if got := callCount(t, log); got != 1 {
		t.Fatalf("the keychain was asked %d times; one timeout must settle it for this browser", got)
	}
	if took := time.Since(started); took > 5*time.Second {
		t.Fatalf("three cookie reads took %s; only the first may wait", took)
	}
}

func TestBrowserSearchStopsWhenTheMacNeedsAPerson(t *testing.T) {
	var asked []BrowserType
	read := func(browser BrowserType) ([]string, error) {
		asked = append(asked, browser)
		if browser == Chrome {
			return nil, ErrInteractiveRequired
		}
		return []string{strings.Repeat("b", 192)}, nil
	}

	_, _, err := findValidBrowserARL([]BrowserType{Chrome, Firefox, Edge}, read, func(string) error { return nil })

	if !errors.Is(err, ErrInteractiveRequired) {
		t.Fatalf("findValidBrowserARL() error = %v, want ErrInteractiveRequired", err)
	}
	if len(asked) != 1 {
		t.Fatalf("browsers asked: %v; no further browser may be tried, each could raise another dialog", asked)
	}
}
