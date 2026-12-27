package roleservice

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

type canonicalSafetyMailbox struct {
	Mailbox
	copies func(context.Context, string, uint64, int) ([]rolelease.MailboxCopy, error)
}

func (m canonicalSafetyMailbox) Last(ctx context.Context, subject string) (rolelease.MailboxCopy, error) {
	copies, err := m.Mailbox.Copies(ctx, subject, 0, 1<<20)
	if err != nil {
		return rolelease.MailboxCopy{}, err
	}
	if len(copies) == 0 {
		return rolelease.MailboxCopy{}, rolelease.ErrNotFound
	}
	return copies[len(copies)-1], nil
}

func (m canonicalSafetyMailbox) Copies(ctx context.Context, subject string, after uint64, limit int) ([]rolelease.MailboxCopy, error) {
	if m.copies != nil {
		return m.copies(ctx, subject, after, limit)
	}
	return m.Mailbox.Copies(ctx, subject, after, limit)
}

func canonicalSafetyAccepting(t *testing.T) (*engineRig, rolelease.SendRecord) {
	t.Helper()
	r, _, record, _ := pendingTestTrustedSend(t, rolelease.CallerSession, false)
	r.request.PublicationID = record.PublicationID
	r.request.Envelope = []byte(record.Message)
	r.e.cfg.Mailbox = canonicalSafetyMailbox{Mailbox: r.mail}
	return r, record
}

func canonicalSafetyPublish(t *testing.T, r *engineRig, record rolelease.SendRecord, stream string) rolelease.MailboxCopy {
	t.Helper()
	subject, err := mailboxSubject(record)
	if err != nil {
		t.Fatal(err)
	}
	last, err := (canonicalSafetyMailbox{Mailbox: r.mail}).Last(t.Context(), subject)
	if err != nil && !errors.Is(err, rolelease.ErrNotFound) {
		t.Fatal(err)
	}
	publish, err := rolelease.SendCopy(record, stream, last.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	r.mail.NextStoredAt(record.CreatedAt)
	ack, err := r.mail.Publish(t.Context(), publish)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := r.mail.Get(t.Context(), ack.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	return stored
}

func canonicalSafetyFill(t *testing.T, r *engineRig, record rolelease.SendRecord, count int) {
	t.Helper()
	info, err := r.mail.Info(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	predecessor := info.LastSequence
	for range count {
		record.PublicationID = fmt.Sprintf("canonical-safety-fill-%d", predecessor+1)
		publish, err := rolelease.SendCopy(record, testStream, predecessor)
		if err != nil {
			t.Fatal(err)
		}
		r.mail.NextStoredAt(record.CreatedAt)
		ack, err := r.mail.Publish(t.Context(), publish)
		if err != nil {
			t.Fatal(err)
		}
		predecessor = ack.Sequence
	}
}

func canonicalSafetyIndexed(t *testing.T, r *engineRig, record rolelease.SendRecord) string {
	t.Helper()
	if record.Copy == nil {
		t.Fatal("completed record has no copy")
	}
	index, err := rolelease.IndexWrite(r.key(t), record, *record.Copy)
	if err != nil {
		t.Fatal(err)
	}
	entry, found := r.store.Peek(index.Ops[0].Key)
	if !found || entry.Deleted {
		t.Fatal("completed record has no live copy index")
	}
	indexed, err := rolelease.DecodeIndexEntry(entry.Key, entry.Value)
	if err != nil || indexed.Admission != r.key(t) {
		t.Fatalf("index=%+v err=%v", indexed, err)
	}
	return entry.Key
}

func TestCanonicalLongHistoryHandleSendStoresAfterRetainedCopies(t *testing.T) {
	r, original := canonicalSafetyAccepting(t)
	canonicalSafetyFill(t, r, original, 1025)
	r.mail.NextStoredAt(r.clock.now)
	answer, err := r.e.HandleSend(t.Context(), r.caller, r.request)
	if err != nil || answer.Outcome != "stored" || answer.Sequence != 1026 {
		t.Fatalf("long-history send=%+v err=%v", answer, err)
	}
	_, record := r.record(t)
	if record.State != rolelease.SendStored || record.Copy == nil || record.Copy.Sequence != 1026 || record.WakePending || record.AnsweredAt.IsZero() {
		t.Fatalf("long-history record=%+v", record)
	}
	canonicalSafetyIndexed(t, r, record)
	if len(r.journal.DataStores()) != 1026 || len(r.journal.Of(rolelease.WriteRoleWake)) != 1 || len(r.calls) != 0 {
		t.Fatalf("data=%d wakes=%d executor calls=%d", len(r.journal.DataStores()), len(r.journal.Of(rolelease.WriteRoleWake)), len(r.calls))
	}
}

func TestCanonicalLongHistoryPassCompletesCopyBeyondFormerCap(t *testing.T) {
	r, original := canonicalSafetyAccepting(t)
	canonicalSafetyFill(t, r, original, 1025)
	copy := canonicalSafetyPublish(t, r, original, testStream)
	canonicalSafetyFill(t, r, original, 65)
	r.clock.now = original.CreatedAt.Add(rolelease.OldRecordAge)
	if err := r.e.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	_, record := r.record(t)
	if record.State != rolelease.SendStored || record.Copy == nil || record.Copy.Sequence != 1026 || !record.Copy.StoredAt.Equal(copy.StoredAt) || record.WakePending || !record.AnsweredAt.IsZero() {
		t.Fatalf("pass did not complete the existing non-tail copy: %+v", record)
	}
	canonicalSafetyIndexed(t, r, record)
	answer, err := r.e.HandleSend(t.Context(), r.caller, r.request)
	if err != nil || answer.Outcome != "stored" || answer.Sequence != 1026 {
		t.Fatalf("completed replay=%+v err=%v", answer, err)
	}
	if len(r.journal.DataStores()) != 1091 || len(r.journal.Of(rolelease.WriteRoleWake)) != 1 || len(r.journal.Markers()) != 0 || pendingTestLease(t, r).Active.Projects["INFRA"].Pending != nil {
		t.Fatalf("completion replaced the existing copy: data=%d wakes=%d markers=%d", len(r.journal.DataStores()), len(r.journal.Of(rolelease.WriteRoleWake)), len(r.journal.Markers()))
	}
}

func TestCanonicalLongHistoryOldRecordEndsOnlyAfterCertifiedAbsence(t *testing.T) {
	r, original := canonicalSafetyAccepting(t)
	canonicalSafetyFill(t, r, original, 1025)
	r.clock.now = original.CreatedAt.Add(rolelease.CopyWindow)
	if err := r.e.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	_, waiting := r.record(t)
	if waiting.State != rolelease.SendAccepting || len(r.journal.Markers()) != 0 || len(r.journal.DataStores()) != 1025 {
		t.Fatalf("copy-window wait changed record=%+v", waiting)
	}
	owedOnEnd := false
	r.store.beforeApply = func(batch rolelease.Batch) error {
		for _, op := range batch.Ops {
			if op.Key != r.key(t) || len(op.Value) == 0 {
				continue
			}
			record, err := rolelease.DecodeAdmissionRecord(op.Key, op.Value)
			if err != nil {
				t.Fatal(err)
			}
			if record.Send != nil && record.Send.State == rolelease.SendEnded {
				if record.Send.Decision == nil || record.Send.Decision.Reason != rolelease.NoticeLost || record.Send.Decision.Origin != rolelease.LossOldRecord || !record.Send.Decision.Owed {
					t.Fatalf("old record ended without recording its owed loss decision: %+v", record.Send.Decision)
				}
				owedOnEnd = true
			}
		}
		return nil
	}
	r.clock.now = original.CreatedAt.Add(rolelease.OldRecordAge)
	if err := r.e.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	_, ended := r.record(t)
	if ended.State != rolelease.SendEnded || ended.Copy != nil || ended.Answer == nil || ended.Answer.Outcome != rolelease.OutcomeRefused || ended.Answer.Reason != rolelease.ReasonLost || !ended.AnsweredAt.IsZero() || !ended.CreatedAt.Equal(original.CreatedAt) || !owedOnEnd || pendingTestLease(t, r).Active.Projects["INFRA"].Pending == nil {
		t.Fatalf("old-record end=%+v owed-on-end=%t", ended, owedOnEnd)
	}
	marker, err := r.mail.Get(t.Context(), 1026)
	if err != nil || pendingHeader(marker.Headers, native.HeaderGapKind) != native.GapKindLost || len(r.journal.Markers()) != 1 || len(r.journal.DataStores()) != 1025 || len(r.journal.Of(rolelease.WriteSenderNotice, rolelease.WriteRoleWake)) != 0 {
		t.Fatalf("old-record marker=%+v err=%v journal=%+v", marker, err, r.journal.Landed())
	}
}

func TestCanonicalPageCancellationStopsBeforeAnotherRead(t *testing.T) {
	for _, source := range []string{"context", "attempt"} {
		t.Run(source, func(t *testing.T) {
			r, original := canonicalSafetyAccepting(t)
			canonicalSafetyFill(t, r, original, 65)
			canonicalSafetyPublish(t, r, original, testStream)
			r.clock.now = original.CreatedAt.Add(r.e.cfg.StoreTimeout)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			reads := 0
			r.e.cfg.Mailbox = canonicalSafetyMailbox{Mailbox: r.mail, copies: func(ctx context.Context, subject string, after uint64, limit int) ([]rolelease.MailboxCopy, error) {
				reads++
				if reads > 1 {
					return nil, ErrUnavailable
				}
				page, err := r.mail.Copies(ctx, subject, after, limit)
				if source == "context" {
					cancel()
				} else {
					r.cancel()
				}
				return page, err
			}}
			if err := r.e.Pass(ctx); err != nil && !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			_, record := r.record(t)
			if reads != 1 || record.State != rolelease.SendAccepting || record.Copy != nil || len(r.journal.Of(rolelease.WriteRoleWake, rolelease.WriteIndexKey)) != 0 || len(r.journal.DataStores()) != 66 {
				t.Fatalf("canceled scan reads=%d record=%+v", reads, record)
			}
		})
	}
}

func TestCanonicalPageRejectsMalformedOrNonadvancingEvidence(t *testing.T) {
	for _, fault := range []string{"subject", "history", "order", "duplicate", "zero", "overflow", "oversized", "repeated", "nonadvancing-match", "unreadable-short"} {
		t.Run(fault, func(t *testing.T) {
			r, original := canonicalSafetyAccepting(t)
			canonicalSafetyFill(t, r, original, 65)
			target := canonicalSafetyPublish(t, r, original, testStream)
			preceding, err := r.mail.Get(t.Context(), 65)
			if err != nil {
				t.Fatal(err)
			}
			r.clock.now = original.CreatedAt.Add(r.e.cfg.StoreTimeout)
			reads := 0
			r.e.cfg.Mailbox = canonicalSafetyMailbox{Mailbox: r.mail, copies: func(ctx context.Context, subject string, after uint64, limit int) ([]rolelease.MailboxCopy, error) {
				reads++
				if reads > 2 {
					return nil, ErrUnavailable
				}
				page := []rolelease.MailboxCopy{preceding, target}
				switch fault {
				case "subject":
					page[0].Subject = "notifications.agent.ses_other"
				case "history":
					page[0].StreamID = strings.Repeat("f", 32)
				case "order":
					page[0], page[1] = page[1], page[0]
				case "duplicate":
					page[0].Sequence = target.Sequence
				case "zero":
					page[0].Sequence = 0
				case "overflow":
					page[0].Sequence = native.JSONSequenceMax + 1
				case "oversized":
					oversized, err := r.mail.Copies(ctx, subject, 0, 64)
					if err != nil {
						return nil, err
					}
					page = append(oversized, target)
				case "repeated":
					return r.mail.Copies(ctx, subject, 0, limit)
				case "nonadvancing-match":
					if reads == 1 {
						return r.mail.Copies(ctx, subject, after, limit)
					}
					page = page[1:]
					page[0].Sequence = after
				case "unreadable-short":
					return page[:1], rolelease.ErrUnreadableSubject
				}
				return page, nil
			}}
			if err := r.e.Pass(t.Context()); err != nil {
				t.Fatal(err)
			}
			_, record := r.record(t)
			if record.State != rolelease.SendAccepting || record.Copy != nil || len(r.journal.Of(rolelease.WriteIndexKey, rolelease.WriteRoleWake)) != 0 || len(r.journal.DataStores()) != 66 {
				t.Fatalf("malformed evidence completed record=%+v reads=%d", record, reads)
			}
			if (fault == "repeated" || fault == "nonadvancing-match") && reads != 2 {
				t.Fatalf("nonadvancing scan used %d reads", reads)
			}
			r.e.cfg.Mailbox = canonicalSafetyMailbox{Mailbox: r.mail}
			if err := r.e.Pass(t.Context()); err != nil {
				t.Fatal(err)
			}
			_, record = r.record(t)
			if record.State != rolelease.SendStored || record.Copy == nil || record.Copy.Sequence != 66 || record.WakePending || len(r.journal.DataStores()) != 66 {
				t.Fatalf("recovered scan=%+v", record)
			}
		})
	}
}

func TestCanonicalConvertedSettlementRequiresLeaderCopyIdentity(t *testing.T) {
	for _, evidence := range []string{"other-publication", "other-stored-stream", "exact", "restored-exact", "absent", "unreadable"} {
		t.Run(evidence, func(t *testing.T) {
			r, original := canonicalSafetyAccepting(t)
			converted := original
			converted.Path = rolelease.PathAction
			converted.Action = &rolelease.LegacyAction{Kind: rolelease.ActionKeep, Target: "notifications.envoy.kept.role.INFRA.reviewer", Envelope: converted.Message, MessageID: "original-keep", Mode: rolelease.ModeOrdinary}
			converted.Message = ""
			converted.Answer = &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeStored}
			converted.Converted = true
			pendingTestPutRecord(t, r, converted)
			r.clock.now = original.CreatedAt.Add(r.e.cfg.StoreTimeout)
			if err := r.e.Pass(t.Context()); err != nil {
				t.Fatal(err)
			}
			_, stored := r.record(t)
			if !stored.Converted || stored.State != rolelease.SendStored || stored.Copy == nil || stored.Copy.Sequence != 1 || stored.WakePending {
				t.Fatalf("converted setup=%+v", stored)
			}
			answer, err := r.e.HandleSend(t.Context(), r.caller, r.request)
			if err != nil || answer.Outcome != "stored" || answer.Sequence != 1 {
				t.Fatalf("converted answer=%+v err=%v", answer, err)
			}
			_, stored = r.record(t)
			index := canonicalSafetyIndexed(t, r, stored)
			r.clock.now = stored.AnsweredAt.Add(rolelease.AnswerWindow)
			lease := pendingTestLease(t, r)
			state := lease.Active.Projects["INFRA"]
			state.Handled = stored.Copy.Sequence
			lease.Active.Projects["INFRA"] = state
			putEngineLease(t, r, lease)
			switch evidence {
			case "other-publication":
				r.mail.Recreate(testStream)
				other := converted
				other.PublicationID = "different-publication"
				canonicalSafetyPublish(t, r, other, testStream)
			case "other-stored-stream":
				stream := strings.Repeat("f", 32)
				r.mail.Recreate(stream)
				canonicalSafetyPublish(t, r, converted, stream)
			case "restored-exact":
				r.mail.Restore(r.mail.Cut(), strings.Repeat("f", 32))
			case "absent":
				if err := r.mail.Delete(stored.Copy.Sequence); err != nil {
					t.Fatal(err)
				}
			case "unreadable":
				r.e.cfg.Mailbox = pendingTestMailbox{Mailbox: r.e.cfg.Mailbox, getErr: ErrUnavailable}
			}
			refuse := evidence == "other-publication" || evidence == "other-stored-stream" || evidence == "unreadable"
			for pass := range 2 {
				err := r.e.Pass(t.Context())
				if evidence == "unreadable" {
					if !errors.Is(err, ErrUnavailable) {
						t.Fatalf("unreadable copy pass=%d err=%v", pass, err)
					}
				} else if err != nil {
					t.Fatal(err)
				}
				entry, found := r.store.Peek(r.key(t))
				indexed, indexFound := r.store.Peek(index)
				if refuse {
					if !found || entry.Deleted || !indexFound || indexed.Deleted {
						t.Fatal("unverified converted copy was purged")
					}
					_, record := r.record(t)
					if record.State != rolelease.SendStored || *record.Copy != *stored.Copy || !record.AnsweredAt.Equal(stored.AnsweredAt) {
						t.Fatalf("unverified converted copy settled: %+v", record)
					}
				} else if pass == 0 {
					_, record := r.record(t)
					if record.State != rolelease.SendSettled || *record.Copy != *stored.Copy || !record.AnsweredAt.Equal(stored.AnsweredAt) {
						t.Fatalf("canonical settlement control=%+v", record)
					}
				} else if !found || !entry.Deleted || !indexFound || !indexed.Deleted {
					t.Fatalf("eligible converted record/index were not purged: record=%+v index=%+v", entry, indexed)
				}
			}
		})
	}
}
