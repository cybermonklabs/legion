package roleservice

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

func TestSendRetryKeepsFirstRecordedAnswerAcrossHolderChangesThrough72Hours(t *testing.T) {
	for _, state := range []rolelease.SendState{rolelease.SendStored, rolelease.SendSettled} {
		for _, change := range []string{"replacement", "vacant", "absent"} {
			t.Run(string(state)+"/"+change, func(t *testing.T) {
				r := newEngineRig(t)
				lease := rolelease.Lease{Generation: 1, Role: testRole, Active: &rolelease.Active{
					Pair: rolelease.Pair{Generation: 1, Count: 4}, Side: rolelease.SideListener,
					Holder:   &rolelease.Holder{Session: "ses_first", ClientInstanceID: "first-process", LivePushContext: strings.Repeat("c", 64), ClaimedAt: rolelease.RecordTime(r.clock.now)},
					Projects: map[string]rolelease.ProjectState{"INFRA": {StreamID: testStream}},
				}}
				putEngineLease(t, r, lease)
				r.mail.NextStoredAt(r.clock.now)
				origin, err := native.RoleSendSubject(r.caller.Outer.Kind, r.caller.Outer.Identity, r.caller.Outer.ContextID)
				if err != nil {
					t.Fatal(err)
				}
				caller := rolelease.SendingCaller{Kind: rolelease.CallerSession, Identity: testSession, Session: testSession}
				_, record, batch := admitEngineSend(t, r.store, rolelease.CanonicalSend{
					PublicationID: r.request.PublicationID, OriginSubject: origin, StatedSender: testSession,
					SenderKind: rolelease.CallerSession, Route: rolelease.RouteDirect, Caller: &caller,
					Role: testRole, Project: "INFRA", Envelope: r.request.Envelope, CreatedAt: r.clock.now,
				}, rolelease.SelectedAnswer{Outcome: rolelease.OutcomeStored})
				if _, err := r.store.Apply(t.Context(), batch); err != nil {
					t.Fatal(err)
				}
				entry, _ := r.record(t)
				if condition := r.e.completeCanonical(t.Context(), r.gen.state, entry.Key, entry, record); condition != "" {
					t.Fatalf("canonical setup waits on %q", condition)
				}
				entry, record = r.record(t)
				record.Answer = &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeDelivered, Holder: &rolelease.HolderSnapshot{
					Session: "ses_first", Process: "first-process", State: rolelease.HolderLive, Pair: lease.Active.Pair,
				}}
				body, err := rolelease.EncodeAdmissionRecord(entry.Key, rolelease.AdmissionRecord{Send: &record})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := r.store.Apply(t.Context(), rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteAdmissionTransition}, rolelease.UpdateOp(entry.Key, body, entry.Revision))); err != nil {
					t.Fatal(err)
				}
				if state == rolelease.SendSettled {
					project := lease.Active.Projects["INFRA"]
					project.Handled = record.Copy.Sequence
					lease.Active.Projects["INFRA"] = project
					putEngineLease(t, r, lease)
					entry, _ = r.record(t)
					copy, err := r.mail.Get(t.Context(), record.Copy.Sequence)
					if err != nil {
						t.Fatal(err)
					}
					_, batch, err := rolelease.SettleSendRecord(entry.Key, entry, lease, &copy)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := r.store.Apply(t.Context(), batch); err != nil {
						t.Fatal(err)
					}
				}
				first, err := r.e.HandleSend(t.Context(), r.caller, r.request)
				want := native.RoleSendAnswer{PublicationID: "publication-one", Outcome: "delivered", Sequence: 1, Holder: &native.RoleSendHolder{
					Session: "ses_first", Process: "first-process", HolderState: "live", HolderGeneration: 1, HolderEpoch: 4,
				}}
				if err != nil || !reflect.DeepEqual(first, want) {
					t.Fatalf("first selected answer = %+v holder=%+v, %v; want %+v holder=%+v", first, first.Holder, err, want, want.Holder)
				}
				firstWire, err := native.EncodeRoleSendAnswer(first)
				if err != nil {
					t.Fatal(err)
				}
				anchored, recorded := r.record(t)
				if recorded.State != state || !recorded.AnsweredAt.Equal(r.clock.now) {
					t.Fatalf("selected answer retention anchor = %+v", recorded)
				}
				leaseKey, err := lease.Key()
				if err != nil {
					t.Fatal(err)
				}
				leaseEntry, ok := r.store.Peek(leaseKey)
				if !ok {
					t.Fatal("original holder lease is absent")
				}
				if change == "absent" {
					if _, err := r.store.Apply(t.Context(), rolelease.NewBatch(rolelease.LeaseBucket, nil, rolelease.DeleteOp(leaseKey, leaseEntry.Revision))); err != nil {
						t.Fatal(err)
					}
				} else {
					lease.Active.Pair.Count = 9
					lease.Active.Holder = nil
					if change == "replacement" {
						lease.Active.Holder = &rolelease.Holder{Session: "ses_successor", ClientInstanceID: "successor-process", LivePushContext: strings.Repeat("d", 64), ClaimedAt: rolelease.RecordTime(r.clock.now)}
					}
					putEngineLease(t, r, lease)
				}
				sequence := r.store.LastSequence()
				writes, calls, charges := len(r.journal.Landed()), len(r.calls), r.charges
				for index, elapsed := range []time.Duration{72*time.Hour - time.Nanosecond, 72 * time.Hour} {
					r.clock.now = recorded.AnsweredAt.Add(elapsed)
					replayed, err := r.e.HandleSend(t.Context(), r.caller, r.request)
					if err != nil {
						t.Errorf("retry at %s = %v", elapsed, err)
					} else if wire, err := native.EncodeRoleSendAnswer(replayed); err != nil || !bytes.Equal(wire, firstWire) {
						t.Errorf("retry at %s changed first answer: first=%s retry=%s holder=%+v err=%v", elapsed, firstWire, wire, replayed.Holder, err)
					}
					after, retained := r.record(t)
					if after.Revision != anchored.Revision || !bytes.Equal(after.Value, anchored.Value) || !retained.AnsweredAt.Equal(recorded.AnsweredAt) {
						t.Errorf("retry at %s rewrote selected answer or retention anchor: before=%+v after=%+v", elapsed, recorded, retained)
					}
					if r.store.LastSequence() != sequence || len(r.journal.Landed()) != writes || len(r.calls) != calls || r.charges != charges+index+1 {
						t.Errorf("retry at %s performed effects beyond its required sender debit: sequence=%d/%d writes=%d/%d executions=%d/%d charges=%d/%d", elapsed, r.store.LastSequence(), sequence, len(r.journal.Landed()), writes, len(r.calls), calls, r.charges, charges+index+1)
					}
				}
			})
		}
	}
}

type sendLimitMailbox struct {
	Mailbox
	limit int64
	reads int
}

func (m *sendLimitMailbox) MaxMessageBytes(context.Context) (int64, error) {
	m.reads++
	return m.limit, nil
}

func TestCanonicalSendSizeIncludesHeadersAndLookupKeepsRecordedOutcome(t *testing.T) {
	for _, kind := range []string{native.RoleCallerSession, native.RoleCallerDaemon} {
		for _, oversized := range []bool{false, true} {
			t.Run(kind+map[bool]string{false: "/exact-limit", true: "/headers-exceed-limit"}[oversized], func(t *testing.T) {
				r := newEngineRig(t)
				lease := mutationLease(r, true)
				putEngineLease(t, r, lease)
				if kind == native.RoleCallerDaemon {
					scope := native.CanonicalScope{Scope: native.RoleScopeAll}
					r.caller = Caller{Outer: native.RoleServiceCaller{Kind: kind, Identity: "daemon-one"},
						Effective: native.VerifiedDelegatedCaller{Kind: kind, Identity: "daemon-one", Scope: scope}}
					r.request.Authority = native.RoleRequestAuthority{Scope: &scope}
				}
				origin, err := native.RoleSendSubject(r.caller.Outer.Kind, r.caller.Outer.Identity, r.caller.Outer.ContextID)
				if err != nil {
					t.Fatal(err)
				}
				caller := rolelease.SendingCaller{Kind: rolelease.CallerKind(kind), Identity: r.caller.Effective.Identity, Session: r.caller.Effective.Session}
				send := rolelease.CanonicalSend{PublicationID: r.request.PublicationID, OriginSubject: origin, StatedSender: testSession,
					SenderKind: caller.Kind, Route: rolelease.RouteDirect, Caller: &caller, Role: testRole, Project: "INFRA", Envelope: r.request.Envelope, CreatedAt: r.clock.now}
				selected := rolelease.SelectedAnswer{Outcome: rolelease.OutcomeStored}
				if kind == native.RoleCallerDaemon {
					var item contracts.Envelope
					if err := json.Unmarshal(r.request.Envelope, &item); err != nil {
						t.Fatal(err)
					}
					send.Notice = &rolelease.DaemonNotice{Topic: item.Topic, Summary: item.PayloadSummary, Payload: item.Payload, DedupeKey: item.DedupeKey}
					selected = rolelease.SelectedAnswer{Outcome: rolelease.OutcomeDelivered, Holder: rolelease.SnapshotHolder(*lease.Active, rolelease.HolderLive)}
				}
				_, record, _ := admitEngineSend(t, r.store, send, selected)
				publish, err := rolelease.SendCopy(record, testStream, rolelease.MaxCounter)
				if err != nil {
					t.Fatal(err)
				}
				encoded := int64(bus.MessageBytes(&nats.Msg{Header: nats.Header(publish.Headers.Map()), Data: publish.Body}))
				mailbox := &sendLimitMailbox{Mailbox: r.mail, limit: encoded}
				if oversized {
					mailbox.limit--
				}
				if mailbox.limit < int64(len(publish.Body)) {
					t.Fatal("size control does not isolate header bytes")
				}
				r.e.cfg.Mailbox = mailbox
				r.mail.NextStoredAt(r.clock.now)
				answer, err := r.e.HandleSend(t.Context(), r.caller, r.request)
				want := string(selected.Outcome)
				if oversized {
					want = "refused"
				}
				if err != nil || answer.Outcome != want || oversized && answer.Reason != "too_large" {
					t.Fatalf("size answer=%+v err=%v body=%d total=%d limit=%d", answer, err, len(publish.Body), encoded, mailbox.limit)
				}
				if oversized && (len(r.journal.DataStores()) != 0 || len(r.journal.Of(rolelease.WriteRoleWake)) != 0) {
					t.Fatalf("size refusal stored a copy or wake: %+v", r.journal.Landed())
				}
				if oversized {
					mailbox.limit = encoded + 1024
				} else {
					mailbox.limit = 1
				}
				before := len(r.journal.Landed())
				replay, err := r.e.HandleSend(t.Context(), r.caller, r.request)
				if err != nil || !reflect.DeepEqual(replay, answer) || mailbox.reads != 1 || len(r.journal.Landed()) != before {
					t.Fatalf("limit-change retry=%+v want=%+v err=%v size-reads=%d", replay, answer, err, mailbox.reads)
				}
			})
		}
	}
}

func TestHolderReadAndClaimRequireDecisionFencedMark(t *testing.T) {
	for _, mark := range []rolelease.MarkEvidence{
		{},
		{Session: "ses_holder", State: rolelease.MarkStanding, Basis: rolelease.MarkDecisionFence},
		{Session: "ses_holder", State: rolelease.MarkEnded, Basis: rolelease.MarkFenced},
		{Session: "ses_holder", State: rolelease.MarkEnded, Basis: rolelease.MarkDecisionFence},
		{Session: "ses_holder", State: rolelease.MarkAbsentConfirmed, Basis: rolelease.MarkDecisionFence},
	} {
		t.Run(string(mark.State)+"/"+string(mark.Basis), func(t *testing.T) {
			r := newEngineRig(t)
			lease := mutationLease(r, true)
			lease.Active.Holder.Session = "ses_holder"
			putEngineLease(t, r, lease)
			calls := 0
			r.e.cfg.Mark = func(_ context.Context, session string, decisionFence bool) (rolelease.MarkEvidence, error) {
				if session != "ses_holder" || !decisionFence {
					t.Fatalf("mark read session=%s decision-fence=%t", session, decisionFence)
				}
				calls++
				return mark, nil
			}
			answer, err := r.e.HandleRead(t.Context(), r.caller, native.RoleLeaseReadRequest{Project: "INFRA", Role: "reviewer"})
			clear := mark.Basis == rolelease.MarkDecisionFence && (mark.State == rolelease.MarkEnded || mark.State == rolelease.MarkAbsentConfirmed)
			wantState, wantClaim := native.HolderUnresponsive, rolelease.ClaimUnavailable
			if clear {
				wantState, wantClaim = native.HolderGone, rolelease.ClaimGranted
			} else if mark.State == rolelease.MarkStanding {
				wantClaim = rolelease.ClaimHeld
			}
			if err != nil || answer.Holder == nil || answer.Holder.HolderState != wantState {
				t.Fatalf("holder read=%+v err=%v want=%s", answer, err, wantState)
			}
			decision, err := r.e.claim(t.Context(), r.caller, testRole, mutationClaimRequest())
			if err != nil || decision.Outcome != wantClaim || calls != 2 {
				t.Fatalf("claim=%+v err=%v mark-reads=%d", decision, err, calls)
			}
		})
	}
}

func TestDaemonSendUsesHolderMarkAndProjectEvidence(t *testing.T) {
	for _, mode := range []string{"standing-included", "standing-excluded", "ended", "unknown", "missing-applicability", "mark-read-failed"} {
		t.Run(mode, func(t *testing.T) {
			r := newEngineRig(t)
			putEngineLease(t, r, mutationLease(r, true))
			r.presence.Remove(testSession, "process-one")
			scope := native.CanonicalScope{Scope: native.RoleScopeAll}
			r.caller = Caller{Outer: native.RoleServiceCaller{Kind: native.RoleCallerDaemon, Identity: "daemon-one"},
				Effective: native.VerifiedDelegatedCaller{Kind: native.RoleCallerDaemon, Identity: "daemon-one", Scope: scope}}
			r.request.Authority = native.RoleRequestAuthority{Scope: &scope}
			r.e.cfg.Mark = func(_ context.Context, session string, decisionFence bool) (rolelease.MarkEvidence, error) {
				if session != testSession {
					t.Fatalf("mark used sender rather than holder: %s", session)
				}
				if mode == "mark-read-failed" {
					return rolelease.MarkEvidence{}, errors.New("mark reader unavailable")
				}
				mark := rolelease.MarkEvidence{Session: session, State: rolelease.MarkStanding, Basis: rolelease.MarkDecisionFence}
				if mode == "ended" {
					mark.State = rolelease.MarkEnded
				} else if mode == "unknown" {
					mark.State = rolelease.MarkUnknown
				}
				return mark, nil
			}
			if mode != "missing-applicability" {
				r.e.cfg.MarkApplies = func(_ context.Context, session, project string) (rolelease.MarkApplicability, error) {
					if session != testSession || project != "INFRA" {
						t.Fatalf("applicability=%s %s", session, project)
					}
					state := rolelease.ApplicabilityIncluded
					if mode == "standing-excluded" {
						state = rolelease.ApplicabilityExcluded
					}
					return rolelease.MarkApplicability{Session: session, Project: project, State: state}, nil
				}
			}
			r.mail.NextStoredAt(r.clock.now)
			answer, err := r.e.HandleSend(t.Context(), r.caller, r.request)
			want := "unavailable"
			if mode == "standing-included" {
				want = "stored"
			} else if mode == "standing-excluded" || mode == "ended" {
				want = "refused"
			}
			if err != nil || answer.Outcome != want || want == "refused" && answer.Reason != "holder_lapsed" {
				t.Fatalf("marked send=%+v err=%v want=%s", answer, err, want)
			}
			if want == "unavailable" && len(r.journal.Of(rolelease.WriteNewAdmission)) != 0 {
				t.Fatal("unknown mark authority created an admission")
			}
		})
	}
}

type sendBehindStore struct {
	rolelease.Bucket
	key    string
	behind int
}

func (s *sendBehindStore) Get(ctx context.Context, key string) (rolelease.Entry, error) {
	entry, err := s.Bucket.Get(ctx, key)
	if err == nil && key == s.key && s.behind > 0 {
		s.behind--
		entry.UpTo = entry.Revision
	}
	return entry, err
}

func TestSendLooksUpAgainWhileAReplicaIsBehindTheLease(t *testing.T) {
	for _, tc := range []struct {
		behind int
		want   string
		stores int
	}{{behind: 3, want: "stored", stores: 1}, {behind: 4, want: "unavailable"}} {
		t.Run(tc.want, func(t *testing.T) {
			r := newEngineRig(t)
			key := r.key(t)
			revision := r.store.Put(key, []byte(`{}`))
			if _, err := r.store.Apply(t.Context(), rolelease.NewBatch(rolelease.LeaseBucket, nil, rolelease.DeleteOp(key, revision))); err != nil {
				t.Fatal(err)
			}
			putEngineLease(t, r, mutationLease(r, false))
			r.e.cfg.Store = &sendBehindStore{Bucket: r.store, key: key, behind: tc.behind}
			r.mail.NextStoredAt(r.clock.now)
			answer, err := r.e.HandleSend(t.Context(), r.caller, r.request)
			if err != nil || answer.Outcome != tc.want || len(r.journal.DataStores()) != tc.stores || len(r.journal.Of(rolelease.WriteNewAdmission)) != tc.stores {
				t.Fatalf("send behind the lease %d times=%+v,%v journal=%+v", tc.behind, answer, err, r.journal.Landed())
			}
		})
	}
}

func TestSendAdmissionDecidesAgainAfterAMoveTakesTheRole(t *testing.T) {
	for _, tc := range []struct {
		name     string
		mismatch bool
		leased   bool
		want     string
	}{
		{name: "action-meets-prepare", want: "unavailable"},
		{name: "refusal-meets-prepare", mismatch: true, want: "unavailable"},
		{name: "action-meets-commit", leased: true, want: "stored"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newEngineRig(t)
			if tc.mismatch {
				r.request.Envelope = []byte(strings.Replace(string(r.request.Envelope), testSession+`"}}`, `ses_other"}}`, 1))
			}
			activation := strings.Repeat("c", 32)
			r.store.beforeApply = func(rolelease.Batch) error {
				r.store.beforeApply = nil
				lease := mutationLease(r, false)
				if !tc.leased {
					lease.Active = nil
					lease.Activating = &rolelease.Activating{ActivationID: activation, Deadline: rolelease.RecordTime(r.clock.now.Add(time.Minute)), Mover: rolelease.MoverFirstUse, Phase: rolelease.PhasePrepared}
				}
				controlCallbackPutHead(t, r, rolelease.ControlHead{Closed: activation})
				putEngineLease(t, r, lease)
				return nil
			}
			r.mail.NextStoredAt(r.clock.now)
			answer, err := r.e.HandleSend(t.Context(), r.caller, r.request)
			if err != nil || answer.Outcome != tc.want || len(r.calls) != 0 {
				t.Fatalf("send=%+v,%v executions=%d want=%s", answer, err, len(r.calls), tc.want)
			}
			if !tc.leased {
				if _, admitted := r.store.Peek(r.key(t)); admitted {
					t.Fatal("a role that a move holds recorded the send")
				}
				return
			}
			if _, record := r.record(t); record.Path != rolelease.PathCanonical || record.Action != nil || len(r.journal.DataStores()) != 1 {
				t.Fatalf("send after the commit=%+v journal=%+v", record, r.journal.Landed())
			}
		})
	}
}

func sendKeepAgain(t *testing.T, r *engineRig) contracts.Envelope {
	t.Helper()
	var item contracts.Envelope
	if err := json.Unmarshal(r.request.Envelope, &item); err != nil {
		t.Fatal(err)
	}
	item.Source, item.EventID, item.SourceEventID = rolelease.KeepAgainSource, "dispatch-42", "42"
	item.SourceSession, item.Sender, item.Role = "", nil, testRole
	var err error
	if r.request.Envelope, err = json.Marshal(item); err != nil {
		t.Fatal(err)
	}
	scope := native.CanonicalScope{Scope: native.RoleScopeAll}
	r.caller = Caller{Outer: native.RoleServiceCaller{Kind: native.RoleCallerDispatch, Identity: "dispatch"},
		Effective: native.VerifiedDelegatedCaller{Kind: native.RoleCallerDispatch, Identity: "dispatch", Scope: scope}}
	r.request.Authority = native.RoleRequestAuthority{Scope: &scope}
	return item
}

func TestDispatchKeepAgainObeysItsImportGroup(t *testing.T) {
	for _, tc := range []struct{ group, want string }{{"none", "stored"}, {"bound", "unavailable"}, {"mismatch", "unavailable"}} {
		t.Run(tc.group, func(t *testing.T) {
			r := newEngineRig(t)
			putEngineLease(t, r, mutationLease(r, false))
			item := sendKeepAgain(t, r)
			if tc.group != "none" {
				identity := item.DedupeKey
				if tc.group == "mismatch" {
					identity = "another-dedupe-key"
				}
				key, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindImportGroup, Generation: 1, Role: testRole,
					GroupID: rolelease.ImportGroupID(testRole, item.Source, item.EventID, item.SourceEventID)})
				if err != nil {
					t.Fatal(err)
				}
				value, err := rolelease.EncodeImportGroup(key, rolelease.ImportGroup{
					Role: testRole, Source: item.Source, EventID: item.EventID, SourceEventID: item.SourceEventID,
					IssuedAt: item.IssuedAt, Payload: item.Payload, Summary: item.PayloadSummary,
					Occurrences: []rolelease.ImportOccurrence{{Kind: rolelease.OccurrenceOriginal, Subject: bus.KeptRoleSubject(testRole),
						StreamID: testStream, Sequence: 9, StoredAt: r.clock.now, Identities: []string{identity}}},
					Target:   rolelease.StoredCopy{StreamID: testStream, Sequence: 1, StoredAt: r.clock.now},
					Deadline: r.clock.now.Add(rolelease.ExpiryWindow),
					Outcome:  rolelease.ImportOutcome{Answer: rolelease.SelectedAnswer{Outcome: rolelease.OutcomeStored}},
				})
				if err != nil {
					t.Fatal(err)
				}
				r.store.Put(key, value)
			}
			before := r.store.LastSequence()
			r.mail.NextStoredAt(r.clock.now)
			answer, err := r.e.HandleSend(t.Context(), r.caller, r.request)
			if err != nil || answer.Outcome != tc.want {
				t.Fatalf("keep-again=%+v,%v want=%s", answer, err, tc.want)
			}
			if tc.want == "unavailable" && (r.store.LastSequence() != before || len(r.mail.Stored()) != 0) {
				t.Fatalf("keep-again beside its import group wrote: %+v", r.journal.Landed())
			}
		})
	}
}

func TestSendRetryAnswersARecoveredLossOnceItsNoticeIsStored(t *testing.T) {
	r, key, record, copy := pendingTestTrustedSend(t, rolelease.CallerSession, true)
	envelope, _, err := rolelease.DecodeStoredRoleCopy(copy.Body)
	if err != nil {
		t.Fatal(err)
	}
	r.request.PublicationID, r.request.Envelope = record.PublicationID, envelope
	record.State, record.Original, record.Copy = rolelease.SendEnded, record.Copy, nil
	record.Answer = &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonLost}
	record.Decision = &rolelease.SendDecision{Reason: rolelease.NoticeLost, Origin: rolelease.LossRecovery, Nonce: strings.Repeat("e", 32), ReadState: rolelease.ReadUnknown, Owed: true}
	legacyLifecyclePut(t, r, key, record)
	answer, err := r.e.HandleSend(t.Context(), r.caller, r.request)
	if err != nil || answer.Outcome != "unavailable" {
		t.Fatalf("retry before the loss is told=%+v,%v", answer, err)
	}
	if _, held := legacyLifecycleRecord(t, r, key); !held.AnsweredAt.IsZero() {
		t.Fatalf("untold loss was anchored: %+v", held)
	}
	slot, err := rolelease.NoticeSlot(record, testStream)
	if err != nil {
		t.Fatal(err)
	}
	notice, err := r.e.buildPendingNotice(record, slot)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.notes.Publish(t.Context(), notice); err != nil {
		t.Fatal(err)
	}
	answer, err = r.e.HandleSend(t.Context(), r.caller, r.request)
	if err != nil || answer.Outcome != "refused" || answer.Reason != "lost" {
		t.Fatalf("retry after the loss is told=%+v,%v", answer, err)
	}
	if _, told := legacyLifecycleRecord(t, r, key); told.AnsweredAt.IsZero() || !told.Decision.Owed {
		t.Fatalf("answer moved the loss's debt or left no anchor: %+v", told)
	}
}
