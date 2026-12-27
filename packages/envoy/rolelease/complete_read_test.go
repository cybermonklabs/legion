package rolelease_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/rolelease"
)

func wholeReadAt(copies []rolelease.MailboxCopy, at time.Time) rolelease.RoleCopyRead {
	return rolelease.RoleCopyRead{Copies: copies, Complete: true, CapturedAt: at}
}

func wholeRead(copies []rolelease.MailboxCopy) rolelease.RoleCopyRead {
	return wholeReadAt(copies, time.Now())
}

type passDecisions struct {
	pass func(rolelease.SendRecord, rolelease.RoleCopyRead, time.Time) (rolelease.PassDecision, error)
	end  func(string, rolelease.Entry, rolelease.RoleCopyRead, time.Time) (rolelease.SendRecord, rolelease.Batch, error)
}

func TestAnOldRecordEndsOnlyOnACompleteReadWithoutItsCopy(t *testing.T) {
	real := passDecisions{pass: rolelease.DecidePass, end: rolelease.EndRecord}
	run := func(impl passDecisions) error {
		return s2Run(s2Real(), true, func(ctx context.Context, w *s2World) error {
			w.n++
			send := s3Send(fmt.Sprintf("pub-%d", w.n))
			key := s3Key(w.n)
			record, batch, err := rolelease.AdmitSend(send, s3NewIn(w.leases, key, send), rolelease.SelectedAnswer{Outcome: rolelease.OutcomeStored})
			if err != nil {
				return err
			}
			if err := w.apply(ctx, &batch); err != nil {
				return err
			}
			read, _ := w.leases.Peek(key)
			publish, err := rolelease.SendCopy(record, s3MailboxStream, 0)
			if err != nil {
				return err
			}
			published, err := w.mailbox.Publish(ctx, publish)
			if err != nil {
				return err
			}
			stored, err := w.mailbox.Get(ctx, published.Sequence)
			if err != nil {
				return err
			}
			old, last := record.CreatedAt.Add(rolelease.OldRecordAge), record.CreatedAt.Add(rolelease.CopyWindow)
			for name, c := range map[string]struct {
				read rolelease.RoleCopyRead
				now  time.Time
				want rolelease.PassStep
				ends bool
			}{
				"an unfinished read of a young record":       {rolelease.RoleCopyRead{CapturedAt: last}, record.CreatedAt.Add(time.Hour), rolelease.PassWait, false},
				"an unfinished read of an old record":        {rolelease.RoleCopyRead{CapturedAt: old}, old, rolelease.PassWait, false},
				"a read from before the last possible copy":  {wholeReadAt(nil, last.Add(-time.Nanosecond)), old, rolelease.PassWait, false},
				"a complete read that holds the copy":        {wholeReadAt([]rolelease.MailboxCopy{stored}, old), old, rolelease.PassComplete, false},
				"an unfinished read that holds the copy":     {rolelease.RoleCopyRead{Copies: []rolelease.MailboxCopy{stored}, CapturedAt: old}, old, rolelease.PassComplete, false},
				"a complete read from after it with no copy": {wholeReadAt(nil, last), old, rolelease.PassEnd, true},
				"a complete read of a young record, no copy": {wholeReadAt(nil, record.CreatedAt), record.CreatedAt.Add(time.Hour), rolelease.PassStore, false},
			} {
				step, err := impl.pass(record, c.read, c.now)
				if err != nil || step.Step != c.want {
					return fmt.Errorf("%s: the pass decides %q, %v; want %q", name, step.Step, err, c.want)
				}
				if _, _, err := impl.end(key, read, c.read, c.now); (err == nil) != c.ends {
					return fmt.Errorf("%s: the old-record end answers %v; want an end: %t", name, err, c.ends)
				}
			}
			return nil
		})
	}
	recRunRows(t, real, []recRow[passDecisions]{{"reads", run}}, []recFault[passDecisions]{
		{"take-an-unfinished-read-for-a-whole-one", "reads", passDecisions{end: real.end, pass: func(r rolelease.SendRecord, found rolelease.RoleCopyRead, now time.Time) (rolelease.PassDecision, error) {
			found.Complete = true
			return rolelease.DecidePass(r, found, now)
		}}},
		{"end-a-record-without-reading-its-mailbox", "reads", passDecisions{pass: real.pass, end: func(key string, read rolelease.Entry, _ rolelease.RoleCopyRead, now time.Time) (rolelease.SendRecord, rolelease.Batch, error) {
			return rolelease.EndRecord(key, read, wholeReadAt(nil, now), now)
		}}},
		{"end-a-record-on-a-read-from-before-its-last-copy", "reads", passDecisions{pass: real.pass, end: func(key string, read rolelease.Entry, found rolelease.RoleCopyRead, now time.Time) (rolelease.SendRecord, rolelease.Batch, error) {
			found.CapturedAt = now
			return rolelease.EndRecord(key, read, found, now)
		}}},
	})
}

func TestAReceiptAndAnInputClaimNeedTheCopyAndItsRecord(t *testing.T) {
	rows := []recRow[s2Impl]{{"evidence", func(impl s2Impl) error {
		return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
			m, err := w.send(ctx, recProject, "")
			if err != nil {
				return err
			}
			other, err := w.send(ctx, recProject, "")
			if err != nil {
				return err
			}
			whole, foreign := w.evidence(ctx, m.seq), w.evidence(ctx, other.seq)
			revision := w.leases.LastSequence()
			for name, c := range map[string]struct {
				evidence rolelease.CopyEvidence
				claim    rolelease.InputOutcome
				refused  bool
			}{
				"the copy without its record": {rolelease.CopyEvidence{Stored: whole.Stored}, rolelease.InputUnresolved, false},
				"the record without its copy": {rolelease.CopyEvidence{Record: whole.Record}, rolelease.InputUnresolved, false},
				"another send's record":       {rolelease.CopyEvidence{Stored: whole.Stored, Record: foreign.Record}, "", true},
			} {
				receipt, err := impl.receipt(w, w.read(), w.req(m), c.evidence, rolelease.PrefixScan{})
				if errors.Is(err, rolelease.ErrInvalidRequest) != c.refused || err == nil && (receipt.Outcome != rolelease.ReceiptRetry || receipt.Help != "" || receipt.Write != nil) {
					return fmt.Errorf("%s: the receipt answers %q for %q, %v", name, receipt.Outcome, receipt.Help, err)
				}
				claim, err := impl.inputClaim(w.read(), w.inputReq(m, "attempt-1"), c.evidence.Stored, c.evidence.Record)
				if errors.Is(err, rolelease.ErrInvalidRequest) != c.refused || err == nil && (claim.Outcome != c.claim || claim.Write != nil) {
					return fmt.Errorf("%s: the input claim answers %q, %v", name, claim.Outcome, err)
				}
			}
			return s2NoWrite("the refused evidence", w, revision)
		})
	}}}
	assumed := func(w *s2World, m *rolelease.MailboxCopy, record *rolelease.SendRecord) *rolelease.SendRecord {
		if m != nil {
			return w.recordOf(*m)
		}
		return record
	}
	recRunRows(t, s2Real(), rows, []recFault[s2Impl]{
		{"commit-a-receipt-on-a-copy-alone", "evidence", s2Real().with(func(i *s2Impl) {
			i.receipt = func(w *s2World, read rolelease.LeaseRead, req rolelease.ReceiptRequest, e rolelease.CopyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
				e.Record = assumed(w, e.Stored, e.Record)
				return rolelease.DecideReceipt(read, req, e, scan)
			}
		})},
		{"claim-an-input-without-its-record", "evidence", s2Real().with(func(i *s2Impl) {
			i.inputClaim = func(read rolelease.LeaseRead, req rolelease.InputClaimRequest, stored *rolelease.MailboxCopy, record *rolelease.SendRecord) (rolelease.InputClaimDecision, error) {
				if stored != nil && record == nil {
					record = &rolelease.SendRecord{State: rolelease.SendStored, PublicationID: stored.PublicationID, OriginSubject: s3Origin, Caller: s3Caller(), Role: recRole, Project: recProject}
					digest, err := rolelease.RecordDigest(*record)
					if err != nil {
						return rolelease.InputClaimDecision{}, err
					}
					copied := *stored
					copied.Digest = digest
					stored = &copied
				}
				return rolelease.DecideInputClaim(read, req, stored, record)
			}
		})},
	})
}
