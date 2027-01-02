//go:build testhooks

package outbox

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type outboxHooks struct {
	afterRetryArmed      func(wait time.Duration)
	afterIntentPassArmed func(wait time.Duration)
	afterListening       func()
	beforeServeWait      func()
	beforeStandbyWait    func()
}

func (h outboxHooks) runAfterRetryArmed(wait time.Duration) {
	if h.afterRetryArmed != nil {
		h.afterRetryArmed(wait)
	}
}

func (h outboxHooks) runAfterIntentPassArmed(next intentPassDue) {
	if next.relaying && h.afterIntentPassArmed != nil {
		h.afterIntentPassArmed(next.relay)
	}
}

func (h outboxHooks) runAfterListening() {
	if h.afterListening != nil {
		h.afterListening()
	}
}

func (h outboxHooks) runBeforeServeWait() {
	if h.beforeServeWait != nil {
		h.beforeServeWait()
	}
}

func (h outboxHooks) runBeforeStandbyWait() {
	if h.beforeStandbyWait != nil {
		h.beforeStandbyWait()
	}
}

type depsHooks struct {
	StoodBy             func()
	afterHoldRead       func()
	afterHoldLocked     func()
	afterIntentSend     func(model.DeliveryIntent)
	afterIntentSettle   func(model.DeliveryIntent)
	beforeKeptNoticeAck func(sequence uint64) error
	sendEndsTime        time.Duration
}

func (h depsHooks) endSendsWithin(limit time.Duration) time.Duration {
	if h.sendEndsTime > 0 {
		return h.sendEndsTime
	}
	return limit
}

func (h depsHooks) runAfterStoodBy() {
	if h.StoodBy != nil {
		h.StoodBy()
	}
}

func (h depsHooks) runAfterHoldRead() {
	if h.afterHoldRead != nil {
		h.afterHoldRead()
	}
}

func (h depsHooks) runAfterHoldLocked() {
	if h.afterHoldLocked != nil {
		h.afterHoldLocked()
	}
}

func (h depsHooks) armAfterIntentSend(fence *model.Fence, intent model.DeliveryIntent) {
	if h.afterIntentSend != nil {
		fence.OnAnswered = func() { h.afterIntentSend(intent) }
	}
}

func (h depsHooks) runAfterIntentSettle(settled bool, intent model.DeliveryIntent) {
	if settled && h.afterIntentSettle != nil {
		h.afterIntentSettle(intent)
	}
}

func (h depsHooks) runBeforeKeptNoticeAck(sequence uint64) error {
	if h.beforeKeptNoticeAck != nil {
		return h.beforeKeptNoticeAck(sequence)
	}
	return nil
}

type laneHooks struct {
	beforeGateWait func()
}

func (h laneHooks) tookGateBeforeWait(gate *sync.Mutex) bool {
	if h.beforeGateWait == nil {
		return false
	}
	if gate.TryLock() {
		return true
	}
	h.beforeGateWait()
	return false
}

// ExpiryNoticeRefusal is the outbox's judgement of stored, an expiry notice it took from the kept
// notices stream (bus.KeptNoticeExpiredSubject), made before the outbox's transaction: the notice's
// decode and its kind, its role and the subject it was stored on, and the kept-lane copy it names,
// which it reads through reader, in that order. It answers the reason the outbox passes the notice
// over at one of those checks, or "" for a notice that passes them all. The transaction can still
// pass over a notice this answers "" for: a delivery's notice when the store holds no delivery of
// its post to the notice's role (settleKeptDelivery), and an outbox copy's notice when its event was
// never routed to that role (routedEventToRole). An error is a failed read of the kept lane, on which
// the outbox records nothing and takes the notice again after its durable's AckWait.
// The notice's sequence is from ENVOY_KEPT_NOTICES and its copy's sequence is from
// ENVOY_NOTIFICATIONS. Comparing those counters can reject a valid copy, so the bound comes
// from a stream-info read of ENVOY_NOTIFICATIONS.
func ExpiryNoticeRefusal(ctx context.Context, reader KeptLaneReader, stored bus.StoredMessage) (string, error) {
	read, err := readExpiryNotice(ctx, reader, keptNotice{subject: stored.Subject, data: stored.Data, sequence: stored.Sequence})
	if err != nil || read.refusal == nil {
		return "", err
	}
	return read.refusal.Error(), nil
}

// Envelope is the envelope the outbox publishes event under and the subject it publishes it on for
// whoever follows its owner, where it has one (ownerSubjects), slug naming the document of a
// document's event.
// A reader of the bus that must be handed what the outbox sends, the event store's tests
// (internal/dispatch/telemetry), builds both here rather than copy the outbox's rule. event is as
// the bus carries it: a Legion record (a type of model.RecordEventTypes) names the issue its
// payload names and that issue's project, which its row leaves null and readBatchSQL joins, so
// Envelope takes them off as the row holds them. A record that names no issue has no envelope, as
// a row whose issue the join cannot find has none.
// An unsubscribe request, a subscription.remove_requested without pending: true, goes out as
// subscription.removed, the form in which a session's program takes it.
func Envelope(event model.Event, slug string) (contracts.Envelope, []string, error) {
	event, _ = asPublished(event)
	var record *recordIssue
	if slices.Contains(model.RecordEventTypes, event.Type) {
		if event.IssueKey == nil {
			return contracts.Envelope{}, nil, fmt.Errorf("a %s names no issue, which its envelope carries", event.Type)
		}
		record = &recordIssue{key: *event.IssueKey, project: event.Project}
		event.IssueKey, event.Project = nil, ""
	}
	item, err := envelope(event, slug, record)
	if err != nil {
		return contracts.Envelope{}, nil, err
	}
	return item, ownerSubjects(event, item), nil
}
