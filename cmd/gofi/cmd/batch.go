package cmd

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"

	"github.com/d-fi/GoFi/internal/failure"
	"github.com/d-fi/GoFi/internal/redact"
	"github.com/d-fi/GoFi/internal/ui"
	"github.com/d-fi/GoFi/types"
	"github.com/d-fi/GoFi/utils"
	"github.com/vbauerster/mpb/v8"
)

// networkFailureLimit is how many network failures in a row, with no success
// in between, end a batch. An outage is then reported once instead of once
// per remaining track.
const networkFailureLimit = 3

// batchJob is one requested track. resolve looks the track up; it runs inside
// a worker, so a slow lookup never holds up the transfers already running.
type batchJob struct {
	label   string
	seed    trackResult
	resolve func(ctx context.Context) (types.TrackType, error)
}

// folderFor returns the folder inside base for something a provider named: an
// artist, an album or a playlist. The name is not ours: one that would lead
// out of base is used as one plain folder name instead.
func folderFor(base, name string) string {
	dir := filepath.Join(base, name)
	if rel, err := filepath.Rel(base, dir); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return dir
	}
	return filepath.Join(base, utils.SanitizeFileName(name))
}

// trackFetcher makes one resolved track present in dir.
type trackFetcher func(ctx context.Context, track types.TrackType, dir string, quality int, bar *mpb.Bar) (trackResult, error)

// downloadBatch runs the jobs with the given concurrency and records one
// result per job. No job is dropped: a lookup that fails is a failed track.
//
// The batch stops early, starting no further track, when ctx ends (a signal),
// when a provider demands a sign-in, when a provider sets a deadline, or when
// the network stays down. Tracks that did not finish are recorded as interrupted.
//
// The files go into the folder for name inside base. name may be empty.
func (r *run) downloadBatch(ctx context.Context, jobs []batchJob, base, name string, quality, concurrency int, fetch trackFetcher) {
	if len(jobs) == 0 {
		return
	}
	dir := folderFor(base, name)
	batchCtx, stopBatch := context.WithCancelCause(ctx)
	defer stopBatch(nil)

	pm := ui.NewProgressManager()
	defer pm.Wait()

	// Unbuffered: a job leaves the queue only when a worker is free to start it.
	work := make(chan batchJob)
	var workers sync.WaitGroup
	for range max(1, min(concurrency, len(jobs))) {
		workers.Go(func() {
			for job := range work {
				r.runJob(batchCtx, stopBatch, job, dir, quality, pm, fetch)
			}
		})
	}
	for _, job := range jobs {
		select {
		case <-batchCtx.Done():
			r.record(notStarted(job.seed))
		case work <- job:
		}
	}
	close(work)
	workers.Wait()
}

func (r *run) runJob(ctx context.Context, stopBatch context.CancelCauseFunc, job batchJob, dir string, quality int, pm *ui.ProgressManager, fetch trackFetcher) {
	if ctx.Err() != nil {
		r.record(notStarted(job.seed))
		return
	}
	bar := pm.AddDownloadBar(job.label, 0)

	track, err := job.resolve(ctx)
	if err != nil {
		ui.AbortBar(bar)
		r.fail(ctx, stopBatch, job.label, job.seed, err)
		return
	}
	result, err := fetch(ctx, track, dir, quality, bar)
	if err != nil {
		ui.AbortBar(bar)
		if result.Title == "" {
			result = trackResultFor(track)
		}
		r.fail(ctx, stopBatch, job.label, result, err)
		return
	}
	ui.CompleteBar(bar)
	r.mu.Lock()
	r.networkFailures = 0
	r.mu.Unlock()
	r.record(result)
}

func notStarted(seed trackResult) trackResult {
	seed.Outcome = outcomeInterrupted
	seed.Message = "not started: the run stopped first"
	seed.class = failure.Canceled
	return seed
}

// fail records a failed track and decides whether the whole batch must stop.
func (r *run) fail(ctx context.Context, stopBatch context.CancelCauseFunc, label string, track trackResult, err error) {
	track.Outcome = outcomeForError(err)
	track.Message = err.Error()
	track.class = failure.Classify(err)
	stopped := ctx.Err() != nil // the batch was already stopping; this track was cut short
	if stopped {
		track.Outcome = outcomeInterrupted
		track.class = failure.Canceled
	}
	r.record(track)
	if stopped {
		return
	}

	var notice string
	switch track.class {
	case failure.AuthRequired:
		provider := failure.ProviderOf(err)
		if provider == "" {
			provider = "deezer"
		}
		notice = fmt.Sprintf("Sign-in required for %s. Run 'gofi auth %s', then run this download again. No further track was started.", provider, provider)
	case failure.RateLimited:
		notice = "The provider asked for a pause. No further track was started."
		if deadline := failure.RetryAfter(err); !deadline.IsZero() {
			notice = fmt.Sprintf("The provider asked for a pause until %s. No further track was started.", deadline.Local().Format("15:04:05 on 2 Jan"))
		}
	case failure.Interrupted:
		notice = "The disk is full. No further track was started."
	case failure.Network:
		r.mu.Lock()
		r.networkFailures++
		outage := r.networkFailures >= networkFailureLimit
		r.mu.Unlock()
		if outage {
			notice = "The network is not reachable. No further track was started."
		}
	}
	if notice == "" {
		if track.Outcome == outcomeNotFound {
			ui.ErrorWithIcon("Not found on Deezer: %s", label)
		} else {
			ui.ErrorWithIcon("Failed: %s - %s", label, redact.Text(err.Error()))
		}
		return
	}

	r.mu.Lock()
	first := r.stopErr == nil
	if first {
		r.stopErr = err
		r.notices = append(r.notices, notice)
	}
	r.mu.Unlock()
	stopBatch(err)
	if first {
		ui.ErrorWithIcon("%s", notice)
	}
}
