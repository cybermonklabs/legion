package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/softlimit"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type retirementKey struct {
	session, context string
	revision         uint64
}

type pendingRetirement struct {
	fence     Fence
	admission *softlimit.Write
}

// RequestRetirement requests retirement of sid's context cid at revision, the revision of its
// head key the owner read. Catch-up, not this owner, commits the retirement if that revision
// still holds. The request names this owner's term on notifications.envoy.retire.<partition>,
// carries no Nats-Msg-Id, and is an ordinary write conditional on the owner's copy fence.
//
// An uncertain publication is read back at the stream's leader. If no equal record is found,
// the owner renews its copy fence and reads again before resending: the first send then either
// landed before the renewal and is found, or arrives too late and is refused by the new fence.
// A caller whose context ends can resolve the same request on its next call. A copy-fence
// refusal stops the owner; an admission refusal leaves the request for the caller to retry.
func (o *Owner) RequestRetirement(ctx context.Context, sid, cid string, revision uint64) (uint64, error) {
	if o.cfg.Partition == RouterSlot {
		return 0, errors.New("store: the router writes no retirement request")
	}
	o.retirementMu.Lock()
	defer o.retirementMu.Unlock()
	if err := o.Err(); err != nil {
		return 0, err
	}
	body, err := listenerwire.EncodeCatchup(listenerwire.CatchupOwnerRetirementRequest{
		SessionID: sid, ContextID: cid, Term: o.term, Revision: revision,
	})
	if err != nil {
		return 0, err
	}
	key := retirementKey{session: sid, context: cid, revision: revision}
	subject := native.RetirementRequestSubject(uint64(o.cfg.Partition))
	for range maxAttempts {
		if pending, exists := o.retirements[key]; exists {
			if seq, err := o.resolveRetirement(ctx, subject, body, pending); err != nil {
				return 0, err
			} else if seq != 0 {
				delete(o.retirements, key)
				return seq, nil
			}
			delete(o.retirements, key)
		}
		// Take the fence and publish while holding the same lock as fence refreshes and
		// checkpoints. Our own interval must not replace the fence between these two steps.
		o.mu.Lock()
		if o.stopped != nil {
			err := o.stopped
			o.mu.Unlock()
			return 0, err
		}
		fence := copyFenceOf(o.cfg.Partition)
		fence.Seq = o.record.CopyFenceSeq
		// Bound each publication independently so an unanswered send leaves time for leader
		// reads and fence renewal within the caller's deadline.
		attempt, cancel := context.WithTimeout(ctx, o.h.js.Options().DefaultTimeout)
		admitted, seq, err := o.controlAttempt(attempt, fence, subject, body)
		cancel()
		if errors.Is(err, bus.ErrWrongLastSequence) {
			err = o.stopLocked(ErrFenceRefused, err)
		}
		o.mu.Unlock()
		switch {
		case err == nil:
			return seq, nil
		case !errors.Is(err, bus.ErrUnacknowledged):
			return 0, err
		}
		if o.retirements == nil {
			o.retirements = map[retirementKey]pendingRetirement{}
		}
		o.retirements[key] = pendingRetirement{fence: fence, admission: admitted}
	}
	return 0, fmt.Errorf("store: the retirement request of %s/%s at revision %d had no conclusive answer after %d attempts", sid, cid, revision, maxAttempts)
}

// resolveRetirement resolves a previous uncertain send without allowing an unfenced resend.
// Its second leader read is after the renewal's acknowledgement, so no later arrival under
// pending.fence can store an equal request after that read.
func (o *Owner) resolveRetirement(ctx context.Context, subject string, body []byte, pending pendingRetirement) (uint64, error) {
	seq, err := o.findRetirement(ctx, subject, body, pending.fence)
	if err != nil {
		return 0, err
	}
	if seq != 0 {
		pending.admission.Stored()
		return seq, nil
	}
	if err := o.RefreshFences(ctx); err != nil {
		return 0, err
	}
	seq, err = o.findRetirement(ctx, subject, body, pending.fence)
	if err != nil {
		return 0, err
	}
	if seq != 0 {
		pending.admission.Stored()
	} else {
		pending.admission.NotStored()
	}
	return seq, nil
}

// findRetirement scans the request subject, not just its newest value: a request for another
// context may have stored after this one. Equal bytes include the owner's term and head revision.
func (o *Owner) findRetirement(ctx context.Context, subject string, body []byte, fence Fence) (uint64, error) {
	for next := fence.Seq + 1; ; {
		msg, err := o.h.client.NextBySubject(ctx, fence.Stream, subject, next)
		if errors.Is(err, bus.ErrNoMessage) {
			return 0, nil
		}
		if err != nil {
			return 0, fmt.Errorf("store: read back retirement requests on %s: %w", subject, err)
		}
		header := nats.Header(msg.Header)
		if bytes.Equal(msg.Data, body) && header.Get(jetstream.ExpectedLastSubjSeqHeader) == strconv.FormatUint(fence.Seq, 10) &&
			header.Get(jetstream.ExpectedLastSubjSeqSubjHeader) == fence.Subject {
			return msg.Sequence, nil
		}
		next = msg.Sequence + 1
	}
}
