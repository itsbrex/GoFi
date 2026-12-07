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

// Two limits bound one transfer attempt. Neither changes the shared API
// client's settings.
var (
	// transferIdleLimit ends an attempt when no byte has arrived for this
	// long. It is a stall limit: a slow link that keeps delivering is fine.
	transferIdleLimit = 60 * time.Second
	// transferBaseLimit plus the time the file needs at
	// transferMinBytesPerSecond is the most one attempt may take in total.
	transferBaseLimit               = 5 * time.Minute
	transferMinBytesPerSecond int64 = 16 * 1024
	// transferRetryPause is the pause before a second try. Each further try
	// waits that much longer.
	transferRetryPause = time.Second
)

// ErrTransferStalled means the server stopped sending. The attempt is retried.
var ErrTransferStalled = fmt.Errorf("audio transfer stalled, no bytes received in time: %w", context.DeadlineExceeded)

// ErrTransferTooSlow means the transfer kept moving but could not finish
// inside its size-scaled allowance. It is not retried: a second try from zero
// on the same link would only spend the allowance again.
var ErrTransferTooSlow = fmt.Errorf("audio transfer too slow to finish in its allowance: %w", context.DeadlineExceeded)

// transferAllowance is the total time one attempt may take for a file of the
// given size. A larger file gets proportionally longer.
func transferAllowance(size int64) time.Duration {
	if size <= 0 || transferMinBytesPerSecond <= 0 {
		return transferBaseLimit
	}
	return transferBaseLimit + time.Duration(float64(size)/float64(transferMinBytesPerSecond)*float64(time.Second))
}

// limitCause returns the limit that ended an attempt, if one did.
func limitCause(ctx context.Context) error {
	cause := context.Cause(ctx)
	if errors.Is(cause, ErrTransferStalled) || errors.Is(cause, ErrTransferTooSlow) {
		return cause
	}
	return nil
}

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
		delay := time.Duration(attempt) * transferRetryPause
		var limited *request.RateLimitError
		if errors.As(err, &limited) {
			// The server named the time for the next try.
			delay = max(time.Until(limited.RetryAfter), 0)
		}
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
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	idle := time.AfterFunc(transferIdleLimit, func() { cancel(ErrTransferStalled) })
	defer idle.Stop()
	allowance := time.AfterFunc(transferAllowance(track.FileSize), func() { cancel(ErrTransferTooSlow) })
	defer allowance.Stop()

	resp, err := request.Client.R().SetContext(ctx).SetDoNotParseResponse(true).
		SetHeader("Accept-Encoding", "identity").Get(track.TrackUrl)
	if err != nil {
		if cause := limitCause(ctx); cause != nil {
			return errors.Is(cause, ErrTransferStalled), cause
		}
		// Signed media URLs must not leak into warnings or result messages.
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return retryableTransferError(err), err
	}
	defer resp.RawBody().Close()
	if status := resp.StatusCode(); status != http.StatusOK {
		return refusedTransfer(status, resp.Header())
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
			idle.Reset(transferIdleLimit) // bytes arrived: the transfer is alive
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
			if cause := limitCause(ctx); cause != nil {
				return errors.Is(cause, ErrTransferStalled), cause
			}
			return retryableTransferError(readErr), readErr
		}
	}
}

// maxTransferPause is the longest deadline of the audio server that a
// transfer waits out itself. A later one ends the transfer and travels with
// the error, so that the caller can wait for it.
const maxTransferPause = 30 * time.Second

// refusedTransfer reads an answer of the audio server that is not the file,
// and says whether another try is worth it. The error keeps its kind: a pause
// with the deadline the server named, or the status.
func refusedTransfer(status int, header http.Header) (retry bool, err error) {
	refused := request.Refused(status, header)
	var limited *request.RateLimitError
	switch {
	case errors.As(refused, &limited):
		retry = !limited.RetryAfter.IsZero() && time.Until(limited.RetryAfter) <= maxTransferPause
	case refused == nil:
		// Not an error status, and not the file either.
		refused = &request.StatusError{Status: status}
	default:
		retry = status == http.StatusRequestTimeout || status == http.StatusInternalServerError ||
			status == http.StatusBadGateway || status == http.StatusServiceUnavailable || status == http.StatusGatewayTimeout
	}
	return retry, fmt.Errorf("audio server: %w", refused)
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
