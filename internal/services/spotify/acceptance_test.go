package spotify

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// FI-6: a refresh that works puts the new token in a fresh file that takes the
// place of the old one in one step, and only the owner may read it. A file
// that is written over in place can be read half written, and it keeps the
// wider rights the old file had.
func TestFI6ARefreshedTokenReplacesTheFileWholeAndPrivate(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"new-access","token_type":"Bearer","expires_in":3600}`))
	}))
	t.Cleanup(server.Close)
	service, tokenPath, old := expiredTokenService(t, server.URL)
	if err := os.Chmod(tokenPath, 0o644); err != nil {
		t.Fatalf("widen the old token file: %v", err)
	}
	before, err := os.Stat(tokenPath)
	if err != nil {
		t.Fatalf("look at the old token file: %v", err)
	}

	if _, err := service.GetClient(context.Background()); err != nil {
		t.Fatalf("GetClient() error = %v", err)
	}

	now, err := os.ReadFile(tokenPath)
	if err != nil {
		t.Fatalf("read the token file: %v", err)
	}
	if bytes.Equal(old, now) {
		t.Fatal("the token file still holds the old token after a refresh")
	}
	after, err := os.Stat(tokenPath)
	if err != nil {
		t.Fatalf("look at the new token file: %v", err)
	}
	if os.SameFile(before, after) {
		t.Error("the new token was written over the old file; want a fresh file that takes its place in one step")
	}
	if runtime.GOOS != "windows" {
		if mode := after.Mode().Perm(); mode != 0o600 {
			t.Errorf("token file rights = %o, want 600: the old file's wider rights must not stay", mode)
		}
	}
	entries, err := os.ReadDir(filepath.Dir(tokenPath))
	if err != nil {
		t.Fatalf("list the token folder: %v", err)
	}
	for _, entry := range entries {
		if entry.Name() != filepath.Base(tokenPath) {
			t.Errorf("a working file was left beside the token: %s", entry.Name())
		}
	}
}
