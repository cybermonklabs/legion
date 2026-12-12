//go:build natslive

// The transfer vectors, packages/contracts/fixtures/envoy-native/transfer.json, which
// src/envoy-native-records.test.ts runs too.

package native_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func followedFields(followed []native.FollowedSubject) []any {
	out := make([]any, len(followed))
	for i, f := range followed {
		out[i] = map[string]any{"subject": f.Subject, "after": float64(f.After)}
	}
	return out
}

func transferFields(t native.Transfer) map[string]any {
	m := map[string]any{
		"protocol":               float64(native.TransferProtocol),
		"state":                  string(t.State),
		"transfer_id":            t.TransferID,
		"session_id":             t.SessionID,
		"source_stream_id":       t.SourceStreamID,
		"target_profile":         t.TargetProfile,
		"target_profile_version": t.TargetProfileVersion,
	}
	if c := t.Commit; c != nil {
		m["start"] = float64(c.Start)
		m["floor_unknown"] = c.FloorUnknown()
		if c.FloorUnknown() {
			m["floor_unknown_reason"] = c.FloorUnknownReason
		}
		m["followed"] = followedFields(c.Followed)
		m["transition"] = map[string]any{
			"place":        float64(c.Transition.Place),
			"digest":       c.Transition.Digest,
			"committed_at": c.Transition.CommittedAt.UTC().Format(time.RFC3339Nano),
		}
	}
	if t.RoleCut != "" {
		m["role_cut"] = t.RoleCut
	}
	return m
}

// Each transfer state decodes to its record and encodes back to its exact bytes under the key
// <sid>, whose subject $KV.envoy_transfers.<sid> answers no project; every refused value is
// refused, among them a committed state with no transition identity, an open or activated state
// with no role-side cut and a prepared one with a start; the transition reason names its transfer
// alone; and the open state's registration member is the one its vector holds.
func TestTransferVectors(t *testing.T) {
	t.Parallel()
	var vectors struct {
		Valid   []recordVector  `json:"valid"`
		Refused []refusedVector `json:"refused"`
		Reasons []struct {
			Reason     string  `json:"reason"`
			TransferID *string `json:"transfer_id"`
		} `json:"reasons"`
		Registration struct {
			From    string          `json:"from"`
			Value   string          `json:"value"`
			Refused []refusedVector `json:"refused"`
		} `json:"registration"`
	}
	readVectors(t, "transfer", &vectors)
	atLeast(t, "transfers", len(vectors.Valid), 7)
	atLeast(t, "transfer refusals", len(vectors.Refused), 40)
	atLeast(t, "transition reasons", len(vectors.Reasons), 7)
	atLeast(t, "registration refusals", len(vectors.Registration.Refused), 3)
	states := map[native.TransferState]native.Transfer{}
	for _, row := range vectors.Valid {
		transfer, err := native.DecodeTransfer([]byte(row.Value))
		if err != nil {
			t.Errorf("%s: DecodeTransfer = %v", row.Name, err)
			continue
		}
		if got, want := transferFields(transfer), fields(t, row.Record); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: DecodeTransfer read %v, want %v", row.Name, got, want)
		}
		if raw, err := native.EncodeTransfer(transfer); err != nil || string(raw) != row.Value {
			t.Errorf("%s: EncodeTransfer = %s, %v; want %s", row.Name, raw, err, row.Value)
		}
		if key, err := native.TransferKey(row.SID); err != nil || key != row.Key {
			t.Errorf("%s: TransferKey(%q) = %q, %v; want %q", row.Name, row.SID, key, err, row.Key)
		}
		subject, err := native.TransferKeySubject(row.SID)
		if want := "$KV." + native.TransfersBucket + "." + row.Key; err != nil || subject != want {
			t.Errorf("%s: TransferKeySubject(%q) = %q, %v; want %q", row.Name, row.SID, subject, err, want)
		}
		if project, _, ok := contracts.SubjectProject(subject); project != contracts.NoProject || !ok {
			t.Errorf("SubjectProject(%q) = %q, %t; want no project", subject, project, ok)
		}
		if _, seen := states[transfer.State]; !seen {
			states[transfer.State] = transfer
		}
	}
	if len(states) != 5 {
		t.Errorf("the valid vectors hold %d of the five states", len(states))
	}
	for _, row := range vectors.Refused {
		if transfer, err := native.DecodeTransfer([]byte(row.Value)); err == nil {
			t.Errorf("%s: DecodeTransfer = %+v, want a refusal", row.Name, transfer)
		}
	}
	for _, row := range vectors.Reasons {
		got, ok := native.ParseTransitionReason(row.Reason)
		switch {
		case row.TransferID == nil && ok:
			t.Errorf("ParseTransitionReason(%q) = %q, want no transfer", row.Reason, got)
		case row.TransferID != nil && (!ok || got != *row.TransferID):
			t.Errorf("ParseTransitionReason(%q) = %q, %t; want %q", row.Reason, got, ok, *row.TransferID)
		case row.TransferID != nil:
			if reason, err := native.TransitionReason(got); err != nil || reason != row.Reason {
				t.Errorf("TransitionReason(%q) = %q, %v; want %q", got, reason, err, row.Reason)
			}
		}
	}
	registration, err := states[native.TransferState(vectors.Registration.From)].Registration()
	if err != nil {
		t.Fatalf("the %s transfer's Registration = %v", vectors.Registration.From, err)
	}
	if raw, err := native.EncodeTransferRegistration(registration); err != nil || string(raw) != vectors.Registration.Value {
		t.Errorf("EncodeTransferRegistration = %s, %v; want %s", raw, err, vectors.Registration.Value)
	}
	if decoded, err := native.DecodeTransferRegistration([]byte(vectors.Registration.Value)); err != nil || !reflect.DeepEqual(decoded, registration) {
		t.Errorf("DecodeTransferRegistration = %+v, %v; want %+v", decoded, err, registration)
	}
	for _, row := range vectors.Registration.Refused {
		if registration, err := native.DecodeTransferRegistration([]byte(row.Value)); err == nil {
			t.Errorf("%s: DecodeTransferRegistration = %+v, want a refusal", row.Name, registration)
		}
	}
	for state, transfer := range states {
		if state != native.TransferOpen {
			if _, err := transfer.Registration(); err == nil {
				t.Errorf("a %s transfer gave a registration, want only an open one to", state)
			}
		}
	}
}
