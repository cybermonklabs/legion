package store

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// RetirementResolveEvery is how long a retirement request an owner keeps waits before the owner
// resolves it (Owner.ResolveRetirements), and the least time between two resolutions of one owner:
// so the owner stores at most one copy-fence version an hour for its unanswered requests, and
// publishes a stored request whose retirement has not landed again at most once an hour.
const RetirementResolveEvery = time.Hour

type retirementKey struct {
	session, context string
	revision         uint64
}

type keptRetirement struct {
	fence    Fence
	sent     time.Time
	answered bool
}

// RequestRetirement requests retirement of sid's context cid at revision, the revision of its
// head key the owner read. Catch-up, not this owner, commits the retirement if that revision
// still holds. The request names this owner's term on notifications.envoy.retire.<partition>,
// carries no Nats-Msg-Id, and is conditional on the owner's copy fence. It answers the sequence
// the request is stored at.
//
// The request is sent once, and kept with the copy fence it went under and the time it was sent,
// on the owner's clock, until ResolveRetirements answers it. One whose answer does not come
// answers 0 and no error: the owner reads it back at its next resolution, after it has renewed its
// copy fence, rather than at once, and sends nothing for it while it keeps it unanswered. One
// stored is kept too, so it is published again while its retirement does not land. A copy-fence
// refusal stops the owner once a read of the fence finds another version (fencedControl); any
// other refusal, a full stream among them, and one answered ErrWriteUnavailable, is its error, and
// leaves the request for the caller to send again.
func (o *Owner) RequestRetirement(ctx context.Context, sid, cid string, revision uint64) (uint64, error) {
	if o.cfg.Partition == listenerwire.RouterSlot {
		return 0, errors.New("store: the router writes no retirement request")
	}
	o.retirementMu.Lock()
	defer o.retirementMu.Unlock()
	if err := o.Err(); err != nil {
		return 0, err
	}
	key := retirementKey{session: sid, context: cid, revision: revision}
	if kept, ok := o.retirements[key]; ok && !kept.answered {
		return 0, nil
	}
	body, err := o.retirementBody(key)
	if err != nil {
		return 0, err
	}
	attempt, cancel := context.WithTimeout(ctx, o.h.js.Options().DefaultTimeout)
	fence, _, seq, err := o.fencedControl(attempt, native.RetirementRequestSubject(uint64(o.cfg.Partition)), body)
	cancel()
	switch {
	case err == nil:
		o.keepRetirement(key, keptRetirement{fence: fence, sent: o.clock.Now(), answered: true})
		return seq, nil
	case errors.Is(err, bus.ErrUnacknowledged):
		o.keepRetirement(key, keptRetirement{fence: fence, sent: o.clock.Now()})
		return 0, nil
	}
	return 0, err
}

// ResolveRetirements resolves the retirement requests the owner keeps (RequestRetirement) at now,
// on the owner's clock, and answers those to be sent again, which it keeps no longer: its caller
// sends each again (RequestRetirement) while it still owes it, and drops it otherwise. It resolves
// nothing before RetirementResolveEvery has passed since a request was sent, nor within
// RetirementResolveEvery of its last resolution. Once the oldest request whose answer did not come
// was sent RetirementResolveEvery before now, it renews the copy fence once for all of them
// (RefreshFences), so a send of any that arrives later is refused, and then reads each back at the
// stream's leader from the version it went under (findRetirement): one found is stored, and is
// kept as stored from now; one found nowhere is to be sent again. A stored request sent
// RetirementResolveEvery before now is to be published again too, its retirement not having
// landed while its caller still owes it. A renewal that fails is its error and resolves nothing;
// a read that fails is its error, and leaves that request and those it had not read kept for the
// next resolution.
func (o *Owner) ResolveRetirements(ctx context.Context, now time.Time) ([]protocol.Write, error) {
	o.retirementMu.Lock()
	defer o.retirementMu.Unlock()
	if err := o.Err(); err != nil {
		return nil, err
	}
	if now.Before(o.resolveRetirementsAt) {
		return nil, nil
	}
	every := cmp.Or(o.cfg.RetirementResendEvery, RetirementResolveEvery)
	due := func(kept keptRetirement) bool { return !now.Before(kept.sent.Add(every)) }
	var resolve, renew bool
	for _, kept := range o.retirements {
		if due(kept) {
			resolve = true
			renew = renew || !kept.answered
		}
	}
	if !resolve {
		return nil, nil
	}
	if renew {
		if err := o.RefreshFences(ctx); err != nil {
			return nil, err
		}
	}
	o.resolveRetirementsAt = now.Add(every)
	keys := slices.SortedFunc(func(yield func(retirementKey) bool) {
		for key := range o.retirements {
			if !yield(key) {
				return
			}
		}
	}, func(a, b retirementKey) int {
		return cmp.Or(cmp.Compare(a.session, b.session), cmp.Compare(a.context, b.context), cmp.Compare(a.revision, b.revision))
	})
	var again []protocol.Write
	for _, key := range keys {
		kept := o.retirements[key]
		switch {
		case !kept.answered && renew:
			body, err := o.retirementBody(key)
			if err != nil {
				return again, err
			}
			seq, err := o.findRetirement(ctx, native.RetirementRequestSubject(uint64(o.cfg.Partition)), body, kept.fence)
			if err != nil {
				return again, err
			}
			if seq != 0 {
				o.retirements[key] = keptRetirement{fence: kept.fence, sent: now, answered: true}
				continue
			}
		case !kept.answered || !due(kept):
			continue
		}
		delete(o.retirements, key)
		again = append(again, protocol.Write{Kind: protocol.WriteRetirement, Session: key.session, Context: key.context, Revision: key.revision})
	}
	return again, nil
}

func (o *Owner) retirementBody(key retirementKey) ([]byte, error) {
	return listenerwire.EncodeCatchup(listenerwire.CatchupOwnerRetirementRequest{
		SessionID: key.session, ContextID: key.context, Term: o.term, Revision: key.revision,
	})
}

func (o *Owner) keepRetirement(key retirementKey, kept keptRetirement) {
	if o.retirements == nil {
		o.retirements = map[retirementKey]keptRetirement{}
	}
	o.retirements[key] = kept
}

// findRetirement scans the request subject, not just its newest value: a request for another
// context may have stored after this one. Equal bytes include the owner's term and head revision.
func (o *Owner) findRetirement(ctx context.Context, subject string, body []byte, fence Fence) (uint64, error) {
	for next := fence.Seq + 1; ; {
		msg, err := o.h.client.NextBySubject(ctx, fence.Stream, subject, next)
		err = CountUnreadable(o.h.api.Unreadable, fence.Stream, err)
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
