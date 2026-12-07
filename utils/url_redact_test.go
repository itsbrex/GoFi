package utils

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The link of an audio file is signed: who has it can fetch the file. A size
// check that fails must not show it.
func TestAFailedSizeCheckShowsNoSignedLink(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	target := server.URL
	server.Close() // Nothing answers there now.

	_, err := CheckURLFileSize(context.Background(), target+"/api/1/SECRET-TOKEN?hdnea=SECRET-SIGNATURE", nil)
	if err == nil {
		t.Fatal("the check did not fail")
	}
	if strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("the error shows the signed link: %v", err)
	}
}
