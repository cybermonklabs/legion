package outbox

import (
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/lonecr"
	"github.com/sjawhar/envoy/internal/metrics"
)

type heldCopies struct {
	clock      clock.Clock
	mu         sync.Mutex
	rows       map[heldCopyKey]*heldCopy
	swept      time.Time
	registered sync.Once
}

type heldCopyKey struct {
	comment, destination string
}

type heldCopy struct {
	owner       string
	since, seen time.Time
	warned      bool
}

func newHeldCopies(clk clock.Clock) *heldCopies {
	return &heldCopies{clock: clk, rows: map[heldCopyKey]*heldCopy{}}
}

func (h *heldCopies) register(registry *metrics.Registry) {
	if h == nil || registry == nil {
		return
	}
	h.registered.Do(func() {
		registry.NewGaugeFunc("envoy_dispatch_outbox_fallback_copies_held",
			"Fallback copies of comment mentions that wait behind an earlier event of their owner the outbox still owes a send their recipient may take",
			func() int64 { count, _ := h.samples(h.clock.Now()); return count })
		registry.NewGaugeFunc("envoy_dispatch_outbox_fallback_copy_held_oldest_seconds",
			"How long the oldest fallback copy of a comment mention has waited behind an earlier event of its owner, in whole seconds",
			func() int64 { _, oldest := h.samples(h.clock.Now()); return int64(oldest / time.Second) })
	})
}

func (h *heldCopies) hold(row fallbackCopy, event model.Event, by model.MentionCopyHolder) {
	if h == nil {
		return
	}
	now := h.clock.Now()
	key := heldCopyKey{comment: row.commentID, destination: row.destination}
	h.mu.Lock()
	if now.Sub(h.swept) > fallbackClaim {
		for stale, entry := range h.rows {
			if now.Sub(entry.seen) > fallbackClaim {
				delete(h.rows, stale)
			}
		}
		h.swept = now
	}
	entry := h.rows[key]
	if entry == nil {
		entry = &heldCopy{owner: eventOwner(event), since: now}
		h.rows[key] = entry
	}
	entry.seen = now
	warn := !entry.warned && now.Sub(entry.since) >= model.MentionCopyHeldWarnAfter
	entry.warned = entry.warned || warn
	owner, since := entry.owner, entry.since
	h.mu.Unlock()
	if warn {
		publishError := ""
		if by.PublishError != nil {
			publishError = *by.PublishError
		}
		slog.Warn("dispatch outbox: a fallback copy of a mention waits behind an earlier event of its owner",
			"owner", owner, "comment_id", row.commentID, "destination", lonecr.Diagnostic(row.destination),
			"event_id", by.EventID, "publish_error", lonecr.Diagnostic(publishError), "held_for", now.Sub(since).Round(time.Second))
	}
}

func (h *heldCopies) forget(row fallbackCopy) {
	if h == nil {
		return
	}
	h.mu.Lock()
	delete(h.rows, heldCopyKey{comment: row.commentID, destination: row.destination})
	h.mu.Unlock()
}

func (h *heldCopies) samples(now time.Time) (count int64, oldest time.Duration) {
	if h == nil {
		return 0, 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, entry := range h.rows {
		if now.Sub(entry.seen) > fallbackClaim {
			continue
		}
		count++
		oldest = max(oldest, now.Sub(entry.since))
	}
	return count, oldest
}

func eventOwner(event model.Event) string {
	switch {
	case event.IssueKey != nil:
		return *event.IssueKey
	case event.ArtifactID != nil:
		return *event.ArtifactID
	}
	return event.Project
}
