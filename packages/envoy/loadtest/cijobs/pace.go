package cijobs

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
)

const maxBatchDuration = 170 * time.Second

type Action string

const (
	Continue    Action = "continue"
	Pause       Action = "pause"
	Backoff     Action = "backoff"
	EndBatch    Action = "end-batch"
	Unreadable  Action = "repository-unreadable"
	OmitRun     Action = "omit-run"
	OmitSHA     Action = "omit-sha"
	Stop        Action = "stop"
	Done        Action = "done"
	SaveFailure Action = "save-failed"
)

// Decision is an instruction to the collector, not a sleep or a mutation of collected data.
// Commit is false on an unsaved batch; ReadRun asks for the one cause-naming read after a 404.
type Decision struct {
	Action          Action
	NextAt          time.Time
	Delay           time.Duration
	Exit            int
	ReadRun, Commit bool
	Reason          string
}

// PaceState is persisted per installation. OwnCalls counts our requests, not GitHub's Used
// header (which includes every other holder of the token). SecondaryStreak survives batches.
type PaceState struct {
	ResetAt             time.Time `json:"reset_at,omitzero"`
	OwnCalls            int       `json:"own_calls"`
	Limit               int       `json:"limit"`
	Remaining           int       `json:"remaining"`
	RemainingKnown      bool      `json:"remaining_known"`
	PauseUntil          time.Time `json:"pause_until,omitzero"`
	SecondaryStreak     int       `json:"secondary_streak"`
	Failures            int       `json:"failures"`
	Stopped             bool      `json:"stopped"`
	StopAnswer          *Answer   `json:"stop_answer,omitempty"`
	ResumedFromUploadAt time.Time `json:"resumed_from_upload_at,omitzero"`
	UploadResumeUntil   time.Time `json:"upload_resume_until,omitzero"`
	PauseReason         string    `json:"pause_reason,omitempty"`
}

type Pacer struct {
	State        PaceState
	now          func() time.Time
	batchStart   time.Time
	backoffUntil time.Time
}

func NewPacer(now func() time.Time, state PaceState) *Pacer {
	if now == nil {
		now = time.Now
	}
	return &Pacer{now: now, State: state}
}
func (p *Pacer) BeginBatch() {
	p.batchStart = p.now()
	p.backoffUntil = time.Time{}
}

// ResumeFromUpload is used only when the local state is missing. Calls in a lost batch may
// have opened an unrecorded reset window; a full hour without reads retires every such window.
func (p *Pacer) ResumeFromUpload() {
	now := p.now()
	p.State.ResumedFromUploadAt = now
	p.State.UploadResumeUntil = now.Add(time.Hour)
	if p.State.PauseUntil.Before(p.State.UploadResumeUntil) {
		p.State.PauseUntil = p.State.UploadResumeUntil
	}
	p.State.PauseReason = "uploaded state may omit calls from a lost batch; wait one full reset window"
}
func (p *Pacer) reset(now time.Time) {
	expired := !p.State.ResetAt.IsZero() && !now.Before(p.State.ResetAt)
	if !p.State.UploadResumeUntil.IsZero() && !now.Before(p.State.UploadResumeUntil) {
		expired = true
		p.State.UploadResumeUntil = time.Time{}
	}
	if expired {
		p.State.OwnCalls = 0
		p.State.ResetAt = time.Time{}
		p.State.RemainingKnown = false
	}
}
func (p *Pacer) pause(until time.Time) Decision {
	if until.After(p.State.PauseUntil) {
		p.State.PauseUntil = until
	}
	return Decision{Action: Pause, NextAt: p.State.PauseUntil, Commit: true, Reason: p.State.PauseReason}
}

func (p *Pacer) allowanceReached() bool {
	return p.State.Limit > 0 && (p.State.OwnCalls >= max(p.State.Limit/5, 1) ||
		p.State.RemainingKnown && p.State.Remaining*2 < p.State.Limit)
}

// Before must be called before a request and again after a backoff. The fifth failed request
// still receives its 32-second backoff; when it ends the batch yields for five minutes.
func (p *Pacer) Before(resumeAfterLimit bool) Decision {
	now := p.now()
	p.reset(now)
	if p.State.Stopped {
		if !resumeAfterLimit {
			return Decision{Action: Stop, Exit: 20, Commit: true, Reason: "the installation is stopped after six secondary-limit answers; explicit resume is required"}
		}
		p.State.Stopped = false
		p.State.StopAnswer = nil
		p.State.SecondaryStreak = 0
		if p.State.PauseUntil.Before(p.State.UploadResumeUntil) {
			p.State.PauseUntil = p.State.UploadResumeUntil
		}
	}
	// Response classification can return before its allowance check. Check the saved counters
	// here as well, so an omission or retry never authorizes a request past the window's bound.
	if p.allowanceReached() {
		if p.State.ResetAt.IsZero() {
			p.State.ResetAt = now.Add(time.Hour)
		}
		return p.pause(p.State.ResetAt)
	}
	if now.Before(p.State.PauseUntil) {
		return Decision{Action: Pause, NextAt: p.State.PauseUntil, Commit: true, Reason: p.State.PauseReason}
	}
	p.State.PauseUntil = time.Time{}
	p.State.PauseReason = ""
	if now.Before(p.backoffUntil) {
		return Decision{Action: Backoff, NextAt: p.backoffUntil, Delay: p.backoffUntil.Sub(now), Commit: true}
	}
	if p.State.Failures >= 5 {
		p.State.Failures = 0
		p.State.PauseReason = "five transient failures; wait five minutes before retrying"
		d := p.pause(now.Add(5 * time.Minute))
		d.Action = EndBatch
		d.Exit = 10
		return d
	}
	if !p.batchStart.IsZero() && now.Sub(p.batchStart) >= maxBatchDuration {
		return Decision{Action: EndBatch, Exit: 10, NextAt: now, Commit: true}
	}
	return Decision{Action: Continue, Commit: true}
}
func (p *Pacer) Observe(a Answer, err error) Decision {
	now := p.now()
	p.reset(now)
	kind := a.ErrorKind
	var read *ReadError
	if errors.As(err, &read) {
		kind = read.Kind
	}
	if errors.Is(err, context.Canceled) {
		kind = FailureCanceled
	}
	p.State.OwnCalls++
	if limit, ok := a.RateLimit(); ok {
		p.State.Limit = limit
	}
	remaining, hasRemaining := a.Remaining()
	if hasRemaining {
		p.State.Remaining = remaining
		p.State.RemainingKnown = true
	}
	if reset, ok := a.Reset(); ok && reset.After(now) {
		p.State.ResetAt = reset
	} else if p.State.ResetAt.IsZero() {
		// A headerless attempt can still have spent a call. Persist this boundary before any
		// early return; a restored batch must not start another allowance in the same hour.
		p.State.ResetAt = now.Add(time.Hour)
	}
	if kind == FailureCanceled {
		return Decision{Action: EndBatch, Exit: 10, NextAt: now, Commit: true, Reason: "read canceled; request remains pending"}
	}
	if kind == FailureRefused {
		return Decision{Action: Unreadable, Commit: true, Reason: a.Error}
	}
	if a.Status == http.StatusProxyAuthRequired {
		return Decision{Action: EndBatch, Exit: 10, NextAt: now, Commit: true, Reason: "broker grant ended; obtain a new grant"}
	}
	if err != nil || a.Error != "" || a.Status >= 500 {
		p.State.Failures++
		delay := time.Second * time.Duration(1<<min(p.State.Failures, 5))
		p.backoffUntil = now.Add(delay)
		return Decision{Action: Backoff, Delay: delay, NextAt: p.backoffUntil, Commit: true}
	}
	p.State.Failures = 0
	p.backoffUntil = time.Time{}
	retry, hasRetry := a.RetryAfter(now)
	if (a.Status == 403 || a.Status == 429) && hasRetry || hasRemaining && remaining == 0 {
		until := p.State.ResetAt
		if retryAt := now.Add(retry); hasRetry && retryAt.After(until) {
			until = retryAt
		}
		return p.pause(until)
	}
	secondary := a.Status == 429 || a.Status == 403 && secondaryMessage(a)
	if secondary {
		p.State.SecondaryStreak++
		if p.State.SecondaryStreak >= 6 {
			p.State.Stopped = true
			copy := a
			p.State.StopAnswer = &copy
			return Decision{Action: Stop, Exit: 20, Commit: true, Reason: "six secondary-limit answers in a row"}
		}
		return p.pause(now.Add(time.Minute * time.Duration(1<<(p.State.SecondaryStreak-1))))
	}
	p.State.SecondaryStreak = 0
	if a.Status == 403 {
		return Decision{Action: Unreadable, Commit: true, Reason: string(a.Body) + a.BodyText}
	}
	if a.Status == 404 {
		switch a.Purpose {
		case "jobs", "attempt-jobs", "run-attempt":
			return Decision{Action: OmitRun, ReadRun: true, Commit: true, Reason: "run read failed; omit every page and read the run once to name the cause"}
		default:
			return Decision{Action: Unreadable, Commit: true, Reason: "repository read returned 404"}
		}
	}
	if a.Status == 422 && (a.Purpose == "suite-check-runs" || a.Purpose == "check-suites") {
		return Decision{Action: OmitSHA, Commit: true, Reason: "commit no longer available"}
	}
	if a.Status < 200 || a.Status >= 300 {
		return Decision{Action: Unreadable, Commit: true, Reason: "GitHub refused the read"}
	}
	if p.allowanceReached() {
		return p.pause(p.State.ResetAt)
	}
	return Decision{Action: Continue, Commit: true}
}
func (p *Pacer) Done() Decision { return Decision{Action: Done, Exit: 0, Commit: true} }
func (p *Pacer) SaveFailed(err error) Decision {
	reason := "save failed"
	if err != nil {
		reason = err.Error()
	}
	return Decision{Action: SaveFailure, Exit: 1, Reason: reason}
}

func secondaryMessage(a Answer) bool {
	var body struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(a.Body, &body) == nil {
		return strings.Contains(strings.ToLower(body.Message), "secondary rate limit")
	}
	return strings.Contains(strings.ToLower(a.BodyText), "secondary rate limit")
}

// beforeRead limits admission, never the lifetime of a request that has already been charged.
func (p *Pacer) beforeRead(ctx context.Context, resume bool, batchSeconds int) Decision {
	if err := ctx.Err(); err != nil {
		return Decision{Action: EndBatch, Exit: 10, NextAt: p.now(), Commit: true, Reason: err.Error()}
	}
	d := p.Before(resume)
	if d.Action != Continue && d.Action != Backoff {
		return d
	}
	cutoff := p.batchStart.Add(min(time.Duration(batchSeconds)*time.Second, maxBatchDuration-ReadTimeout))
	now := p.now()
	if now.Before(cutoff) && (d.Action != Backoff || d.NextAt.Before(cutoff)) {
		return d
	}
	if d.Action == Backoff {
		d = p.pause(d.NextAt)
		d.Action = EndBatch
		d.Exit = 10
		return d
	}
	return Decision{Action: EndBatch, Exit: 10, NextAt: now, Commit: true}
}
