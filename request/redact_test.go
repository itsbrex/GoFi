package request

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// The session id travels in the address of every Deezer call. A call that
// fails must not show it: not in the error, and not in what the HTTP library
// prints for each try.
func TestAFailedCallShowsNoSessionIdAnywhere(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	target := server.URL
	server.Close() // Nothing answers there now.

	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stderr
	os.Stderr = write
	client := newClient().SetRetryWaitTime(time.Millisecond).SetRetryMaxWaitTime(time.Millisecond)
	_, failed := client.R().SetQueryParam("sid", "SECRET-SESSION").Get(target + "/gateway")
	os.Stderr = saved
	write.Close()
	printed, _ := io.ReadAll(read)

	if failed == nil {
		t.Fatal("the call did not fail")
	}
	if strings.Contains(failed.Error(), "SECRET-SESSION") {
		t.Errorf("the error shows the session id: %v", failed)
	}
	if strings.Contains(string(printed), "SECRET-SESSION") {
		t.Errorf("the HTTP library printed the session id:\n%s", printed)
	}
}
