package auth

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestNewCookieReader(t *testing.T) {
	tests := []struct {
		name    string
		browser BrowserType
		want    BrowserType
	}{
		{"Chrome", Chrome, Chrome},
		{"Firefox", Firefox, Firefox},
		{"Safari", Safari, Safari},
		{"Edge", Edge, Edge},
		{"Comet", Comet, Comet},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cr := NewCookieReader(tt.browser)
			if cr.browser != tt.want {
				t.Errorf("NewCookieReader() browser = %v, want %v", cr.browser, tt.want)
			}
			if cr.os != runtime.GOOS {
				t.Errorf("NewCookieReader() os = %v, want %v", cr.os, runtime.GOOS)
			}
		})
	}
}

func TestChromiumCookiePathsIncludeDefaultAndNamedProfiles(t *testing.T) {
	root := t.TempDir()
	paths := []string{
		filepath.Join(root, "Default", "Cookies"),
		filepath.Join(root, "Profile 1", "Network", "Cookies"),
		filepath.Join(root, "Profile 6", "Cookies"),
	}
	for _, path := range paths {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(root, "Guest Profile"), 0o700); err != nil {
		t.Fatal(err)
	}

	got, err := chromiumCookiePaths(root)
	if err != nil {
		t.Fatalf("chromiumCookiePaths() error = %v", err)
	}
	if len(got) != len(paths) {
		t.Fatalf("chromiumCookiePaths() = %v, want %v", got, paths)
	}
	for index, want := range paths {
		if got[index] != want {
			t.Fatalf("chromiumCookiePaths()[%d] = %q, want %q", index, got[index], want)
		}
	}
}

func TestFirefoxCookiePathsIncludeAllProfiles(t *testing.T) {
	root := t.TempDir()
	paths := []string{
		filepath.Join(root, "alpha.default-release", "cookies.sqlite"),
		filepath.Join(root, "work-profile", "cookies.sqlite"),
	}
	for _, path := range paths {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(root, "no-cookie-db"), 0o700); err != nil {
		t.Fatal(err)
	}

	got, err := firefoxCookiePaths(root)
	if err != nil {
		t.Fatalf("firefoxCookiePaths() error = %v", err)
	}
	if len(got) != len(paths) {
		t.Fatalf("firefoxCookiePaths() = %v, want %v", got, paths)
	}
	for index, want := range paths {
		if got[index] != want {
			t.Fatalf("firefoxCookiePaths()[%d] = %q, want %q", index, got[index], want)
		}
	}
}

func TestFirefoxCookiePathsReportNoProfileWhenFirefoxWasNeverInstalled(t *testing.T) {
	_, err := firefoxCookiePaths(filepath.Join(t.TempDir(), "Profiles"))
	if err == nil || err.Error() != "no Firefox profile found" {
		t.Fatalf("firefoxCookiePaths() error = %v, want no Firefox profile found", err)
	}
}

func TestCopyCookieDBCreatesUniquePrivateFiles(t *testing.T) {
	source := filepath.Join(t.TempDir(), "Cookies")
	if err := os.WriteFile(source, []byte("cookie-db"), 0o600); err != nil {
		t.Fatal(err)
	}

	first, err := copyCookieDB(source)
	if err != nil {
		t.Fatalf("copyCookieDB() first error = %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(first) })
	second, err := copyCookieDB(source)
	if err != nil {
		t.Fatalf("copyCookieDB() second error = %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(second) })

	if first == second {
		t.Fatalf("copyCookieDB() reused path %q", first)
	}
	for _, path := range []string{first, second} {
		info, statErr := os.Stat(path)
		if statErr != nil {
			t.Fatal(statErr)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("copy mode = %o, want 600", info.Mode().Perm())
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil || string(data) != "cookie-db" {
			t.Fatalf("copy contents = %q, %v", data, readErr)
		}
	}
}

func TestParseCookieString(t *testing.T) {
	tests := []struct {
		name         string
		cookieString string
		want         string
		wantErr      bool
	}{
		{
			name:         "Standard cookie format",
			cookieString: "sid=abc123; arl=xyz789; uid=456",
			want:         "xyz789",
			wantErr:      false,
		},
		{
			name:         "ARL only",
			cookieString: "arl=myarlvalue123",
			want:         "myarlvalue123",
			wantErr:      false,
		},
		{
			name:         "Raw ARL value",
			cookieString: "a1b2c3d4e5f6g7h8i9j0k1l2m3n4o5p6q7r8s9t0u1v2w3x4y5z6a7b8c9d0e1f2g3h4i5j6k7l8m9n0o1p2q3r4s5t6u7v8w9x0y1z2",
			want:         "a1b2c3d4e5f6g7h8i9j0k1l2m3n4o5p6q7r8s9t0u1v2w3x4y5z6a7b8c9d0e1f2g3h4i5j6k7l8m9n0o1p2q3r4s5t6u7v8w9x0y1z2",
			wantErr:      false,
		},
		{
			name:         "No ARL cookie",
			cookieString: "sid=abc123; uid=456",
			want:         "",
			wantErr:      true,
		},
		{
			name:         "Empty string",
			cookieString: "",
			want:         "",
			wantErr:      true,
		},
		{
			name:         "Case insensitive ARL",
			cookieString: "ARL=upperCaseValue",
			want:         "upperCaseValue",
			wantErr:      false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseCookieString(tt.cookieString)
			if (err != nil) != tt.wantErr {
				t.Errorf("ParseCookieString() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if got != tt.want {
				t.Errorf("ParseCookieString() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestGetCookiePath(t *testing.T) {
	// This test checks that getCookiePath returns valid paths for different browsers
	browsers := []BrowserType{Chrome, Firefox, Edge}
	if runtime.GOOS == "darwin" {
		browsers = append(browsers, Safari)
	}

	for _, browser := range browsers {
		t.Run(string(browser), func(t *testing.T) {
			cr := NewCookieReader(browser)
			path, err := cr.getCookiePath()

			// We expect either a valid path or a "file not found" error
			if err != nil {
				// Check if it's a "file not found" error (expected) or another error (unexpected)
				if !strings.Contains(err.Error(), "cookie file not found") &&
					!strings.Contains(err.Error(), "not found") &&
					!strings.Contains(err.Error(), "no Firefox profile found") {
					t.Errorf("getCookiePath() returned unexpected error for %s: %v", browser, err)
				}
			} else {
				// If no error, path should not be empty
				if path == "" {
					t.Errorf("getCookiePath() returned empty path for %s", browser)
				}
			}
		})
	}
}

func TestDecryptAES128CBC(t *testing.T) {
	// Test basic AES-128-CBC decryption functionality
	cr := NewCookieReader(Chrome)

	// This is a basic test with known values
	// In real scenarios, the encrypted data would come from the browser
	key := []byte("0123456789abcdef") // 16 bytes for AES-128

	// Test with empty data
	_, err := cr.decryptAES128CBC(key, []byte{})
	if err == nil {
		t.Error("decryptAES128CBC() should fail with empty data")
	}

	// Test with data shorter than block size
	_, err = cr.decryptAES128CBC(key, []byte("short"))
	if err == nil {
		t.Error("decryptAES128CBC() should fail with data shorter than block size")
	}
}
