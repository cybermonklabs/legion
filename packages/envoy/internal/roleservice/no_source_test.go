package roleservice

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

func useOperator(t *testing.T, r *engineRig) string {
	t.Helper()
	scope := native.CanonicalScope{Scope: "all"}
	r.caller = Caller{Outer: native.RoleServiceCaller{Kind: "operator", Identity: "operator"}, Effective: native.VerifiedDelegatedCaller{Kind: "operator", Identity: "operator", Scope: scope}}
	r.request.Authority = native.RoleRequestAuthority{Scope: &scope}
	key, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindAdmission, Generation: 1, IDHash: rolelease.SendKeyHash(rolelease.SendingCaller{Kind: rolelease.CallerOperator, Identity: "operator"}, r.request.PublicationID)})
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func TestLegacyKeepRequiresAnswerableSourceSession(t *testing.T) {
	for _, row := range []struct {
		name     string
		operator bool
		holder   *rolelease.HolderSnapshot
		readErr  error
		want     string
	}{
		{name: "absent", want: "refused"},
		{name: "unresponsive", holder: &rolelease.HolderSnapshot{Session: "ses_holder", Process: "one", State: rolelease.HolderUnresponsive}, want: "refused"},
		{name: "gone", holder: &rolelease.HolderSnapshot{Session: "ses_holder", Process: "one", State: rolelease.HolderGone}, want: "refused"},
		{name: "stopped", holder: &rolelease.HolderSnapshot{Session: "ses_holder", Process: "one", State: rolelease.HolderStopped}, want: "refused"},
		{name: "unreadable", readErr: errors.New("legacy claim unreadable"), want: "unavailable"},
		{name: "operator", operator: true, want: "refused"},
		{name: "operator-unresponsive", operator: true, holder: &rolelease.HolderSnapshot{Session: "ses_holder", Process: "one", State: rolelease.HolderUnresponsive}, want: "refused"},
		{name: "operator-gone", operator: true, holder: &rolelease.HolderSnapshot{Session: "ses_holder", Process: "one", State: rolelease.HolderGone}, want: "refused"},
		{name: "operator-stopped", operator: true, holder: &rolelease.HolderSnapshot{Session: "ses_holder", Process: "one", State: rolelease.HolderStopped}, want: "refused"},
		{name: "operator-unreadable", operator: true, readErr: errors.New("legacy claim unreadable"), want: "unavailable"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newEngineRig(t)
			var envelope map[string]json.RawMessage
			if err := json.Unmarshal(r.request.Envelope, &envelope); err != nil {
				t.Fatal(err)
			}
			delete(envelope, "source_session")
			delete(envelope, "sender")
			var err error
			r.request.Envelope, err = json.Marshal(envelope)
			if err != nil {
				t.Fatal(err)
			}
			key := r.key(t)
			if row.operator {
				key = useOperator(t, r)
			}
			r.e.cfg.Legacy = func(context.Context, string) (*rolelease.HolderSnapshot, error) { return row.holder, row.readErr }
			before := r.store.LastSequence()
			answer, err := r.e.HandleSend(t.Context(), r.caller, r.request)
			if err != nil || answer.Outcome != row.want {
				t.Fatalf("send=%+v,%v want %s", answer, err, row.want)
			}
			if row.want == "refused" && (answer.Reason != "no_source_session" || answer.Sequence != 0 || answer.Holder != nil) {
				t.Fatalf("no-source refusal=%+v", answer)
			}
			if row.want == "unavailable" && answer.Reason != "" {
				t.Fatalf("unreadable claim became refusal: %+v", answer)
			}
			if _, err := native.EncodeRoleSendAnswer(answer); err != nil {
				t.Fatal(err)
			}
			if len(r.mail.Stored()) != 0 || len(r.notes.Stored()) != 0 {
				t.Fatalf("no-source attempt stored payload: mailbox=%v notifications=%v", r.mail.Stored(), r.notes.Stored())
			}
			if len(r.calls) != 0 || r.charges != 0 {
				t.Fatalf("no-source attempt acted: calls=%d charges=%d", len(r.calls), r.charges)
			}
			if row.operator && row.want == "refused" {
				checkNoSourceRefusalRetained(t, r, key)
				return
			}
			if _, ok := r.store.Peek(key); ok || r.store.LastSequence() != before {
				t.Fatalf("unrecorded no-source attempt changed store: admitted=%t sequence=%d/%d", ok, r.store.LastSequence(), before)
			}
		})
	}
}

func checkNoSourceRefusalRetained(t *testing.T, r *engineRig, key string) {
	t.Helper()
	answeredAt := r.clock.now
	first, recorded := r.store.Peek(key)
	if !recorded {
		t.Error("operator no-source refusal left no admission record")
	} else {
		record, err := admission(first)
		if err != nil {
			t.Fatal(err)
		}
		if record.State != rolelease.SendRefused || record.Answer == nil || *record.Answer != (rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonNoSourceSession}) ||
			record.SenderKind != rolelease.CallerOperator || record.Message != "" || record.Copy != nil || record.Action != nil ||
			!record.CreatedAt.Equal(answeredAt) || !record.AnsweredAt.Equal(answeredAt) {
			t.Fatalf("operator no-source refusal record=%+v answer=%+v", record, record.Answer)
		}
	}
	r.e.cfg.Legacy = func(context.Context, string) (*rolelease.HolderSnapshot, error) {
		return &rolelease.HolderSnapshot{Session: "ses_successor", Process: "two", State: rolelease.HolderLive}, nil
	}
	landed := len(r.journal.Landed())
	for _, retry := range []struct {
		name    string
		elapsed time.Duration
		restart bool
	}{
		{name: "live holder", elapsed: time.Minute},
		{name: "restarted engine", elapsed: 72*time.Hour - time.Nanosecond, restart: true},
		{name: "end of the answer window", elapsed: 72 * time.Hour},
	} {
		r.clock.now = answeredAt.Add(retry.elapsed)
		if retry.restart {
			r.cancel()
			cfg := r.e.cfg
			cfg.Attempt = t.Context()
			engine, err := New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			r.e = engine
			if err := r.e.Start(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		answer, err := r.e.HandleSend(t.Context(), r.caller, r.request)
		if err != nil || answer != (native.RoleSendAnswer{PublicationID: "publication-one", Outcome: "refused", Reason: "no_source_session"}) {
			t.Fatalf("%s: same-id retry=%+v,%v calls=%d, want the recorded no_source_session refusal", retry.name, answer, err, len(r.calls))
		}
		if entry, _ := r.store.Peek(key); entry.Deleted || entry.Revision != first.Revision {
			t.Fatalf("%s: retry rewrote the refusal: revision=%d/%d deleted=%t", retry.name, entry.Revision, first.Revision, entry.Deleted)
		}
		if len(r.journal.Landed()) != landed || len(r.calls) != 0 || r.charges != 0 {
			t.Fatalf("%s: retry acted: writes=%d/%d calls=%d charges=%d", retry.name, len(r.journal.Landed()), landed, len(r.calls), r.charges)
		}
	}
	if err := r.e.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if entry, _ := r.store.Peek(key); !entry.Deleted {
		t.Fatal("answered refusal outlived its 72-hour answer window")
	}
}

func TestLegacyKeepAcceptsSourceSessionWithoutStatedSender(t *testing.T) {
	r := newEngineRig(t)
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(r.request.Envelope, &envelope); err != nil {
		t.Fatal(err)
	}
	delete(envelope, "sender")
	var err error
	r.request.Envelope, err = json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	answer, err := r.e.HandleSend(t.Context(), r.caller, r.request)
	if err != nil || answer.Outcome != "unavailable" || len(r.calls) != 1 || r.charges != 1 {
		t.Fatalf("answerable keep=%+v,%v calls=%d charges=%d", answer, err, len(r.calls), r.charges)
	}
	_, record := r.record(t)
	if record.State != rolelease.SendAccepting || record.Action == nil || record.Action.Kind != rolelease.ActionKeep || record.StatedSender != "" {
		t.Fatalf("answerable keep record=%+v", record)
	}
	if string(r.calls[0].Envelope) != string(r.request.Envelope) || r.calls[0].StatedSender != "" {
		t.Fatal("empty stated sender or original envelope was replaced")
	}
}

func TestLegacyForwardWithoutSourceSessionRemainsAdmitted(t *testing.T) {
	for _, kind := range []rolelease.CallerKind{rolelease.CallerSession, rolelease.CallerOperator} {
		t.Run(string(kind), func(t *testing.T) {
			r := newEngineRig(t)
			var envelope map[string]json.RawMessage
			if err := json.Unmarshal(r.request.Envelope, &envelope); err != nil {
				t.Fatal(err)
			}
			delete(envelope, "source_session")
			var err error
			r.request.Envelope, err = json.Marshal(envelope)
			if err != nil {
				t.Fatal(err)
			}
			key := r.key(t)
			if kind == rolelease.CallerOperator {
				key = useOperator(t, r)
			}
			r.e.cfg.Legacy = func(context.Context, string) (*rolelease.HolderSnapshot, error) {
				return &rolelease.HolderSnapshot{Session: "ses_holder", Process: "one", State: rolelease.HolderLive}, nil
			}
			answer, err := r.e.HandleSend(t.Context(), r.caller, r.request)
			if err != nil || answer.Outcome != "unavailable" || len(r.calls) != 1 || r.charges != 0 {
				t.Fatalf("live forward=%+v,%v calls=%d charges=%d", answer, err, len(r.calls), r.charges)
			}
			entry, _ := r.store.Peek(key)
			record, err := admission(entry)
			if err != nil || record.Action == nil || record.Action.Kind != rolelease.ActionForward || record.SenderKind != kind {
				t.Fatalf("no-source live forward record=%+v,%v", record, err)
			}
		})
	}
}

func TestDispatchKeepWithoutSourceSessionRemainsAdmitted(t *testing.T) {
	r := newEngineRig(t)
	var item contracts.Envelope
	if err := json.Unmarshal(r.request.Envelope, &item); err != nil {
		t.Fatal(err)
	}
	item.Source, item.SourceSession, item.Sender, item.Role = "dispatch", "", nil, testRole
	if bus.ClassifyKeptCopy(item) != bus.KeptCopyUnanswered {
		t.Fatal("Dispatch control must exercise an otherwise unanswered kept copy")
	}
	var err error
	r.request.Envelope, err = json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	scope := native.CanonicalScope{Scope: "all"}
	r.caller = Caller{Outer: native.RoleServiceCaller{Kind: "dispatch", Identity: "dispatch"}, Effective: native.VerifiedDelegatedCaller{Kind: "dispatch", Identity: "dispatch", Scope: scope}}
	r.request.Authority = native.RoleRequestAuthority{Scope: &scope}
	r.e.cfg.Execute = func(ctx context.Context, a native.RoleExecuteRequest) error {
		r.calls = append(r.calls, a)
		copy := r.storeActionCopy(t, a)
		completed, err := r.e.HandleCompletion(ctx, r.listener(), native.RoleCompletionRequest{Action: a, Outcome: "own_copy", Copy: &copy, Authority: completionAuthority()})
		if err != nil || completed.Outcome != "accepted" {
			t.Fatalf("Dispatch keep completion=%+v,%v", completed, err)
		}
		return nil
	}
	answer, err := r.e.HandleSend(t.Context(), r.caller, r.request)
	if err != nil || answer.Outcome != "stored" || answer.Sequence == 0 || len(r.calls) != 1 || r.charges != 0 {
		t.Fatalf("Dispatch no-source keep=%+v,%v calls=%d charges=%d", answer, err, len(r.calls), r.charges)
	}
	entry, found := r.store.Peek(r.calls[0].AdmissionKey)
	if !found {
		t.Fatal("Dispatch no-source keep was not admitted")
	}
	admitted, err := rolelease.DecodeAdmissionRecord(entry.Key, entry.Value)
	if err != nil {
		t.Fatal(err)
	}
	if admitted.Send == nil || admitted.Send.State != rolelease.SendStored || admitted.Send.AnsweredAt.IsZero() || admitted.Send.Action == nil || admitted.Send.Action.Kind != rolelease.ActionKeep || admitted.Send.SenderKind != rolelease.CallerDispatch {
		t.Fatalf("Dispatch keep admission=%+v", admitted)
	}
}

func TestLegacyNoSourcePreservesSenderMismatchPrecedence(t *testing.T) {
	r := newEngineRig(t)
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(r.request.Envelope, &envelope); err != nil {
		t.Fatal(err)
	}
	delete(envelope, "source_session")
	envelope["sender"] = json.RawMessage(`{"session_id":"ses_other"}`)
	var err error
	r.request.Envelope, err = json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	r.e.cfg.Legacy = func(context.Context, string) (*rolelease.HolderSnapshot, error) {
		t.Fatal("sender mismatch reached legacy resolver")
		return nil, nil
	}
	answer, err := r.e.HandleSend(t.Context(), r.caller, r.request)
	if err != nil || answer.Outcome != "refused" || answer.Reason != "sender_mismatch" || len(r.calls) != 0 {
		t.Fatalf("sender mismatch=%+v,%v calls=%d", answer, err, len(r.calls))
	}
	_, record := r.record(t)
	if record.State != rolelease.SendRefused || record.AnsweredAt.IsZero() {
		t.Fatalf("sender mismatch refusal=%+v", record)
	}
}

func TestLegacyNoSourceWaitsWhileAMoveHoldsTheRole(t *testing.T) {
	for _, operator := range []bool{false, true} {
		r := newEngineRig(t)
		var envelope map[string]json.RawMessage
		if err := json.Unmarshal(r.request.Envelope, &envelope); err != nil {
			t.Fatal(err)
		}
		delete(envelope, "source_session")
		delete(envelope, "sender")
		var err error
		if r.request.Envelope, err = json.Marshal(envelope); err != nil {
			t.Fatal(err)
		}
		key := r.key(t)
		if operator {
			key = useOperator(t, r)
		}
		controlCallbackPutHead(t, r, rolelease.ControlHead{Closed: "cccccccccccccccccccccccccccccccc"})
		answer, err := r.e.HandleSend(t.Context(), r.caller, r.request)
		if err != nil || answer.Outcome != "unavailable" || answer.Reason != "" {
			t.Fatalf("operator=%t: no-source send during a move=%+v,%v", operator, answer, err)
		}
		if _, admitted := r.store.Peek(key); admitted {
			t.Fatalf("operator=%t: a move's role recorded a no-source refusal", operator)
		}
	}
}
