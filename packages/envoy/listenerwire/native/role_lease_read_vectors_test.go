//go:build natslive

// The lease read vectors, packages/contracts/fixtures/envoy-native/role-lease-read.json, which
// src/envoy-native-roles.test.ts runs too.

package native_test

import (
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// Each valid read decodes to its fields and encodes back to its exact text; each refused read is
// refused, an unknown lease kind, holder state or serving side, a field of another lease kind,
// both or neither of client_instance_id and instance_missing, a field twice and every text but
// the encoder's among them; and the encoder refuses a read that sets a field its lease kind does
// not carry.
func TestRoleLeaseReadVectors(t *testing.T) {
	t.Parallel()
	var vectors struct {
		Reads []struct {
			Name    string `json:"name"`
			Read    string `json:"read"`
			Decoded *struct {
				Role             string             `json:"role"`
				Lease            native.LeaseKind   `json:"lease"`
				Holder           string             `json:"holder"`
				ClientInstanceID string             `json:"client_instance_id"`
				InstanceMissing  bool               `json:"instance_missing"`
				HolderState      native.HolderState `json:"holder_state"`
				HolderGeneration uint64             `json:"holder_generation"`
				HolderEpoch      uint64             `json:"holder_epoch"`
				ServingSide      native.ServingSide `json:"serving_side"`
			} `json:"decoded"`
			Refused bool `json:"refused"`
		} `json:"reads"`
	}
	readVectors(t, "role-lease-read", &vectors)
	atLeast(t, "lease reads", len(vectors.Reads), 52)
	for _, vector := range vectors.Reads {
		t.Run(vector.Name, func(t *testing.T) {
			read, err := native.DecodeRoleLeaseRead([]byte(vector.Read))
			if vector.Refused {
				if err == nil {
					t.Fatalf("taken as %+v, want refused", read)
				}
				return
			}
			if err != nil {
				t.Fatalf("DecodeRoleLeaseRead: %v", err)
			}
			if vector.Decoded == nil {
				t.Fatal("the vector is neither decoded nor refused")
			}
			want := native.RoleLeaseRead{
				Role:             vector.Decoded.Role,
				Lease:            vector.Decoded.Lease,
				Holder:           vector.Decoded.Holder,
				ClientInstanceID: vector.Decoded.ClientInstanceID,
				HolderState:      vector.Decoded.HolderState,
				HolderGeneration: vector.Decoded.HolderGeneration,
				HolderEpoch:      vector.Decoded.HolderEpoch,
				ServingSide:      vector.Decoded.ServingSide,
			}
			if read != want || read.InstanceMissing() != vector.Decoded.InstanceMissing {
				t.Fatalf("read = %+v (instance missing %t), want %+v (instance missing %t)", read, read.InstanceMissing(), want, vector.Decoded.InstanceMissing)
			}
			encoded, err := native.EncodeRoleLeaseRead(read)
			if err != nil || string(encoded) != vector.Read {
				t.Fatalf("encoded %s (%v), want %s", encoded, err, vector.Read)
			}
		})
	}
	const role = "legion-infra-controller"
	for name, bad := range map[string]native.RoleLeaseRead{
		"a vacant lease with a holder":               {Role: role, Lease: native.LeaseVacant, Holder: "ses_a", HolderGeneration: 2, HolderEpoch: 8, ServingSide: native.ServingRoleService},
		"a vacant lease with a client instance":      {Role: role, Lease: native.LeaseVacant, ClientInstanceID: "a", HolderGeneration: 2, HolderEpoch: 8, ServingSide: native.ServingRoleService},
		"no lease with an epoch pair":                {Role: role, Lease: native.LeaseNoLease, HolderGeneration: 2, HolderEpoch: 8},
		"a held lease whose holder is no session id": {Role: role, Lease: native.LeaseHeld, Holder: "ses.a", HolderState: native.HolderLive, ServingSide: native.ServingListener},
		"an unknown lease kind":                      {Role: role, Lease: "expired"},
	} {
		if raw, err := native.EncodeRoleLeaseRead(bad); err == nil {
			t.Errorf("EncodeRoleLeaseRead of %s = %s, want a refusal", name, raw)
		}
	}
}
