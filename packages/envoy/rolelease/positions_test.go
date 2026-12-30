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
			return plainDelivery(w.lease(), c, w.recordOf(c))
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
		d, err := plainDelivery(w.lease(), c, w.recordOf(c))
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

func TestACopyWithItsOwnRecordIsNoMail(t *testing.T) {
	type impl struct {
		deliver func(lease rolelease.Lease, c rolelease.MailboxCopy, record *rolelease.SendRecord, copies rolelease.CopyRecords) (rolelease.CopyDelivery, error)
		decided func(state rolelease.ProjectState, seq uint64, own *rolelease.CopyRecord) bool
	}
	real := impl{deliver: rolelease.DeliverCopy, decided: rolelease.CopyDecided}
	nothing := func(what string, d rolelease.CopyDelivery, err error) error {
		return s2Expect(err == nil && !d.Data && d.Gap == nil, "%s is delivered as %+v, %v", what, d, err)
	}
	rows := []recRow[impl]{
		{"whatever-its-record-says", func(i impl) error {
			return copyRun(func(ctx context.Context, w *copyWorld) error {
				sent, err := s2Sends(ctx, w.s2World, recProject, 2)
				if err != nil {
					return err
				}
				var errs []error
				for _, state := range copyStates {
					w.recorded(sent[0].copy, state)
					d, err := i.deliver(w.lease(), sent[0].copy, w.recordOf(sent[0].copy), w.copyRecords())
					errs = append(errs, nothing(fmt.Sprintf("a copy whose record says %s", state), d, err))
				}
				other, err := i.deliver(w.lease(), sent[1].copy, w.recordOf(sent[1].copy), w.copyRecords())
				return errors.Join(append(errs, err, s2Expect(other.Data, "the copy beside it is delivered as %+v", other))...)
			})
		}},
		{"no-copy-of-an-undecided-role", func(i impl) error {
			return copyRun(func(ctx context.Context, w *copyWorld) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				record := w.recordOf(m.copy)
				w.closeAs("marked")
				marked, markedErr := i.deliver(w.lease(), m.copy, record, w.copyRecords())
				w.closeAs("bare")
				bare, bareErr := i.deliver(w.lease(), m.copy, record, w.copyRecords())
				return errors.Join(nothing("a copy under a marked lease", marked, markedErr), nothing("a copy under a bare mark", bare, bareErr))
			})
		}},
		{"a-copy-that-this-build-cannot-read", func(i impl) error {
			return copyRun(func(ctx context.Context, w *copyWorld) error {
				bad, err := w.storeUnreadable(ctx, recProject)
				if err != nil {
					return err
				}
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				w.garbled[m.seq] = true
				alone, aloneErr := i.deliver(w.lease(), bad, nil, w.copyRecords())
				named, namedErr := i.deliver(w.lease(), w.copyAt(ctx, m.seq), w.recordOf(m.copy), w.copyRecords())
				return errors.Join(nothing("an unreadable copy with no record at all", alone, aloneErr), nothing("an unreadable copy that its send names", named, namedErr))
			})
		}},
		{"records-that-do-not-do", func(i impl) error {
			return copyRun(func(ctx context.Context, w *copyWorld) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				other := w.copyRecords()
				other.Generation++
				unread, unreadErr := i.deliver(w.lease(), m.copy, w.recordOf(m.copy), rolelease.CopyRecords{})
				later, laterErr := i.deliver(w.lease(), m.copy, w.recordOf(m.copy), other)
				return errors.Join(s2Expect(errors.Is(unreadErr, rolelease.ErrInvalidRequest) || errors.Is(unreadErr, rolelease.ErrIncompleteEvidence) && !unread.Data, "over records that nobody read the copy is delivered as %+v, %v", unread, unreadErr),
					s2Expect(errors.Is(laterErr, rolelease.ErrInvalidRequest) && !later.Data, "over records of another generation the copy is delivered as %+v, %v", later, laterErr))
			})
		}},
		{"only-told-is-decided", func(i impl) error {
			passed := rolelease.ProjectState{StreamID: s3MailboxStream, Handled: 9, Floor: 12}
			var errs []error
			for state, want := range map[rolelease.CopyState]bool{rolelease.CopyUnread: false, rolelease.CopyPending: false, rolelease.CopyTold: true} {
				own := rolelease.CopyRecord{State: state}
				for _, project := range []rolelease.ProjectState{passed, {StreamID: s3MailboxStream}} {
					errs = append(errs, s2Expect(i.decided(project, 7, &own) == want, "a copy at 7 whose record says %s is decided %t under the bound %d, want %t", state, !want, project.SettledThrough(), want))
				}
			}
			return errors.Join(append(errs, s2Expect(i.decided(passed, 7, nil) && !i.decided(passed, 13, nil), "a copy without a record is not decided by the project's bound"))...)
		}},
	}
	recRunRows(t, real, rows, []recFault[impl]{
		{"deliver-a-copy-by-the-positions-alone", "whatever-its-record-says", impl{decided: real.decided, deliver: func(lease rolelease.Lease, c rolelease.MailboxCopy, record *rolelease.SendRecord, _ rolelease.CopyRecords) (rolelease.CopyDelivery, error) {
			return plainDelivery(lease, c, record)
		}}},
		{"deliver-under-an-undecided-mark", "no-copy-of-an-undecided-role", impl{decided: real.decided, deliver: func(lease rolelease.Lease, c rolelease.MailboxCopy, record *rolelease.SendRecord, copies rolelease.CopyRecords) (rolelease.CopyDelivery, error) {
			lease.Undecided = nil
			return rolelease.DeliverCopy(lease, c, record, copies)
		}}},
		{"take-an-unreadable-copy-for-data", "a-copy-that-this-build-cannot-read", impl{decided: real.decided, deliver: func(lease rolelease.Lease, c rolelease.MailboxCopy, record *rolelease.SendRecord, copies rolelease.CopyRecords) (rolelease.CopyDelivery, error) {
			if _, _, err := rolelease.DecodeStoredRoleCopy(c.Body); err != nil {
				return rolelease.CopyDelivery{Data: true}, nil
			}
			return rolelease.DeliverCopy(lease, c, record, copies)
		}}},
		{"take-unread-records-for-none", "records-that-do-not-do", impl{decided: real.decided, deliver: func(lease rolelease.Lease, c rolelease.MailboxCopy, record *rolelease.SendRecord, _ rolelease.CopyRecords) (rolelease.CopyDelivery, error) {
			return plainDelivery(lease, c, record)
		}}},
		{"decide-a-recorded-copy-by-its-position", "only-told-is-decided", impl{deliver: real.deliver, decided: func(state rolelease.ProjectState, seq uint64, _ *rolelease.CopyRecord) bool {
			return rolelease.CopyDecided(state, seq, nil)
		}}},
	})
}
