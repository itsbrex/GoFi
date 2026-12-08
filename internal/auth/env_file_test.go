package auth

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var savedARL = strings.Repeat("c", 192)

func fileMode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestSaveARLToFileCreatesAPrivateFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")

	if err := SaveARLToFile(path, savedARL); err != nil {
		t.Fatal(err)
	}

	if got := readFile(t, path); got != "DEEZER_ARL="+savedARL+"\n" {
		t.Fatalf("file = %q", got)
	}
	if mode := fileMode(t, path); mode != 0o600 {
		t.Fatalf("mode = %o, want 600: the file holds a session", mode)
	}
}

func TestSaveARLToFileReplacesOnlyTheSessionLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	before := "# my settings\nSPOTIFY_CLIENT_ID=abc\nexport DEEZER_ARL=old-value\nGOFI_QUALITY=9\n"
	if err := os.WriteFile(path, []byte(before), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := SaveARLToFile(path, savedARL); err != nil {
		t.Fatal(err)
	}

	want := "# my settings\nSPOTIFY_CLIENT_ID=abc\nDEEZER_ARL=" + savedARL + "\nGOFI_QUALITY=9\n"
	if got := readFile(t, path); got != want {
		t.Fatalf("file = %q, want %q", got, want)
	}
	if mode := fileMode(t, path); mode != 0o600 {
		t.Fatalf("mode = %o, want 600 even when the old file was readable by others", mode)
	}
	leftovers, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".*.part"))
	if len(leftovers) != 0 {
		t.Fatalf("temporary files left behind: %v", leftovers)
	}
}

func TestSaveARLToFileAppendsWhenThereIsNoSessionLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(path, []byte("SPOTIFY_CLIENT_ID=abc"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := SaveARLToFile(path, savedARL); err != nil {
		t.Fatal(err)
	}

	if got := readFile(t, path); got != "SPOTIFY_CLIENT_ID=abc\nDEEZER_ARL="+savedARL+"\n" {
		t.Fatalf("file = %q", got)
	}
}

func TestSaveARLToFileWritesThroughALink(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real.env")
	link := filepath.Join(dir, ".env")
	if err := os.WriteFile(real, []byte("DEEZER_ARL=old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}

	if err := SaveARLToFile(link, savedARL); err != nil {
		t.Fatal(err)
	}

	if target, err := os.Readlink(link); err != nil || target != real {
		t.Fatalf("link = %q, %v; the link itself must stay", target, err)
	}
	if got := readFile(t, real); got != "DEEZER_ARL="+savedARL+"\n" {
		t.Fatalf("file = %q", got)
	}
}

func TestSaveARLToFileStripsControlCharacters(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")

	if err := SaveARLToFile(path, "\x00"+savedARL+"\r\n"); err != nil {
		t.Fatal(err)
	}

	if got := readFile(t, path); got != "DEEZER_ARL="+savedARL+"\n" {
		t.Fatalf("file = %q", got)
	}
}

func TestSaveARLToFileFailsWhenTheFolderIsMissing(t *testing.T) {
	err := SaveARLToFile(filepath.Join(t.TempDir(), "missing", ".env"), savedARL)

	if err == nil {
		t.Fatal("expected an error")
	}
	if strings.Contains(err.Error(), savedARL) {
		t.Fatal("an error must never contain the session value")
	}
}
