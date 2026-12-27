package roleservice

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolenotice"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/roleturn"
)

type legacyLifecycleEvidenceMailbox struct {
	Mailbox
	copyErr    error
	bindingErr error
}

func (m legacyLifecycleEvidenceMailbox) Copies(ctx context.Context, subject string, after uint64, limit int) ([]rolelease.MailboxCopy, error) {
	if m.copyErr != nil {
		return nil, m.copyErr
	}
	return m.Mailbox.Copies(ctx, subject, after, limit)
}

func (m legacyLifecycleEvidenceMailbox) Last(ctx context.Context, subject string) (rolelease.MailboxCopy, error) {
	if m.bindingErr != nil && strings.HasPrefix(subject, "notifications.envoy.kept.binding.") {
		return rolelease.MailboxCopy{}, m.bindingErr
	}
	return m.Mailbox.Last(ctx, subject)
}

func legacyLifecycleAdmit(t *testing.T, kind rolelease.CallerKind, actionKind rolelease.ActionKind) (*engineRig, string, rolelease.SendRecord, native.RoleExecuteRequest) {
	t.Helper()
	r := newEngineRig(t)
	r.clock.now = time.Date(2026, time.December, 20, 12, 0, 0, 0, time.UTC)
	r.e.cfg.Notifications = pendingTestMailbox{Mailbox: r.notes, before: func(rolelease.Publish) error {
		r.notes.NextStoredAt(r.clock.now)
		return nil
	}}
	if kind != rolelease.CallerSession {
		scope := native.CanonicalScope{Scope: "all"}
		identity := string(kind) + "-one"
		r.caller = Caller{Outer: native.RoleServiceCaller{Kind: string(kind), Identity: identity}, Effective: native.VerifiedDelegatedCaller{Kind: string(kind), Identity: identity, Scope: scope}}
		r.request.Authority = native.RoleRequestAuthority{Scope: &scope}
		var item contracts.Envelope
		if err := json.Unmarshal(r.request.Envelope, &item); err != nil {
			t.Fatal(err)
		}
		item.SourceSession, item.Sender = "", nil
		if kind == rolelease.CallerDispatch {
			item.Source, item.Role = "dispatch", testRole
		}
		var err error
		r.request.Envelope, err = json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
	}
	if actionKind == rolelease.ActionForward {
		r.e.cfg.Legacy = func(context.Context, string) (*rolelease.HolderSnapshot, error) {
			return &rolelease.HolderSnapshot{Session: "ses_holder", Process: "holder-process", State: rolelease.HolderLive}, nil
		}
	}
	answer, err := r.e.HandleSend(t.Context(), r.caller, r.request)
	if err != nil || answer.Outcome != "unavailable" || len(r.calls) != 1 {
		t.Fatalf("abandoned admission=%+v err=%v executions=%d", answer, err, len(r.calls))
	}
	action := r.calls[0]
	_, record := legacyLifecycleRecord(t, r, action.AdmissionKey)
	if record.State != rolelease.SendAccepting || record.Path != rolelease.PathAction || record.Converted || record.Action == nil || record.Action.Kind != actionKind || !record.AnsweredAt.IsZero() {
		t.Fatalf("no-lease action=%+v", record)
	}
	legacyLifecycleNoLease(t, r)
	return r, action.AdmissionKey, record, action
}

func legacyLifecycleRecord(t *testing.T, r *engineRig, key string) (rolelease.Entry, rolelease.SendRecord) {
	t.Helper()
	entry, found := r.store.Peek(key)
	if !found || entry.Deleted {
		t.Fatalf("no-lease admission missing: %+v", entry)
	}
	record, err := admission(entry)
	if err != nil {
		t.Fatal(err)
	}
	return entry, record
}

func legacyLifecyclePut(t *testing.T, r *engineRig, key string, record rolelease.SendRecord) {
	t.Helper()
	body, err := rolelease.EncodeAdmissionRecord(key, rolelease.AdmissionRecord{Send: &record})
	if err != nil {
		t.Fatal(err)
	}
	r.store.Put(key, body)
}

func legacyLifecycleNoLease(t *testing.T, r *engineRig) {
	t.Helper()
	answer, err := r.e.HandleRead(t.Context(), r.caller, native.RoleLeaseReadRequest{Project: "INFRA", Role: "reviewer"})
	if err != nil || answer.Result != native.LeaseResultNoLease || answer.Holder != nil || answer.HolderGeneration != 0 || answer.HolderEpoch != 0 {
		t.Fatalf("no-lease read=%+v err=%v", answer, err)
	}
	key, err := rolelease.LeaseKey(1, testRole)
	if err != nil {
		t.Fatal(err)
	}
	if entry, found := r.store.Peek(key); found {
		t.Fatalf("lifecycle fabricated a lease: %+v", entry)
	}
	for _, copy := range r.mail.Stored() {
		if pendingHeader(copy.Headers, native.HeaderMarker) != native.MarkerGap || pendingHeader(copy.Headers, native.HeaderGapKind) != native.GapKindLost {
			t.Fatalf("no-lease lifecycle wrote non-loss mailbox evidence: %+v", copy)
		}
	}
	if len(r.mail.Stored()) != len(r.journal.Markers()) {
		t.Fatalf("no-lease loss evidence differs from marker writes: copies=%+v markers=%+v", r.mail.Stored(), r.journal.Markers())
	}
}

func legacyLifecycleIdentity(t *testing.T, before, after rolelease.SendRecord) {
	t.Helper()
	if before.PublicationID != after.PublicationID || before.OriginSubject != after.OriginSubject || before.StatedSender != after.StatedSender || before.SenderKind != after.SenderKind || before.Route != after.Route || before.Role != after.Role || before.Project != after.Project || before.Path != after.Path || !before.CreatedAt.Equal(after.CreatedAt) || !reflect.DeepEqual(before.Caller, after.Caller) || !reflect.DeepEqual(before.Action, after.Action) || !reflect.DeepEqual(before.Notice, after.Notice) {
		t.Fatalf("immutable no-lease identity changed: before=%+v after=%+v", before, after)
	}
}

func legacyLifecycleRestart(t *testing.T, r *engineRig) {
	t.Helper()
	cfg := r.e.cfg
	r.cancel()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	cfg.Attempt, r.cancel = ctx, cancel
	var err error
	r.e, err = New(cfg)
	if err != nil {
		t.Fatal(err)
	}
}

func legacyLifecycleComplete(t *testing.T, r *engineRig, action native.RoleExecuteRequest, copy native.RoleExecutionCopy) {
	t.Helper()
	answer, err := r.e.HandleCompletion(t.Context(), r.listener(), native.RoleCompletionRequest{Action: action, Outcome: "own_copy", Copy: &copy, Authority: completionAuthority()})
	if err != nil || answer.Outcome != "accepted" {
		t.Fatalf("verified completion=%+v err=%v", answer, err)
	}
}

func legacyLifecycleBinding(t *testing.T, r *engineRig, action native.RoleExecuteRequest, binding rolelease.FenceBinding) []byte {
	t.Helper()
	body, err := rolelease.EncodeFenceBinding(binding)
	if err != nil {
		t.Fatal(err)
	}
	r.notes.NextStoredAt(r.clock.now)
	if _, err := r.notes.Publish(t.Context(), rolelease.NewPublish(rolelease.WriteRoleWake, roleturn.BindingSubject(action.PublicationDigest), "role-binding:"+action.PublicationDigest, nil, body)); err != nil {
		t.Fatal(err)
	}
	return body
}

func legacyLifecycleWakes(r *engineRig, id string) []rolelease.MailboxCopy {
	var wakes []rolelease.MailboxCopy
	for _, copy := range r.notes.Stored() {
		if copy.Subject == bus.LegionWakeTopic && (id == "" || copy.MsgID == id) {
			wakes = append(wakes, copy)
		}
	}
	return wakes
}

func TestLegacyOldActionEndsAtOriginal73HourBoundary(t *testing.T) {
	for _, kind := range []rolelease.CallerKind{rolelease.CallerSession, rolelease.CallerDaemon, rolelease.CallerDispatch} {
		for _, actionKind := range []rolelease.ActionKind{rolelease.ActionKeep, rolelease.ActionForward} {
			for _, state := range []rolelease.SendState{rolelease.SendAccepting, rolelease.SendUncertain} {
				t.Run(string(kind)+"/"+string(actionKind)+"/"+string(state), func(t *testing.T) {
					r, key, original, action := legacyLifecycleAdmit(t, kind, actionKind)
					if state == rolelease.SendUncertain {
						answer, err := r.e.HandleCompletion(t.Context(), r.listener(), native.RoleCompletionRequest{Action: action, Outcome: "uncertain", Authority: completionAuthority()})
						if err != nil || answer.Outcome != "accepted" {
							t.Fatalf("uncertain completion=%+v err=%v", answer, err)
						}
						_, original = legacyLifecycleRecord(t, r, key)
						if original.State != rolelease.SendUncertain {
							t.Fatalf("uncertain action=%+v", original)
						}
					}
					r.clock.now = original.CreatedAt.Add(71*time.Hour - time.Millisecond)
					if err := r.e.Pass(t.Context()); err != nil {
						t.Fatal(err)
					}
					if len(r.calls) != 2 || !native.RoleExecuteIdentityEqual(action, r.calls[1]) {
						t.Fatalf("last permitted execution changed identity: %+v", r.calls)
					}
					for _, age := range []time.Duration{71 * time.Hour, 72 * time.Hour, 73*time.Hour - time.Millisecond} {
						r.clock.now = original.CreatedAt.Add(age)
						if err := r.e.Pass(t.Context()); err != nil {
							t.Fatal(err)
						}
						_, held := legacyLifecycleRecord(t, r, key)
						if !reflect.DeepEqual(held, original) || len(r.calls) != 2 || len(r.journal.DataStores()) != 0 || len(r.journal.Of(rolelease.WriteSenderNotice)) != 0 {
							t.Fatalf("boundary %v changed open action=%+v executions=%d journal=%+v", age, held, len(r.calls), r.journal.Landed())
						}
					}
					r.clock.now = original.CreatedAt.Add(73 * time.Hour)
					if err := r.e.Pass(t.Context()); err != nil {
						t.Fatal(err)
					}
					_, ended := legacyLifecycleRecord(t, r, key)
					if ended.State != rolelease.SendEnded || ended.Copy != nil || ended.Answer == nil || ended.Answer.Outcome != rolelease.OutcomeRefused || ended.Answer.Reason != rolelease.ReasonLost || !ended.AnsweredAt.IsZero() || len(r.calls) != 2 || len(r.journal.DataStores()) != 0 {
						t.Fatalf("73-hour action did not end without late execution or DATA: record=%+v executions=%d journal=%+v", ended, len(r.calls), r.journal.Landed())
					}
					legacyLifecycleIdentity(t, original, ended)
					answer, err := r.e.HandleSend(t.Context(), r.caller, r.request)
					if err != nil || answer.Outcome != "refused" || answer.Reason != "lost" || answer.Sequence != 0 || answer.Holder != nil {
						t.Fatalf("old action replay=%+v err=%v", answer, err)
					}
					_, anchored := legacyLifecycleRecord(t, r, key)
					if !anchored.AnsweredAt.Equal(r.clock.now) {
						t.Fatalf("background end fabricated or lost first-answer time: %+v", anchored)
					}
					legacyLifecycleNoLease(t, r)
				})
			}
		}
	}
}

func TestLegacyOldActionUnknownEvidenceCannotBecomeLoss(t *testing.T) {
	for _, actionKind := range []rolelease.ActionKind{rolelease.ActionKeep, rolelease.ActionForward} {
		for _, fault := range []string{"copy-history", "binding"} {
			t.Run(string(actionKind)+"/"+fault, func(t *testing.T) {
				r, key, original, _ := legacyLifecycleAdmit(t, rolelease.CallerSession, actionKind)
				r.clock.now = original.CreatedAt.Add(73 * time.Hour)
				healthy := r.e.cfg.Notifications
				broken := legacyLifecycleEvidenceMailbox{Mailbox: healthy}
				if fault == "copy-history" {
					broken.copyErr = rolelease.ErrUnreadableSubject
				} else {
					broken.bindingErr = rolelease.ErrUnreadableSubject
				}
				r.e.cfg.Notifications = broken
				for range 2 {
					_ = r.e.Pass(t.Context())
					_, held := legacyLifecycleRecord(t, r, key)
					if !reflect.DeepEqual(held, original) || len(r.calls) != 1 || len(r.journal.DataStores()) != 0 || len(r.journal.Of(rolelease.WriteSenderNotice)) != 0 {
						t.Fatalf("unknown %s became a decision: record=%+v executions=%d journal=%+v", fault, held, len(r.calls), r.journal.Landed())
					}
					legacyLifecycleNoLease(t, r)
					legacyLifecycleRestart(t, r)
				}
				r.e.cfg.Notifications = healthy
				if err := r.e.Pass(t.Context()); err != nil {
					t.Fatal(err)
				}
				_, ended := legacyLifecycleRecord(t, r, key)
				if ended.State != rolelease.SendEnded || ended.Answer == nil || ended.Answer.Reason != rolelease.ReasonLost {
					t.Fatalf("confirmed-absent evidence did not release old action: %+v", ended)
				}
				legacyLifecycleIdentity(t, original, ended)
				legacyLifecycleNoLease(t, r)
			})
		}
	}
}

func TestLegacyOldActionFoundCopyOrBindingForbidsLoss(t *testing.T) {
	for _, actionKind := range []rolelease.ActionKind{rolelease.ActionKeep, rolelease.ActionForward} {
		for _, evidence := range []string{"own-copy", "bound-copy", "refused-binding"} {
			t.Run(string(actionKind)+"/"+evidence, func(t *testing.T) {
				r, key, original, action := legacyLifecycleAdmit(t, rolelease.CallerSession, actionKind)
				var copy native.RoleExecutionCopy
				if evidence != "refused-binding" {
					copy = r.storeActionCopy(t, action)
				}
				if evidence == "bound-copy" {
					bindingKind := rolelease.BindingRepeat
					if actionKind == rolelease.ActionForward {
						bindingKind = rolelease.BindingForeignDuplicate
					}
					legacyLifecycleBinding(t, r, action, rolelease.FenceBinding{Digest: action.PublicationDigest, Kind: bindingKind, Copy: &rolelease.StoredCopy{StreamID: copy.StreamID, Sequence: copy.Sequence, StoredAt: copy.StoredAt, KeepUntil: copy.StoredAt.Add(time.Hour)}})
				}
				if evidence == "refused-binding" {
					legacyLifecycleBinding(t, r, action, rolelease.FenceBinding{Digest: action.PublicationDigest, Kind: rolelease.BindingRefused, Answer: &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonUnclaimed}})
				}
				data := len(r.journal.DataStores())
				r.clock.now = original.CreatedAt.Add(73 * time.Hour)
				if err := r.e.Pass(t.Context()); err != nil {
					t.Fatal(err)
				}
				_, completed := legacyLifecycleRecord(t, r, key)
				wantOutcome, wantReason := "stored", ""
				if evidence == "refused-binding" {
					wantOutcome, wantReason = "refused", "unclaimed"
					if completed.State != rolelease.SendRefused || completed.Copy != nil {
						t.Fatalf("found refusal binding was not applied: %+v", completed)
					}
				} else if (completed.State != rolelease.SendStored && completed.State != rolelease.SendSettled) || completed.Copy == nil || completed.Copy.StreamID != copy.StreamID || completed.Copy.Sequence != copy.Sequence || !completed.Copy.StoredAt.Equal(copy.StoredAt) {
					t.Fatalf("found copy was not completed: %+v", completed)
				}
				legacyLifecycleIdentity(t, original, completed)
				answer, err := r.e.HandleSend(t.Context(), r.caller, r.request)
				if err != nil || answer.Outcome != wantOutcome || answer.Reason != wantReason || len(r.calls) != 1 || len(r.journal.DataStores()) != data || len(r.journal.Of(rolelease.WriteSenderNotice)) != 0 {
					t.Fatalf("found evidence became loss or another copy: answer=%+v err=%v executions=%d journal=%+v", answer, err, len(r.calls), r.journal.Landed())
				}
				legacyLifecycleNoLease(t, r)
			})
		}
	}
}

func TestLegacyOldNoticeSurvivesFullStoreAndRestart(t *testing.T) {
	for _, kind := range []rolelease.CallerKind{rolelease.CallerSession, rolelease.CallerDaemon, rolelease.CallerDispatch} {
		t.Run(string(kind), func(t *testing.T) {
			r, key, original, _ := legacyLifecycleAdmit(t, kind, rolelease.ActionKeep)
			healthy := r.e.cfg.Notifications
			var attempted []rolelease.Publish
			r.e.cfg.Notifications = pendingTestMailbox{Mailbox: healthy, before: func(p rolelease.Publish) error {
				if p.Kind == rolelease.WriteSenderNotice {
					attempted = append(attempted, p)
				}
				return nil
			}}
			r.notes.SetMaxBytes(1)
			r.clock.now = original.CreatedAt.Add(73 * time.Hour)
			for range 2 {
				_ = r.e.Pass(t.Context())
			}
			_, ended := legacyLifecycleRecord(t, r, key)
			if ended.State != rolelease.SendEnded || ended.Copy != nil || ended.Answer == nil || ended.Answer.Reason != rolelease.ReasonLost || !ended.AnsweredAt.IsZero() || len(r.notes.Stored()) != 0 {
				t.Fatalf("full notice store erased or prevented durable old end: %+v notes=%+v", ended, r.notes.Stored())
			}
			legacyLifecycleIdentity(t, original, ended)
			answer, err := r.e.HandleSend(t.Context(), r.caller, r.request)
			if err != nil || answer.Outcome != "refused" || answer.Reason != "lost" {
				t.Fatalf("full-store lost replay=%+v err=%v", answer, err)
			}
			_, anchored := legacyLifecycleRecord(t, r, key)
			r.clock.now = anchored.AnsweredAt.Add(72 * time.Hour)
			legacyLifecycleRestart(t, r)
			_ = r.e.Start(t.Context())
			_ = r.e.Pass(t.Context())
			_, held := legacyLifecycleRecord(t, r, key)
			if held.State != rolelease.SendEnded || !held.AnsweredAt.Equal(anchored.AnsweredAt) || !reflect.DeepEqual(held.Answer, anchored.Answer) || len(r.notes.Stored()) != 0 {
				t.Fatalf("restart or replay horizon erased pending notice: record=%+v notes=%+v", held, r.notes.Stored())
			}
			legacyLifecycleIdentity(t, original, held)
			legacyLifecycleNoLease(t, r)
			if kind == rolelease.CallerDispatch {
				r.notes.SetMaxBytes(0)
				r.clock.now = anchored.AnsweredAt.Add(7 * 24 * time.Hour)
				legacyLifecycleRestart(t, r)
				_ = r.e.Start(t.Context())
				_ = r.e.Pass(t.Context())
				_, held = legacyLifecycleRecord(t, r, key)
				if held.State != rolelease.SendEnded || len(attempted) != 0 || len(r.notes.Stored()) != 0 {
					t.Fatalf("Dispatch debt was purged or assigned an invented notice: record=%+v attempted=%+v notes=%+v", held, attempted, r.notes.Stored())
				}
				return
			}
			if len(attempted) == 0 || attempted[0].MsgID == "" {
				t.Fatal("lost SEND owes no stable sender-notice publication")
			}
			for _, p := range attempted {
				if p.MsgID != attempted[0].MsgID || p.Subject != attempted[0].Subject {
					t.Fatalf("full store or restart changed the durable notice: first=%+v retry=%+v", attempted[0], p)
				}
			}
			r.notes.SetMaxBytes(0)
			legacyLifecycleRestart(t, r)
			if err := r.e.Start(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := r.e.Pass(t.Context()); err != nil {
				t.Fatal(err)
			}
			notices := r.journal.Of(rolelease.WriteSenderNotice)
			if len(notices) != 1 || notices[0].MsgID != attempted[0].MsgID || notices[0].Subject != attempted[0].Subject {
				t.Fatalf("recovered sender notice=%+v first obligation=%+v", notices, attempted[0])
			}
			stored, err := r.notes.Get(t.Context(), notices[0].Sequence)
			if err != nil {
				t.Fatal(err)
			}
			if kind == rolelease.CallerSession {
				letter, err := rolenotice.DecodeSenderNotice(stored.Subject, stored.Body)
				if err != nil || stored.Subject != "notifications.envoy.kept.session.INFRA.ses_02sender" || letter.EventID != stored.MsgID || letter.DedupeKey != stored.MsgID || letter.SourceEventID != "e-1" || letter.Topic != "notifications.agent.ses_02sender" || letter.ReadState == nil || *letter.ReadState != "unknown" || !strings.Contains(letter.Payload, "lost") {
					t.Fatalf("session lost notice=%+v err=%v stored=%+v", letter, err, stored)
				}
			} else {
				var letter listenerwire.RoleLaneException
				if err := json.Unmarshal(stored.Body, &letter); err != nil || stored.Subject != "notifications.envoy.kept.daemon.INFRA.reviewer" || letter.Reason != "lost" || letter.EventID != "e-1" || letter.OriginalTopic != original.Notice.Topic || letter.PayloadSummary != original.Notice.Summary || letter.Payload != original.Notice.Payload || letter.DedupeKey != original.Notice.DedupeKey || letter.ReadState == nil || *letter.ReadState != "unknown" {
					t.Fatalf("daemon lost notice=%+v err=%v stored=%+v", letter, err, stored)
				}
			}
			for range 2 {
				if err := r.e.Pass(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			if len(r.journal.Of(rolelease.WriteSenderNotice)) != 1 || len(r.journal.DataStores()) != 0 || len(r.calls) != 1 {
				t.Fatalf("notice replay duplicated effects: executions=%d journal=%+v", len(r.calls), r.journal.Landed())
			}
			legacyLifecycleNoLease(t, r)
		})
	}
}

func TestLegacyWakeStoredCommitSurvivesRestart(t *testing.T) {
	for _, completion := range []string{"own-copy", "binding"} {
		for _, cut := range []string{"full-store", "lost-wake-answer", "wake-clear"} {
			t.Run(completion+"/"+cut, func(t *testing.T) {
				r, key, original, action := legacyLifecycleAdmit(t, rolelease.CallerSession, rolelease.ActionKeep)
				copy := r.storeActionCopy(t, action)
				copy.KeepUntil = copy.StoredAt.Add(time.Hour)
				request := native.RoleCompletionRequest{Action: action, Outcome: "own_copy", Copy: &copy, Authority: completionAuthority()}
				if completion == "binding" {
					request.Outcome, request.Copy = "binding", nil
					request.Binding = legacyLifecycleBinding(t, r, action, rolelease.FenceBinding{Digest: action.PublicationDigest, Kind: rolelease.BindingRepeat, Copy: &rolelease.StoredCopy{StreamID: copy.StreamID, Sequence: copy.Sequence, StoredAt: copy.StoredAt, KeepUntil: copy.KeepUntil}})
				}
				committed := false
				r.e.cfg.Store = pendingTestStore{Bucket: r.store, after: func(batch rolelease.Batch) error {
					for _, op := range batch.Ops {
						if op.Key != key {
							continue
						}
						record, err := rolelease.DecodeAdmissionRecord(key, op.Value)
						if err == nil && record.Send != nil && record.Send.State == rolelease.SendStored {
							committed = true
							r.cancel()
							return errPendingCrash
						}
					}
					return nil
				}}
				answer, err := r.e.HandleCompletion(t.Context(), r.listener(), request)
				if err != nil || answer.Outcome != "unavailable" || !committed {
					t.Fatalf("stored-commit interruption=%+v err=%v committed=%t", answer, err, committed)
				}
				_, pending := legacyLifecycleRecord(t, r, key)
				if pending.State != rolelease.SendStored || pending.Copy == nil || pending.Copy.Sequence != copy.Sequence || !pending.WakePending || pending.WakeID == "" || !pending.AnsweredAt.IsZero() || len(legacyLifecycleWakes(r, "")) != 0 {
					t.Fatalf("committed keep did not durably owe its wake: %+v wakes=%+v", pending, legacyLifecycleWakes(r, ""))
				}
				legacyLifecycleIdentity(t, original, pending)
				r.e.cfg.Store = r.store
				legacyLifecycleRestart(t, r)
				switch cut {
				case "full-store":
					r.notes.SetMaxBytes(r.notes.StoredBytes())
				case "lost-wake-answer":
					r.notes.LoseNextAnswer()
				case "wake-clear":
					r.store.beforeApply = func(batch rolelease.Batch) error {
						for _, op := range batch.Ops {
							if op.Key == key {
								record, err := rolelease.DecodeAdmissionRecord(key, op.Value)
								if err == nil && record.Send != nil && !record.Send.WakePending {
									return errPendingCrash
								}
							}
						}
						return nil
					}
				}
				if err := r.e.Start(t.Context()); err == nil {
					t.Fatalf("%s reported a completed wake", cut)
				}
				_, held := legacyLifecycleRecord(t, r, key)
				if !held.WakePending || held.WakeID != pending.WakeID || held.State != rolelease.SendStored || !reflect.DeepEqual(held.Copy, pending.Copy) {
					t.Fatalf("%s lost the original wake obligation: %+v", cut, held)
				}
				r.store.beforeApply = nil
				replay, err := r.e.HandleSend(t.Context(), r.caller, r.request)
				if err != nil || replay.Outcome != "stored" || replay.Sequence != copy.Sequence || len(r.journal.DataStores()) != 1 || len(r.calls) != 1 {
					t.Fatalf("pending-wake replay=%+v err=%v executions=%d journal=%+v", replay, err, len(r.calls), r.journal.Landed())
				}
				r.notes.SetMaxBytes(0)
				legacyLifecycleRestart(t, r)
				if err := r.e.Start(t.Context()); err != nil {
					t.Fatal(err)
				}
				if err := r.e.Pass(t.Context()); err != nil {
					t.Fatal(err)
				}
				_, completed := legacyLifecycleRecord(t, r, key)
				wakes := legacyLifecycleWakes(r, "")
				if completed.WakePending || completed.WakeID != "" || len(wakes) != 1 || wakes[0].MsgID != pending.WakeID || string(wakes[0].Body) != `{"wake":true}` || len(r.journal.DataStores()) != 1 || len(r.calls) != 1 {
					t.Fatalf("restarted wake did not converge exactly once: record=%+v wakes=%+v executions=%d journal=%+v", completed, wakes, len(r.calls), r.journal.Landed())
				}
				legacyLifecycleIdentity(t, original, completed)
				legacyLifecycleNoLease(t, r)
			})
		}
	}
}

func TestLegacyWakeRequiresVerifiedDurableDuplicate(t *testing.T) {
	for _, evidence := range []string{"foreign-copy", "unreadable-copy"} {
		t.Run(evidence, func(t *testing.T) {
			r, key, original, action := legacyLifecycleAdmit(t, rolelease.CallerSession, rolelease.ActionKeep)
			copy := r.storeActionCopy(t, action)
			legacyLifecycleComplete(t, r, action, copy)
			_, pending := legacyLifecycleRecord(t, r, key)
			pending.WakePending, pending.WakeID = true, strings.Repeat("d", 32)
			legacyLifecyclePut(t, r, key, pending)
			id, body := "foreign-wake", []byte(`{"wake":false}`)
			if evidence == "unreadable-copy" {
				id, body = pending.WakeID, []byte(`{"wake":true}`)
			}
			r.notes.NextStoredAt(r.clock.now)
			ack, err := r.notes.Publish(t.Context(), rolelease.NewPublish(rolelease.WriteRoleWake, bus.LegionWakeTopic, id, nil, body))
			if err != nil {
				t.Fatal(err)
			}
			healthy := r.e.cfg.Notifications
			if evidence == "unreadable-copy" {
				r.e.cfg.Notifications = pendingTestMailbox{Mailbox: healthy, getErr: rolelease.ErrUnreadableSubject}
			}
			r.notes.DuplicateOnce(ack.Sequence)
			if err := r.e.Start(t.Context()); err == nil {
				t.Fatalf("%s discharged the wake", evidence)
			}
			_, held := legacyLifecycleRecord(t, r, key)
			if !reflect.DeepEqual(held, pending) {
				t.Fatalf("unverified duplicate changed pending keep: before=%+v after=%+v", pending, held)
			}
			r.e.cfg.Notifications = healthy
			legacyLifecycleRestart(t, r)
			if err := r.e.Start(t.Context()); err != nil {
				t.Fatal(err)
			}
			_, completed := legacyLifecycleRecord(t, r, key)
			wakes := legacyLifecycleWakes(r, pending.WakeID)
			if completed.WakePending || completed.WakeID != "" || len(wakes) != 1 || string(wakes[0].Body) != `{"wake":true}` || len(r.journal.DataStores()) != 1 || len(r.calls) != 1 {
				t.Fatalf("verified duplicate did not discharge exactly one wake: record=%+v wakes=%+v journal=%+v", completed, wakes, r.journal.Landed())
			}
			legacyLifecycleIdentity(t, original, completed)
			legacyLifecycleNoLease(t, r)
		})
	}
}

func TestLegacyWakeForwardCreatesNoKeepWakeOrSecondDataCopy(t *testing.T) {
	for _, completion := range []string{"own-copy", "binding"} {
		t.Run(completion, func(t *testing.T) {
			r, key, original, action := legacyLifecycleAdmit(t, rolelease.CallerSession, rolelease.ActionForward)
			copy := r.storeActionCopy(t, action)
			if completion == "own-copy" {
				legacyLifecycleComplete(t, r, action, copy)
			} else {
				body := legacyLifecycleBinding(t, r, action, rolelease.FenceBinding{Digest: action.PublicationDigest, Kind: rolelease.BindingForeignDuplicate, Copy: &rolelease.StoredCopy{StreamID: copy.StreamID, Sequence: copy.Sequence, StoredAt: copy.StoredAt, KeepUntil: copy.StoredAt.Add(72 * time.Hour)}})
				answer, err := r.e.HandleCompletion(t.Context(), r.listener(), native.RoleCompletionRequest{Action: action, Outcome: "binding", Binding: body, Authority: completionAuthority()})
				if err != nil || answer.Outcome != "accepted" {
					t.Fatalf("forward binding=%+v err=%v", answer, err)
				}
			}
			for range 2 {
				if err := r.e.Start(t.Context()); err != nil {
					t.Fatal(err)
				}
				answer, err := r.e.HandleSend(t.Context(), r.caller, r.request)
				if err != nil || answer.Outcome != "delivered" || answer.Holder == nil || answer.Holder.Session != "ses_holder" || answer.Holder.HolderGeneration != 0 || answer.Holder.HolderEpoch != 0 || answer.Sequence != copy.Sequence {
					t.Fatalf("forward replay=%+v err=%v", answer, err)
				}
			}
			_, completed := legacyLifecycleRecord(t, r, key)
			if completed.Converted || completed.WakePending || completed.WakeID != "" || len(legacyLifecycleWakes(r, "")) != 0 || len(r.journal.DataStores()) != 1 || len(r.calls) != 1 {
				t.Fatalf("forward acquired keep effects: record=%+v executions=%d journal=%+v", completed, len(r.calls), r.journal.Landed())
			}
			legacyLifecycleIdentity(t, original, completed)
			legacyLifecycleNoLease(t, r)
		})
	}
}

func TestLegacySettleForwardRequiresVerifiedCopyWithoutActive(t *testing.T) {
	for _, evidence := range []string{"exact", "absent", "unreadable", "wrong-envelope", "wrong-msg-id", "restored-stream"} {
		t.Run(evidence, func(t *testing.T) {
			r, key, original, action := legacyLifecycleAdmit(t, rolelease.CallerSession, rolelease.ActionForward)
			copy := r.storeActionCopy(t, action)
			legacyLifecycleComplete(t, r, action, copy)
			r.clock.now = original.CreatedAt.Add(time.Minute)
			answer, err := r.e.HandleSend(t.Context(), r.caller, r.request)
			if err != nil || answer.Outcome != "delivered" || answer.Holder == nil || answer.Holder.Session != "ses_holder" || answer.Sequence != copy.Sequence {
				t.Fatalf("completed forward answer=%+v err=%v", answer, err)
			}
			_, stored := legacyLifecycleRecord(t, r, key)
			if stored.State != rolelease.SendStored || stored.AnsweredAt.IsZero() {
				t.Fatalf("stored forward setup=%+v", stored)
			}
			switch evidence {
			case "absent":
				if err := r.notes.Delete(copy.Sequence); err != nil {
					t.Fatal(err)
				}
			case "unreadable":
				r.e.cfg.Notifications = pendingTestMailbox{Mailbox: r.e.cfg.Notifications, getErr: rolelease.ErrUnreadableSubject}
			case "restored-stream":
				r.notes.Restore(r.notes.Cut(), strings.Repeat("f", 32))
			case "wrong-envelope", "wrong-msg-id":
				raw, err := r.notes.Get(t.Context(), copy.Sequence)
				if err != nil {
					t.Fatal(err)
				}
				if evidence == "wrong-envelope" {
					var item contracts.Envelope
					if err := json.Unmarshal(raw.Body, &item); err != nil {
						t.Fatal(err)
					}
					item.Payload = "another publication's payload"
					raw.Body, err = json.Marshal(item)
					if err != nil {
						t.Fatal(err)
					}
				} else {
					raw.MsgID = "another-forward-id"
				}
				r.notes.Recreate(testStream)
				r.notes.NextStoredAt(raw.StoredAt)
				publish := rolelease.NewPublish(rolelease.WriteSendCopy, raw.Subject, raw.MsgID, raw.Headers, raw.Body)
				publish.StopAt = action.Deadline
				if _, err := r.notes.Publish(t.Context(), publish); err != nil {
					t.Fatal(err)
				}
			}
			data := len(r.journal.DataStores())
			if err := r.e.Pass(t.Context()); err != nil && evidence == "exact" {
				t.Fatal(err)
			}
			_, after := legacyLifecycleRecord(t, r, key)
			want := stored
			if evidence == "exact" {
				want.State = rolelease.SendSettled
			}
			if !reflect.DeepEqual(after, want) || len(r.calls) != 1 || len(r.journal.DataStores()) != data || len(r.journal.Of(rolelease.WriteSenderNotice)) != 0 || len(legacyLifecycleWakes(r, "")) != 0 {
				t.Fatalf("%s settlement=%+v want=%+v executions=%d journal=%+v", evidence, after, want, len(r.calls), r.journal.Landed())
			}
			if evidence != "exact" {
				r.clock.now = stored.AnsweredAt.Add(73 * time.Hour)
				_ = r.e.Pass(t.Context())
				_, held := legacyLifecycleRecord(t, r, key)
				if !reflect.DeepEqual(held, stored) {
					t.Fatalf("retention age replaced qualifying settlement evidence: %+v", held)
				}
			}
			legacyLifecycleIdentity(t, original, after)
			legacyLifecycleNoLease(t, r)
		})
	}
}

func TestLegacySettleKeepCannotFinishWhileWakeOrHandlingIsPending(t *testing.T) {
	for _, wakePending := range []bool{false, true} {
		name := "unhandled"
		if wakePending {
			name = "pending-wake"
		}
		t.Run(name, func(t *testing.T) {
			r, key, original, action := legacyLifecycleAdmit(t, rolelease.CallerSession, rolelease.ActionKeep)
			copy := r.storeActionCopy(t, action)
			copy.KeepUntil = copy.StoredAt.Add(time.Hour)
			legacyLifecycleComplete(t, r, action, copy)
			answer, err := r.e.HandleSend(t.Context(), r.caller, r.request)
			if err != nil || answer.Outcome != "stored" {
				t.Fatalf("kept answer=%+v err=%v", answer, err)
			}
			_, stored := legacyLifecycleRecord(t, r, key)
			stored.WakePending, stored.WakeID = wakePending, ""
			if wakePending {
				stored.WakeID = strings.Repeat("e", 32)
			}
			legacyLifecyclePut(t, r, key, stored)
			r.notes.SetMaxBytes(r.notes.StoredBytes())
			r.clock.now = original.CreatedAt.Add(time.Minute)
			legacyLifecycleRestart(t, r)
			_ = r.e.Start(t.Context())
			_ = r.e.Pass(t.Context())
			_, held := legacyLifecycleRecord(t, r, key)
			if !reflect.DeepEqual(held, stored) || len(r.calls) != 1 || len(r.journal.DataStores()) != 1 || len(r.journal.Of(rolelease.WriteSenderNotice)) != 0 {
				t.Fatalf("unfinished keep settled or changed effects: record=%+v want=%+v journal=%+v", held, stored, r.journal.Landed())
			}
			legacyLifecycleNoLease(t, r)
		})
	}
}

func TestLegacySettlePurgeUsesFullFirstAnswerHorizon(t *testing.T) {
	r, key, original, action := legacyLifecycleAdmit(t, rolelease.CallerSession, rolelease.ActionForward)
	copy := r.storeActionCopy(t, action)
	legacyLifecycleComplete(t, r, action, copy)
	r.clock.now = original.CreatedAt.Add(2 * time.Hour)
	answer, err := r.e.HandleSend(t.Context(), r.caller, r.request)
	if err != nil || answer.Outcome != "delivered" || answer.Holder == nil || answer.Holder.Session != "ses_holder" {
		t.Fatalf("first answer=%+v err=%v", answer, err)
	}
	_, anchored := legacyLifecycleRecord(t, r, key)
	if !anchored.AnsweredAt.Equal(r.clock.now) {
		t.Fatalf("first-answer anchor=%+v", anchored)
	}
	if err := r.e.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	_, settled := legacyLifecycleRecord(t, r, key)
	if settled.State != rolelease.SendSettled || !settled.AnsweredAt.Equal(anchored.AnsweredAt) || !reflect.DeepEqual(settled.Copy, anchored.Copy) {
		t.Fatalf("verified no-lease forward did not settle: %+v", settled)
	}
	legacyLifecycleIdentity(t, original, settled)
	for _, at := range []time.Time{original.CreatedAt.Add(72 * time.Hour), anchored.AnsweredAt.Add(72*time.Hour - time.Millisecond)} {
		r.clock.now = at
		if err := r.e.Pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		_, held := legacyLifecycleRecord(t, r, key)
		if !reflect.DeepEqual(held, settled) {
			t.Fatalf("record changed before first-answer horizon: %+v", held)
		}
		answer, err := r.e.HandleSend(t.Context(), r.caller, r.request)
		if err != nil || answer.Outcome != "delivered" || answer.Holder == nil || answer.Holder.Session != "ses_holder" || answer.Sequence != copy.Sequence {
			t.Fatalf("retained replay=%+v err=%v", answer, err)
		}
	}
	r.clock.now = anchored.AnsweredAt.Add(72 * time.Hour)
	if err := r.e.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if entry, found := r.store.Peek(key); !found || !entry.Deleted {
		t.Fatalf("settled action survived its full first-answer horizon: %+v", entry)
	}
	if len(r.calls) != 1 || len(r.journal.DataStores()) != 1 || len(r.journal.Of(rolelease.WriteSenderNotice)) != 0 {
		t.Fatalf("settlement or purge replayed payload effects: %+v", r.journal.Landed())
	}
	legacyLifecycleNoLease(t, r)
}

func TestLegacySettlePurgeRetainsPendingWakeAndUnansweredRecord(t *testing.T) {
	for _, hold := range []string{"pending-wake", "unanswered"} {
		t.Run(hold, func(t *testing.T) {
			r, key, original, action := legacyLifecycleAdmit(t, rolelease.CallerSession, rolelease.ActionKeep)
			copy := r.storeActionCopy(t, action)
			legacyLifecycleComplete(t, r, action, copy)
			_, settled := legacyLifecycleRecord(t, r, key)
			settled.State = rolelease.SendSettled
			settled.WakePending, settled.WakeID = false, ""
			if hold == "pending-wake" {
				settled.AnsweredAt = r.clock.now
				settled.WakePending, settled.WakeID = true, strings.Repeat("c", 32)
			}
			legacyLifecyclePut(t, r, key, settled)
			r.notes.SetMaxBytes(r.notes.StoredBytes())
			r.clock.now = original.CreatedAt.Add(200 * time.Hour)
			legacyLifecycleRestart(t, r)
			_ = r.e.Start(t.Context())
			_ = r.e.Pass(t.Context())
			_, held := legacyLifecycleRecord(t, r, key)
			if !reflect.DeepEqual(held, settled) {
				t.Fatalf("%s allowed no-lease purge: before=%+v after=%+v", hold, settled, held)
			}
			if hold == "pending-wake" {
				r.notes.SetMaxBytes(0)
				if err := r.e.Start(t.Context()); err != nil {
					t.Fatal(err)
				}
				if err := r.e.Pass(t.Context()); err != nil {
					t.Fatal(err)
				}
				if len(legacyLifecycleWakes(r, settled.WakeID)) != 1 {
					t.Fatalf("purge lost its pending wake: %+v", r.notes.Stored())
				}
			} else {
				answer, err := r.e.HandleSend(t.Context(), r.caller, r.request)
				if err != nil || answer.Outcome != "stored" {
					t.Fatalf("first answer after background completion=%+v err=%v", answer, err)
				}
				_, anchored := legacyLifecycleRecord(t, r, key)
				if !anchored.AnsweredAt.Equal(r.clock.now) {
					t.Fatalf("background completion backdated first answer: %+v", anchored)
				}
				r.clock.now = anchored.AnsweredAt.Add(72*time.Hour - time.Millisecond)
				if err := r.e.Pass(t.Context()); err != nil {
					t.Fatal(err)
				}
				legacyLifecycleRecord(t, r, key)
				r.clock.now = anchored.AnsweredAt.Add(72 * time.Hour)
				if err := r.e.Pass(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			if entry, found := r.store.Peek(key); !found || !entry.Deleted {
				t.Fatalf("discharged %s hold did not permit purge: %+v", hold, entry)
			}
			if len(r.calls) != 1 || len(r.journal.DataStores()) != 1 || len(r.journal.Of(rolelease.WriteSenderNotice)) != 0 {
				t.Fatalf("purge changed payload or sender effects: %+v", r.journal.Landed())
			}
			legacyLifecycleNoLease(t, r)
		})
	}
}

func TestLegacySettleKeepUsesLaneCursorOrGoneDeadline(t *testing.T) {
	for _, evidence := range []string{"passed", "claimed", "behind", "other-stream", "gone-before-deadline", "gone-at-deadline"} {
		t.Run(evidence, func(t *testing.T) {
			r, key, _, action := legacyLifecycleAdmit(t, rolelease.CallerSession, rolelease.ActionKeep)
			copy := r.storeActionCopy(t, action)
			copy.KeepUntil = copy.StoredAt.Add(time.Hour)
			legacyLifecycleComplete(t, r, action, copy)
			answer, err := r.e.HandleSend(t.Context(), r.caller, r.request)
			if err != nil || answer.Outcome != "stored" {
				t.Fatalf("keep answer=%+v err=%v", answer, err)
			}
			_, before := legacyLifecycleRecord(t, r, key)
			r.clock.now = copy.KeepUntil.Add(-time.Millisecond)
			wantSettled := evidence == "passed" || evidence == "gone-at-deadline"
			if strings.HasPrefix(evidence, "gone-") {
				if err := r.notes.Delete(copy.Sequence); err != nil {
					t.Fatal(err)
				}
				if evidence == "gone-at-deadline" {
					r.clock.now = copy.KeepUntil
				}
			} else {
				cursor := rolelease.LaneCursor{StreamID: copy.StreamID, Passed: copy.Sequence}
				switch evidence {
				case "claimed":
					cursor.Claimed = true
				case "behind":
					cursor.Passed--
				case "other-stream":
					cursor.StreamID = strings.Repeat("f", 32)
				}
				r.e.cfg.KeptLane = func(_ context.Context, role, subject string) (*rolelease.LaneCursor, error) {
					if role != action.Role || subject != action.Target {
						t.Fatalf("cursor routed to %s %s", role, subject)
					}
					return &cursor, nil
				}
			}
			if err := r.e.Pass(t.Context()); err != nil {
				t.Fatal(err)
			}
			_, after := legacyLifecycleRecord(t, r, key)
			want := before
			if wantSettled {
				want.State = rolelease.SendSettled
			}
			if !reflect.DeepEqual(after, want) || len(r.calls) != 1 || len(r.journal.DataStores()) != 1 || len(r.journal.Of(rolelease.WriteSenderNotice)) != 0 {
				t.Fatalf("keep evidence=%s record=%+v want=%+v", evidence, after, want)
			}
		})
	}
}
