package rolelease_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

func (w *rcWorld) finishedSend(ctx context.Context, pub string) (s2Msg, error) {
	send := rcSend(pub, recProject)
	hash := rolelease.SendKeyHash(*send.Caller, pub)
	w.ids[pub] = hash
	m, err := w.admit(ctx, rolelease.AdmissionKey(w.gen, hash), send, "")
	if err != nil {
		return m, err
	}
	return m, errors.Join(w.receive(ctx, m), w.settle(ctx, pub))
}

type finishedForm struct {
	name  string
	plant func(ctx context.Context, w *rcWorld, pub string) error
	want  rolelease.RoleSendAnswer
}

// finishedForms are the three ways in which a send is over, each planted with no first answer.
func finishedForms() []finishedForm {
	return []finishedForm{
		{"settled", func(ctx context.Context, w *rcWorld, pub string) error {
			_, err := w.finishedSend(ctx, pub)
			return err
		}, rolelease.RoleSendAnswer{Outcome: rolelease.OutcomeStored}},
		{"refused", func(ctx context.Context, w *rcWorld, pub string) error {
			w.ids[pub] = rolelease.SendKeyHash(*s3Caller(), pub)
			return rcPlantOwn(ctx, w, w.gen, pub)
		}, rcMismatch()},
		{"ended", func(ctx context.Context, w *rcWorld, pub string) error {
			w.ids[pub] = rolelease.SendKeyHash(*s3Caller(), pub)
			key := rolelease.AdmissionKey(w.gen, w.ids[pub])
			_, err := w.oldRecord(ctx, key, rcSend(pub, recProject))
			return errors.Join(err, w.finishLoss(ctx, key, recProject))
		}, s3Lost()},
	}
}

func eachFinished(impl rcImpl, run func(ctx context.Context, w *rcWorld, pub string, want rolelease.RoleSendAnswer) error) error {
	var errs []error
	for _, form := range finishedForms() {
		if err := rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
			const pub = "pub-over"
			if err := form.plant(ctx, w, pub); err != nil {
				return err
			}
			return run(ctx, w, pub, form.want)
		}); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", form.name, err))
		}
	}
	return errors.Join(errs...)
}

func (w *rcWorld) lookedUp(ctx context.Context, pub string) (rolelease.SendLookup, error) {
	lease, err := rolelease.ReadRoleRecord(ctx, w.leases, w.gen, recRole)
	if err != nil {
		return rolelease.SendLookup{}, err
	}
	return w.rc.lookup(ctx, w.leases, lease, rolelease.SendIdentity{Sender: rolelease.VerifiedSender{Caller: rcSender()}, PublicationID: pub, StatedSender: recSender, At: time.Now()})
}

func (w *rcWorld) looksUp(ctx context.Context, when, pub string, want rolelease.LookupStep) error {
	found, err := w.lookedUp(ctx, pub)
	return errors.Join(err, s2Expect(found.Step == want, "%s the send %s is %s from %q, want %s", when, pub, found.Step, found.Key, want))
}

// answersUntil checks that a retry of pub is answered want from an earlier generation up to end, and
// writes nothing there, and that the id is new from end on.
func (w *rcWorld) answersUntil(ctx context.Context, pub string, want rolelease.RoleSendAnswer, end time.Time) error {
	synctest.Sleep(time.Until(end) - time.Nanosecond)
	again, err := rcNoWrite(w, "a retry over an answered record of an earlier generation", func() (rolelease.RoleSendAnswer, error) { return w.retry(ctx, pub, rcSender()) })
	if err := errors.Join(err, s3Answer(again, want)); err != nil {
		return err
	}
	synctest.Sleep(time.Nanosecond)
	return w.looksUp(ctx, "once its window ended", pub, rolelease.LookupNew)
}

func (w *rcWorld) purgedAlone(ctx context.Context) error {
	purged, err := purgeAdmissions(ctx, w.leases, w.gen, recRole, rolelease.PurgeSendRecord)
	return errors.Join(err, s2Expect(purged == 1, "the purge took %d records, want one", purged))
}

func TestAnEarlierGenerationsRecordAnswersOnlyInItsWindow(t *testing.T) {
	real := rcReal()
	rows := []recRow[rcImpl]{
		{"unanswered-then-purged", func(impl rcImpl) error {
			return eachFinished(impl, func(ctx context.Context, w *rcWorld, pub string, want rolelease.RoleSendAnswer) error {
				if err := w.recover(ctx, false); err != nil {
					return err
				}
				first, err := w.retry(ctx, pub, rcSender())
				if err := errors.Join(err, s3Answer(first, want)); err != nil {
					return err
				}
				answered, err := w.recordAt(pub)
				if err := errors.Join(err, s2Expect(answered.AnsweredAt.Equal(time.Now()), "the first answer after the move is recorded at %s in the serving generation", answered.AnsweredAt)); err != nil {
					return err
				}
				synctest.Sleep(rolelease.AnswerWindow)
				return errors.Join(w.purgedAlone(ctx), w.looksUp(ctx, "after its purge", pub, rolelease.LookupNew))
			})
		}},
		{"open-then-purged", func(impl rcImpl) error {
			return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
				m, err := w.post(ctx, recProject)
				if err != nil {
					return err
				}
				if err := errors.Join(w.recover(ctx, false), w.receive(ctx, m), w.settle(ctx, m.pub)); err != nil {
					return err
				}
				synctest.Sleep(rolelease.AnswerWindow)
				return errors.Join(w.purgedAlone(ctx), w.looksUp(ctx, "after the purge of a record that the move carried open", m.pub, rolelease.LookupNew))
			})
		}},
		{"answered-before-the-move", func(impl rcImpl) error {
			return eachFinished(impl, func(ctx context.Context, w *rcWorld, pub string, want rolelease.RoleSendAnswer) error {
				first, err := w.answerRecord(ctx, rolelease.AdmissionKey(w.gen, w.ids[pub]), []string{recProject})
				if err := errors.Join(err, s3Answer(first, want)); err != nil {
					return err
				}
				end := time.Now().Add(rolelease.AnswerWindow)
				if err := w.recover(ctx, false); err != nil {
					return err
				}
				return w.answersUntil(ctx, pub, want, end)
			})
		}},
		{"answered-and-not-finished", func(impl rcImpl) error {
			return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
				m, err := w.post(ctx, recProject)
				if err != nil {
					return err
				}
				end := time.Now().Add(rolelease.AnswerWindow)
				if err := w.recover(ctx, false); err != nil {
					return err
				}
				newer := w.entry(rolelease.AdmissionKey(w.gen, w.ids[m.pub]))
				lost := rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteAdmissionPurge}, rolelease.DeleteOp(newer.Key, newer.Revision))
				if err := w.apply(ctx, &lost); err != nil {
					return err
				}
				return w.answersUntil(ctx, m.pub, rolelease.RoleSendAnswer{Outcome: rolelease.OutcomeStored}, end)
			})
		}},
		{"unanswered-over-two-moves", func(impl rcImpl) error {
			return eachFinished(impl, func(ctx context.Context, w *rcWorld, pub string, want rolelease.RoleSendAnswer) error {
				copies := len(w.roleCopies())
				if err := errors.Join(w.recover(ctx, false), w.recover(ctx, false)); err != nil {
					return err
				}
				synctest.Sleep(leasetest.DuplicateWindow)
				answer, err := w.retry(ctx, pub, rcSender())
				return errors.Join(err, s3Answer(answer, want),
					s2Expect(len(w.roleCopies()) == copies, "the retry after two moves left %d copies, want %d", len(w.roleCopies()), copies))
			})
		}},
		{"wake-pending-over-a-move", func(impl rcImpl) error {
			return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
				var kept rolelease.SendRecord
				for _, form := range sendForms() {
					if form.name == "legacy-keep-wake-pending" {
						kept = form.record
					}
				}
				kept.State, kept.AnsweredAt = rolelease.SendSettled, time.Now().UTC()
				key := recKey(w.gen, kept)
				value, err := rolelease.EncodeAdmissionRecord(key, rolelease.AdmissionRecord{Send: &kept})
				if err != nil {
					return err
				}
				w.leases.Put(key, value)
				if err := w.recover(ctx, false); err != nil {
					return err
				}
				moved, _, err := w.record(recKey(w.gen, kept))
				if err != nil {
					return err
				}
				wake, err := rolelease.RoleWake(moved, s3WakeSubject, []byte("{}"))
				return errors.Join(err, s2Expect(wake.MsgID == kept.WakeID, "after the move the wake is %q, want %q", wake.MsgID, kept.WakeID))
			})
		}},
	}
	leaves := func(waking bool) func(rolelease.CopyPlan, rolelease.RecoveryBasis, []rolelease.MailboxCopy) (rolelease.CopyPlan, error) {
		return boundPlan(func(key string, op *rolelease.KeyOp) bool {
			r, err := rolelease.DecodeAdmissionRecord(key, op.Value)
			return err != nil || r.Send == nil || r.Send.State != rolelease.SendSettled || r.Send.WakePending != waking
		})
	}
	older := func(counts func(r rolelease.SendRecord) bool) func(context.Context, rolelease.Bucket, rolelease.RoleRecord, rolelease.SendIdentity) (rolelease.SendLookup, error) {
		return func(ctx context.Context, b rolelease.Bucket, lease rolelease.RoleRecord, send rolelease.SendIdentity) (rolelease.SendLookup, error) {
			found, err := rolelease.LookUpSend(ctx, b, lease, send)
			if err != nil || found.Step != rolelease.LookupNew {
				return found, err
			}
			info, err := rolelease.ParseKey(found.Key)
			if err != nil {
				return found, err
			}
			key := rolelease.AdmissionKey(info.Generation-1, info.IDHash)
			read, err := b.Get(ctx, key)
			if err != nil || read.Deleted {
				return found, nil
			}
			record, err := rolelease.DecodeAdmissionRecord(key, read.Value)
			if err != nil || record.Send == nil || !counts(*record.Send) {
				return found, err
			}
			return rolelease.SendLookup{Step: rolelease.LookupOwn, Key: key, Read: read, Record: record, Lease: lease}, nil
		}
	}
	recRunRows(t, real, rows, []recFault[rcImpl]{
		{"count-an-unanswered-record-of-an-earlier-generation", "unanswered-then-purged", real.with(func(i *rcImpl) {
			i.lookup = older(func(r rolelease.SendRecord) bool { return r.AnsweredAt.IsZero() })
		})},
		{"count-an-open-record-of-an-earlier-generation", "open-then-purged", real.with(func(i *rcImpl) {
			i.lookup = older(func(r rolelease.SendRecord) bool { return r.State == rolelease.SendStored })
		})},
		{"count-an-answer-with-no-end", "answered-before-the-move", real.with(func(i *rcImpl) {
			i.lookup = older(func(r rolelease.SendRecord) bool { return !r.AnsweredAt.IsZero() })
		})},
		{"write-the-first-answer-into-an-earlier-generation", "answered-before-the-move", real.with(func(i *rcImpl) {
			i.answer = func(key string, read rolelease.Entry, retry rolelease.SendRetry, now time.Time) (rolelease.RetryDecision, error) {
				if r, err := rolelease.DecodeAdmissionRecord(key, read.Value); err == nil && r.Send != nil && r.Send.AnsweredAt.Before(now) {
					r.Send.AnsweredAt = time.Time{}
					if read.Value, err = rolelease.EncodeAdmissionRecord(key, r); err != nil {
						return rolelease.RetryDecision{}, err
					}
				}
				return rolelease.AnswerSendRetry(key, read, retry, now)
			}
		})},
		{"count-only-a-finished-record", "answered-and-not-finished", real.with(func(i *rcImpl) {
			i.lookup = func(ctx context.Context, b rolelease.Bucket, lease rolelease.RoleRecord, send rolelease.SendIdentity) (rolelease.SendLookup, error) {
				found, err := rolelease.LookUpSend(ctx, b, lease, send)
				if err == nil && found.Record.Send != nil && found.Record.Send.State == rolelease.SendStored {
					found.Step, found.Record = rolelease.LookupNew, rolelease.AdmissionRecord{}
				}
				return found, err
			}
		})},
		{"carry-only-open-records", "unanswered-over-two-moves", real.with(func(i *rcImpl) { i.reconcile = leaves(false) })},
		{"leave-a-pending-wake-behind", "wake-pending-over-a-move", real.with(func(i *rcImpl) { i.reconcile = leaves(true) })},
	})
}
