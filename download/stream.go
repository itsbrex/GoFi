package download

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"syscall"
	"time"

	"github.com/d-fi/GoFi/logger"
	"github.com/d-fi/GoFi/request"
)

const audioTransferAttempts = 3

// downloadAudio retries the entire stream, not just the request for its headers.
// Restarting from zero avoids mixing partial encrypted bytes or relying on CDN
// Range support. The destination belongs to this download and is reset each time.
func downloadAudio(ctx context.Context, track *TrackDownloadUrl, out *os.File, progress ProgressCallback) error {
	for attempt := 1; attempt <= audioTransferAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("download interrupted: %w", err)
		}
		if err := out.Truncate(0); err != nil {
			return fmt.Errorf("failed to reset download file: %w", err)
		}
		if _, err := out.Seek(0, io.SeekStart); err != nil {
			return fmt.Errorf("failed to rewind download file: %w", err)
		}
		retry, err := downloadAudioAttempt(ctx, track, out, progress)
		if ctx.Err() != nil {
			return fmt.Errorf("download interrupted: %w", ctx.Err())
		}
		if err == nil {
			return nil
		}
		if !retry || attempt == audioTransferAttempts {
			return fmt.Errorf("audio transfer failed after %d attempt(s): %w", attempt, err)
		}
		delay := time.Duration(attempt) * time.Second
		logger.Warn("Audio transfer interrupted; retrying %d/%d in %s: %v", attempt+1, audioTransferAttempts, delay, err)
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("download interrupted: %w", ctx.Err())
		case <-timer.C:
		}
	}
	return nil // Every final attempt returns above.
}

func downloadAudioAttempt(ctx context.Context, track *TrackDownloadUrl, out *os.File, progress ProgressCallback) (bool, error) {
	// Bound a stalled transfer without changing the shared API client's settings.
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	resp, err := request.Client.R().SetContext(ctx).SetDoNotParseResponse(true).
		SetHeader("Accept-Encoding", "identity").Get(track.TrackUrl)
	if err != nil {
		// Signed media URLs must not leak into warnings or result messages.
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return retryableTransferError(err), err
	}
	defer resp.RawBody().Close()
	if status := resp.StatusCode(); status != http.StatusOK {
		retry := status == http.StatusRequestTimeout || status == http.StatusTooManyRequests ||
			status == http.StatusInternalServerError || status == http.StatusBadGateway ||
			status == http.StatusServiceUnavailable || status == http.StatusGatewayTimeout
		return retry, fmt.Errorf("audio server returned HTTP %d (%s)", status, http.StatusText(status))
	}
	total := resp.RawResponse.ContentLength
	if total <= 0 {
		total = track.FileSize
	}
	var downloaded int64
	if progress != nil && total > 0 {
		progress(0, 0, total)
	}
	buffer := make([]byte, 32*1024)
	for {
		n, readErr := resp.RawBody().Read(buffer)
		if n > 0 {
			written, writeErr := out.Write(buffer[:n])
			if writeErr != nil {
				return false, fmt.Errorf("failed to write download: %w", writeErr)
			}
			if written != n {
				return false, fmt.Errorf("failed to write download: %w", io.ErrShortWrite)
			}
			downloaded += int64(written)
			if progress != nil && total > 0 {
				progress(float64(downloaded)/float64(total)*100, downloaded, total)
			}
		}
		if readErr == io.EOF {
			if downloaded == 0 || (total > 0 && downloaded < total) {
				return true, fmt.Errorf("received %d of %d audio bytes: %w", downloaded, total, io.ErrUnexpectedEOF)
			}
			if total > 0 && downloaded > total {
				return false, fmt.Errorf("received %d audio bytes; expected %d", downloaded, total)
			}
			return false, nil
		}
		if readErr != nil {
			return retryableTransferError(readErr), readErr
		}
	}
}

func retryableTransferError(err error) bool {
	if errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ETIMEDOUT) {
		return true
	}
	var networkError net.Error
	return errors.As(err, &networkError) && (networkError.Timeout() || networkError.Temporary())
}
