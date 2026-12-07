package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/d-fi/GoFi/api"
	"github.com/d-fi/GoFi/download"
	"github.com/d-fi/GoFi/internal/failure"
	"github.com/d-fi/GoFi/internal/redact"
	"github.com/d-fi/GoFi/internal/safefile"
	"github.com/d-fi/GoFi/types"
)

// Track outcomes. They are part of the --result-json contract: wrappers read
// these words, so they must not change.
const (
	outcomeDownloaded        = "downloaded"
	outcomeLinked            = "linked"
	outcomeExists            = "exists"
	outcomeBrokenExisting    = "broken_existing"
	outcomeNotFound          = "not_found"
	outcomeFormatFallback    = "format_fallback"
	outcomeFormatUnavailable = "format_unavailable"
	outcomeLicense           = "license"
	outcomeGeoBlocked        = "geo_blocked"
	outcomeAuthRequired      = "auth_required"
	outcomeTransient         = "transient"
	outcomeInterrupted       = "interrupted"
	outcomeFailed            = "failed"
)

// resultSchema is the version of the --result-json layout.
const resultSchema = 1

// trackResult is what happened to one requested track.
type trackResult struct {
	ID      string `json:"id,omitempty"`
	Title   string `json:"title"`
	Artist  string `json:"artist"`
	ISRC    string `json:"isrc,omitempty"`
	Path    string `json:"path,omitempty"`
	Quality int    `json:"quality,omitempty"`
	Outcome string `json:"outcome"`
	Message string `json:"message,omitempty"`

	class failure.Class
}

// present reports whether the track is in the library after this run.
func (t trackResult) present() bool {
	switch t.Outcome {
	case outcomeDownloaded, outcomeLinked, outcomeExists, outcomeFormatFallback:
		return true
	}
	return false
}

// runResult is the machine-readable result of one download command.
type runResult struct {
	Schema           int           `json:"schema"`
	Source           string        `json:"source"`
	Kind             string        `json:"kind,omitempty"`
	RequestedQuality int           `json:"requested_quality"`
	ExitCode         int           `json:"exit_code"`
	Status           string        `json:"status"`
	Reason           string        `json:"reason,omitempty"`
	Provider         string        `json:"provider,omitempty"`
	RetryAfterAt     *time.Time    `json:"retry_after_at,omitempty"`
	Tracks           []trackResult `json:"tracks"`
}

// run collects what happens during one download command.
type run struct {
	mu     sync.Mutex
	result runResult
	// notices are the one-line messages shown when a batch stops early.
	notices []string
	// stopErr is why the batch stopped early, if it did.
	stopErr error
	// networkFailures counts network failures with no success in between.
	networkFailures int
	// index finds tracks that already exist elsewhere, with one walk per folder.
	index *existingIndex
}

func newRun(source string, requestedQuality int) *run {
	return &run{
		result: runResult{Schema: resultSchema, Source: source, RequestedQuality: requestedQuality, Tracks: []trackResult{}},
		index:  newExistingIndex(),
	}
}

func (r *run) setKind(kind string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.result.Kind = kind
}

func (r *run) record(track trackResult) {
	// The result file is read and kept by other programs: no link in it shows
	// a session id or a signature.
	track.Message = redact.Text(track.Message)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.result.Tracks = append(r.result.Tracks, track)
}

// counts returns how many tracks are present, failed, and were not finished
// because the run stopped.
func (r *run) counts() (present, failed, interrupted int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, track := range r.result.Tracks {
		switch {
		case track.present():
			present++
		case track.Outcome == outcomeInterrupted:
			interrupted++
		default:
			failed++
		}
	}
	return present, failed, interrupted
}

// finish settles the exit code and the summary fields. fatal is an error that
// ended the command outside any single track; signaled says a signal stopped it.
func (r *run) finish(fatal error, signaled bool) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	cause := fatal
	if cause == nil {
		cause = r.stopErr
	}
	code := decideExit(r.result.Tracks, cause, signaled)
	r.result.ExitCode = code
	r.result.Status = statusForExit(code)
	r.result.Reason, r.result.Provider, r.result.RetryAfterAt = "", "", nil
	if errors.Is(cause, syscall.ENOSPC) || errors.Is(cause, syscall.EDQUOT) {
		r.result.Reason = "disk_full"
	}
	if code == failure.ExitAuthRequired || code == failure.ExitRateLimited {
		r.result.Provider = failure.ProviderOf(cause)
	}
	if deadline := failure.RetryAfter(cause); !deadline.IsZero() {
		deadline = deadline.UTC()
		r.result.RetryAfterAt = &deadline
	}
	return code
}

// write saves the result so that path only ever holds a complete document.
func (r *run) write(path string) error {
	r.mu.Lock()
	data, err := json.MarshalIndent(r.result, "", "  ")
	r.mu.Unlock()
	if err != nil {
		return err
	}
	return safefile.WriteFile(path, append(data, '\n'))
}

func statusForExit(code int) string {
	switch code {
	case failure.ExitOK:
		return "ok"
	case failure.ExitAuthRequired:
		return string(failure.AuthRequired)
	case failure.ExitCapability:
		return string(failure.Capability)
	case failure.ExitNetwork:
		return string(failure.Network)
	case failure.ExitRateLimited:
		return string(failure.RateLimited)
	case failure.ExitProvider:
		return string(failure.Provider)
	case failure.ExitConfiguration:
		return string(failure.Configuration)
	case failure.ExitInterrupted:
		return string(failure.Interrupted)
	case failure.ExitPartial:
		return "partial"
	case failure.ExitSignal:
		return "stopped_by_signal"
	}
	return string(failure.Other)
}

// decideExit turns the track results and the reason a run ended into one exit
// code. Zero means every requested track is present and complete.
func decideExit(tracks []trackResult, fatal error, signaled bool) int {
	if signaled {
		return failure.ExitSignal
	}
	for _, track := range tracks {
		if track.Outcome == outcomeAuthRequired {
			return failure.ExitAuthRequired
		}
	}
	if fatal != nil {
		return failure.ExitCode(failure.Classify(fatal))
	}

	present := 0
	classes := map[failure.Class]bool{}
	for _, track := range tracks {
		if track.present() {
			present++
			continue
		}
		class := track.class
		if class == failure.None {
			class = failure.Other
		}
		classes[class] = true
	}
	switch {
	case len(classes) == 0:
		return failure.ExitOK
	case present > 0 || len(classes) > 1:
		return failure.ExitPartial
	}
	for class := range classes {
		return failure.ExitCode(class)
	}
	return failure.ExitFailure
}

// outcomeForError names what an error means for one track.
func outcomeForError(err error) string {
	var broken *safefile.BrokenError
	var noFormat *download.FormatUnavailable
	var wrongLicense *download.WrongLicense
	var geoBlocked *download.GeoBlocked
	switch {
	case errors.As(err, &broken):
		return outcomeBrokenExisting
	case errors.Is(err, api.ErrNoMatch):
		return outcomeNotFound
	case errors.As(err, &noFormat):
		return outcomeFormatUnavailable
	case errors.As(err, &wrongLicense):
		return outcomeLicense
	case errors.As(err, &geoBlocked):
		return outcomeGeoBlocked
	}
	switch failure.Classify(err) {
	case failure.AuthRequired:
		return outcomeAuthRequired
	case failure.Network, failure.RateLimited, failure.Provider:
		return outcomeTransient
	case failure.Canceled, failure.Interrupted:
		return outcomeInterrupted
	}
	return outcomeFailed
}

// trackResultFor starts a result from what is known about a Deezer track.
func trackResultFor(track types.TrackType) trackResult {
	return trackResult{ID: track.SNG_ID, Title: track.SNG_TITLE, Artist: track.ART_NAME, ISRC: track.ISRC}
}

// exitError carries the exit code a command decided on.
type exitError struct {
	code int
	err  error
}

func (e *exitError) Error() string {
	if e.err == nil {
		return statusForExit(e.code)
	}
	return e.err.Error()
}

func (e *exitError) Unwrap() error { return e.err }

// exitCodeFor returns the process exit code for a command's error.
func exitCodeFor(err error) int {
	if err == nil {
		return failure.ExitOK
	}
	var exit *exitError
	if errors.As(err, &exit) {
		return exit.code
	}
	return failure.ExitCode(failure.Classify(err))
}

// rootContext returns a context that ends on SIGINT or SIGTERM. Every worker
// and transfer of a command hangs off it, so one signal stops the whole run.
// A second signal gets the default action and ends the process at once.
func rootContext() (context.Context, context.CancelFunc) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	go func() {
		<-ctx.Done()
		stop()
	}()
	return ctx, stop
}
