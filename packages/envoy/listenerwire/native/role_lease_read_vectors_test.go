//go:build natslive

// The lease read vectors, packages/contracts/fixtures/envoy-native/role-lease-read.json, which
// src/envoy-native-roles.test.ts runs too.

package native_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// Each valid lease read request decodes to its role mailbox and encodes back to its exact text;
// each refused request is refused, a missing or unknown field, a role or project
// RoleMailboxSubject refuses, a field twice and every text but the encoder's among them; and the
// encoder refuses a request the decoder refuses.
func TestRoleLeaseReadRequestVectors(t *testing.T) {
	t.Parallel()
	var vectors struct {
		Requests []struct {
			Name           string                       `json:"name"`
			Request        string                       `json:"request"`
			MailboxSubject string                       `json:"mailbox_subject"`
			Decoded        *native.RoleLeaseReadRequest `json:"decoded"`
			Refused        bool                         `json:"refused"`
		} `json:"requests"`
	}
	readVectors(t, "role-lease-read", &vectors)
	atLeast(t, "lease read requests", len(vectors.Requests), 25)
	for _, vector := range vectors.Requests {
		t.Run(vector.Name, func(t *testing.T) {
			request, err := native.DecodeRoleLeaseReadRequest([]byte(vector.Request))
			if vector.Refused {
				if err == nil {
					t.Fatalf("taken as %+v, want refused", request)
				}
				return
			}
			if err != nil {
				t.Fatalf("DecodeRoleLeaseReadRequest: %v", err)
			}
			if vector.Decoded == nil {
				t.Fatal("the vector is neither decoded nor refused")
			}
			if request != *vector.Decoded {
				t.Fatalf("request = %+v, want %+v", request, *vector.Decoded)
			}
			if subject, err := request.MailboxSubject(); err != nil || subject != vector.MailboxSubject {
				t.Fatalf("MailboxSubject = %q, %v; want %q", subject, err, vector.MailboxSubject)
			}
			encoded, err := native.EncodeRoleLeaseReadRequest(request)
			if err != nil || string(encoded) != vector.Request {
				t.Fatalf("encoded %s (%v), want %s", encoded, err, vector.Request)
			}
		})
	}
	for name, bad := range map[string]native.RoleLeaseReadRequest{
		"a project that is no project key": {Role: "legion-infra-controller", Project: "infra"},
		"a role holding a dot":             {Role: "a.b", Project: "INFRA"},
		"a role that is not UTF-8":         {Role: "\xff", Project: "INFRA"},
	} {
		if raw, err := native.EncodeRoleLeaseReadRequest(bad); err == nil {
			t.Errorf("EncodeRoleLeaseReadRequest of %s = %s, want a refusal", name, raw)
		}
	}
}

// Each valid read decodes to its fields and encodes back to its exact text; each refused read is
// refused, a missing or unknown result, holder state or serving side, a holder that is no object
// or holds a missing, unknown or malformed field (client_instance_id among them), a no_lease
// answer that carries a holder, an epoch pair or a serving side, a field twice and every text but
// the encoder's among them; and the encoder refuses a read that sets a field its result does not
// carry.
func TestRoleLeaseReadVectors(t *testing.T) {
	t.Parallel()
	var vectors struct {
		Reads []struct {
			Name    string `json:"name"`
			Read    string `json:"read"`
			Decoded *struct {
				Result native.LeaseResult `json:"result"`
				Holder *struct {
					Session          string             `json:"session"`
					ClientInstanceID string             `json:"client_instance_id"`
					HolderState      native.HolderState `json:"holder_state"`
				} `json:"holder"`
				HolderGeneration uint64             `json:"holder_generation"`
				HolderEpoch      uint64             `json:"holder_epoch"`
				ServingSide      native.ServingSide `json:"serving_side"`
			} `json:"decoded"`
			Refused bool `json:"refused"`
		} `json:"reads"`
	}
	readVectors(t, "role-lease-read", &vectors)
	atLeast(t, "lease reads", len(vectors.Reads), 63)
	for _, vector := range vectors.Reads {
		t.Run(vector.Name, func(t *testing.T) {
			read, err := native.DecodeRoleLeaseRead([]byte(vector.Read))
			if vector.Refused {
				if err == nil {
					t.Fatalf("taken as %+v (holder %+v), want refused", read, read.Holder)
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
				Result:           vector.Decoded.Result,
				HolderGeneration: vector.Decoded.HolderGeneration,
				HolderEpoch:      vector.Decoded.HolderEpoch,
				ServingSide:      vector.Decoded.ServingSide,
			}
			if h := vector.Decoded.Holder; h != nil {
				want.Holder = &native.RoleLeaseHolder{Session: h.Session, ClientInstanceID: h.ClientInstanceID, HolderState: h.HolderState}
			}
			if !read.Equal(want) {
				t.Fatalf("read = %+v (holder %+v), want %+v (holder %+v)", read, read.Holder, want, want.Holder)
			}
			encoded, err := native.EncodeRoleLeaseRead(read)
			if err != nil || string(encoded) != vector.Read {
				t.Fatalf("encoded %s (%v), want %s", encoded, err, vector.Read)
			}
		})
	}
	holder := &native.RoleLeaseHolder{Session: "ses_a", HolderState: native.HolderLive}
	for name, bad := range map[string]native.RoleLeaseRead{
		"no lease with a holder":             {Result: native.LeaseResultNoLease, Holder: holder},
		"no lease with an epoch pair":        {Result: native.LeaseResultNoLease, HolderGeneration: 2, HolderEpoch: 8},
		"no lease with a serving side":       {Result: native.LeaseResultNoLease, ServingSide: native.ServingRoleService},
		"a holder whose session is no id":    {Result: native.LeaseResultLease, Holder: &native.RoleLeaseHolder{Session: "ses.a", HolderState: native.HolderLive}, ServingSide: native.ServingListener},
		"a client instance id past 64":       {Result: native.LeaseResultLease, Holder: &native.RoleLeaseHolder{Session: "ses_a", ClientInstanceID: strings.Repeat("a", native.PresenceClientInstanceIDMaxBytes+1), HolderState: native.HolderLive}, ServingSide: native.ServingListener},
		"a holder with no holder state":      {Result: native.LeaseResultLease, Holder: &native.RoleLeaseHolder{Session: "ses_a"}, ServingSide: native.ServingListener},
		"a vacant lease with no side":        {Result: native.LeaseResultLease, HolderGeneration: 2, HolderEpoch: 8},
		"an unknown result":                  {Result: "expired"},
		"an epoch past the largest JSON one": {Result: native.LeaseResultLease, HolderEpoch: native.JSONSequenceMax + 1, ServingSide: native.ServingListener},
	} {
		if raw, err := native.EncodeRoleLeaseRead(bad); err == nil {
			t.Errorf("EncodeRoleLeaseRead of %s = %s, want a refusal", name, raw)
		}
	}
	// A holder whose connections sent no instance id is a holder of its own, with an empty id.
	empty := native.RoleLeaseRead{Result: native.LeaseResultLease, Holder: &native.RoleLeaseHolder{Session: "ses_b", HolderState: native.HolderUnresponsive}, HolderGeneration: 1, HolderEpoch: 3, ServingSide: native.ServingListener}
	const text = `{"protocol":1,"result":"lease","holder":{"session":"ses_b","client_instance_id":"","holder_state":"unresponsive"},"holder_generation":1,"holder_epoch":3,"serving_side":"listener"}`
	if raw, err := native.EncodeRoleLeaseRead(empty); err != nil || string(raw) != text {
		t.Fatalf("EncodeRoleLeaseRead of an empty-id holder = %s, %v; want %s", raw, err, text)
	}
}
