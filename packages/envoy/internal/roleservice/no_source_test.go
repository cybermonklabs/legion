package roleservice

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

func TestLegacyKeepRequiresAnswerableSourceSession(t *testing.T) {
	for _, row := range []struct {
		name    string
		holder  *rolelease.HolderSnapshot
		readErr error
		want    string
	}{
		{name: "absent", want: "refused"},
		{name: "unresponsive", holder: &rolelease.HolderSnapshot{Session: "ses_holder", Process: "one", State: rolelease.HolderUnresponsive}, want: "refused"},
		{name: "gone", holder: &rolelease.HolderSnapshot{Session: "ses_holder", Process: "one", State: rolelease.HolderGone}, want: "refused"},
		{name: "stopped", holder: &rolelease.HolderSnapshot{Session: "ses_holder", Process: "one", State: rolelease.HolderStopped}, want: "refused"},
		{name: "operator", want: "refused"},
		{name: "unreadable", readErr: errors.New("legacy claim unreadable"), want: "unavailable"},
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
			if row.name == "operator" {
				scope := native.CanonicalScope{Scope: "all"}
				r.caller = Caller{Outer: native.RoleServiceCaller{Kind: "operator", Identity: "operator"}, Effective: native.VerifiedDelegatedCaller{Kind: "operator", Identity: "operator", Scope: scope}}
				r.request.Authority = native.RoleRequestAuthority{Scope: &scope}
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
			if _, ok := r.store.Peek(r.key(t)); ok {
				t.Fatal("no-source refusal or unreadable claim admitted SEND")
			}
			if r.store.LastSequence() != before || len(r.calls) != 0 || r.charges != 0 {
				t.Fatalf("no-source attempt changed store or acted: sequence=%d/%d calls=%d charges=%d", r.store.LastSequence(), before, len(r.calls), r.charges)
			}
			if _, err := native.EncodeRoleSendAnswer(answer); err != nil {
				t.Fatal(err)
			}
		})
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
	r.e.cfg.Legacy = func(context.Context, string) (*rolelease.HolderSnapshot, error) {
		return &rolelease.HolderSnapshot{Session: "ses_holder", Process: "one", State: rolelease.HolderLive}, nil
	}
	answer, err := r.e.HandleSend(t.Context(), r.caller, r.request)
	if err != nil || answer.Outcome != "unavailable" || len(r.calls) != 1 || r.charges != 0 {
		t.Fatalf("live forward=%+v,%v calls=%d charges=%d", answer, err, len(r.calls), r.charges)
	}
	_, record := r.record(t)
	if record.Action == nil || record.Action.Kind != rolelease.ActionForward {
		t.Fatalf("no-source live forward record=%+v", record)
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
