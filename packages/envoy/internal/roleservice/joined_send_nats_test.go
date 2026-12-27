//go:build unix

package roleservice

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

type racedStore struct {
	rolelease.Bucket
	kind    rolelease.WriteKind
	before  func(offer int)
	answers []error
}

func (s *racedStore) Apply(ctx context.Context, batch rolelease.Batch) (rolelease.Applied, error) {
	if !slices.Contains(batch.Kinds, s.kind) {
		return s.Bucket.Apply(ctx, batch)
	}
	offer := len(s.answers)
	s.answers = append(s.answers, nil)
	s.before(offer)
	applied, err := s.Bucket.Apply(ctx, batch)
	s.answers[offer] = err
	return applied, err
}

type natsSendRig struct {
	*engineRig
	natsStores
	leaseKey string
}

func newNATSSendRig(t *testing.T) *natsSendRig {
	t.Helper()
	r := &natsSendRig{engineRig: newEngineRig(t), natsStores: newNATSStores(t, testnats.Context(t), testnats.URL(t))}
	cfg := r.e.cfg
	cfg.Store, cfg.Mailbox, cfg.Notifications = r.bucket, r.natsStores.mail, r.natsStores.notes
	var err error
	if r.e, err = New(cfg); err != nil {
		t.Fatal(err)
	}
	lease := mutationLease(r.engineRig, false)
	if r.leaseKey, err = lease.Key(); err != nil {
		t.Fatal(err)
	}
	value, err := rolelease.EncodeLease(lease)
	if err != nil {
		t.Fatal(err)
	}
	r.write(t, rolelease.CreateOp(r.leaseKey, value))
	return r
}

func (r *natsSendRig) write(t *testing.T, ops ...rolelease.KeyOp) {
	t.Helper()
	if _, err := r.bucket.Apply(t.Context(), rolelease.NewBatch(rolelease.LeaseBucket, nil, ops...)); err != nil {
		t.Fatal(err)
	}
}

func (r *natsSendRig) writeLeaseAgain(t *testing.T) {
	t.Helper()
	held, err := r.bucket.GetFromLeader(t.Context(), r.leaseKey)
	if err != nil {
		t.Fatal(err)
	}
	r.write(t, rolelease.UpdateOp(r.leaseKey, held.Value, held.Revision))
}

func (r *natsSendRig) send(t *testing.T, outcome, reason string, sequence uint64) {
	t.Helper()
	answer, err := r.e.HandleSend(t.Context(), r.caller, r.request)
	if err != nil || answer.Outcome != outcome || answer.Reason != reason || answer.Sequence != sequence {
		t.Fatalf("send=%+v,%v want %s %q at %d", answer, err, outcome, reason, sequence)
	}
}

func (r *natsSendRig) held(t *testing.T, key string) *rolelease.SendRecord {
	t.Helper()
	absent, err := r.bucket.Absent(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	if absent {
		return nil
	}
	entry, err := r.bucket.GetFromLeader(t.Context(), key)
	if errors.Is(err, rolelease.ErrNotFound) || err == nil && entry.Deleted {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	record, err := admission(entry)
	if err != nil {
		t.Fatal(err)
	}
	return &record
}

func (r *natsSendRig) lastSequences(t *testing.T) [3]uint64 {
	t.Helper()
	var last [3]uint64
	for i, stream := range r.streams {
		info, err := stream.Info(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		last[i] = info.State.LastSeq
	}
	return last
}

type joinedNATSRig struct {
	*natsSendRig
	owner, ownerHash, group, bound string
	record                         rolelease.SendRecord
}

func newJoinedNATSRig(t *testing.T) *joinedNATSRig {
	t.Helper()
	r := &joinedNATSRig{natsSendRig: newNATSSendRig(t)}
	item := sendKeepAgain(t, r.engineRig)
	r.request.PublicationID = "keep-again-42"
	caller := rolelease.SendingCaller{Kind: rolelease.CallerDispatch, Identity: "dispatch"}
	origin, err := native.RoleSendSubject(native.RoleCallerDispatch, "dispatch", "")
	if err != nil {
		t.Fatal(err)
	}
	candidate := rolelease.ImportCandidate{
		SenderKey: item.DedupeKey,
		Evidence: rolelease.ImportEvidence{Role: testRole, EventID: item.EventID, Occurrences: []rolelease.ImportedOccurrence{{
			ImportOccurrence: rolelease.ImportOccurrence{Kind: rolelease.OccurrenceOriginal, Subject: bus.KeptRoleSubject(testRole), StreamID: testStream,
				Sequence: 9, StoredAt: r.clock.now.Add(-time.Hour), Identities: []string{item.DedupeKey}},
			Fields:  rolelease.ImportFields{Source: item.Source, SourceEventID: item.SourceEventID, IssuedAt: item.IssuedAt, Payload: item.Payload, Summary: item.PayloadSummary},
			EndRead: true,
		}}},
		Send: rolelease.SendRecord{State: rolelease.SendAccepting, PublicationID: item.DedupeKey, OriginSubject: origin, SenderKind: caller.Kind,
			Route: rolelease.RouteDirect, Caller: &caller, Role: testRole, Project: "INFRA", Path: rolelease.PathCanonical, Message: string(r.request.Envelope), CreatedAt: r.clock.now},
	}
	publish, err := (rolelease.PlannedImport{Candidate: candidate, ActivationID: strings.Repeat("a", 32), PublicationID: item.DedupeKey}).Copy(testStream)
	if err != nil {
		t.Fatal(err)
	}
	mail := r.natsStores.mail
	ack, err := mail.Publish(t.Context(), publish)
	if err != nil {
		t.Fatal(err)
	}
	copy, err := mail.Get(t.Context(), ack.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	imported := candidate.Send
	imported.OriginSubject, imported.Anchor = pendingHeader(copy.Headers, native.HeaderOriginSubject), &rolelease.ImportAnchor{}
	target, err := rolelease.VerifyRoleCopy(imported, ack, copy)
	if err != nil {
		t.Fatal(err)
	}
	decision, err := rolelease.DecideImport(1, candidate.Evidence, target)
	if err != nil {
		t.Fatal(err)
	}
	if r.record, err = decision.ImportedRecord(candidate.Send); err != nil {
		t.Fatal(err)
	}
	r.record.AnsweredAt = r.clock.now
	admissionKey := func(hash string) string {
		key, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindAdmission, Generation: 1, IDHash: hash})
		if err != nil {
			t.Fatal(err)
		}
		return key
	}
	r.ownerHash, r.group = rolelease.ImportedKeyHash(item.DedupeKey), decision.GroupKey
	r.owner, r.bound = admissionKey(r.ownerHash), admissionKey(rolelease.SendKeyHash(caller, r.request.PublicationID))
	index, err := rolelease.IndexWrite(r.owner, r.record, target)
	if err != nil {
		t.Fatal(err)
	}
	group, err := rolelease.EncodeImportGroup(r.group, decision.Group)
	if err != nil {
		t.Fatal(err)
	}
	r.write(t, append(index.Ops, rolelease.CreateOp(r.group, group))...)
	r.putOwner(t)
	return r
}

func (r *joinedNATSRig) putOwner(t *testing.T) {
	t.Helper()
	value, err := rolelease.EncodeAdmissionRecord(r.owner, rolelease.AdmissionRecord{Send: &r.record})
	if err != nil {
		t.Fatal(err)
	}
	r.write(t, rolelease.PutOp(r.owner, value))
}

func (r *joinedNATSRig) final(t *testing.T) rolelease.ImportFinal {
	t.Helper()
	entry, err := r.bucket.GetFromLeader(t.Context(), r.group)
	if err != nil {
		t.Fatal(err)
	}
	group, err := rolelease.DecodeImportGroup(r.group, entry.Value)
	if err != nil {
		t.Fatal(err)
	}
	return group.Outcome.Final
}

func (r *joinedNATSRig) retriesInSilence(t *testing.T, outcome, reason string, sequence uint64) {
	t.Helper()
	before := r.lastSequences(t)
	r.send(t, outcome, reason, sequence)
	if after := r.lastSequences(t); after != before {
		t.Fatalf("a retry of the joined send wrote: streams at %v, then %v", before, after)
	}
}

func TestNATSJoinedKeepAgainFollowsItsOwnersLoss(t *testing.T) {
	r := newJoinedNATSRig(t)
	r.record.State, r.record.Original, r.record.Copy = rolelease.SendEnded, r.record.Copy, nil
	r.record.Answer = &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonLost}
	r.record.Decision = &rolelease.SendDecision{Reason: rolelease.NoticeLost, Origin: rolelease.LossRecovery, Nonce: strings.Repeat("e", 32), ReadState: rolelease.ReadUnknown, Owed: true}
	r.putOwner(t)
	r.retriesInSilence(t, "unavailable", "", 0)
	if record := r.held(t, r.bound); record != nil {
		t.Fatalf("the send joined before the loss was told: %+v", record)
	}
	slot, err := rolelease.NoticeSlot(r.record, testStream)
	if err != nil {
		t.Fatal(err)
	}
	notice, err := r.e.buildPendingNotice(r.record, slot)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.natsStores.notes.Publish(t.Context(), notice); err != nil {
		t.Fatal(err)
	}
	r.send(t, "refused", "lost", 0)
	record := r.held(t, r.bound)
	if record == nil || record.State != rolelease.SendBound || record.Copy != nil || record.Binding == nil || record.Binding.Owner != r.ownerHash || !record.AnsweredAt.Equal(r.clock.now) {
		t.Fatalf("joined record=%+v", record)
	}
	r.retriesInSilence(t, "refused", "lost", 0)
	if last := r.lastSequences(t); last[1] != 1 || last[2] != 1 {
		t.Fatalf("the join stored a copy or a notice: streams at %v", last)
	}
}

func TestNATSOwnerPurgeAndKeepAgainJoinHaveOneOrder(t *testing.T) {
	for _, tc := range []struct {
		name  string
		raced rolelease.WriteKind
		owner bool
	}{
		{name: "join-lands-before-the-purge", raced: rolelease.WriteAdmissionPurge, owner: true},
		{name: "purge-lands-before-the-join", raced: rolelease.WriteNewAdmission},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newJoinedNATSRig(t)
			r.record.State = rolelease.SendSettled
			r.record.CreatedAt = r.clock.now.Add(-rolelease.AnswerWindow)
			r.record.AnsweredAt = r.record.CreatedAt
			r.putOwner(t)
			sequence := r.record.Copy.Sequence
			direct := *r.e
			purge := func(e *Engine) {
				if err := e.purge(t.Context(), r.gen.state, r.owner); err != nil {
					t.Fatalf("purge of the owner: %v", err)
				}
			}
			join := func(e *Engine) {
				answer, err := e.HandleSend(t.Context(), r.caller, r.request)
				if err != nil || answer.Outcome != "stored" || answer.Sequence != sequence {
					t.Fatalf("join=%+v,%v", answer, err)
				}
			}
			first, second := join, purge
			if !tc.owner {
				first, second = purge, join
			}
			store := &racedStore{Bucket: r.bucket, kind: tc.raced, before: func(offer int) {
				if offer == 0 {
					first(&direct)
				}
			}}
			r.e.cfg.Store = store
			second(r.e)
			if len(store.answers) != 2 || !errors.Is(store.answers[0], rolelease.ErrConditionFailed) || store.answers[1] != nil {
				t.Fatalf("the server answered the later batch %v", store.answers)
			}
			record := r.held(t, r.bound)
			if record == nil || record.State != rolelease.SendBound || (record.Binding.Owner == r.ownerHash) != tc.owner {
				t.Fatalf("joined record=%+v", record)
			}
			if owner := r.held(t, r.owner); owner != nil {
				t.Fatalf("the purge left the owner %+v", owner)
			}
			if final := r.final(t); final != rolelease.ImportSettled {
				t.Fatalf("the purge left the group's final state %q", final)
			}
			r.retriesInSilence(t, "stored", "", sequence)
			r.clock.now = r.clock.now.Add(rolelease.AnswerWindow - time.Millisecond)
			if err := r.e.purge(t.Context(), r.gen.state, r.bound); err != nil || r.held(t, r.bound) == nil {
				t.Fatalf("purge of the joined record inside its window: %v", err)
			}
			r.clock.now = r.clock.now.Add(time.Millisecond)
			if err := r.e.purge(t.Context(), r.gen.state, r.bound); err != nil || r.held(t, r.bound) != nil {
				t.Fatalf("purge of the joined record at the end of its window: %v", err)
			}
			if last := r.lastSequences(t); last[1] != 1 || last[2] != 0 {
				t.Fatalf("the race stored a copy or a notice: streams at %v", last)
			}
		})
	}
}

func TestNATSAdmissionLooksUpAgainWhenItsLeaseMoves(t *testing.T) {
	for _, tc := range []struct {
		name     string
		mismatch bool
		lost     int
		outcome  string
		reason   string
		copies   uint64
	}{
		{name: "admission", lost: 1, outcome: "stored", copies: 1},
		{name: "refusal", mismatch: true, lost: 1, outcome: "refused", reason: "sender_mismatch"},
		{name: "lease-never-rests", lost: 4, outcome: "unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newNATSSendRig(t)
			if tc.mismatch {
				r.request.Envelope = []byte(strings.Replace(string(r.request.Envelope), testSession+`"}}`, `ses_other"}}`, 1))
			}
			store := &racedStore{Bucket: r.bucket, kind: rolelease.WriteNewAdmission, before: func(offer int) {
				if offer < tc.lost {
					r.writeLeaseAgain(t)
				}
			}}
			r.e.cfg.Store = store
			r.send(t, tc.outcome, tc.reason, tc.copies)
			offers := min(tc.lost+1, 4)
			if len(store.answers) != offers {
				t.Fatalf("the admission was offered %d times, want %d", len(store.answers), offers)
			}
			for i, err := range store.answers {
				if lost := i < tc.lost; lost != errors.Is(err, rolelease.ErrConditionFailed) || !lost && err != nil {
					t.Fatalf("the server answered offer %d with %v", i, err)
				}
			}
			if record := r.held(t, r.key(t)); (record != nil) != (tc.lost < 4) {
				t.Fatalf("admission record=%+v", record)
			}
			if last := r.lastSequences(t); last[1] != tc.copies || r.charges != 1 {
				t.Fatalf("the send stored %d copies and charged %d times", last[1], r.charges)
			}
		})
	}
}

func TestNATSPrefixScanReadsTheImportedRecordAtItsLease(t *testing.T) {
	for _, tc := range []struct {
		name     string
		recorded bool
		behind   int
		blocks   bool
		want     error
	}{
		{name: "recorded-import-blocks", recorded: true, blocks: true},
		{name: "abandoned-import-is-passed-after-old-reads", behind: 3},
		{name: "reads-stay-old", behind: 4, want: rolelease.ErrReadBehind},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newJoinedNATSRig(t)
			if !tc.recorded {
				held, err := r.bucket.GetFromLeader(t.Context(), r.owner)
				if err != nil {
					t.Fatal(err)
				}
				r.write(t, rolelease.DeleteOp(r.owner, held.Revision))
			}
			r.writeLeaseAgain(t)
			lease, err := rolelease.ReadRoleRecord(t.Context(), r.bucket, 1, testRole)
			if err != nil {
				t.Fatal(err)
			}
			scan, err := rolelease.NewPrefixScan(lease.Lease, "INFRA", r.record.Copy.Sequence+1)
			if err != nil {
				t.Fatal(err)
			}
			r.e.cfg.Store = &sendBehindStore{Bucket: r.bucket, key: r.owner, behind: tc.behind}
			got, err := r.e.scanPrefix(t.Context(), lease, scan)
			if !errors.Is(err, tc.want) || (got.Blocker != nil) != tc.blocks || got.Complete() != (tc.want == nil && !tc.blocks) {
				t.Fatalf("scan=%+v,%v", got, err)
			}
		})
	}
}
