package utils

import (
	"context"
	"errors"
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

// The caller acts on the status: it waits for a pause and tries a broken
// server again. So the status and the headers travel with the error.
func TestARefusedSizeCheckKeepsItsStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "600")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer server.Close()

	_, err := CheckURLFileSize(context.Background(), server.URL, nil)

	var refused *StatusError
	if !errors.As(err, &refused) {
		t.Fatalf("the error does not carry the status: %v", err)
	}
	if refused.Status != http.StatusTooManyRequests || refused.Header.Get("Retry-After") != "600" {
		t.Fatalf("status %d, Retry-After %q", refused.Status, refused.Header.Get("Retry-After"))
	}
	if got, want := err.Error(), "received non-success status code: 429"; got != want {
		t.Fatalf("error text %q, want %q", got, want)
	}
}
