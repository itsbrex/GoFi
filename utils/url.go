package utils

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/d-fi/GoFi/internal/redact"
	"github.com/d-fi/GoFi/logger"
)

// StatusError reports that the size check got an HTTP status that is not a
// success. The headers come with it: a server that asks for a pause names the
// deadline there.
type StatusError struct {
	Status int
	Header http.Header
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("received non-success status code: %d", e.Status)
}

// CheckURLFileSize performs a HEAD request to check the availability of a URL
// and returns the content length if available.
// The timeout parameter is optional. If nil, it defaults to 10 seconds.
func CheckURLFileSize(ctx context.Context, url string, timeout *time.Duration) (int64, error) {
	var clientTimeout time.Duration

	if timeout != nil && *timeout > 0 {
		clientTimeout = *timeout
	} else {
		clientTimeout = 10 * time.Second
	}

	logger.Debug("Checking URL file size for: %s with timeout: %s", url, clientTimeout)

	client := &http.Client{
		Timeout: clientTimeout,
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodHead, url, nil)
	if err != nil {
		return 0, err
	}
	resp, err := client.Do(req)
	if err != nil {
		logger.Debug("Error during HEAD request: %v", err)
		// The link of an audio file is signed. It must not travel on in the error.
		return 0, redact.Error(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		logger.Debug("Non-success status code: %d", resp.StatusCode)
		return 0, &StatusError{Status: resp.StatusCode, Header: resp.Header}
	}

	contentLength := resp.ContentLength
	if contentLength >= 0 {
		logger.Debug("Determined file size: %d bytes", contentLength)
		return contentLength, nil
	}

	logger.Debug("Content-Length header is missing")
	return 0, errors.New("content-length header is missing")
}
