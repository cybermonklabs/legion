package generation_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/roleservice/generation"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

const gapOldStream = "abcdef0123456789abcdef0123456789"

type gapMailbox struct {
	rolelease.Mailbox
	beforePublish func(rolelease.Publish)
	readCopy      func(rolelease.MailboxCopy) rolelease.MailboxCopy
	publish       func(context.Context, rolelease.Publish) (rolelease.Published, error)
	copies        func(context.Context, string, uint64, int) ([]rolelease.MailboxCopy, error)
}

func (m *gapMailbox) Get(ctx context.Context, sequence uint64) (rolelease.MailboxCopy, error) {
	copy, err := m.Mailbox.Get(ctx, sequence)
	if err == nil && m.readCopy != nil {
		copy = m.readCopy(copy)
	}
	return copy, err
}

func (m *gapMailbox) Copies(ctx context.Context, subject string, after uint64, limit int) ([]rolelease.MailboxCopy, error) {
	if m.copies != nil {
		return m.copies(ctx, subject, after, limit)
	}
	return m.Mailbox.Copies(ctx, subject, after, limit)
}

func (m *gapMailbox) Publish(ctx context.Context, p rolelease.Publish) (rolelease.Published, error) {
	if m.beforePublish != nil {
		m.beforePublish(p)
	}
	if m.publish != nil {
		return m.publish(ctx, p)
	}
	return m.Mailbox.Publish(ctx, p)
}

func gapSubject(t *testing.T) string {
	t.Helper()
	subject, err := native.RoleMailboxSubject(project, "reviewer")
	must(t, err)
	return subject
}

func gapSeed(t *testing.T, r *rig, subject, id string) rolelease.Published {
	t.Helper()
	p := rolelease.NewPublish(rolelease.WriteLossMarker, subject, id, native.Headers{
		{Name: native.HeaderNatsMsgID, Value: id},
		{Name: native.HeaderMarker, Value: native.MarkerGap},
		{Name: native.HeaderGapKind, Value: native.GapKindLost},
		{Name: native.HeaderMailboxStreamID, Value: streamID},
		{Name: native.HeaderNatsTTL, Value: native.RoleCopyTTL},
	}, []byte(`{"nonce":"0123456789abcdef0123456789abcdef"}`))
	var predecessor uint64
	for _, copy := range r.mail.Stored() {
		if copy.Subject == subject {
			predecessor = copy.Sequence
		}
	}
	p, err := rolelease.BindRoleGapPredecessor(p, predecessor)
	must(t, err)
	r.mail.NextStoredAt(now)
	ack, err := r.mail.Publish(context.Background(), p)
	must(t, err)
	return ack
}

func gapRig(t *testing.T, descriptor bool) (*rig, *gapMailbox) {
	t.Helper()
	r := newRig()
	r.moving(t, 5)
	r.complete(t, 4, 0)
	state := rolelease.ProjectState{StreamID: gapOldStream, Handled: 88, Floor: 80, ExposedThrough: 88}
	if descriptor {
		rangeID, err := native.GapRangeDigest(gapSubject(t), gapOldStream, 0, 99)
		must(t, err)
		state.Retention = &rolelease.RetentionDescriptor{From: 0, Through: 99, StreamID: gapOldStream, RangeID: rangeID}
	} else {
		lost := storedSend(t, "gap-lost", gapOldStream, 99)
		r.putRecord(t, 4, rolelease.AdmissionRecord{Send: &lost})
	}
	r.putLease(t, 4, state)
	mailbox := &gapMailbox{Mailbox: r.mail}
	r.d = generation.New(r.o, r.s, mailbox, r.notes, fixedClock{})
	return r, mailbox
}

func assertGapNotReady(t *testing.T, r *rig, result generation.Result) {
	t.Helper()
	if result.Serving() {
		t.Fatalf("unverified recovery served: %+v", result)
	}
	key, err := rolelease.CompleteKey(5)
	must(t, err)
	if _, ok := r.s.Peek(key); ok {
		t.Fatal("unverified recovery committed complete")
	}
	if _, ready := r.d.State(); ready {
		t.Fatal("unverified recovery published readiness")
	}
}

func assertGapFrame(t *testing.T, copy rolelease.MailboxCopy, predecessor uint64) {
	t.Helper()
	headers, err := native.BuildServiceFrame(native.ServiceFrame{
		Kind: native.FrameKindRole,
		Stored: native.StoredCopy{
			Subject: copy.Subject, Sequence: copy.Sequence, StoredAt: copy.StoredAt, Headers: copy.Headers.Map(),
		},
		ReadStreamID: copy.StreamID, Holder: session, HolderGeneration: 5, HolderEpoch: 9,
	})
	must(t, err)
	frame, err := native.DecodeFrame(headers.Map(), copy.Body)
	must(t, err)
	gap := frame.Item.Gap
	if frame.Sequence != copy.Sequence || frame.MailboxStreamID != streamID || frame.Subject != copy.Subject || frame.LastSequence != predecessor || frame.RolePredecessor == nil || *frame.RolePredecessor != predecessor ||
		gap == nil || gap.Kind != native.GapKindLost || gap.Form != native.GapFormScalar || gap.CoveredSeq == nil || *gap.CoveredSeq != copy.Sequence || gap.From != nil || gap.Through != nil {
		t.Fatalf("stored marker has wrong native coordinates: %+v", frame)
	}
	for _, name := range []string{native.HeaderRolePredecessor, native.HeaderNatsExpectedLastSubjectSequence} {
		if !slices.Equal(copy.Headers.Map()[name], []string{native.FormatSequence(predecessor)}) {
			t.Fatalf("stored %s = %v, want %d", name, copy.Headers.Map()[name], predecessor)
		}
	}
}

func TestRecoveryGapUsesTargetPredecessorAfterAnotherSubjectsWrite(t *testing.T) {
	for _, descriptor := range []bool{true, false} {
		t.Run(map[bool]string{true: "descriptor", false: "scalar"}[descriptor], func(t *testing.T) {
			r, mailbox := gapRig(t, descriptor)
			gapSeed(t, r, gapSubject(t), "target-seed")
			gapSeed(t, r, native.RoleMailboxPrefix+"OTHER.worker", "other-seed")
			var publication rolelease.Publish
			mailbox.beforePublish = func(p rolelease.Publish) { publication = p }
			result, err := r.d.Start(context.Background())
			must(t, err)
			if !result.Serving() {
				t.Fatalf("recovery did not serve: %+v", result)
			}
			stored := r.mail.Stored()
			if len(stored) != 3 {
				t.Fatalf("stored %d copies, want two seeds and one marker", len(stored))
			}
			marker := stored[2]
			assertGapFrame(t, marker, 1)
			if publication.ExpectLastSubjectSequence == nil || *publication.ExpectLastSubjectSequence != 1 || marker.MsgID != publication.MsgID || !slices.Equal(marker.Body, publication.Body) || publication.Kind != rolelease.WriteLossMarker || publication.Class != rolelease.ClassOf(rolelease.WriteLossMarker) {
				t.Fatalf("recovery changed the marker identity or condition: %+v / %+v", publication, marker)
			}
			if descriptor {
				var body struct {
					Tail uint64 `json:"recovered_tail"`
				}
				must(t, json.Unmarshal(marker.Body, &body))
				lease, err := rolelease.ReadRoleRecord(context.Background(), r.s, 5, role)
				must(t, err)
				d := lease.Lease.Active.Projects[project].Retention
				if body.Tail != 2 || d == nil || d.Through != 3 || d.From != 0 || d.StreamID != streamID {
					t.Fatalf("descriptor did not rebase onto its actual marker: body %+v, descriptor %+v", body, d)
				}
			}
		})
	}
}

func TestRecoveryGapRereadsAndRebindsAfterASameSubjectConflict(t *testing.T) {
	r, mailbox := gapRig(t, true)
	gapSeed(t, r, gapSubject(t), "target-seed")
	var attempts []rolelease.Publish
	mailbox.beforePublish = func(p rolelease.Publish) {
		attempts = append(attempts, p)
		if len(attempts) == 1 {
			gapSeed(t, r, gapSubject(t), "racing-seed")
		}
	}
	result, err := r.d.Start(context.Background())
	must(t, err)
	if !result.Serving() || len(attempts) != 2 {
		t.Fatalf("conflicting recovery did not retry to readiness: %+v, attempts %d", result, len(attempts))
	}
	if attempts[0].ExpectLastSubjectSequence == nil || *attempts[0].ExpectLastSubjectSequence != 1 || attempts[1].ExpectLastSubjectSequence == nil || *attempts[1].ExpectLastSubjectSequence != 2 || attempts[0].MsgID != attempts[1].MsgID || !slices.Equal(attempts[0].Body, attempts[1].Body) {
		t.Fatalf("retry did not preserve identity and replace its predecessor: %+v", attempts)
	}
	assertGapFrame(t, r.mail.Stored()[2], 2)
}

func TestRecoveryGapLostReplyRestartKeepsTheOriginalMarker(t *testing.T) {
	for _, descriptor := range []bool{true, false} {
		t.Run(map[bool]string{true: "descriptor", false: "scalar"}[descriptor], func(t *testing.T) {
			r, _ := gapRig(t, descriptor)
			gapSeed(t, r, gapSubject(t), "target-seed")
			r.mail.NextStoredAt(now)
			r.mail.LoseNextAnswer()
			result, err := r.d.Start(context.Background())
			if !errors.Is(err, rolelease.ErrAnswerLost) {
				t.Fatalf("lost marker reply answered %v", err)
			}
			assertGapNotReady(t, r, result)
			original := r.mail.Stored()[1]
			gapSeed(t, r, gapSubject(t), "after-lost-reply")
			r.d = generation.New(r.o, r.s, r.mail, r.notes, fixedClock{})
			result, err = r.d.Start(context.Background())
			must(t, err)
			stored := r.mail.Stored()
			if !result.Serving() || len(stored) != 3 || !reflect.DeepEqual(original, stored[1]) {
				t.Fatalf("restart duplicated or changed the original marker: %+v / %+v", result, stored)
			}
			assertGapFrame(t, stored[1], 1)
		})
	}
}

func TestRecoveryGapDuplicateKeepsItsOriginalPredecessor(t *testing.T) {
	r, mailbox := gapRig(t, true)
	gapSeed(t, r, gapSubject(t), "target-seed")
	var original rolelease.MailboxCopy
	mailbox.publish = func(ctx context.Context, p rolelease.Publish) (rolelease.Published, error) {
		if original.Sequence != 0 {
			t.Fatal("the existing marker was published again")
		}
		if p.ExpectLastSubjectSequence == nil || *p.ExpectLastSubjectSequence != 1 {
			t.Fatalf("initial marker has no target predecessor: %+v", p)
		}
		r.mail.NextStoredAt(now)
		ack, err := r.mail.Publish(ctx, p)
		must(t, err)
		original, err = r.mail.Get(ctx, ack.Sequence)
		must(t, err)
		gapSeed(t, r, gapSubject(t), "after-original-marker")
		return rolelease.Published{}, rolelease.ErrConditionFailed
	}
	result, err := r.d.Start(context.Background())
	must(t, err)
	stored := r.mail.Stored()
	if !result.Serving() || len(stored) != 3 || !reflect.DeepEqual(stored[1], original) {
		t.Fatalf("duplicate retry changed the original marker: %+v / %+v", result, stored)
	}
	assertGapFrame(t, stored[1], 1)
	lease, err := rolelease.ReadRoleRecord(context.Background(), r.s, 5, role)
	must(t, err)
	if got := lease.Lease.Active.Projects[project].Retention.Through; got != original.Sequence {
		t.Fatalf("descriptor ends at %d, want original marker %d", got, original.Sequence)
	}
}

func TestRecoveryGapRejectsAnUnverifiedDuplicate(t *testing.T) {
	for _, fault := range []string{"id", "body", "gap", "nonce", "subject", "history", "sequence", "predecessor", "condition", "digest", "ack-history", "ack-zero", "missing"} {
		t.Run(fault, func(t *testing.T) {
			r, mailbox := gapRig(t, false)
			gapSeed(t, r, gapSubject(t), "target-seed")
			mailbox.publish = func(ctx context.Context, p rolelease.Publish) (rolelease.Published, error) {
				r.mail.NextStoredAt(now)
				ack, err := r.mail.Publish(ctx, p)
				must(t, err)
				ack.Duplicate = true
				if fault == "ack-history" {
					ack.StreamID = gapOldStream
				}
				if fault == "ack-zero" {
					ack.Sequence = 0
				}
				if fault == "missing" {
					must(t, r.mail.Delete(ack.Sequence))
				}
				mailbox.readCopy = func(copy rolelease.MailboxCopy) rolelease.MailboxCopy {
					if copy.Sequence != 2 {
						return copy
					}
					switch fault {
					case "id":
						copy.MsgID = "another-marker"
					case "body":
						copy.Body = []byte(`{}`)
					case "nonce":
						copy.Body = []byte(`{"nonce":"invalid-nonce"}`)
					case "subject":
						copy.Subject = native.RoleMailboxPrefix + "OTHER.worker"
					case "history":
						copy.StreamID = gapOldStream
					case "sequence":
						copy.Sequence++
					case "gap", "predecessor", "condition", "digest":
						name, value := native.HeaderGapKind, native.GapKindExpired
						if fault == "predecessor" {
							name, value = native.HeaderRolePredecessor, "2"
						}
						if fault == "condition" {
							name, value = native.HeaderNatsExpectedLastSubjectSequence, "0"
						}
						if fault == "digest" {
							name, value = native.HeaderPublicationDigest, "wrong-digest"
						}
						for i := range copy.Headers {
							if copy.Headers[i].Name == name {
								copy.Headers[i].Value = value
							}
						}
					}
					return copy
				}
				return ack, nil
			}
			result, err := r.d.Start(context.Background())
			if err == nil {
				t.Fatal("the wrong stored duplicate was accepted")
			}
			assertGapNotReady(t, r, result)
		})
	}
}

func TestRecoveryGapCancellationDuringObservationPreventsPublishing(t *testing.T) {
	for _, source := range []string{"context", "attempt"} {
		t.Run(source, func(t *testing.T) {
			r, mailbox := gapRig(t, true)
			gapSeed(t, r, gapSubject(t), "target-seed")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			mailbox.copies = func(ctx context.Context, subject string, after uint64, limit int) ([]rolelease.MailboxCopy, error) {
				copies, err := r.mail.Copies(ctx, subject, after, limit)
				if source == "context" {
					cancel()
				} else {
					r.d.Invalidate()
				}
				return copies, err
			}
			result, err := r.d.Start(ctx)
			want := error(context.Canceled)
			if source == "attempt" {
				want = generation.ErrAttemptEnded
			}
			if !errors.Is(err, want) || len(r.mail.Stored()) != 1 {
				t.Fatalf("ended observation published a late marker: %+v, %v, copies %+v", result, err, r.mail.Stored())
			}
			assertGapNotReady(t, r, result)
		})
	}
}

func TestRecoveryGapObservesASubjectWriteAfterTheRecoveryScan(t *testing.T) {
	r, mailbox := gapRig(t, true)
	gapSeed(t, r, gapSubject(t), "target-seed")
	observed := false
	mailbox.copies = func(ctx context.Context, subject string, after uint64, limit int) ([]rolelease.MailboxCopy, error) {
		if !observed {
			observed = true
			gapSeed(t, r, subject, "after-recovery-scan")
		}
		return r.mail.Copies(ctx, subject, after, limit)
	}
	result, err := r.d.Start(context.Background())
	must(t, err)
	if !result.Serving() || !observed || len(r.mail.Stored()) != 3 {
		t.Fatalf("recovery did not observe the new subject tail: %+v, observed %t, copies %+v", result, observed, r.mail.Stored())
	}
	assertGapFrame(t, r.mail.Stored()[2], 2)
}

func TestRecoveryGapPagesSubjectHistoryWithoutUsingTheGlobalTail(t *testing.T) {
	r, mailbox := gapRig(t, true)
	for i := uint64(1); i <= 129; i++ {
		gapSeed(t, r, gapSubject(t), "seed-"+native.FormatSequence(i))
	}
	gapSeed(t, r, native.RoleMailboxPrefix+"OTHER.worker", "other-seed")
	key, err := rolelease.LeaseKey(4, role)
	must(t, err)
	entry, ok := r.s.Peek(key)
	if !ok {
		t.Fatal("the recovery fixture has no lease")
	}
	lease, err := rolelease.DecodeLease(key, entry.Value)
	must(t, err)
	state := lease.Active.Projects[project]
	state.Retention.Through = 999
	state.Retention.RangeID, err = native.GapRangeDigest(gapSubject(t), gapOldStream, 0, 999)
	must(t, err)
	lease.Active.Projects[project] = state
	value, err := rolelease.EncodeLease(lease)
	must(t, err)
	r.s.Put(key, value)
	mailbox.copies = func(ctx context.Context, subject string, after uint64, limit int) ([]rolelease.MailboxCopy, error) {
		return r.mail.Copies(ctx, subject, after, min(limit, 7))
	}
	result, err := r.d.Start(context.Background())
	must(t, err)
	stored := r.mail.Stored()
	if !result.Serving() || len(stored) != 131 {
		t.Fatalf("paged recovery did not serve with one marker: %+v / %d copies", result, len(stored))
	}
	assertGapFrame(t, stored[130], 129)
}

func TestRecoveryGapRejectsChangedSubjectObservation(t *testing.T) {
	for _, fault := range []string{"history", "subject", "sequence", "beyond-tail", "unreadable"} {
		t.Run(fault, func(t *testing.T) {
			r, mailbox := gapRig(t, true)
			gapSeed(t, r, gapSubject(t), "target-seed")
			mailbox.copies = func(ctx context.Context, subject string, after uint64, limit int) ([]rolelease.MailboxCopy, error) {
				if fault == "unreadable" {
					return nil, rolelease.ErrUnreadableSubject
				}
				copies, err := r.mail.Copies(ctx, subject, after, limit)
				if len(copies) == 0 {
					return copies, err
				}
				switch fault {
				case "history":
					copies[0].StreamID = gapOldStream
				case "subject":
					copies[0].Subject = native.RoleMailboxPrefix + "OTHER.worker"
				case "sequence":
					copies[0].Sequence = after
				case "beyond-tail":
					copies[0].Sequence = 2
				}
				return copies, err
			}
			result, err := r.d.Start(context.Background())
			if err == nil || len(r.mail.Stored()) != 1 {
				t.Fatalf("unverified predecessor published a marker: %+v, %v, copies %+v", result, err, r.mail.Stored())
			}
			assertGapNotReady(t, r, result)
		})
	}
}

func TestRecoveryGapCancellationAfterStoragePreventsComplete(t *testing.T) {
	r, mailbox := gapRig(t, true)
	gapSeed(t, r, gapSubject(t), "target-seed")
	mailbox.publish = func(ctx context.Context, p rolelease.Publish) (rolelease.Published, error) {
		ack, err := r.mail.Publish(ctx, p)
		r.d.Invalidate()
		return ack, err
	}
	result, err := r.d.Start(context.Background())
	if !errors.Is(err, generation.ErrAttemptEnded) || len(r.mail.Stored()) != 2 {
		t.Fatalf("invalidated marker publish answered %+v, %v, copies %+v", result, err, r.mail.Stored())
	}
	assertGapNotReady(t, r, result)
}

func TestRecoveryGapBindsZeroForAnEmptySubject(t *testing.T) {
	for _, descriptor := range []bool{true, false} {
		t.Run(map[bool]string{true: "descriptor", false: "scalar"}[descriptor], func(t *testing.T) {
			r, _ := gapRig(t, descriptor)
			result, err := r.d.Start(context.Background())
			must(t, err)
			stored := r.mail.Stored()
			if !result.Serving() || len(stored) != 1 {
				t.Fatalf("empty-subject recovery did not store its marker: %+v / %+v", result, stored)
			}
			assertGapFrame(t, stored[0], 0)
		})
	}
}

func TestRecoveryGapCancellationBetweenConflictsPreventsALateRetry(t *testing.T) {
	r, mailbox := gapRig(t, true)
	gapSeed(t, r, gapSubject(t), "target-seed")
	mailbox.publish = func(ctx context.Context, p rolelease.Publish) (rolelease.Published, error) {
		r.d.Invalidate()
		return rolelease.Published{}, rolelease.ErrConditionFailed
	}
	result, err := r.d.Start(context.Background())
	if !errors.Is(err, generation.ErrAttemptEnded) || len(r.mail.Stored()) != 1 {
		t.Fatalf("invalidated conflict retried its marker: %+v, %v, copies %+v", result, err, r.mail.Stored())
	}
	assertGapNotReady(t, r, result)
}

func TestRecoveryGapFindsAnOldMarkerBeforePublishingAgain(t *testing.T) {
	r, mailbox := gapRig(t, true)
	gapSeed(t, r, gapSubject(t), "target-seed")
	var original rolelease.MailboxCopy
	mailbox.publish = func(ctx context.Context, p rolelease.Publish) (rolelease.Published, error) {
		if original.Sequence != 0 {
			t.Fatal("recovery republished an existing marker beyond the duplicate window")
		}
		r.mail.NextStoredAt(now.Add(-2 * rolelease.CopyWindow))
		ack, err := r.mail.Publish(ctx, p)
		must(t, err)
		original, err = r.mail.Get(ctx, ack.Sequence)
		must(t, err)
		gapSeed(t, r, gapSubject(t), "after-old-marker")
		return rolelease.Published{}, rolelease.ErrConditionFailed
	}
	result, err := r.d.Start(context.Background())
	must(t, err)
	if !result.Serving() || len(r.mail.Stored()) != 3 || !reflect.DeepEqual(original, r.mail.Stored()[1]) {
		t.Fatalf("old marker was not reused unchanged: %+v / %+v", result, r.mail.Stored())
	}
	assertGapFrame(t, original, 1)
}

func TestRecoveryGapRejectsMalformedMarkerOnRestart(t *testing.T) {
	for _, descriptor := range []bool{true, false} {
		for _, fault := range []string{"body", "gap", "predecessor", "coverage"} {
			t.Run(map[bool]string{true: "descriptor", false: "scalar"}[descriptor]+"/"+fault, func(t *testing.T) {
				r, mailbox := gapRig(t, descriptor)
				gapSeed(t, r, gapSubject(t), "target-seed")
				r.mail.LoseNextAnswer()
				_, err := r.d.Start(context.Background())
				if !errors.Is(err, rolelease.ErrAnswerLost) {
					t.Fatalf("planting marker answered %v", err)
				}
				mailbox.readCopy = func(copy rolelease.MailboxCopy) rolelease.MailboxCopy {
					if copy.Sequence != 2 {
						return copy
					}
					if fault == "body" {
						copy.Body = []byte(`{}`)
					} else if fault == "coverage" {
						copy.Headers = append(copy.Headers, native.HeaderField{Name: native.HeaderGapSeq, Value: "99"})
					} else {
						name, value := native.HeaderGapKind, native.GapKindExpired
						if fault == "predecessor" {
							name, value = native.HeaderRolePredecessor, "2"
						}
						for i := range copy.Headers {
							if copy.Headers[i].Name == name {
								copy.Headers[i].Value = value
							}
						}
					}
					return copy
				}
				r.d = generation.New(r.o, r.s, mailbox, r.notes, fixedClock{})
				result, err := r.d.Start(context.Background())
				if err == nil {
					t.Fatal("restart accepted malformed stored marker evidence")
				}
				assertGapNotReady(t, r, result)
			})
		}
	}
}

func TestRecoveryGapDuplicateAcknowledgementUsesTheStoredOriginalBinding(t *testing.T) {
	r, mailbox := gapRig(t, true)
	gapSeed(t, r, gapSubject(t), "target-seed")
	var original rolelease.MailboxCopy
	mailbox.publish = func(ctx context.Context, p rolelease.Publish) (rolelease.Published, error) {
		r.mail.NextStoredAt(now)
		ack, err := r.mail.Publish(ctx, p)
		must(t, err)
		original, err = r.mail.Get(ctx, ack.Sequence)
		must(t, err)
		gapSeed(t, r, gapSubject(t), "after-duplicate-marker")
		ack.Duplicate = true
		return ack, nil
	}
	result, err := r.d.Start(context.Background())
	must(t, err)
	if !result.Serving() || len(r.mail.Stored()) != 3 || !reflect.DeepEqual(original, r.mail.Stored()[1]) {
		t.Fatalf("duplicate acknowledgement changed its stored original: %+v / %+v", result, r.mail.Stored())
	}
	assertGapFrame(t, original, 1)
}

func TestRecoveryGapRejectsADuplicateBoundBeforeAnInterveningWrite(t *testing.T) {
	r, mailbox := gapRig(t, true)
	gapSeed(t, r, gapSubject(t), "target-seed")
	mailbox.publish = func(ctx context.Context, p rolelease.Publish) (rolelease.Published, error) {
		original := p
		original.Headers = slices.Clone(p.Headers)
		for i := range original.Headers {
			if original.Headers[i].Name == native.HeaderRolePredecessor || original.Headers[i].Name == native.HeaderNatsExpectedLastSubjectSequence {
				original.Headers[i].Value = "0"
			}
		}
		original = original.WithExpectedLastSubjectSequence(1)
		r.mail.NextStoredAt(now)
		ack, err := r.mail.Publish(ctx, original)
		must(t, err)
		ack.Duplicate = true
		return ack, nil
	}
	result, err := r.d.Start(context.Background())
	if err == nil {
		t.Fatal("a duplicate with an invented predecessor was accepted")
	}
	assertGapNotReady(t, r, result)
}

func TestRecoveryGapKeepsAPersistedScalarNonceDifferentFromItsTemplate(t *testing.T) {
	for _, mode := range []string{"existing", "duplicate-ack"} {
		t.Run(mode, func(t *testing.T) {
			r, mailbox := gapRig(t, false)
			gapSeed(t, r, gapSubject(t), "target-seed")
			var original rolelease.MailboxCopy
			var template rolelease.Publish
			var templateBody []byte
			mailbox.publish = func(ctx context.Context, p rolelease.Publish) (rolelease.Published, error) {
				if original.Sequence != 0 {
					t.Fatal("recovery republished the scalar marker instead of using its persisted nonce")
				}
				template, templateBody = p, slices.Clone(p.Body)
				stored := p
				stored.Body = []byte(`{"nonce":"abcdef0123456789abcdef0123456789"}`)
				if slices.Equal(stored.Body, p.Body) {
					stored.Body = []byte(`{"nonce":"0123456789abcdef0123456789abcdef"}`)
				}
				r.mail.NextStoredAt(now)
				ack, err := r.mail.Publish(ctx, stored)
				must(t, err)
				original, err = r.mail.Get(ctx, ack.Sequence)
				must(t, err)
				gapSeed(t, r, gapSubject(t), "after-persisted-scalar-marker")
				if mode != "duplicate-ack" {
					return rolelease.Published{}, rolelease.ErrConditionFailed
				}
				ack.Duplicate = true
				return ack, nil
			}
			result, err := r.d.Start(context.Background())
			must(t, err)
			stored := r.mail.Stored()
			if !result.Serving() || len(stored) != 3 || !reflect.DeepEqual(original, stored[1]) || slices.Equal(original.Body, templateBody) || !slices.Equal(template.Body, templateBody) {
				t.Fatalf("recovery did not preserve both persisted and template scalar bytes: %+v / %+v", result, stored)
			}
			assertGapFrame(t, stored[1], 1)
		})
	}
}

func TestRecoveryGapStoresItsOwnMarkerBesideAnEarlierSendsOldOne(t *testing.T) {
	r, _ := gapRig(t, false)
	gapSeed(t, r, gapSubject(t), "target-seed")
	hash := rolelease.SendKeyHash(*sendCaller(), "gap-lost")
	digest, err := rolelease.RecordDigest(*r.record(t, 4, hash).Send)
	must(t, err)
	old, err := rolelease.GapMarker(role, project, rolelease.PendingNotice{
		PublicationID: "gap-lost", Digest: digest.String(), Reason: rolelease.NoticeLost, Nonce: nonce, EvidenceStreamID: streamID,
	})
	must(t, err)
	old, err = rolelease.BindRoleGapPredecessor(old, 1)
	must(t, err)
	r.mail.NextStoredAt(now.Add(-2 * rolelease.CopyWindow))
	_, err = r.mail.Publish(context.Background(), old)
	must(t, err)
	r.mail.NextStoredAt(now)
	result, err := r.d.Start(context.Background())
	must(t, err)
	stored := r.mail.Stored()
	if !result.Serving() || len(stored) != 3 || stored[2].MsgID != old.MsgID {
		t.Fatalf("the recovery did not store its own marker beside the earlier send's: %+v / %+v", result, stored)
	}
	assertGapFrame(t, stored[2], 2)
	decision := r.record(t, 5, hash).Send.Decision
	if decision == nil || decision.Evidence == nil || decision.Evidence.Sequence != 3 || decision.Nonce == nonce {
		t.Fatalf("the loss took the earlier send's marker for its own: %+v", decision)
	}
}

func TestRecoveryGapRejectsMalformedOrMixedPersistedScalarBodies(t *testing.T) {
	for _, body := range []string{
		`{}`,
		`{"nonce":"not-hex"}`,
		`{"nonce":"ABCDEF0123456789ABCDEF0123456789"}`,
		`{"nonce":"abcdef0123456789abcdef012345678"}`,
		`{"nonce":"abcdef0123456789abcdef0123456789","extra":true}`,
		`{"nonce":"abcdef0123456789abcdef0123456789","range_id":"range","recovered_tail":1}`,
		`{"nonce":"abcdef0123456789abcdef0123456789","nonce":"0123456789abcdef0123456789abcdef"}`,
		`{"nonce":"abcdef0123456789abcdef0123456789"} {}`,
	} {
		t.Run(body, func(t *testing.T) {
			r, mailbox := gapRig(t, false)
			gapSeed(t, r, gapSubject(t), "target-seed")
			mailbox.publish = func(ctx context.Context, p rolelease.Publish) (rolelease.Published, error) {
				stored := p
				stored.Body = []byte(body)
				ack, err := r.mail.Publish(ctx, stored)
				ack.Duplicate = true
				return ack, err
			}
			result, err := r.d.Start(context.Background())
			if err == nil {
				t.Fatal("recovery accepted a malformed or mixed persisted scalar body")
			}
			assertGapNotReady(t, r, result)
		})
	}
}

func TestRecoveryGapRequiresExactDescriptorDiagnosticsForADuplicate(t *testing.T) {
	for _, mode := range []string{"scalar-body", "mixed-body", "changed-tail"} {
		t.Run(mode, func(t *testing.T) {
			r, mailbox := gapRig(t, true)
			gapSeed(t, r, gapSubject(t), "target-seed")
			mailbox.publish = func(ctx context.Context, p rolelease.Publish) (rolelease.Published, error) {
				stored := p
				switch mode {
				case "scalar-body":
					stored.Body = []byte(`{"nonce":"abcdef0123456789abcdef0123456789"}`)
				case "mixed-body":
					stored.Body = append(slices.Clone(p.Body[:len(p.Body)-1]), []byte(`,"nonce":"abcdef0123456789abcdef0123456789"}`)...)
				case "changed-tail":
					var body map[string]json.RawMessage
					must(t, json.Unmarshal(p.Body, &body))
					body["recovered_tail"] = json.RawMessage(`0`)
					var err error
					stored.Body, err = json.Marshal(body)
					must(t, err)
				}
				ack, err := r.mail.Publish(ctx, stored)
				ack.Duplicate = true
				return ack, err
			}
			result, err := r.d.Start(context.Background())
			if err == nil {
				t.Fatal("recovery accepted descriptor diagnostics different from its publication")
			}
			assertGapNotReady(t, r, result)
		})
	}
}
