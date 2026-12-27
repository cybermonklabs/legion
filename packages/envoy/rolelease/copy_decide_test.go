package rolelease_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

type copyDecide func(in rolelease.CopyExpiryInput) (rolelease.CopyExpiryStep, error)

type copyImpl struct {
	expire copyDecide
	again  func(in rolelease.CopyExpiryInput, letters rolelease.DeadLetterRead) (rolelease.CopyExpiryStep, error)
	unread func(in rolelease.UnreadInput) (*rolelease.Batch, error)
	told   func(lease rolelease.RoleRecord, records rolelease.CopyRecords, c rolelease.MailboxCopy, notices rolelease.StreamHistory) (rolelease.ToldCopy, error)
	drop   func(records rolelease.CopyRecords, read rolelease.SequenceRead) (*rolelease.Batch, error)
}

func copyReal() copyImpl {
	return copyImpl{
		expire: rolelease.DecideCopyExpiry, again: rolelease.DecideCopyRead, unread: rolelease.DecideUnread,
		told: rolelease.DecideToldCopy, drop: rolelease.DecideCopyRecordDelete,
	}
}

func (i copyImpl) with(change func(i *copyImpl)) copyImpl {
	change(&i)
	return i
}

// before changes what each decision over one copy takes, and after what it gives.
func (i copyImpl) before(change func(in *rolelease.CopyExpiryInput)) copyImpl {
	return i.with(func(i *copyImpl) {
		i.expire = func(in rolelease.CopyExpiryInput) (rolelease.CopyExpiryStep, error) {
			change(&in)
			return rolelease.DecideCopyExpiry(in)
		}
		i.again = func(in rolelease.CopyExpiryInput, letters rolelease.DeadLetterRead) (rolelease.CopyExpiryStep, error) {
			change(&in)
			return rolelease.DecideCopyRead(in, letters)
		}
	})
}

func (i copyImpl) after(change func(in rolelease.CopyExpiryInput, step rolelease.CopyExpiryStep) rolelease.CopyExpiryStep) copyImpl {
	return i.with(func(i *copyImpl) {
		i.expire = func(in rolelease.CopyExpiryInput) (rolelease.CopyExpiryStep, error) {
			step, err := rolelease.DecideCopyExpiry(in)
			return change(in, step), err
		}
		i.again = func(in rolelease.CopyExpiryInput, letters rolelease.DeadLetterRead) (rolelease.CopyExpiryStep, error) {
			step, err := rolelease.DecideCopyRead(in, letters)
			return change(in, step), err
		}
	})
}

type copyWorld struct {
	*s2World
	garbled    map[uint64]bool
	recoveries []rolelease.StreamRecovery
}

func copyRun(run func(ctx context.Context, w *copyWorld) error) error {
	return s2Run(s2Real(), true, func(ctx context.Context, w *s2World) error {
		return run(ctx, &copyWorld{s2World: w, garbled: map[uint64]bool{}})
	})
}

func (w *copyWorld) closeAs(form string) {
	lease, mark := w.lease(), &rolelease.Undecided{StreamID: s3MailboxStream, Sequence: 1}
	bare := rolelease.Lease{Generation: lease.Generation, Role: lease.Role}
	guard := &rolelease.Activating{
		ActivationID: recActivation, Phase: rolelease.PhaseGuard, GuardedAt: rolelease.RecordTime(time.Now()),
		Recovery: &rolelease.RecoveryRef{Generation: s3Gen, RecoveryID: "advance-3"},
	}
	switch form {
	case "marked":
		lease.Undecided = mark
	case "bare":
		lease, bare.Undecided = bare, mark
		lease = bare
	case "guarded":
		bare.Activating = guard
		lease = bare
	case "unleased":
		guard.Phase, bare.Activating = rolelease.PhaseUnleased, guard
		lease = bare
	}
	w.put(lease)
}

func copyKeyRead(b *leasetest.Bucket, key string) rolelease.LeaseRead {
	ctx := context.Background()
	read := rolelease.LeaseRead{Key: key, UpTo: b.LastSequence()}
	if entry, err := b.Get(ctx, key); err == nil {
		return rolelease.LeaseRead{Key: key, Found: true, Entry: entry}
	}
	read.Absent, _ = b.Absent(ctx, key)
	return read
}

func (w *copyWorld) forget(ctx context.Context, key string) error {
	return w.apply(ctx, &rolelease.Batch{Bucket: rolelease.LeaseBucket, Ops: []rolelease.KeyOp{rolelease.DeleteOp(key, w.entry(key).Revision)}})
}

// noCopies are the copy records of a role none of whose copies has one, as listed upTo.
func noCopies(leaseKey string, upTo uint64) rolelease.CopyRecords {
	info, err := rolelease.ParseKey(leaseKey)
	if err != nil {
		panic(err)
	}
	records, err := rolelease.ReadCopyRecords(info.Generation, info.Role, rolelease.Listing{Filters: []string{rolelease.CopyRecordFilter(info.Generation)}, LastSequence: upTo, Tail: upTo})
	if err != nil {
		panic(err)
	}
	return records
}

func noCopiesOf(read rolelease.LeaseRead) rolelease.CopyRecords {
	return noCopies(read.Key, max(read.Entry.Revision, read.Entry.UpTo, read.UpTo))
}

// The plain decisions are those over a role none of whose copies has a record of its own.
func plainReceipt(read rolelease.LeaseRead, req rolelease.ReceiptRequest, e copyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
	e.Copies = noCopiesOf(read)
	return receiptOn(read, req, e, scan)
}

func plainExpiry(read rolelease.LeaseRead, c rolelease.MailboxCopy, record rolelease.SendRecord, scan rolelease.PrefixScan, now time.Time) (rolelease.ExpiryDecision, error) {
	return expiryOn(read, c, record, noCopiesOf(read), scan, now)
}

func plainOwed(read rolelease.LeaseRead, key string, entry rolelease.Entry, scan rolelease.PrefixScan, streamID string) (rolelease.OwedDecision, error) {
	return rolelease.DecideOwed(read, key, entry, noCopiesOf(read), scan, streamID)
}

func plainInputClaim(read rolelease.LeaseRead, req rolelease.InputClaimRequest, stored *rolelease.MailboxCopy, record *rolelease.SendRecord) (rolelease.InputClaimDecision, error) {
	return inputClaimOn(read, req, stored, record, noCopiesOf(read))
}

func plainDelivery(lease rolelease.Lease, c rolelease.MailboxCopy, record *rolelease.SendRecord) (rolelease.CopyDelivery, error) {
	key, err := lease.Key()
	if err != nil {
		return rolelease.CopyDelivery{}, err
	}
	return rolelease.DeliverCopy(lease, c, record, noCopies(key, 1))
}

func plainPurge(key string, read rolelease.Entry, index *rolelease.Entry, group *rolelease.KeyRead, lease rolelease.LeaseRead, now time.Time) (rolelease.Batch, error) {
	return rolelease.PurgeSendRecord(key, read, index, group, lease, noCopiesOf(lease), now)
}

func plainSettle(key string, read rolelease.Entry, lease rolelease.Lease, stored *rolelease.MailboxCopy) (rolelease.SendRecord, rolelease.Batch, error) {
	leaseKey, err := lease.Key()
	if err != nil {
		return rolelease.SendRecord{}, rolelease.Batch{}, err
	}
	return rolelease.SettleSendRecord(key, read, lease, stored, noCopies(leaseKey, read.Revision))
}

func (w *copyWorld) copyAt(ctx context.Context, seq uint64) rolelease.MailboxCopy {
	c, err := w.mailbox.Get(ctx, seq)
	if err != nil {
		panic(fmt.Sprintf("the world holds no copy at %d: %v", seq, err))
	}
	if w.garbled[seq] {
		c.Body = []byte(`{"form":"of a later build"}`)
	}
	return c
}

func (w *copyWorld) history(ctx context.Context) rolelease.StreamHistory {
	info, err := w.notes.Info(ctx)
	if err != nil {
		panic(err)
	}
	return rolelease.StreamHistory{StreamID: info.StreamID, Recoveries: w.recoveries}
}

func (w *copyWorld) input(ctx context.Context, seq uint64) rolelease.CopyExpiryInput {
	lease, err := w.read().Record()
	if err != nil {
		panic(err)
	}
	info, err := w.mailbox.Info(ctx)
	if err != nil {
		panic(err)
	}
	c := w.copyAt(ctx, seq)
	return rolelease.CopyExpiryInput{
		Lease: lease, Records: w.copyRecords(), Copy: c, Mailbox: rolelease.StreamPosition{StreamID: info.StreamID, Sequence: info.LastSequence},
		Copies: w.subjectCopies(ctx, w.mailbox, c.Subject), Send: copyKeyRead(w.leases, w.byPub[c.PublicationID]),
		Notices: rolelease.NoticeRead{Read: true, History: w.history(ctx), Sent: (&rcWorld{s2World: w.s2World}).sentNotices()}, Now: time.Now(),
	}
}

func (w *copyWorld) held(seq uint64) *rolelease.HeldCopyRecord {
	records, err := w.copyRecords().All()
	if err != nil {
		panic(err)
	}
	for _, r := range records {
		if r.Sequence == seq {
			return &r
		}
	}
	return nil
}

// record puts a copy's own record, as an earlier step or build left it.
func (w *copyWorld) recorded(c rolelease.MailboxCopy, state rolelease.CopyState) rolelease.CopyRecord {
	record := rolelease.CopyRecord{State: state, StreamID: c.StreamID, Sequence: c.Sequence, StoredAt: c.StoredAt, Nonce: s3Hex(0x9000 + int(c.Sequence))}
	if state == rolelease.CopyTold {
		record.EndedBy = &rolelease.DebtEnd{Stream: rolelease.NotificationStream, StreamID: s2NotesStream, Sequence: 1}
	}
	w.putCopyRecord(recRole, record)
	return record
}

func (w *copyWorld) putCopyRecord(role string, record rolelease.CopyRecord) {
	key, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindCopyRecord, Generation: s3Gen, Role: role, Sequence: record.Sequence})
	if err != nil {
		panic(err)
	}
	value, err := rolelease.EncodeCopyRecord(key, record)
	if err != nil {
		panic(err)
	}
	w.leases.Put(key, value)
}

func recordWritten(batch *rolelease.Batch) (state string) {
	for _, op := range batch.Ops {
		if !strings.HasPrefix(op.Key, "copy.") {
			continue
		}
		record, err := rolelease.DecodeCopyRecord(op.Key, op.Value)
		if err != nil {
			return err.Error()
		}
		state = string(record.State)
	}
	return state
}

func (w *copyWorld) senderNotice(step rolelease.CopyExpiryStep) (rolelease.Publish, error) {
	slot, reason, readState := *step.Slot, rolelease.NoticeRefused, rolelease.ReadState("")
	if slot.Notice != nil {
		reason, readState = slot.Notice.Reason, slot.Notice.ReadState
	}
	headers := native.Headers{{Name: s2ReasonHeader, Value: string(reason)}}
	if at := rolelease.NoticeOriginal(slot, step.Send); at != nil {
		headers = append(headers, native.HeaderField{Name: s2OriginalHeader, Value: fmt.Sprintf("%s %d", at.StreamID, at.Sequence)})
	}
	p, err := rolelease.SenderNotice(slot, s2NoticeTopic, headers, s2NoticeBody("session", step.Publish.MsgID, "", readState))
	if err == nil && p.MsgID != step.Publish.MsgID {
		err = fmt.Errorf("the slot's notice has the id %q, and the step's %q", p.MsgID, step.Publish.MsgID)
	}
	return p, err
}

// finish runs decide for the copy at seq to its end, as the service does, and names each step.
func (w *copyWorld) finish(ctx context.Context, seq uint64, decide copyDecide) ([]string, error) {
	var steps []string
	for range 12 {
		step, err := decide(w.input(ctx, seq))
		switch {
		case err != nil:
			return steps, err
		case step.Told:
			return append(steps, "end"), nil
		case step.Write != nil:
			steps = append(steps, recordWritten(step.Write))
			err = w.applyStep(ctx, step.Write)
		case step.DeadLetter:
			steps = append(steps, "dead letter")
			err = w.storeDeadLetter(ctx, step)
		case step.Publish == nil:
			return steps, nil
		case step.Publish.Kind == rolelease.WriteSenderNotice:
			steps = append(steps, "notice")
			var p rolelease.Publish
			if p, err = w.senderNotice(step); err == nil {
				_, err = w.publish(ctx, w.notes, p, rolelease.NoticeStart{})
			}
		default:
			steps = append(steps, "marker")
			_, err = w.publish(ctx, w.mailbox, *step.Publish, rolelease.NoticeStart{})
		}
		if err != nil {
			return steps, err
		}
	}
	return steps, fmt.Errorf("the copy at %d came to no end in 12 steps: %v", seq, steps)
}

func (w *copyWorld) storeDeadLetter(ctx context.Context, step rolelease.CopyExpiryStep) error {
	in := rolelease.DeadLetterInput{Role: recRole, Project: step.Send.Project, Refusal: *step.Slot.Refusal}
	in.Routing, _ = step.Send.SenderRouting(s2NoticeTopic)
	p, err := rolelease.RefusalDeadLetter(in, w.lastOn(ctx, w.notes, s2DeadLetterSubject(in.Project)))
	if err != nil {
		return err
	}
	_, err = w.notes.Publish(ctx, p)
	return err
}

func (w *copyWorld) again(ctx context.Context, impl copyImpl) copyDecide {
	return func(in rolelease.CopyExpiryInput) (rolelease.CopyExpiryStep, error) {
		return impl.again(in, rolelease.DeadLetterRead{Read: true, Found: w.deadLetters(ctx, recProject)})
	}
}

func copySteps(what string, got []string, err error, want ...string) error {
	if err != nil {
		return fmt.Errorf("%s stops after %v: %w", what, got, err)
	}
	return s2Expect(slices.Equal(got, want), "%s takes the steps %q, want %q", what, got, want)
}

// toldOnce checks that the copy ended with the notices and markers wanted, that its record names the notice,
// and that nothing took the copy.
func (w *copyWorld) toldOnce(ctx context.Context, m s2Msg, notices, markers int) error {
	held := w.held(m.seq)
	if held == nil || held.State != rolelease.CopyTold {
		return fmt.Errorf("the copy at %d has the record %+v, want one that says told", m.seq, held)
	}
	_, gone := w.mailbox.Get(ctx, m.seq)
	errs := []error{
		s2Expect(w.noticeCount(m.pub) == notices, "the sender of %s got %d notices, want %d", m.pub, w.noticeCount(m.pub), notices),
		s2Expect(w.markerCount(m.project) == markers, "the project holds %d markers, want %d", w.markerCount(m.project), markers),
		s2Expect(gone == nil, "the copy at %d is gone: %v", m.seq, gone),
	}
	if notice, _, ok := w.noticeOf(m.pub); ok {
		errs = append(errs,
			s2Expect(held.EndedBy.Stream == rolelease.NotificationStream && held.EndedBy.StreamID == notice.StreamID && held.EndedBy.Sequence == notice.Sequence,
				"the record says that %+v ended the debt, and the notice is at %d", *held.EndedBy, notice.Sequence))
	}
	return errors.Join(errs...)
}

func withoutKeys(batch *rolelease.Batch, prefix string) *rolelease.Batch {
	if batch == nil {
		return nil
	}
	kept := *batch
	kept.Ops = slices.DeleteFunc(slices.Clone(batch.Ops), func(op rolelease.KeyOp) bool { return strings.HasPrefix(op.Key, prefix) })
	return &kept
}

func renonced(batch *rolelease.Batch) *rolelease.Batch {
	if batch == nil {
		return nil
	}
	changed := *batch
	changed.Ops = slices.Clone(batch.Ops)
	for n, op := range changed.Ops {
		if record, err := rolelease.DecodeCopyRecord(op.Key, op.Value); err == nil {
			record.Nonce = s3Hex(0xabc)
			changed.Ops[n].Value, _ = rolelease.EncodeCopyRecord(op.Key, record)
		}
	}
	return &changed
}

func TestADueCopyOfAClosedRoleEndsByItself(t *testing.T) {
	whole := []string{"pending", "notice", "marker", "told", "end"}
	rows := []recRow[copyImpl]{
		{"behind-an-earlier-copy-with-time", func(impl copyImpl) error {
			return copyRun(func(ctx context.Context, w *copyWorld) error {
				early, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				w.mailbox.NextStoredAt(time.Now().Add(-2 * time.Hour).UTC())
				due, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				w.closeAs("marked")
				before := w.state(recProject)
				synctest.Sleep(rolelease.ExpiryWindow - 2*time.Hour - time.Nanosecond)
				before72, err := w.finish(ctx, due.seq, impl.expire)
				if err := copySteps("the copy just before its deadline", before72, err); err != nil {
					return err
				}
				synctest.Sleep(time.Nanosecond)
				steps, err := w.finish(ctx, due.seq, impl.expire)
				if err := copySteps("the due copy", steps, err, whole...); err != nil {
					return err
				}
				waits, err := w.finish(ctx, early.seq, impl.expire)
				send, _, sendErr := w.record(due.key)
				after, held := w.state(recProject), w.held(due.seq)
				_, body, _ := w.noticeOf(due.pub)
				return errors.Join(copySteps("the earlier copy", waits, err), sendErr, w.toldOnce(ctx, due, 1, 1),
					s2Expect(body["read_state"] == string(rolelease.ReadUnknown), "the notice says %v", body),
					s2Expect(after.Handled == before.Handled && after.Floor == before.Floor && after.Pending == nil, "the expiry of one copy moved the project from %+v to %+v", before, after),
					s2Expect(send.State == rolelease.SendSettled && send.Decision != nil && send.Decision.Reason == rolelease.NoticeExpired && !send.Decision.Owed && send.Decision.Nonce == held.Nonce,
						"the send's record is %s with the decision %+v, want it settled as expired under the nonce %s", send.State, send.Decision, held.Nonce))
			})
		}},
		{"every-form-of-a-closed-role", func(impl copyImpl) error {
			var errs []error
			for _, form := range []string{"marked", "bare", "guarded", "unleased"} {
				errs = append(errs, copyRun(func(ctx context.Context, w *copyWorld) error {
					m, err := w.send(ctx, recProject, "")
					if err != nil {
						return err
					}
					if err := w.forget(ctx, m.key); err != nil {
						return err
					}
					w.closeAs(form)
					synctest.Sleep(rolelease.ExpiryWindow)
					steps, err := w.finish(ctx, m.seq, impl.expire)
					if err := copySteps("the copy without a send record, "+form, steps, err, whole...); err != nil {
						return err
					}
					_, body, _ := w.noticeOf(m.pub)
					return errors.Join(w.toldOnce(ctx, m, 1, 1), s2Expect(body["read_state"] == string(rolelease.ReadUnknown), "%s: the notice says %v", form, body))
				}))
			}
			return errors.Join(errs...)
		}},
		{"a-crash-before-each-step", func(impl copyImpl) error {
			var errs []error
			for crash := range len(whole) - 1 {
				errs = append(errs, copyRun(func(ctx context.Context, w *copyWorld) error {
					m, err := w.send(ctx, recProject, "")
					if err != nil {
						return err
					}
					w.closeAs("marked")
					synctest.Sleep(rolelease.ExpiryWindow)
					w.budget = crash
					if _, err := w.finish(ctx, m.seq, impl.expire); !errors.Is(err, errS3Crash) {
						return fmt.Errorf("the pass ended with %v, want the crash before step %d", err, crash)
					}
					// Past the streams' duplicate window, so that only the evidence keeps a second message out.
					synctest.Sleep(time.Hour)
					w.budget = -1
					steps, err := w.finish(ctx, m.seq, impl.expire)
					return errors.Join(copySteps(fmt.Sprintf("the pass after a crash before step %d", crash), steps, err, whole[crash:]...), w.toldOnce(ctx, m, 1, 1))
				}))
			}
			return errors.Join(errs...)
		}},
		{"a-marker-is-no-answer", func(impl copyImpl) error {
			return copyRun(func(ctx context.Context, w *copyWorld) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				synctest.Sleep(rolelease.ExpiryWindow)
				if err := w.markerFor(ctx, m); err != nil {
					return err
				}
				if err := w.forget(ctx, m.key); err != nil {
					return err
				}
				w.closeAs("guarded")
				steps, err := w.finish(ctx, m.seq, impl.expire)
				return errors.Join(copySteps("the copy whose marker stands", steps, err, "pending", "notice", "told", "end"), w.toldOnce(ctx, m, 1, 1))
			})
		}},
		{"an-exact-notice-answers", func(impl copyImpl) error {
			return copyRun(func(ctx context.Context, w *copyWorld) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				other, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				synctest.Sleep(rolelease.ExpiryWindow)
				if err := w.noticeFor(ctx, m, rolelease.NoticeLost); err != nil {
					return err
				}
				if err := errors.Join(w.forget(ctx, m.key), w.forget(ctx, other.key)); err != nil {
					return err
				}
				w.closeAs("guarded")
				told, err := w.finish(ctx, m.seq, impl.expire)
				untold, otherErr := w.finish(ctx, other.seq, impl.expire)
				return errors.Join(copySteps("the copy whose sender was told", told, err, "pending", "marker", "told", "end"), copySteps("the other copy", untold, otherErr, whole...),
					w.toldOnce(ctx, m, 1, 2), w.toldOnce(ctx, other, 1, 2))
			})
		}},
		{"a-copy-that-something-covers", func(impl copyImpl) error {
			var errs []error
			for name, cover := range map[string]func(w *copyWorld, m s2Msg) error{
				"a handled position": func(w *copyWorld, m s2Msg) error {
					w.change(func(a *rolelease.Active) {
						a.Projects[recProject] = rolelease.ProjectState{StreamID: s3MailboxStream, Handled: m.seq}
					})
					w.closeAs("marked")
					return nil
				},
				"an expiry floor": func(w *copyWorld, m s2Msg) error {
					w.change(func(a *rolelease.Active) {
						a.Projects[recProject] = rolelease.ProjectState{StreamID: s3MailboxStream, Floor: m.seq}
					})
					w.closeAs("marked")
					return nil
				},
				"a decision in the slot": func(w *copyWorld, m s2Msg) error {
					d, err := w.decideExpiry(w.read(), m.copy, *w.recordOf(m.copy), time.Now())
					if err != nil || d.Write == nil {
						return fmt.Errorf("the ordinary expiry answers %q, %v", d.Outcome, err)
					}
					if err := w.apply(context.Background(), d.Write); err != nil {
						return err
					}
					w.change(func(a *rolelease.Active) {
						state := a.Projects[recProject]
						state.Floor = 0
						a.Projects[recProject] = state
					})
					w.closeAs("marked")
					return nil
				},
				"a decision that its send still owes": func(w *copyWorld, m s2Msg) error {
					w.closeAs("guarded")
					return w.changeSend(m, func(s *rolelease.SendRecord) {
						s.Decision = &rolelease.SendDecision{Reason: rolelease.NoticeExpired, Nonce: leaseNonce, ReadState: rolelease.ReadUnread, Owed: true}
					})
				},
				"the receipt that settled its send": func(w *copyWorld, m s2Msg) error {
					w.closeAs("guarded")
					return w.changeSend(m, func(s *rolelease.SendRecord) { s.State = rolelease.SendSettled })
				},
			} {
				errs = append(errs, copyRun(func(ctx context.Context, w *copyWorld) error {
					m, err := w.send(ctx, recProject, "")
					if err != nil {
						return err
					}
					synctest.Sleep(rolelease.ExpiryWindow)
					if err := cover(w, m); err != nil {
						return err
					}
					steps, err := w.finish(ctx, m.seq, impl.expire)
					return errors.Join(copySteps("the copy under "+name, steps, err), s2Expect(w.held(m.seq) == nil && w.noticeCount(m.pub) == 0, "the copy under %s got the record %+v and %d notices", name, w.held(m.seq), w.noticeCount(m.pub)))
				}))
			}
			return errors.Join(errs...)
		}},
		{"an-imported-copy", func(impl copyImpl) error {
			return errors.Join(copyRun(func(ctx context.Context, w *copyWorld) error {
				m, err := w.admitImported(ctx, recProject, time.Now().Add(-10*time.Hour))
				if err != nil {
					return err
				}
				w.closeAs("marked")
				synctest.Sleep(rolelease.ExpiryWindow - 10*time.Hour)
				steps, err := w.finish(ctx, m.seq, impl.expire)
				return errors.Join(copySteps("the imported copy at its original's deadline", steps, err, whole...), w.toldOnce(ctx, m, 1, 1))
			}), copyRun(func(ctx context.Context, w *copyWorld) error {
				m, err := w.admitImported(ctx, recProject, time.Now().Add(-10*time.Hour))
				if err != nil {
					return err
				}
				if err := w.forget(ctx, m.key); err != nil {
					return err
				}
				w.closeAs("guarded")
				synctest.Sleep(rolelease.ExpiryWindow)
				steps, err := w.finish(ctx, m.seq, impl.expire)
				return errors.Join(copySteps("the imported copy that no import committed", steps, err), s2Expect(w.held(m.seq) == nil, "it got the record %+v", w.held(m.seq)))
			}))
		}},
		{"nobody-to-tell", func(impl copyImpl) error {
			return copyRun(func(ctx context.Context, w *copyWorld) error {
				send := s3Send("pub-operator")
				send.SenderKind, send.StatedSender, send.Envelope = rolelease.CallerOperator, "", []byte(rcQuietEnvelope)
				send.Caller = &rolelease.SendingCaller{Kind: rolelease.CallerOperator, Identity: "operator-1"}
				m, err := w.admit(ctx, s3KeyOf(send), send, "")
				if err != nil {
					return err
				}
				w.closeAs("marked")
				synctest.Sleep(rolelease.ExpiryWindow)
				steps, err := w.finish(ctx, m.seq, impl.expire)
				if err := copySteps("the copy with nobody to tell", steps, err, "pending", "marker", "told", "end"); err != nil {
					return err
				}
				marker := w.lastOn(ctx, w.mailbox, s2Subject(recProject))
				end := w.held(m.seq).EndedBy
				return errors.Join(w.toldOnce(ctx, m, 0, 1),
					s2Expect(*end == rolelease.DebtEnd{Stream: native.MailboxStream, StreamID: s3MailboxStream, Sequence: marker}, "the record says that %+v ended the debt, want the marker at %d", *end, marker),
					s2Expect(w.unknowns == 1, "%d batches name an unknown sender, want the one that ends the debt", w.unknowns))
			})
		}},
		{"two-helpers", func(impl copyImpl) error {
			return copyRun(func(ctx context.Context, w *copyWorld) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				w.closeAs("marked")
				synctest.Sleep(rolelease.ExpiryWindow)
				late, err := impl.expire(w.input(ctx, m.seq))
				if err != nil || late.Write == nil {
					return fmt.Errorf("the due copy gives %+v, %v", late, err)
				}
				lease := w.lease()
				lease.Undecided = nil
				w.put(lease)
				first := w.apply(ctx, late.Write)
				w.closeAs("marked")
				if _, err := w.finish(ctx, m.seq, func(in rolelease.CopyExpiryInput) (rolelease.CopyExpiryStep, error) {
					step, err := impl.expire(in)
					if step.Write != nil && recordWritten(step.Write) == "told" {
						late = step
						return rolelease.CopyExpiryStep{}, err
					}
					return step, err
				}); err != nil {
					return err
				}
				lease = w.lease()
				lease.Undecided = nil
				w.put(lease)
				last := w.apply(ctx, late.Write)
				return errors.Join(s2Expect(errors.Is(first, rolelease.ErrConditionFailed), "a decision from before the role opened stores the record: %v", first),
					s2Expect(errors.Is(last, rolelease.ErrConditionFailed), "a decision from before the role opened ends the debt: %v", last))
			})
		}},
		{"evidence-that-does-not-do", func(impl copyImpl) error {
			var errs []error
			for name, c := range map[string]struct {
				change func(w *copyWorld, in *rolelease.CopyExpiryInput)
				want   error
			}{
				"an open role": {func(w *copyWorld, in *rolelease.CopyExpiryInput) { in.Lease.Lease.Undecided = nil }, rolelease.ErrRecordState},
				"records that nobody read": {func(w *copyWorld, in *rolelease.CopyExpiryInput) {
					in.Records = rolelease.CopyRecords{Generation: s3Gen, Role: recRole, Through: 1 << 20}
				}, rolelease.ErrIncompleteEvidence},
				"records from before the lease": {func(w *copyWorld, in *rolelease.CopyExpiryInput) { in.Records.Through = in.Lease.Revision - 1 }, rolelease.ErrIncompleteEvidence},
				"records of another generation": {func(w *copyWorld, in *rolelease.CopyExpiryInput) { in.Records.Generation++ }, rolelease.ErrInvalidRequest},
				"an unconfirmed absence":        {func(w *copyWorld, in *rolelease.CopyExpiryInput) { in.Send = rolelease.LeaseRead{Key: in.Send.Key} }, rolelease.ErrAbsenceUnconfirmed},
				"an absence from before the lease": {func(w *copyWorld, in *rolelease.CopyExpiryInput) {
					in.Send = rolelease.LeaseRead{Key: in.Send.Key, Absent: true, UpTo: in.Lease.Revision - 1}
				}, rolelease.ErrReadBehind},
				"another send's key": {func(w *copyWorld, in *rolelease.CopyExpiryInput) {
					in.Send = rolelease.LeaseRead{Key: s3Key(99), Absent: true, UpTo: 1 << 20}
				}, rolelease.ErrInvalidRequest},
				"a mailbox that ends below the copy":  {func(w *copyWorld, in *rolelease.CopyExpiryInput) { in.Mailbox.Sequence = in.Copy.Sequence - 1 }, rolelease.ErrIncompleteEvidence},
				"a mailbox of another identity":       {func(w *copyWorld, in *rolelease.CopyExpiryInput) { in.Mailbox.StreamID = s2MovedStream }, rolelease.ErrIncompleteEvidence},
				"a subject's list without the copy":   {func(w *copyWorld, in *rolelease.CopyExpiryInput) { in.Copies = nil }, rolelease.ErrIncompleteEvidence},
				"a send whose admission is not ended": {func(w *copyWorld, in *rolelease.CopyExpiryInput) { in.Send = w.accepting(in.Copy) }, rolelease.ErrRecordState},
				"positions of the stream before": {func(w *copyWorld, in *rolelease.CopyExpiryInput) {
					in.Lease.Lease.Active.Projects[recProject] = rolelease.ProjectState{StreamID: s2MovedStream}
				}, rolelease.ErrIncompleteEvidence},
			} {
				errs = append(errs, copyRun(func(ctx context.Context, w *copyWorld) error {
					m, err := w.send(ctx, recProject, "")
					if err != nil {
						return err
					}
					w.closeAs("marked")
					synctest.Sleep(rolelease.ExpiryWindow)
					in := w.input(ctx, m.seq)
					c.change(w, &in)
					step, err := impl.expire(in)
					return s2Expect(errors.Is(err, c.want) && step.Write == nil && step.Publish == nil, "over %s the decision is %+v, %v; want %v", name, step, err, c.want)
				}))
			}
			errs = append(errs, copyRun(func(ctx context.Context, w *copyWorld) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				w.closeAs("marked")
				synctest.Sleep(rolelease.ExpiryWindow)
				w.recorded(m.copy, rolelease.CopyPending)
				unread, moved := w.input(ctx, m.seq), w.input(ctx, m.seq)
				unread.Notices.Read = false
				step, first := impl.expire(unread)
				if err := w.noticeFor(ctx, m, rolelease.NoticeExpired); err != nil {
					return err
				}
				moved = w.input(ctx, m.seq)
				moved.Notices.History.StreamID = s2MovedStream
				_, second := impl.expire(moved)
				return errors.Join(s2Expect(errors.Is(first, rolelease.ErrIncompleteEvidence), "over notices that nobody read the decision is %+v, %v", step, first),
					s2Expect(errors.Is(second, rolelease.ErrIncompleteEvidence), "over notices of another identity than the history's the decision answers %v", second))
			}))
			return errors.Join(errs...)
		}},
	}
	real := copyReal()
	recRunRows(t, real, rows, []recFault[copyImpl]{
		{"wait-for-an-earlier-copy", "behind-an-earlier-copy-with-time", real.with(func(i *copyImpl) {
			i.expire = func(in rolelease.CopyExpiryInput) (rolelease.CopyExpiryStep, error) {
				if in.Copies[0].Sequence < in.Copy.Sequence {
					return rolelease.CopyExpiryStep{}, nil
				}
				return rolelease.DecideCopyExpiry(in)
			}
		})},
		{"end-a-copy-before-its-deadline", "behind-an-earlier-copy-with-time", real.before(func(in *rolelease.CopyExpiryInput) { in.Now = in.Now.Add(time.Second) })},
		{"raise-the-floor-to-the-copy", "behind-an-earlier-copy-with-time", real.after(func(in rolelease.CopyExpiryInput, step rolelease.CopyExpiryStep) rolelease.CopyExpiryStep {
			if step.Write != nil {
				raised := *step.Write
				raised.Ops = slices.Clone(raised.Ops)
				for n, op := range raised.Ops {
					if lease, err := rolelease.DecodeLease(op.Key, op.Value); err == nil {
						state := lease.Active.Projects[recProject]
						state.Floor = in.Copy.Sequence
						lease.Active.Projects[recProject] = state
						raised.Ops[n].Value, _ = rolelease.EncodeLease(lease)
					}
				}
				step.Write = &raised
			}
			return step
		})},
		{"leave-the-send-record-to-the-slot", "behind-an-earlier-copy-with-time", real.after(func(_ rolelease.CopyExpiryInput, step rolelease.CopyExpiryStep) rolelease.CopyExpiryStep {
			step.Write = withoutKeys(step.Write, "adm.")
			return step
		})},
		{"store-the-marker-before-the-notice", "behind-an-earlier-copy-with-time", real.after(func(in rolelease.CopyExpiryInput, step rolelease.CopyExpiryStep) rolelease.CopyExpiryStep {
			if step.Slot != nil && step.Slot.Notice != nil && !slices.ContainsFunc(in.Copies, s2IsMarker) {
				p, _ := rolelease.GapMarker(recRole, recProject, *step.Slot.Notice)
				return rolelease.CopyExpiryStep{Publish: &p}
			}
			return step
		})},
		{"end-only-the-copies-of-an-active-lease", "every-form-of-a-closed-role", real.with(func(i *copyImpl) {
			i.expire = func(in rolelease.CopyExpiryInput) (rolelease.CopyExpiryStep, error) {
				if in.Lease.State != rolelease.RecordActive {
					return rolelease.CopyExpiryStep{}, nil
				}
				return rolelease.DecideCopyExpiry(in)
			}
		})},
		{"say-that-nobody-read-the-message", "every-form-of-a-closed-role", real.after(func(_ rolelease.CopyExpiryInput, step rolelease.CopyExpiryStep) rolelease.CopyExpiryStep {
			if step.Slot != nil && step.Slot.Notice != nil {
				step.Slot.Notice.ReadState = rolelease.ReadUnread
			}
			return step
		})},
		{"tell-again-after-a-crash", "a-crash-before-each-step", real.before(func(in *rolelease.CopyExpiryInput) {
			if !slices.ContainsFunc(in.Copies, s2IsMarker) {
				in.Notices.Sent = nil
			}
		})},
		{"take-a-marker-for-an-answer", "a-marker-is-no-answer", real.with(func(i *copyImpl) {
			i.expire = func(in rolelease.CopyExpiryInput) (rolelease.CopyExpiryStep, error) {
				return rolelease.CopyExpiryStep{Told: slices.ContainsFunc(in.Copies, s2IsMarker)}, nil
			}
		})},
		{"store-a-second-marker", "a-marker-is-no-answer", real.before(func(in *rolelease.CopyExpiryInput) {
			in.Copies = slices.DeleteFunc(slices.Clone(in.Copies), s2IsMarker)
		})},
		{"count-only-the-records-own-notice", "an-exact-notice-answers", real.before(func(in *rolelease.CopyExpiryInput) {
			for n := range in.Notices.Sent {
				in.Notices.Sent[n].Original = nil
			}
		})},
		{"count-any-notice-of-the-sender", "an-exact-notice-answers", real.before(func(in *rolelease.CopyExpiryInput) {
			own := in.Notices.Sent
			for n := range own {
				at := rolelease.StreamPosition{StreamID: s3MailboxStream, Sequence: in.Copy.Sequence}
				own[n].Original, own[n].MsgID = &at, rolelease.NoticeMsgID(in.Copy.PublicationID, own[n].MsgID[strings.LastIndexByte(own[n].MsgID, ':')+1:])
				own[n].Headers = native.Headers{{Name: native.HeaderPublicationDigest, Value: in.Copy.Digest.String()}}
			}
		})},
		{"end-a-handled-copy", "a-copy-that-something-covers", real.before(func(in *rolelease.CopyExpiryInput) {
			if a := in.Lease.Lease.Active; a != nil && a.Projects[recProject].Handled > 0 {
				a.Projects[recProject] = rolelease.ProjectState{StreamID: s3MailboxStream}
			}
		})},
		{"end-a-copy-under-the-floor", "a-copy-that-something-covers", real.before(func(in *rolelease.CopyExpiryInput) {
			if a := in.Lease.Lease.Active; a != nil && a.Projects[recProject].Floor > 0 {
				a.Projects[recProject] = rolelease.ProjectState{StreamID: s3MailboxStream}
			}
		})},
		{"end-a-copy-that-the-slot-names", "a-copy-that-something-covers", real.before(func(in *rolelease.CopyExpiryInput) {
			if a := in.Lease.Lease.Active; a != nil && a.Projects[recProject].Pending != nil {
				a.Projects[recProject] = rolelease.ProjectState{StreamID: s3MailboxStream}
			}
		})},
		{"pass-over-the-send-record", "a-copy-that-something-covers", real.before(func(in *rolelease.CopyExpiryInput) {
			in.Send = rolelease.LeaseRead{Key: in.Send.Key, Absent: true, UpTo: 1 << 20}
		})},
		{"name-a-notice-that-nobody-got", "nobody-to-tell", real.after(func(_ rolelease.CopyExpiryInput, step rolelease.CopyExpiryStep) rolelease.CopyExpiryStep {
			if step.Write != nil && recordWritten(step.Write) == "told" {
				ended := *step.Write
				ended.Ops = slices.Clone(ended.Ops)
				for n, op := range ended.Ops {
					if record, err := rolelease.DecodeCopyRecord(op.Key, op.Value); err == nil {
						record.EndedBy = &rolelease.DebtEnd{Stream: rolelease.NotificationStream, StreamID: s2NotesStream, Sequence: 1}
						ended.Ops[n].Value, _ = rolelease.EncodeCopyRecord(op.Key, record)
					}
				}
				step.Write = &ended
			}
			return step
		})},
		{"rest-no-batch-on-the-lease", "two-helpers", real.after(func(_ rolelease.CopyExpiryInput, step rolelease.CopyExpiryStep) rolelease.CopyExpiryStep {
			step.Write = withoutKeys(step.Write, "lease.")
			return step
		})},
		{"end-a-copy-of-an-open-role", "evidence-that-does-not-do", real.before(func(in *rolelease.CopyExpiryInput) {
			in.Lease.Lease.Undecided = &rolelease.Undecided{StreamID: s3MailboxStream, Sequence: 1}
		})},
		{"take-an-unread-notice-list-for-an-empty-one", "evidence-that-does-not-do", real.before(func(in *rolelease.CopyExpiryInput) { in.Notices.Read = true })},
		{"take-a-bare-not-found-for-absence", "evidence-that-does-not-do", real.before(func(in *rolelease.CopyExpiryInput) {
			if !in.Send.Found {
				in.Send.Absent, in.Send.UpTo = true, 1<<20
			}
		})},
		{"take-older-records", "evidence-that-does-not-do", real.before(func(in *rolelease.CopyExpiryInput) { in.Records.Through = max(in.Records.Through, in.Lease.Revision) })},
		{"count-an-imported-copy-from-its-own-time", "an-imported-copy", real.with(func(i *copyImpl) {
			i.expire = func(in rolelease.CopyExpiryInput) (rolelease.CopyExpiryStep, error) {
				if in.Now.Before(in.Copy.StoredAt.Add(rolelease.ExpiryWindow)) {
					return rolelease.CopyExpiryStep{}, nil
				}
				return rolelease.DecideCopyExpiry(in)
			}
		})},
	})
}

func (w *copyWorld) accepting(c rolelease.MailboxCopy) rolelease.LeaseRead {
	key := w.byPub[c.PublicationID]
	record, entry, err := w.record(key)
	if err != nil {
		panic(err)
	}
	record.State, record.Copy, record.Source, record.Message = rolelease.SendAccepting, nil, nil, s3Envelope
	record.WakePending, record.WakeID = false, ""
	if entry.Value, err = rolelease.EncodeAdmissionRecord(key, rolelease.AdmissionRecord{Send: &record}); err != nil {
		panic(err)
	}
	return rolelease.LeaseRead{Key: key, Found: true, Entry: entry}
}

func (w *copyWorld) changeSend(m s2Msg, change func(s *rolelease.SendRecord)) error {
	record, _, err := w.record(m.key)
	if err != nil {
		return err
	}
	change(&record)
	value, err := rolelease.EncodeAdmissionRecord(m.key, rolelease.AdmissionRecord{Send: &record})
	if err == nil {
		w.leases.Put(m.key, value)
	}
	return err
}

func (w *copyWorld) noticeSlot(m s2Msg, reason rolelease.NoticeReason) rolelease.PendingSlot {
	record, _, err := w.record(m.key)
	if err != nil {
		panic(err)
	}
	digest, err := rolelease.RecordDigest(record)
	if err != nil {
		panic(err)
	}
	info, _ := rolelease.ParseKey(m.key)
	return rolelease.PendingSlot{Notice: &rolelease.PendingNotice{
		PublicationID: m.pub, Digest: digest.String(), IDHash: info.IDHash, Sequence: m.seq, Reason: reason, ReadState: rolelease.ReadUnknown, Nonce: s3Hex(0x4321), EvidenceStreamID: s3MailboxStream,
	}}
}

// noticeFor stores the notice of an earlier decision about the message, under a nonce of its own.
func (w *copyWorld) noticeFor(ctx context.Context, m s2Msg, reason rolelease.NoticeReason) error {
	p, err := w.noticePublish(w.noticeSlot(m, reason))
	if err == nil {
		_, err = w.publish(ctx, w.notes, p, rolelease.NoticeStart{})
	}
	return err
}

func (w *copyWorld) markerFor(ctx context.Context, m s2Msg) error {
	p, err := rolelease.GapMarker(recRole, m.project, *w.noticeSlot(m, rolelease.NoticeExpired).Notice)
	if err == nil {
		_, err = w.publish(ctx, w.mailbox, p, rolelease.NoticeStart{})
	}
	return err
}

func (w *copyWorld) stamped(state rolelease.GenerationState) rolelease.KeyRead {
	streams := rolelease.StreamIdentities{Lease: leaseStream, Mailbox: s3MailboxStream}
	stamp := rolelease.ServingStamp(s3Gen, "31", s3Hex(0x77), streams)
	if state == rolelease.GenerationMoving {
		stamp = rolelease.MovingStamp(s3Gen, "31", streams)
	}
	value, err := rolelease.EncodeStamp(stamp)
	if err != nil {
		panic(err)
	}
	w.leases.Put(rolelease.StampKey, value)
	return w.stampRead()
}

func (w *copyWorld) stampRead() rolelease.KeyRead {
	return rolelease.KeyRead{Found: true, Entry: w.entry(rolelease.StampKey)}
}

func (w *copyWorld) unreadInput(ctx context.Context, seq uint64) rolelease.UnreadInput {
	lease, err := w.read().Record()
	if err != nil {
		panic(err)
	}
	in := rolelease.UnreadInput{Lease: lease, Stamp: w.stampRead(), Copy: w.copyAt(ctx, seq), Now: time.Now()}
	index, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindIndex, Generation: s3Gen, Role: recRole, Project: recProject, Sequence: seq})
	if err != nil {
		panic(err)
	}
	in.NamedBy = copyKeyRead(w.leases, index)
	if in.Records, err = w.leases.List(ctx, rolelease.CopyRecordFilter(s3Gen), rolelease.StampKey); err != nil {
		panic(err)
	}
	return in
}

// unreadable stores a copy that no build here reads, and that no record names.
func (w *copyWorld) unreadable(ctx context.Context) (s2Msg, error) {
	m, err := w.send(ctx, recProject, "")
	if err != nil {
		return m, err
	}
	index, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindIndex, Generation: s3Gen, Role: recRole, Project: recProject, Sequence: m.seq})
	if err != nil {
		return m, err
	}
	w.garbled[m.seq] = true
	return m, errors.Join(w.forget(ctx, index), w.forget(ctx, m.key))
}

func (w *copyWorld) fill(role string, state rolelease.CopyState, n int) {
	for i := range n {
		record := rolelease.CopyRecord{State: state, StreamID: s3MailboxStream, Sequence: uint64(10_000 + i), StoredAt: recNow, Nonce: s3Hex(i)}
		if state == rolelease.CopyTold {
			record.EndedBy = &rolelease.DebtEnd{Stream: rolelease.NotificationStream, StreamID: s2NotesStream, Sequence: 1}
		}
		w.putCopyRecord(role, record)
	}
}

func TestAnUnreadableCopyGetsItsRecordAt72Hours(t *testing.T) {
	due := func(run func(ctx context.Context, w *copyWorld, m s2Msg) error) error {
		return copyRun(func(ctx context.Context, w *copyWorld) error {
			m, err := w.unreadable(ctx)
			if err != nil {
				return err
			}
			w.stamped(rolelease.GenerationServing)
			w.closeAs("marked")
			synctest.Sleep(rolelease.ExpiryWindow)
			return run(ctx, w, m)
		})
	}
	roles := func(n int) string { return fmt.Sprintf("INFRA.role-%d", n) }
	rows := []recRow[copyImpl]{
		{"at-its-72-hours-and-once", func(impl copyImpl) error {
			return copyRun(func(ctx context.Context, w *copyWorld) error {
				m, err := w.unreadable(ctx)
				if err != nil {
					return err
				}
				w.stamped(rolelease.GenerationServing)
				w.closeAs("marked")
				synctest.Sleep(rolelease.ExpiryWindow - time.Nanosecond)
				if early, err := impl.unread(w.unreadInput(ctx, m.seq)); early != nil || err != nil {
					return fmt.Errorf("just before its 72 hours the copy gets %+v, %v", early, err)
				}
				synctest.Sleep(time.Nanosecond)
				batch, err := impl.unread(w.unreadInput(ctx, m.seq))
				if err != nil || batch == nil {
					return fmt.Errorf("at its 72 hours the copy gets %+v, %v", batch, err)
				}
				class, kinds := batch.Describe()
				if err := w.apply(ctx, batch); err != nil {
					return err
				}
				held := w.held(m.seq)
				again, err := impl.unread(w.unreadInput(ctx, m.seq))
				return errors.Join(err,
					s2Expect(class == rolelease.Ordinary && slices.Equal(kinds, []rolelease.WriteKind{rolelease.WriteUnreadCopy}), "the write is %s with the kinds %v", class, kinds),
					s2Expect(held != nil && held.State == rolelease.CopyUnread && held.StreamID == s3MailboxStream && held.StoredAt.Equal(m.copy.StoredAt) && len(held.Nonce) == 32, "the record is %+v", held),
					s2Expect(again == nil, "a copy with its record gets %+v", again))
			})
		}},
		{"sixteen-of-one-role", func(impl copyImpl) error {
			return errors.Join(due(func(ctx context.Context, w *copyWorld, m s2Msg) error {
				w.fill(recRole, rolelease.CopyUnread, rolelease.MaxRoleUnread-1)
				w.fill(roles(1), rolelease.CopyUnread, rolelease.MaxRoleUnread)
				batch, err := impl.unread(w.unreadInput(ctx, m.seq))
				return s2Expect(batch != nil && err == nil, "the sixteenth unread copy of the role gets %+v, %v", batch, err)
			}), due(func(ctx context.Context, w *copyWorld, m s2Msg) error {
				w.fill(recRole, rolelease.CopyUnread, rolelease.MaxRoleUnread)
				batch, err := impl.unread(w.unreadInput(ctx, m.seq))
				return s2Expect(batch == nil && errors.Is(err, rolelease.ErrUnreadFull), "the seventeenth unread copy of the role gets %+v, %v", batch, err)
			}), due(func(ctx context.Context, w *copyWorld, m s2Msg) error {
				w.fill(recRole, rolelease.CopyTold, 2*rolelease.MaxRoleUnread)
				batch, err := impl.unread(w.unreadInput(ctx, m.seq))
				return s2Expect(batch != nil && err == nil, "beside records in another state the copy gets %+v, %v", batch, err)
			}))
		}},
		{"256-of-a-stack", func(impl copyImpl) error {
			full := rolelease.MaxStackUnread / rolelease.MaxRoleUnread
			return errors.Join(due(func(ctx context.Context, w *copyWorld, m s2Msg) error {
				for n := range full {
					w.fill(roles(n), rolelease.CopyUnread, rolelease.MaxRoleUnread)
				}
				batch, err := impl.unread(w.unreadInput(ctx, m.seq))
				return s2Expect(batch == nil && errors.Is(err, rolelease.ErrUnreadFull), "the 257th unread copy of the stack gets %+v, %v", batch, err)
			}), due(func(ctx context.Context, w *copyWorld, m s2Msg) error {
				for n := range full - 1 {
					w.fill(roles(n), rolelease.CopyUnread, rolelease.MaxRoleUnread)
				}
				w.fill(roles(full), rolelease.CopyUnread, rolelease.MaxRoleUnread-1)
				w.fill(roles(full+1), rolelease.CopyPending, rolelease.MaxRoleUnread)
				batch, err := impl.unread(w.unreadInput(ctx, m.seq))
				return s2Expect(batch != nil && err == nil, "the 256th unread copy of the stack gets %+v, %v", batch, err)
			}))
		}},
		{"two-replicas-at-the-last-place", func(impl copyImpl) error {
			return due(func(ctx context.Context, w *copyWorld, m s2Msg) error {
				for n := range rolelease.MaxStackUnread/rolelease.MaxRoleUnread - 1 {
					w.fill(roles(n), rolelease.CopyUnread, rolelease.MaxRoleUnread)
				}
				w.fill(roles(99), rolelease.CopyUnread, rolelease.MaxRoleUnread-1)
				batch, err := impl.unread(w.unreadInput(ctx, m.seq))
				if err != nil || batch == nil {
					return fmt.Errorf("the last place gives %+v, %v", batch, err)
				}
				// The other replica gives the last place to another role, whose lease this batch does not write.
				w.leases.Put(rolelease.StampKey, w.entry(rolelease.StampKey).Value)
				w.fill(roles(98), rolelease.CopyUnread, 1)
				err = w.apply(ctx, batch)
				return s2Expect(errors.Is(err, rolelease.ErrConditionFailed), "a second replica takes the last place too: %v", err)
			})
		}},
		{"under-a-recoverys-pin", func(impl copyImpl) error {
			return due(func(ctx context.Context, w *copyWorld, m s2Msg) error {
				read := w.stamped(rolelease.GenerationMoving)
				basis := rolelease.RecoveryBasis{Generation: s3Gen, StreamID: s3MailboxStream, LeaseStreamID: leaseStream}
				pin, err := rolelease.PinRecovery(basis, read)
				if err != nil {
					return err
				}
				bare := w.unreadInput(ctx, m.seq)
				if batch, err := impl.unread(bare); err == nil {
					return fmt.Errorf("a move with no pin writes %+v", batch)
				}
				in := w.unreadInput(ctx, m.seq)
				in.Pin = &pin
				batch, err := impl.unread(in)
				if err != nil || batch == nil {
					return fmt.Errorf("under its pin the recovery gets %+v, %v", batch, err)
				}
				stamps := slices.ContainsFunc(batch.Ops, func(op rolelease.KeyOp) bool { return op.Key == rolelease.StampKey })
				w.leases.Put(rolelease.StampKey, w.entry(rolelease.StampKey).Value)
				late := w.unreadInput(ctx, m.seq)
				late.Pin = &pin
				_, lost := impl.unread(late)
				return errors.Join(s2Expect(!stamps, "the batch writes the stamp, which the pin adds to each batch of a recovery"),
					s2Expect(errors.Is(lost, rolelease.ErrPinLost), "a pin that another write passed answers %v", lost))
			})
		}},
		{"a-copy-that-needs-no-such-record", func(impl copyImpl) error {
			return errors.Join(due(func(ctx context.Context, w *copyWorld, m s2Msg) error {
				w.garbled[m.seq] = false
				batch, err := impl.unread(w.unreadInput(ctx, m.seq))
				return s2Expect(batch == nil && errors.Is(err, rolelease.ErrRecordState), "a copy that this build reads gets %+v, %v", batch, err)
			}), copyRun(func(ctx context.Context, w *copyWorld) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				w.garbled[m.seq] = true
				w.stamped(rolelease.GenerationServing)
				w.closeAs("marked")
				synctest.Sleep(rolelease.ExpiryWindow)
				batch, err := impl.unread(w.unreadInput(ctx, m.seq))
				in := w.unreadInput(ctx, m.seq)
				in.NamedBy = rolelease.LeaseRead{Key: in.NamedBy.Key}
				unconfirmed, second := impl.unread(in)
				old := w.unreadInput(ctx, m.seq)
				old.NamedBy = w.accepting(m.copy)
				old.NamedBy.Entry.Revision, old.NamedBy.Entry.UpTo = old.Lease.Revision-1, old.Lease.Revision-1
				early, third := impl.unread(old)
				return errors.Join(s2Expect(batch == nil && errors.Is(err, rolelease.ErrRecordState), "a copy that an admission record names gets %+v, %v", batch, err),
					s2Expect(unconfirmed == nil && errors.Is(second, rolelease.ErrAbsenceUnconfirmed), "over an unconfirmed absence of its index key the copy gets %+v, %v", unconfirmed, second),
					s2Expect(early == nil && errors.Is(third, rolelease.ErrReadBehind), "over an admission record read before the lease, which named no copy yet, the copy gets %+v, %v", early, third))
			}))
		}},
		{"evidence-of-another-time", func(impl copyImpl) error {
			return due(func(ctx context.Context, w *copyWorld, m s2Msg) error {
				var errs []error
				for name, c := range map[string]struct {
					change func(in *rolelease.UnreadInput)
					want   error
				}{
					"records of the role alone": {func(in *rolelease.UnreadInput) { in.Records.Filters = []string{"copy.3." + recRole + ".*"} }, rolelease.ErrIncompleteEvidence},
					"records from before the lease": {func(in *rolelease.UnreadInput) {
						in.Records = rolelease.Listing{Filters: in.Records.Filters, LastSequence: in.Lease.Revision - 1, Tail: in.Lease.Revision - 1}
					}, rolelease.ErrIncompleteEvidence},
					"no stamp":                       {func(in *rolelease.UnreadInput) { in.Stamp = rolelease.KeyRead{} }, rolelease.ErrIncompleteEvidence},
					"a stamp from after the records": {func(in *rolelease.UnreadInput) { in.Stamp.Entry.Revision = in.Records.LastSequence + 1 }, rolelease.ErrReadBehind},
				} {
					in := w.unreadInput(ctx, m.seq)
					c.change(&in)
					batch, err := impl.unread(in)
					errs = append(errs, s2Expect(batch == nil && errors.Is(err, c.want), "over %s the copy gets %+v, %v; want %v", name, batch, err, c.want))
				}
				return errors.Join(errs...)
			})
		}},
	}
	real := copyReal()
	before := func(change func(in *rolelease.UnreadInput)) copyImpl {
		return real.with(func(i *copyImpl) {
			i.unread = func(in rolelease.UnreadInput) (*rolelease.Batch, error) {
				change(&in)
				return rolelease.DecideUnread(in)
			}
		})
	}
	only := func(in *rolelease.UnreadInput, keep func(e rolelease.Entry) bool) {
		in.Records.Entries = slices.DeleteFunc(slices.Clone(in.Records.Entries), func(e rolelease.Entry) bool { return !keep(e) })
	}
	recRunRows(t, real, rows, []recFault[copyImpl]{
		{"record-a-copy-before-its-72-hours", "at-its-72-hours-and-once", before(func(in *rolelease.UnreadInput) { in.Now = in.Now.Add(time.Second) })},
		{"record-a-copy-twice", "at-its-72-hours-and-once", before(func(in *rolelease.UnreadInput) { in.Records.Entries = nil })},
		{"count-no-record-of-the-role", "sixteen-of-one-role", before(func(in *rolelease.UnreadInput) {
			only(in, func(e rolelease.Entry) bool { return !strings.HasPrefix(e.Key, "copy.3."+recRole+".") })
		})},
		{"count-the-records-of-every-state", "sixteen-of-one-role", before(func(in *rolelease.UnreadInput) {
			for n, e := range in.Records.Entries {
				if record, err := rolelease.DecodeCopyRecord(e.Key, e.Value); err == nil {
					record.State, record.EndedBy = rolelease.CopyUnread, nil
					in.Records.Entries[n].Value, _ = rolelease.EncodeCopyRecord(e.Key, record)
				}
			}
		})},
		{"count-the-role-alone", "256-of-a-stack", before(func(in *rolelease.UnreadInput) {
			only(in, func(e rolelease.Entry) bool { return strings.HasPrefix(e.Key, "copy.3."+recRole+".") })
		})},
		{"rest-the-count-on-no-key", "two-replicas-at-the-last-place", real.with(func(i *copyImpl) {
			i.unread = func(in rolelease.UnreadInput) (*rolelease.Batch, error) {
				batch, err := rolelease.DecideUnread(in)
				return withoutKeys(batch, rolelease.StampKey), err
			}
		})},
		{"write-the-stamp-beside-the-pin", "under-a-recoverys-pin", real.with(func(i *copyImpl) {
			i.unread = func(in rolelease.UnreadInput) (*rolelease.Batch, error) {
				batch, err := rolelease.DecideUnread(in)
				if batch != nil && in.Pin != nil {
					batch.Ops = append(batch.Ops, rolelease.UpdateOp(rolelease.StampKey, in.Stamp.Entry.Value, in.Stamp.Entry.Revision))
				}
				return batch, err
			}
		})},
		{"record-a-copy-that-a-send-names", "a-copy-that-needs-no-such-record", before(func(in *rolelease.UnreadInput) {
			in.NamedBy = rolelease.LeaseRead{Key: in.NamedBy.Key, Absent: true, UpTo: 1 << 20}
		})},
		{"take-the-naming-record-of-any-age", "a-copy-that-needs-no-such-record", before(func(in *rolelease.UnreadInput) {
			if in.NamedBy.Found {
				in.NamedBy.Entry.UpTo = 1 << 40
			}
		})},
		{"trust-a-listing-of-the-role", "evidence-of-another-time", before(func(in *rolelease.UnreadInput) {
			in.Records.Filters = []string{rolelease.CopyRecordFilter(s3Gen), rolelease.StampKey}
		})},
	})
}

func TestACopyThatCanBeReadAgainEndsItsDebt(t *testing.T) {
	refusal := &rolelease.SendDecision{Reason: rolelease.NoticeRefused, Nonce: leaseNonce, Refusal: &rolelease.RefusalFacts{Reason: "not_mine", Holder: s2Holder, Pair: leasetest.Pair(s3Gen, 1)}, Owed: true}
	rows := []recRow[copyImpl]{
		{"in-an-open-role-under-its-positions", func(impl copyImpl) error {
			return copyRun(func(ctx context.Context, w *copyWorld) error {
				m, err := w.unreadable(ctx)
				if err != nil {
					return err
				}
				synctest.Sleep(rolelease.ExpiryWindow)
				record := w.recorded(m.copy, rolelease.CopyUnread)
				w.change(func(a *rolelease.Active) {
					a.Projects[recProject] = rolelease.ProjectState{StreamID: s3MailboxStream, Handled: m.seq + 5, Floor: m.seq + 9}
				})
				before := w.state(recProject)
				still, err := w.finish(ctx, m.seq, w.again(ctx, impl))
				if err := copySteps("the copy that no build reads", still, err); err != nil {
					return err
				}
				w.garbled[m.seq] = false
				steps, err := w.finish(ctx, m.seq, w.again(ctx, impl))
				if err := copySteps("the copy that can be read", steps, err, "pending", "notice", "marker", "told", "end"); err != nil {
					return err
				}
				notice, body, _ := w.noticeOf(m.pub)
				return errors.Join(w.toldOnce(ctx, m, 1, 1),
					s2Expect(w.held(m.seq).Nonce == record.Nonce && notice.MsgID == rolelease.NoticeMsgID(m.pub, record.Nonce), "the notice %s and the record's nonce %s do not keep the nonce %s", notice.MsgID, w.held(m.seq).Nonce, record.Nonce),
					s2Expect(body["read_state"] == string(rolelease.ReadUnknown), "the notice says %v", body),
					s2Expect(w.state(recProject) == before, "the copy moved the project from %+v to %+v", before, w.state(recProject)))
			})
		}},
		{"a-decision-committed-before", func(impl copyImpl) error {
			var errs []error
			for name, c := range map[string]struct {
				change func(s *rolelease.SendRecord)
				steps  []string
				reason rolelease.NoticeReason
				told   int
			}{
				"an expiry that is owed": {func(s *rolelease.SendRecord) {
					s.Decision = &rolelease.SendDecision{Reason: rolelease.NoticeExpired, Nonce: leaseNonce, ReadState: rolelease.ReadUnknown, Owed: true}
				}, []string{"pending", "notice", "marker", "told", "end"}, rolelease.NoticeExpired, 1},
				"a refusal that is owed": {func(s *rolelease.SendRecord) { d := *refusal; s.Decision = &d }, []string{"pending", "dead letter", "notice", "marker", "told", "end"}, rolelease.NoticeRefused, 1},
				"a loss that is owed": {func(s *rolelease.SendRecord) {
					s.State, s.Original, s.Copy = rolelease.SendEnded, s.Copy, nil
					s.Answer = &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonLost}
					s.Decision = &rolelease.SendDecision{Reason: rolelease.NoticeLost, Origin: rolelease.LossRecovery, Nonce: leaseNonce, ReadState: rolelease.ReadUnknown, Owed: true}
				}, []string{"pending", "notice", "marker", "told", "end"}, rolelease.NoticeLost, 1},
				"an expiry that is finished": {func(s *rolelease.SendRecord) {
					s.State, s.Decision = rolelease.SendSettled, &rolelease.SendDecision{Reason: rolelease.NoticeExpired, Nonce: leaseNonce, ReadState: rolelease.ReadUnread}
				}, []string{"marker", "told", "end"}, "", 0},
				"a receipt": {func(s *rolelease.SendRecord) { s.State = rolelease.SendSettled }, []string{"marker", "told", "end"}, "", 0},
			} {
				errs = append(errs, copyRun(func(ctx context.Context, w *copyWorld) error {
					m, err := w.send(ctx, recProject, "")
					if err != nil {
						return err
					}
					if err := w.changeSend(m, c.change); err != nil {
						return err
					}
					synctest.Sleep(rolelease.ExpiryWindow)
					w.recorded(m.copy, rolelease.CopyUnread)
					steps, err := w.finish(ctx, m.seq, w.again(ctx, impl))
					if err := copySteps("the copy with "+name, steps, err, c.steps...); err != nil {
						return err
					}
					notice, _, _ := w.noticeOf(m.pub)
					send, _, err := w.record(m.key)
					return errors.Join(err, w.toldOnce(ctx, m, c.told, 1),
						s2Expect(s2Header(notice, s2ReasonHeader) == string(c.reason), "%s: the notice says %q, want %q", name, s2Header(notice, s2ReasonHeader), c.reason),
						s2Expect(send.Decision == nil || !send.Decision.Owed, "%s: the send still owes %+v", name, send.Decision))
				}))
			}
			return errors.Join(errs...)
		}},
		{"told-from-the-send-that-names-it", func(impl copyImpl) error {
			return copyRun(func(ctx context.Context, w *copyWorld) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				w.garbled[m.seq] = true
				w.closeAs("marked")
				synctest.Sleep(rolelease.ExpiryWindow - time.Nanosecond)
				early, err := w.finish(ctx, m.seq, w.again(ctx, impl))
				if err := copySteps("the copy just before its 72 hours", early, err); err != nil {
					return err
				}
				synctest.Sleep(time.Nanosecond)
				steps, err := w.finish(ctx, m.seq, w.again(ctx, impl))
				if err := copySteps("the copy whose send is known", steps, err, "pending", "notice", "marker", "told", "end"); err != nil {
					return err
				}
				send, _, err := w.record(m.key)
				return errors.Join(err, w.toldOnce(ctx, m, 1, 1), s2Expect(send.State == rolelease.SendSettled, "the send's record is %s", send.State))
			})
		}},
		{"a-decision-that-the-slot-holds", func(impl copyImpl) error {
			return copyRun(func(ctx context.Context, w *copyWorld) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				synctest.Sleep(rolelease.ExpiryWindow)
				d, err := w.decideExpiry(w.read(), m.copy, *w.recordOf(m.copy), time.Now())
				if err != nil || d.Write == nil {
					return fmt.Errorf("the ordinary expiry answers %q, %v", d.Outcome, err)
				}
				if err := w.apply(ctx, d.Write); err != nil {
					return err
				}
				w.recorded(m.copy, rolelease.CopyUnread)
				waits, err := w.finish(ctx, m.seq, w.again(ctx, impl))
				if err := copySteps("the copy that the slot names", waits, err); err != nil {
					return err
				}
				if _, err := w.drain(ctx, recProject); err != nil {
					return err
				}
				steps, err := w.finish(ctx, m.seq, w.again(ctx, impl))
				return errors.Join(copySteps("the copy once the slot is clear", steps, err, "told", "end"), w.toldOnce(ctx, m, 1, 1))
			})
		}},
		{"a-readable-copy-without-a-record", func(impl copyImpl) error {
			return copyRun(func(ctx context.Context, w *copyWorld) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				synctest.Sleep(rolelease.ExpiryWindow)
				steps, err := w.finish(ctx, m.seq, w.again(ctx, impl))
				return copySteps("the copy that the ordinary expiry decides", steps, err)
			})
		}},
	}
	real := copyReal()
	recRunRows(t, real, rows, []recFault[copyImpl]{
		{"take-a-position-for-a-decision", "in-an-open-role-under-its-positions", real.with(func(i *copyImpl) {
			i.again = func(in rolelease.CopyExpiryInput, letters rolelease.DeadLetterRead) (rolelease.CopyExpiryStep, error) {
				if in.Lease.Lease.Active.Projects[recProject].SettledThrough() >= in.Copy.Sequence {
					return rolelease.CopyExpiryStep{}, nil
				}
				return rolelease.DecideCopyRead(in, letters)
			}
		})},
		{"draw-another-nonce", "in-an-open-role-under-its-positions", real.after(func(_ rolelease.CopyExpiryInput, step rolelease.CopyExpiryStep) rolelease.CopyExpiryStep {
			step.Write = renonced(step.Write)
			return step
		})},
		{"decide-a-refused-copy-again", "a-decision-committed-before", real.before(func(in *rolelease.CopyExpiryInput) {
			record, err := rolelease.DecodeAdmissionRecord(in.Send.Key, in.Send.Entry.Value)
			if err == nil && record.Send.Decision != nil && record.Send.Decision.Reason == rolelease.NoticeRefused {
				record.Send.Decision = nil
				in.Send.Entry.Value, _ = rolelease.EncodeAdmissionRecord(in.Send.Key, record)
			}
		})},
		{"tell-the-sender-of-a-finished-decision", "a-decision-committed-before", real.before(func(in *rolelease.CopyExpiryInput) {
			record, err := rolelease.DecodeAdmissionRecord(in.Send.Key, in.Send.Entry.Value)
			if err == nil && record.Send.State == rolelease.SendSettled {
				record.Send.State, record.Send.Decision = rolelease.SendStored, nil
				in.Send.Entry.Value, _ = rolelease.EncodeAdmissionRecord(in.Send.Key, record)
			}
		})},
		{"refuse-without-the-dead-letter", "a-decision-committed-before", real.after(func(in rolelease.CopyExpiryInput, step rolelease.CopyExpiryStep) rolelease.CopyExpiryStep {
			if step.DeadLetter {
				p, _ := rolelease.SenderNotice(*step.Slot, "", nil, nil)
				step.DeadLetter, step.Publish = false, &p
			}
			return step
		})},
		{"wait-for-the-bytes", "told-from-the-send-that-names-it", real.before(func(in *rolelease.CopyExpiryInput) {
			in.Send = rolelease.LeaseRead{Key: in.Send.Key, Absent: true, UpTo: 1 << 20}
		})},
		{"run-beside-the-slot", "a-decision-that-the-slot-holds", real.before(func(in *rolelease.CopyExpiryInput) {
			state := in.Lease.Lease.Active.Projects[recProject]
			state.Pending = nil
			in.Lease.Lease.Active.Projects[recProject] = state
		})},
		{"end-every-due-copy", "a-readable-copy-without-a-record", real.with(func(i *copyImpl) {
			i.again = func(in rolelease.CopyExpiryInput, letters rolelease.DeadLetterRead) (rolelease.CopyExpiryStep, error) {
				in.Lease.Lease.Undecided = &rolelease.Undecided{StreamID: s3MailboxStream, Sequence: 1}
				return rolelease.DecideCopyExpiry(in)
			}
		})},
	})
}

func TestAToldCopyLeavesWhileItsNoticeStands(t *testing.T) {
	told := func(impl copyImpl, run func(ctx context.Context, w *copyWorld, m s2Msg, decide func() (rolelease.ToldCopy, error)) error) error {
		return copyRun(func(ctx context.Context, w *copyWorld) error {
			m, err := w.send(ctx, recProject, "")
			if err != nil {
				return err
			}
			w.closeAs("marked")
			synctest.Sleep(rolelease.ExpiryWindow)
			if steps, err := w.finish(ctx, m.seq, rolelease.DecideCopyExpiry); err != nil || w.held(m.seq) == nil {
				return fmt.Errorf("the copy was not told: %v, %v", steps, err)
			}
			lease := w.lease()
			lease.Undecided = nil
			lease.Active.SweepWatermark = &rolelease.StreamPosition{StreamID: s3MailboxStream, Sequence: m.seq}
			w.put(lease)
			return run(ctx, w, m, func() (rolelease.ToldCopy, error) {
				in := w.input(ctx, m.seq)
				return impl.told(in.Lease, in.Records, in.Copy, in.Notices.History)
			})
		})
	}
	restore := func(w *copyWorld, through uint64) {
		cut := w.notes.Cut()
		w.notes.Restore(cut, s2MovedStream)
		for _, c := range w.notes.Stored() {
			if c.Sequence > through {
				_ = w.notes.Lose(c.Sequence)
			}
		}
		w.recoveries = append(w.recoveries, rolelease.StreamRecovery{PreviousStreamID: s2NotesStream, StreamID: s2MovedStream, RestoredThrough: through})
	}
	rows := []recRow[copyImpl]{
		{"its-notice-stands", func(impl copyImpl) error {
			return errors.Join(told(impl, func(ctx context.Context, w *copyWorld, m s2Msg, decide func() (rolelease.ToldCopy, error)) error {
				d, err := decide()
				return s2Expect(err == nil && d.Delete && d.Write == nil, "under the notice's own identity the copy gets %+v, %v", d, err)
			}), told(impl, func(ctx context.Context, w *copyWorld, m s2Msg, decide func() (rolelease.ToldCopy, error)) error {
				restore(w, w.held(m.seq).EndedBy.Sequence)
				d, err := decide()
				return s2Expect(err == nil && d.Delete, "after a restore that kept the notice the copy gets %+v, %v", d, err)
			}))
		}},
		{"its-notice-was-lost", func(impl copyImpl) error {
			return told(impl, func(ctx context.Context, w *copyWorld, m s2Msg, decide func() (rolelease.ToldCopy, error)) error {
				before := *w.held(m.seq)
				restore(w, before.EndedBy.Sequence-1)
				if w.noticeCount(m.pub) != 0 {
					return errors.New("the restore kept the notice")
				}
				d, err := decide()
				if err != nil || d.Delete || d.Write == nil {
					return fmt.Errorf("after a restore that lost the notice the copy gets %+v, %v", d, err)
				}
				if err := w.apply(ctx, d.Write); err != nil {
					return err
				}
				back := *w.held(m.seq)
				if err := s2Expect(back.State == rolelease.CopyPending && back.Nonce == before.Nonce && back.EndedBy == nil, "the record went back to %+v, want pending under the nonce %s", back, before.Nonce); err != nil {
					return err
				}
				kept, err := decide()
				if err != nil || kept.Delete || kept.Write != nil {
					return fmt.Errorf("while its sender waits the copy gets %+v, %v", kept, err)
				}
				steps, err := w.finish(ctx, m.seq, w.again(ctx, impl))
				if err := copySteps("the copy whose notice was lost", steps, err, "pending", "notice", "told", "end"); err != nil && !slices.Equal(steps, []string{"notice", "told", "end"}) {
					return err
				}
				notice, _, _ := w.noticeOf(m.pub)
				last, err := decide()
				return errors.Join(err, w.toldOnce(ctx, m, 1, 1), s2Expect(notice.MsgID == rolelease.NoticeMsgID(m.pub, before.Nonce), "the sender is told again as %s, want the id under %s", notice.MsgID, before.Nonce),
					s2Expect(last.Delete, "the copy that is told again gets %+v", last))
			})
		}},
		{"before-the-watermark-passes-it", func(impl copyImpl) error {
			return told(impl, func(ctx context.Context, w *copyWorld, m s2Msg, decide func() (rolelease.ToldCopy, error)) error {
				var errs []error
				open := w.lease()
				for name, change := range map[string]func(l *rolelease.Lease){
					"a watermark below it":        func(l *rolelease.Lease) { l.Active.SweepWatermark.Sequence = m.seq - 1 },
					"a watermark of another time": func(l *rolelease.Lease) { l.Active.SweepWatermark.StreamID = s2MovedStream },
					"no watermark":                func(l *rolelease.Lease) { l.Active.SweepWatermark = nil },
					"no lease": func(l *rolelease.Lease) {
						l.Active, l.Undecided = nil, &rolelease.Undecided{StreamID: s3MailboxStream, Sequence: 1}
					},
					"a marked lease": func(l *rolelease.Lease) { l.Undecided = &rolelease.Undecided{StreamID: s3MailboxStream, Sequence: 1} },
				} {
					w.put(open)
					lease := w.lease()
					change(&lease)
					w.put(lease)
					d, err := decide()
					errs = append(errs, s2Expect(err == nil && !d.Delete && d.Write == nil, "with %s the copy gets %+v, %v", name, d, err))
				}
				return errors.Join(errs...)
			})
		}},
		{"only-a-told-copy", func(impl copyImpl) error {
			return told(impl, func(ctx context.Context, w *copyWorld, m s2Msg, decide func() (rolelease.ToldCopy, error)) error {
				var errs []error
				for _, state := range []rolelease.CopyState{rolelease.CopyUnread, rolelease.CopyPending} {
					w.recorded(m.copy, state)
					d, err := decide()
					errs = append(errs, s2Expect(err == nil && !d.Delete && d.Write == nil, "a copy whose record says %s gets %+v, %v", state, d, err))
				}
				if err := w.forget(ctx, w.held(m.seq).Key); err != nil {
					return err
				}
				d, err := decide()
				return errors.Join(append(errs, s2Expect(errors.Is(err, rolelease.ErrRecordState) && !d.Delete, "a copy without a record gets %+v, %v", d, err))...)
			})
		}},
		{"a-debt-that-its-marker-ended", func(impl copyImpl) error {
			return told(impl, func(ctx context.Context, w *copyWorld, m s2Msg, decide func() (rolelease.ToldCopy, error)) error {
				record := w.held(m.seq).CopyRecord
				record.EndedBy = &rolelease.DebtEnd{Stream: native.MailboxStream, StreamID: s3MailboxStream, Sequence: w.lastOn(ctx, w.mailbox, s2Subject(recProject))}
				w.putCopyRecord(recRole, record)
				restore(w, 0)
				w.recoveries = nil
				d, err := decide()
				return s2Expect(err == nil && d.Delete, "a copy whose own marker ended the debt gets %+v, %v", d, err)
			})
		}},
		{"a-history-that-does-not-reach-back", func(impl copyImpl) error {
			return told(impl, func(ctx context.Context, w *copyWorld, m s2Msg, decide func() (rolelease.ToldCopy, error)) error {
				restore(w, 0)
				w.recoveries = nil
				d, err := decide()
				return s2Expect(errors.Is(err, rolelease.ErrIncompleteEvidence) && !d.Delete && d.Write == nil, "with no recovery record the copy gets %+v, %v", d, err)
			})
		}},
		{"the-record-goes-after-the-copy", func(impl copyImpl) error {
			return told(impl, func(ctx context.Context, w *copyWorld, m s2Msg, _ func() (rolelease.ToldCopy, error)) error {
				gone := rolelease.SequenceRead{StreamID: s3MailboxStream, Sequence: m.seq, Empty: true}
				standing, elsewhere := gone, gone
				standing.Empty, elsewhere.StreamID = false, s2MovedStream
				record := w.held(m.seq).CopyRecord
				first, standErr := impl.drop(w.copyRecords(), standing)
				second, otherErr := impl.drop(w.copyRecords(), elsewhere)
				w.recorded(m.copy, rolelease.CopyPending)
				third, pendingErr := impl.drop(w.copyRecords(), gone)
				w.putCopyRecord(recRole, record)
				batch, err := impl.drop(w.copyRecords(), gone)
				if err != nil || batch == nil {
					return fmt.Errorf("once the copy is gone its record gets %+v, %v", batch, err)
				}
				class, kinds := batch.Describe()
				if err := w.apply(ctx, batch); err != nil {
					return err
				}
				again, err := impl.drop(w.copyRecords(), gone)
				return errors.Join(err,
					s2Expect(first == nil && errors.Is(standErr, rolelease.ErrRecordState), "while the copy stands its record gets %+v, %v", first, standErr),
					s2Expect(second == nil && errors.Is(otherErr, rolelease.ErrIncompleteEvidence), "over a read of another identity the record gets %+v, %v", second, otherErr),
					s2Expect(third == nil && errors.Is(pendingErr, rolelease.ErrRecordState), "a record that says pending gets %+v, %v", third, pendingErr),
					s2Expect(class == "" && slices.Equal(kinds, []rolelease.WriteKind{rolelease.WriteCopyRecordDelete}), "the delete is %q with the kinds %v", class, kinds),
					s2Expect(w.held(m.seq) == nil && again == nil, "the record %+v stands after its delete, and another gives %+v", w.held(m.seq), again))
			})
		}},
	}
	real := copyReal()
	toldBefore := func(change func(lease *rolelease.RoleRecord, records *rolelease.CopyRecords, notices *rolelease.StreamHistory)) copyImpl {
		return real.with(func(i *copyImpl) {
			i.told = func(lease rolelease.RoleRecord, records rolelease.CopyRecords, c rolelease.MailboxCopy, notices rolelease.StreamHistory) (rolelease.ToldCopy, error) {
				change(&lease, &records, &notices)
				return rolelease.DecideToldCopy(lease, records, c, notices)
			}
		})
	}
	byState := real.with(func(i *copyImpl) {
		i.told = func(_ rolelease.RoleRecord, records rolelease.CopyRecords, c rolelease.MailboxCopy, _ rolelease.StreamHistory) (rolelease.ToldCopy, error) {
			held, err := records.Of(c)
			return rolelease.ToldCopy{Delete: held != nil}, err
		}
	})
	recRunRows(t, real, rows, []recFault[copyImpl]{
		{"tell-again-after-each-restore", "its-notice-stands", toldBefore(func(_ *rolelease.RoleRecord, _ *rolelease.CopyRecords, notices *rolelease.StreamHistory) {
			for n := range notices.Recoveries {
				notices.Recoveries[n].RestoredThrough = 0
			}
		})},
		{"delete-without-comparing-the-identity", "its-notice-was-lost", toldBefore(func(_ *rolelease.RoleRecord, _ *rolelease.CopyRecords, notices *rolelease.StreamHistory) {
			*notices = rolelease.StreamHistory{StreamID: s2NotesStream}
		})},
		{"tell-again-under-another-id", "its-notice-was-lost", real.with(func(i *copyImpl) {
			i.told = func(lease rolelease.RoleRecord, records rolelease.CopyRecords, c rolelease.MailboxCopy, notices rolelease.StreamHistory) (rolelease.ToldCopy, error) {
				d, err := rolelease.DecideToldCopy(lease, records, c, notices)
				d.Write = renonced(d.Write)
				return d, err
			}
		})},
		{"delete-a-copy-above-the-watermark", "before-the-watermark-passes-it", byState},
		{"delete-any-copy-with-a-record", "only-a-told-copy", byState},
		{"ask-the-notification-stream-for-a-marker", "a-debt-that-its-marker-ended", real.with(func(i *copyImpl) {
			i.told = func(lease rolelease.RoleRecord, records rolelease.CopyRecords, c rolelease.MailboxCopy, notices rolelease.StreamHistory) (rolelease.ToldCopy, error) {
				held, err := records.Of(c)
				if err != nil {
					return rolelease.ToldCopy{}, err
				}
				kept, err := notices.Keeps(rolelease.StreamPosition{StreamID: held.EndedBy.StreamID, Sequence: held.EndedBy.Sequence})
				return rolelease.ToldCopy{Delete: kept}, err
			}
		})},
		{"take-an-unknown-history-for-no-loss", "a-history-that-does-not-reach-back", toldBefore(func(_ *rolelease.RoleRecord, _ *rolelease.CopyRecords, notices *rolelease.StreamHistory) {
			notices.StreamID = s2NotesStream
		})},
		{"drop-the-record-before-the-copy", "the-record-goes-after-the-copy", real.with(func(i *copyImpl) {
			i.drop = func(records rolelease.CopyRecords, read rolelease.SequenceRead) (*rolelease.Batch, error) {
				read.Empty = true
				return rolelease.DecideCopyRecordDelete(records, read)
			}
		})},
	})
}

// copyEvidence is rolelease.CopyEvidence with the send's record as a value, which the decisions below take as
// a read as new as the lease's own.
type copyEvidence struct {
	Stored *rolelease.MailboxCopy
	Record *rolelease.SendRecord
	Copies rolelease.CopyRecords
}

func sendReadOn(read rolelease.LeaseRead, record *rolelease.SendRecord) rolelease.LeaseRead {
	info, err := rolelease.ParseKey(read.Key)
	if record == nil || err != nil {
		return rolelease.LeaseRead{}
	}
	key := recKey(info.Generation, *record)
	value, err := rolelease.EncodeAdmissionRecord(key, rolelease.AdmissionRecord{Send: record})
	if err != nil {
		value = []byte(err.Error())
	}
	return rolelease.LeaseRead{Key: key, Found: true, Entry: rolelease.Entry{Key: key, Value: value, Revision: 1, UpTo: max(read.Entry.Revision, read.Entry.UpTo, read.UpTo)}}
}

func evidenceOn(read rolelease.LeaseRead, e copyEvidence) rolelease.CopyEvidence {
	return rolelease.CopyEvidence{Stored: e.Stored, Record: sendReadOn(read, e.Record), Copies: e.Copies}
}

func receiptOn(read rolelease.LeaseRead, req rolelease.ReceiptRequest, e copyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
	return rolelease.DecideReceipt(read, req, evidenceOn(read, e), scan)
}

func refusalOn(read rolelease.LeaseRead, req rolelease.RefusalRequest, e copyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
	return rolelease.DecideRefusal(read, req, evidenceOn(read, e), scan)
}

func expiryOn(read rolelease.LeaseRead, c rolelease.MailboxCopy, record rolelease.SendRecord, copies rolelease.CopyRecords, scan rolelease.PrefixScan, now time.Time) (rolelease.ExpiryDecision, error) {
	return rolelease.DecideExpiry(read, c, sendReadOn(read, &record), copies, scan, now)
}

func inputClaimOn(read rolelease.LeaseRead, req rolelease.InputClaimRequest, stored *rolelease.MailboxCopy, record *rolelease.SendRecord, copies rolelease.CopyRecords) (rolelease.InputClaimDecision, error) {
	return rolelease.DecideInputClaim(read, req, stored, sendReadOn(read, record), copies)
}
