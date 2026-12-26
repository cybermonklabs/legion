package native_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

func TestRoleServiceCompletionEvidence(t *testing.T) {
	t.Parallel()
	vectors := roleServiceFixture(t)
	action, err := native.DecodeRoleExecuteRequest(vectors.Action)
	if err != nil {
		t.Fatal(err)
	}
	ceiling := native.CanonicalScope{Scope: "all"}
	stored := &native.RoleExecutionCopy{
		StreamID:  "0123456789abcdef0123456789abcdef",
		Sequence:  7,
		StoredAt:  action.CreatedAt.Add(time.Second),
		KeepUntil: action.CreatedAt.Add(72*time.Hour + time.Second),
	}
	binding, err := rolelease.EncodeFenceBinding(rolelease.FenceBinding{
		Digest: action.PublicationDigest,
		Kind:   rolelease.BindingRepeat,
		Copy: &rolelease.StoredCopy{
			StreamID:  stored.StreamID,
			Sequence:  stored.Sequence,
			StoredAt:  stored.StoredAt,
			KeepUntil: stored.KeepUntil,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, evidence := range []native.RoleCompletionRequest{
		{Outcome: "own_copy", Copy: stored, DuplicateAt: action.CreatedAt.Add(2 * time.Second)},
		{Outcome: "binding", Binding: binding},
		{Outcome: "preempt", Nonce: "0123456789abcdef0123456789abcdef"},
		{Outcome: "uncertain"},
		{Outcome: "not_sent"},
		{Outcome: "no_responders"},
		{Outcome: "uncaptured_subject"},
		{Outcome: "turn_refused"},
	} {
		t.Run(evidence.Outcome, func(t *testing.T) {
			t.Parallel()
			evidence.Action = action
			evidence.Authority = native.RoleRequestAuthority{Ceiling: &ceiling}
			body, err := native.EncodeRoleCompletionRequest(evidence)
			if err != nil {
				t.Fatal(err)
			}
			got, err := native.DecodeRoleCompletionRequest(body)
			if err != nil {
				t.Fatal(err)
			}
			if !native.RoleExecuteIdentityEqual(got.Action, action) || got.Outcome != evidence.Outcome {
				t.Fatalf("completion changed identity: %+v", got)
			}
			if evidence.Binding != nil && !bytes.Equal(got.Binding, binding) {
				t.Error("core binding bytes changed")
			}
			if got.Copy != nil && *got.Copy != *stored {
				t.Errorf("copy = %+v", got.Copy)
			}
		})
	}
	for _, bad := range []native.RoleCompletionRequest{
		{Action: action, Outcome: "uncertain", Copy: stored},
		{Action: action, Outcome: "preempt", Nonce: "short"},
		{Action: action, Outcome: "binding", Binding: []byte(`{"digest":"` + strings.Repeat("0", 64) + `"}`)},
	} {
		bad.Authority = native.RoleRequestAuthority{Ceiling: &ceiling}
		if _, err := native.EncodeRoleCompletionRequest(bad); err == nil {
			t.Errorf("invalid %s completion encoded", bad.Outcome)
		}
	}
}

func TestRoleServiceExecuteClaimKeyParity(t *testing.T) {
	t.Parallel()
	vectors := roleServiceFixture(t)
	base, err := native.DecodeRoleExecuteRequest(vectors.Action)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		project string
		role    string
		wantOK  bool
	}{
		{"INFRA", "INFRA.controller", true},
		{"INFRA", "legion-infra-controller", true},
		{"_", "controller", true},
		{"INFRA", "controller", false},
		{"INFRA", "INFRA.legion-infra-controller", false},
		{"INFRA", "LEGION.controller", false},
		{"INFRA", "INFRA.legion-other-worker", false},
		{"_", "_.controller", false},
		{"_", "legion-infra-controller", false},
		{"INFRA", "INFRA.Controller", false},
		{"INFRA", "INFRA.a.b", false},
	} {
		action := base
		action.Project, action.Role = row.project, row.role
		_, encodeErr := native.EncodeRoleExecuteRequest(action)
		claim, claimErr := contracts.RoleClaimOf(row.role)
		_, leaseErr := rolelease.LeaseKey(1, row.role)
		coreOK := claimErr == nil && claim.Key == row.role && claim.Project == row.project && leaseErr == nil
		if coreOK != row.wantOK {
			t.Fatalf("%s/%s: core parity = %t, want %t", row.project, row.role, coreOK, row.wantOK)
		}
		if (encodeErr == nil) != coreOK {
			t.Errorf("%s/%s: execute accepted = %t (err %v), core accepted = %t", row.project, row.role, encodeErr == nil, encodeErr, coreOK)
		}
	}
}

func TestRoleServiceRejectsMutatedAction(t *testing.T) {
	t.Parallel()
	vectors := roleServiceFixture(t)
	for _, change := range []map[string]any{
		{"generation": 2},
		{"msg_id": "other"},
		{"publication_digest": strings.Repeat("0", 64)},
		{"deadline": "2026-12-29T00:00:00Z"},
		{"target": "notifications.*"},
		{"holder": map[string]any{}},
		{"id_form": "legacy"},
		{"role": "controller"},
		{"extra": true},
	} {
		var action map[string]any
		if err := json.Unmarshal(vectors.Action, &action); err != nil {
			t.Fatal(err)
		}
		for key, value := range change {
			action[key] = value
		}
		body, err := json.Marshal(action)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := native.DecodeRoleExecuteRequest(body); err == nil {
			t.Errorf("mutated action accepted: %v", change)
		}
	}
}

func TestRoleServiceSendRequestPreservesEnvelope(t *testing.T) {
	t.Parallel()
	vectors := roleServiceFixture(t)
	request := native.RoleSendRequest{
		PublicationID: "publication-a",
		Role:          "controller",
		Project:       "INFRA",
		Envelope:      []byte(vectors.Envelope),
		DeliveryMode:  "ordinary",
		Authority:     native.RoleRequestAuthority{Scope: &vectors.Scope},
	}
	body, err := native.EncodeRoleSendRequest(request)
	if err != nil {
		t.Fatal(err)
	}
	got, err := native.DecodeRoleSendRequest(body)
	if err != nil || !bytes.Equal(got.Envelope, request.Envelope) {
		t.Fatalf("envelope changed: %s, %v", got.Envelope, err)
	}
	request.Envelope = []byte(`{}`)
	if _, err := native.EncodeRoleSendRequest(request); err == nil {
		t.Error("malformed envelope encoded")
	}
}

func TestRoleEnvelopeAdditiveFields(t *testing.T) {
	t.Parallel()
	vectors := roleServiceFixture(t)
	for _, readState := range []string{"", "unknown", "future-state"} {
		var fields map[string]any
		if err := json.Unmarshal([]byte(vectors.Envelope), &fields); err != nil {
			t.Fatal(err)
		}
		fields["holder_generation"], fields["holder_epoch"], fields["read_state"] = 0, 9, readState
		body, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		item, err := listenerwire.DecodeEnvelope(body)
		if err != nil {
			t.Fatal(err)
		}
		carried, err := json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
		var decoded map[string]any
		if err := json.Unmarshal(carried, &decoded); err != nil {
			t.Fatal(err)
		}
		if decoded["holder_generation"] != float64(0) || decoded["holder_epoch"] != float64(9) || decoded["read_state"] != readState {
			t.Fatalf("additive fields changed: %s", carried)
		}
	}
}
