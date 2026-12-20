package runner

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// pendingEvent is one event of a run's record and whether the stream has stored it. The record
// keeps each event until the stream acknowledges it, so an event a stopped runner owed is
// published when it starts again.
type pendingEvent struct {
	Event     Event `json:"event"`
	Published bool  `json:"published"`
}

// outboxRetry bounds the wait between two tries of an event the stream did not acknowledge.
const (
	outboxFirstRetry = time.Second
	outboxLastRetry  = time.Minute
)

// emit adds an event to the run's record, once per kind, and wakes the publisher. The caller
// holds r.mu.
func (r *Runner) emitLocked(rec *record, e Event) {
	if slices.ContainsFunc(rec.Events, func(p pendingEvent) bool { return p.Event.Kind == e.Kind }) {
		return
	}
	e.RunID, e.Repository, e.StagingID, e.Push, e.SHA, e.Arch = rec.Request.Run, rec.Request.Repo, rec.Request.Staging, rec.Request.Push, rec.Request.SHA, r.s.Arch
	if e.OccurredAt.IsZero() {
		e.OccurredAt = r.now().UTC()
	}
	rec.Events = append(rec.Events, pendingEvent{Event: e})
	if err := r.save(rec); err != nil {
		slog.Error("merge bot runner: a run's event cannot be recorded", "run", rec.Request.Run, "event", e.Kind, "error", err)
	}
	r.pending[rec.Request.Run] = true
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

func (r *Runner) emit(rec *record, e Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.emitLocked(rec, e)
}

// publishLoop publishes each recorded event the stream has not stored, in each run's order, when
// an event is added and after a failed try, until ctx ends.
func (r *Runner) publishLoop(ctx context.Context) {
	defer close(r.published)
	retry := outboxFirstRetry
	var timer *time.Timer
	for {
		var wait <-chan time.Time
		if timer != nil {
			wait = timer.C
		}
		select {
		case <-ctx.Done():
			return
		case <-r.wake:
		case <-wait:
		}
		timer = nil
		if r.publishPending(ctx) {
			retry = outboxFirstRetry
			continue
		}
		if ctx.Err() != nil {
			return
		}
		timer = time.NewTimer(retry)
		retry = min(2*retry, outboxLastRetry)
	}
}

// publishPending tries each pending event once, in order, and answers whether none is left.
func (r *Runner) publishPending(ctx context.Context) bool {
	r.mu.Lock()
	runs := make([]string, 0, len(r.pending))
	for run := range r.pending {
		runs = append(runs, run)
	}
	r.mu.Unlock()
	slices.Sort(runs)
	for _, run := range runs {
		for {
			r.mu.Lock()
			rec, ok := r.recordLocked(run)
			if !ok {
				delete(r.pending, run)
				r.mu.Unlock()
				break
			}
			i := slices.IndexFunc(rec.Events, func(p pendingEvent) bool { return !p.Published })
			if i < 0 {
				delete(r.pending, run)
				r.mu.Unlock()
				break
			}
			e := rec.Events[i].Event
			r.mu.Unlock()
			if err := r.s.Events.Publish(ctx, e); err != nil {
				slog.Warn("merge bot runner: the stream did not store an event; it is tried again", "run", run, "event", e.Kind, "error", err)
				return false
			}
			r.mu.Lock()
			if rec, ok := r.recordLocked(run); ok {
				rec.Events[i].Published = true
				if err := r.save(rec); err != nil {
					slog.Error("merge bot runner: a published event cannot be recorded", "run", run, "event", e.Kind, "error", err)
				}
			}
			r.mu.Unlock()
		}
	}
	return true
}

// recordLocked is the run's record: the active one, else the volume's. The caller holds r.mu.
func (r *Runner) recordLocked(run string) (*record, bool) {
	if r.active != nil && r.active.Request.Run == run {
		return r.active, true
	}
	if _, ok := r.runs[run]; !ok {
		return nil, false
	}
	rec, err := r.load(run)
	if err != nil {
		slog.Error("merge bot runner: a run's record cannot be read", "run", run, "error", err)
		return nil, false
	}
	return rec, true
}

// archiveServed records the published event of the run whose archive the public listener served
// whole to a download that named its workflow run and artifact.
func (r *Runner) archiveServed(digest, artifact, workflowRun string) {
	data, err := os.ReadFile(r.headerPath(digest))
	if err != nil {
		slog.Error("merge bot runner: a served archive has no header", "digest", digest, "error", err)
		return
	}
	var h header
	if err := json.Unmarshal(data, &h); err != nil {
		slog.Error("merge bot runner: a served archive's header cannot be read", "digest", digest, "error", err)
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, ok := r.recordLocked(h.Run)
	if !ok {
		slog.Error("merge bot runner: a served archive's run has no record", "digest", digest, "run", h.Run)
		return
	}
	r.emitLocked(rec, Event{Kind: EventPublished, ArtifactName: artifact, ArtifactDigest: digest, WorkflowRunID: workflowRun})
}

// startSignalReasons are the reasons the start signal gives; an unavailable event names them as
// no_executor_started, with the reason as its detail.
func unavailableReason(reason string) (string, string) {
	switch {
	case reason == "executor_stalled", reason == "auth_failed", reason == "executor_unreachable",
		strings.HasPrefix(reason, "executor_refused:"), strings.HasPrefix(reason, "executor_failed:"):
		return "no_executor_started", reason
	}
	return reason, ""
}

// emitStarted records the started event once the run's selection is made, before its test
// commands: the executor service the operator's file names, the count of the architecture's
// requested labels, and the selection's digest.
func (p *pass) emitStarted() {
	service := ""
	if e, err := readEndpoint(p.r.s.Bazelrc); err == nil {
		service = e.target
		if e.instance != "" {
			service += "/" + e.instance
		}
	}
	digest, _ := reapiDigest(filepath.Join(p.temp, "ci-targets", "selection.json"))
	hash, _, _ := strings.Cut(digest, "/")
	p.r.emit(p.rec, Event{Kind: EventStarted, ExecutorService: service, RequestedTargets: len(p.part), SelectionDigest: hash})
}

// endEvent is the run's finished or unavailable event. An unavailable run also keeps the failures
// it saw before it ended, in failures-seen.json of its working directory, which its archive holds.
func (p *pass) endEvent(verdict Verdict, reason string) Event {
	if verdict != Unavailable {
		e := Event{Kind: EventFinished, Verdict: verdict, Cause: reason}
		path := filepath.Join(p.temp, "leg-failed", "failed-targets.json")
		if data, err := os.ReadFile(path); err == nil {
			var file struct {
				Targets []json.RawMessage `json:"targets"`
			}
			if json.Unmarshal(data, &file) == nil {
				e.FailedTargets = len(file.Targets)
			}
			digest, _ := reapiDigest(path)
			e.FailedTargetsDigest, _, _ = strings.Cut(digest, "/")
		}
		return e
	}
	name, detail := unavailableReason(reason)
	if detail == "" {
		detail = p.reasonDetail
	}
	e := Event{Kind: EventUnavailable, Reason: name, Detail: detail}
	var seen []TargetResult
	for _, t := range p.targets {
		if statusOutcome(t.Status) == Failed {
			seen = append(seen, t)
		}
	}
	path := filepath.Join(p.temp, "failures-seen.json")
	if data, err := json.Marshal(map[string]any{"targets": append([]TargetResult{}, seen...)}); err == nil && os.WriteFile(path, data, 0o600) == nil {
		e.FailuresSeen = len(seen)
		digest, _ := reapiDigest(path)
		e.FailuresSeenDigest, _, _ = strings.Cut(digest, "/")
	}
	return e
}
