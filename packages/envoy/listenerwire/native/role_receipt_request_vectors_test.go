//go:build natslive

// The role receipt request vectors, packages/contracts/fixtures/envoy-native/role-receipt-request.json,
// which src/envoy-native-roles.test.ts runs too.

package native_test

import (
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// Each valid request decodes to its fields and its role mailbox and encodes back to its exact
// text; each refused request is refused, a missing field, a number past its bound or not written
// as digits, a role or project RoleMailboxSubject refuses, a field twice and every text but the
// encoder's among them; and the encoder refuses a request the decoder refuses.
func TestRoleReceiptRequestVectors(t *testing.T) {
	t.Parallel()
	var vectors struct {
		Requests []struct {
			Name           string `json:"name"`
			Request        string `json:"request"`
			MailboxSubject string `json:"mailbox_subject"`
			Decoded        *struct {
				Role             string `json:"role"`
				Project          string `json:"project"`
				ReceiptSeq       uint64 `json:"receipt_seq"`
				HolderGeneration uint64 `json:"holder_generation"`
				HolderEpoch      uint64 `json:"holder_epoch"`
			} `json:"decoded"`
			Refused bool `json:"refused"`
		} `json:"requests"`
	}
	readVectors(t, "role-receipt-request", &vectors)
	atLeast(t, "role receipt requests", len(vectors.Requests), 41)
	for _, vector := range vectors.Requests {
		t.Run(vector.Name, func(t *testing.T) {
			request, err := native.DecodeRoleReceiptRequest([]byte(vector.Request))
			if vector.Refused {
				if err == nil {
					t.Fatalf("taken as %+v, want refused", request)
				}
				return
			}
			if err != nil {
				t.Fatalf("DecodeRoleReceiptRequest: %v", err)
			}
			if vector.Decoded == nil {
				t.Fatal("the vector is neither decoded nor refused")
			}
			want := native.RoleReceiptRequest{
				Role:             vector.Decoded.Role,
				Project:          vector.Decoded.Project,
				ReceiptSeq:       vector.Decoded.ReceiptSeq,
				HolderGeneration: vector.Decoded.HolderGeneration,
				HolderEpoch:      vector.Decoded.HolderEpoch,
			}
			if request != want {
				t.Fatalf("request = %+v, want %+v", request, want)
			}
			if subject, err := request.MailboxSubject(); err != nil || subject != vector.MailboxSubject {
				t.Fatalf("MailboxSubject = %q, %v; want %q", subject, err, vector.MailboxSubject)
			}
			encoded, err := native.EncodeRoleReceiptRequest(request)
			if err != nil || string(encoded) != vector.Request {
				t.Fatalf("encoded %s (%v), want %s", encoded, err, vector.Request)
			}
		})
	}
	const role = "legion-infra-controller"
	for name, bad := range map[string]native.RoleReceiptRequest{
		"a receipt_seq of 0":                      {Role: role, Project: "INFRA", HolderGeneration: 2, HolderEpoch: 7},
		"an epoch past the largest JSON sequence": {Role: role, Project: "INFRA", ReceiptSeq: 30, HolderGeneration: 2, HolderEpoch: native.JSONSequenceMax + 1},
		"a project that is no project key":        {Role: role, Project: "infra", ReceiptSeq: 30, HolderGeneration: 2, HolderEpoch: 7},
		"a role that is not UTF-8":                {Role: "\xff", Project: "INFRA", ReceiptSeq: 30, HolderGeneration: 2, HolderEpoch: 7},
	} {
		if raw, err := native.EncodeRoleReceiptRequest(bad); err == nil {
			t.Errorf("EncodeRoleReceiptRequest of %s = %s, want a refusal", name, raw)
		}
	}
}
