package rolelease_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/rolelease"
)

const s2MovedStream = "efefefefefefefefefefefefefefefef"

type positionImpl struct {
	clamp   func(state rolelease.ProjectState, tail uint64) rolelease.ProjectState
	deliver func(w *s2World, c rolelease.MailboxCopy) (rolelease.CopyDelivery, error)
}

func TestPositionMoveKeepsUnreadMailWhenStoredTimesFall(t *testing.T) {
	real := positionImpl{
		clamp: rolelease.ClampPositions,
		deliver: func(w *s2World, c rolelease.MailboxCopy) (rolelease.CopyDelivery, error) {
			return rolelease.DeliverCopy(w.lease(), c, w.recordOf(c))
		},
	}
	rows := []recRow[positionImpl]{
		{"clamp-to-tail", func(impl positionImpl) error {
			return s2Run(s2Real(), true, func(ctx context.Context, w *s2World) error {
				read, err := s2Sends(ctx, w, recProject, 2)
				if err != nil {
					return err
				}
				tail := w.mailbox.Cut()
				expired, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				for _, m := range read {
					if _, err := w.receipt(ctx, w.req(m), false); err != nil {
						return err
					}
				}
				synctest.Sleep(rolelease.ExpiryWindow)
				if _, err := w.expire(ctx, recProject); err != nil {
					return err
				}
				w.mailbox.NextStoredAt(read[0].copy.StoredAt.Add(-time.Hour))
				unread, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				before := w.state(recProject)
				if before.Handled != read[1].seq || before.Floor != expired.seq {
					return fmt.Errorf("before the move the project holds handled %d floor %d", before.Handled, before.Floor)
				}
				d, err := impl.deliver(w, unread.copy)
				if err != nil || !d.Data {
					return fmt.Errorf("the unread copy stored at %s, before the read copies, is not delivered as data: %+v %v", unread.copy.StoredAt, d, err)
				}
				for _, cut := range []uint64{read[1].seq, read[0].seq} {
					clamped := impl.clamp(before, cut)
					if clamped.Handled != min(before.Handled, cut) || clamped.Floor != min(before.Floor, cut) {
						return fmt.Errorf("the clamp to tail %d leaves handled %d floor %d, want each at most the tail", cut, clamped.Handled, clamped.Floor)
					}
				}
				w.mailbox.Restore(tail, s2MovedStream)
				w.change(func(a *rolelease.Active) {
					state := impl.clamp(a.Projects[recProject], read[1].seq)
					state.StreamID = s2MovedStream
					a.Projects[recProject] = state
				})
				listing, err := w.leases.List(ctx, fmt.Sprintf("seq.%d.%s.%s.*", s3Gen, recRole, recProject))
				if err != nil {
					return err
				}
				for _, e := range listing.Entries {
					if info, err := rolelease.ParseKey(e.Key); err == nil && !e.Deleted && info.Sequence > read[1].seq {
						if err := w.apply(ctx, &rolelease.Batch{Bucket: rolelease.LeaseBucket, Ops: []rolelease.KeyOp{rolelease.DeleteOp(e.Key, e.Revision)}}); err != nil {
							return err
						}
					}
				}
				after := w.state(recProject)
				fresh, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				d, err = impl.deliver(w, fresh.copy)
				return errors.Join(err,
					s2Expect(after.Handled == read[1].seq && after.Floor == read[1].seq, "the move left handled %d floor %d, want both clamped to the tail %d", after.Handled, after.Floor, read[1].seq),
					s2Expect(fresh.seq == read[1].seq+1 && d.Data, "the new history's first copy %d is delivered as %+v, want data", fresh.seq, d),
				)
			})
		}},
	}
	storedTime := real
	storedTime.deliver = func(w *s2World, c rolelease.MailboxCopy) (rolelease.CopyDelivery, error) {
		d, err := rolelease.DeliverCopy(w.lease(), c, w.recordOf(c))
		if handled, herr := w.mailbox.Get(context.Background(), w.state(recProject).Handled); herr == nil && !c.StoredAt.After(handled.StoredAt) {
			d.Data = false
		}
		return d, err
	}
	keepOutOfTail := real
	keepOutOfTail.clamp = func(state rolelease.ProjectState, _ uint64) rolelease.ProjectState { return state }
	recRunRows(t, real, rows, []recFault[positionImpl]{
		{"use stored time as progress", "clamp-to-tail", storedTime},
		{"retain an out-of-tail position or floor", "clamp-to-tail", keepOutOfTail},
	})
}
