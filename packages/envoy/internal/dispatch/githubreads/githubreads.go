package githubreads

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/githubrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

type Read string

const (
	WebhookRedelivery  Read = "webhook_redelivery"
	ArchitectureImport Read = "architecture_import"
	DeliveryReconcile  Read = "delivery_reconcile"
	CIReconcile        Read = "ci_reconcile"
)

const CauseLimit = 1024

const Channel = "dispatch_github_read_attempts"

const (
	recordTimeout = 5 * time.Second
	loadTimeout   = 5 * time.Second
)

type Attempt struct {
	read    Read
	mu      sync.Mutex
	sent    bool
	refused bool
	failed  bool
	failure Failure
}

type Held struct {
	attempt *Attempt
	parent  *Held
	reached atomic.Bool

	mu      sync.Mutex
	settled bool
	kept    bool
	failed  bool
	failure Failure
}

type frame struct {
	attempt *Attempt
	held    *Held
}

type frameKey struct{}

func Begin(ctx context.Context, read Read) (context.Context, *Attempt) {
	attempt := &Attempt{read: read}
	tagged := githubrate.WithCaller(ctx, string(read))
	return context.WithValue(tagged, frameKey{}, frame{attempt: attempt}), attempt
}

func NoteSent(ctx context.Context) {
	current, ok := ctx.Value(frameKey{}).(frame)
	if !ok {
		return
	}
	current.attempt.mu.Lock()
	current.attempt.sent = true
	current.attempt.refused = false
	current.attempt.mu.Unlock()
	for held := current.held; held != nil; held = held.parent {
		held.reached.Store(true)
	}
}

// NoteRefused records that the client refused a request of ctx's read attempt before it went out:
// a redirect's follow-up refused after the attempt's first request was sent leaves the object the
// attempt reads unrequested (Attempt.LastRefused).
func NoteRefused(ctx context.Context) {
	current, ok := ctx.Value(frameKey{}).(frame)
	if !ok {
		return
	}
	current.attempt.mu.Lock()
	current.attempt.refused = true
	current.attempt.mu.Unlock()
}

// LastRefused reports whether the client refused the attempt's last request before it went out
// (NoteRefused).
func (a *Attempt) LastRefused() bool {
	if a == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.refused
}

func NoteFailure(ctx context.Context, err error) {
	if err == nil {
		return
	}
	if current, ok := unfailed(ctx); ok {
		current.note(err)
	}
}

func NoteFailuref(ctx context.Context, format string, args ...any) {
	if current, ok := unfailed(ctx); ok {
		current.note(fmt.Errorf(format, args...))
	}
}

func unfailed(ctx context.Context) (frame, bool) {
	current, ok := ctx.Value(frameKey{}).(frame)
	if !ok {
		return frame{}, false
	}
	if _, failed, _ := current.attempt.Outcome(); failed {
		return frame{}, false
	}
	return current, true
}

func (f frame) note(err error) {
	if f.held != nil {
		f.held.note(err)
		return
	}
	f.attempt.fail(failureOf(err))
}

func (a *Attempt) fail(met Failure) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.failed {
		return
	}
	a.failed = true
	a.failure = met
}

func Hold(ctx context.Context) (context.Context, *Held) {
	current, ok := ctx.Value(frameKey{}).(frame)
	if !ok {
		return ctx, nil
	}
	held := &Held{attempt: current.attempt, parent: current.held}
	return context.WithValue(ctx, frameKey{}, frame{attempt: current.attempt, held: held}), held
}

func (h *Held) note(err error) {
	h.reached.Store(true)
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case !h.settled:
		if !h.failed {
			h.failed = true
			h.failure = failureOf(err)
		}
	case h.kept:
		h.passOn(failureOf(err))
	}
}

func (h *Held) fail(met Failure) {
	h.reached.Store(true)
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case !h.settled:
		if !h.failed {
			h.failed = true
			h.failure = met
		}
	case h.kept:
		h.passOn(met)
	}
}

func (h *Held) passOn(met Failure) {
	if h.parent != nil {
		h.parent.fail(met)
		return
	}
	h.attempt.fail(met)
}

func (h *Held) Keep() {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.settled {
		return
	}
	h.settled = true
	h.kept = true
	if h.failed {
		h.passOn(h.failure)
	}
	h.failed = false
	h.failure = Failure{}
}

func (h *Held) Drop() {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.settled {
		return
	}
	h.settled = true
	h.failed = false
	h.failure = Failure{}
}

func (h *Held) Reached() bool {
	return h != nil && h.reached.Load()
}

func (a *Attempt) Outcome() (sent, failed bool, cause string) {
	sent, failed, failure := a.met()
	return sent, failed, failure.Cause
}

// Failure is the first failure that the attempt met, and empty where it met none.
func (a *Attempt) Failure() Failure {
	_, _, failure := a.met()
	return failure
}

func (a *Attempt) met() (sent, failed bool, failure Failure) {
	if a == nil {
		return false, false, Failure{}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.sent, a.failed, a.failure
}

func Cause(value string) string {
	value = text.StorableReplacement(value)
	if len(value) <= CauseLimit {
		return value
	}
	marker := " … (cut from " + strconv.Itoa(len(value)) + " bytes)"
	head, _ := text.HeadBytes(value, CauseLimit-len(marker))
	return head + marker
}

// Recorder records the newest attempt of a read, with the failure that ended one that did not succeed.
type Recorder func(ctx context.Context, read Read, succeeded bool, failure Failure) error

func Finish(caller context.Context, attempt *Attempt, record Recorder, logger *slog.Logger) {
	if record == nil || attempt == nil || caller.Err() != nil {
		return
	}
	if logger == nil {
		logger = slog.Default()
	}
	read := attempt.read
	sent, failed, failure := attempt.met()
	if !sent && !failed {
		return
	}
	if failed {
		logger.Warn(failedLine, "read", read, "kind", failure.Kind, "cause", failure.Cause)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(caller), recordTimeout)
	defer cancel()
	if err := record(ctx, read, !failed, failure); err != nil {
		logger.Error("dispatch: the newest attempt of a GitHub read was not recorded; GET /healthz names the one before it", "read", read, "error", err)
	}
}

type Recorded struct {
	Read      Read
	At        time.Time
	Succeeded bool
	Cause     string
}

type Copy struct {
	rows atomic.Pointer[map[Read]Recorded]
}

func (c *Copy) Run(ctx context.Context, load func(context.Context) ([]Recorded, error), wake <-chan struct{}, logger *slog.Logger) {
	if logger == nil {
		logger = slog.Default()
	}
	for {
		c.load(ctx, load, logger)
		select {
		case <-ctx.Done():
			return
		case <-wake:
		}
	}
}

func (c *Copy) load(ctx context.Context, load func(context.Context) ([]Recorded, error), logger *slog.Logger) {
	bounded, cancel := context.WithTimeout(ctx, loadTimeout)
	defer cancel()
	recorded, err := load(bounded)
	if err != nil {
		if ctx.Err() == nil {
			logger.Warn("dispatch: the record of GitHub reads was not read; GET /healthz keeps the copy it has", "error", err)
		}
		return
	}
	rows := make(map[Read]Recorded, len(recorded))
	for _, row := range recorded {
		rows[row.Read] = row
	}
	c.rows.Store(&rows)
}

func (c *Copy) Rows() (rows map[Read]Recorded, loaded bool) {
	held := c.rows.Load()
	if held == nil {
		return nil, false
	}
	return *held, true
}
