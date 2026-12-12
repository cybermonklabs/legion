//go:build natslive

// The role receipt request vectors, packages/contracts/fixtures/envoy-native/role-receipt-request.json,
// which src/envoy-native-roles.test.ts runs too.

package native_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// Each valid request decodes to its fields and its role mailbox and encodes back to its exact
// text; each refused request is refused, a missing field, a number past its bound or not written
// as digits, a role or project RoleMailboxSubject refuses, a refusal that is empty, holds an
// unknown field, a reason that is no word or a detail that is empty, past its bound or holds a
// control character, a field twice and every text but the encoder's among them; and the encoder
// refuses a request the decoder refuses.
func TestRoleReceiptRequestVectors(t *testing.T) {
	t.Parallel()
	var vectors struct {
		Requests []struct {
			Name           string `json:"name"`
			Request        string `json:"request"`
			MailboxSubject string `json:"mailbox_subject"`
			Decoded        *struct {
				Role             string                     `json:"role"`
				Project          string                     `json:"project"`
				ReceiptSeq       uint64                     `json:"receipt_seq"`
				HolderGeneration uint64                     `json:"holder_generation"`
				HolderEpoch      uint64                     `json:"holder_epoch"`
				Refusal          *native.RoleReceiptRefusal `json:"refusal"`
			} `json:"decoded"`
			Refused bool `json:"refused"`
		} `json:"requests"`
	}
	readVectors(t, "role-receipt-request", &vectors)
	atLeast(t, "role receipt requests", len(vectors.Requests), 66)
	for _, vector := range vectors.Requests {
		t.Run(vector.Name, func(t *testing.T) {
			request, err := native.DecodeRoleReceiptRequest([]byte(vector.Request))
			if vector.Refused {
				if err == nil {
					t.Fatalf("taken as %+v (refusal %+v), want refused", request, request.Refusal)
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
				Refusal:          vector.Decoded.Refusal,
			}
			if !request.Equal(want) {
				t.Fatalf("request = %+v (refusal %+v), want %+v (refusal %+v)", request, request.Refusal, want, want.Refusal)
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
	refused := func(reason, detail string) native.RoleReceiptRequest {
		return native.RoleReceiptRequest{Role: role, Project: "INFRA", ReceiptSeq: 31, HolderGeneration: 2, HolderEpoch: 7, Refusal: &native.RoleReceiptRefusal{Reason: reason, Detail: detail}}
	}
	for name, bad := range map[string]native.RoleReceiptRequest{
		"a receipt_seq of 0":                      {Role: role, Project: "INFRA", HolderGeneration: 2, HolderEpoch: 7},
		"an epoch past the largest JSON sequence": {Role: role, Project: "INFRA", ReceiptSeq: 30, HolderGeneration: 2, HolderEpoch: native.JSONSequenceMax + 1},
		"a project that is no project key":        {Role: role, Project: "infra", ReceiptSeq: 30, HolderGeneration: 2, HolderEpoch: 7},
		"a role that is not UTF-8":                {Role: "\xff", Project: "INFRA", ReceiptSeq: 30, HolderGeneration: 2, HolderEpoch: 7},
		"an empty reason":                         refused("", "other_session"),
		"a reason that is no word":                refused("Agent", ""),
		"a reason past its bound":                 refused("r"+strings.Repeat("e", native.RoleReceiptRefusalReasonMaxBytes), ""),
		"a detail holding a control character":    refused(native.AgentInputRefused, "a\x01b"),
		"a detail that is not UTF-8":              refused(native.AgentInputRefused, "\xff"),
		"a detail past its bound":                 refused(native.AgentInputRefused, strings.Repeat("é", native.RoleReceiptRefusalDetailMaxBytes/2)+"a"),
	} {
		if raw, err := native.EncodeRoleReceiptRequest(bad); err == nil {
			t.Errorf("EncodeRoleReceiptRequest of %s = %s, want a refusal", name, raw)
		}
	}
	// A handled receipt's text is the one it had before a receipt could carry a refusal.
	handled := native.RoleReceiptRequest{Role: role, Project: "INFRA", ReceiptSeq: 30, HolderGeneration: 2, HolderEpoch: 7}
	const text = `{"protocol":1,"role":"legion-infra-controller","project":"INFRA","receipt_seq":30,"holder_generation":2,"holder_epoch":7}`
	if raw, err := native.EncodeRoleReceiptRequest(handled); err != nil || string(raw) != text {
		t.Fatalf("EncodeRoleReceiptRequest of a handled receipt = %s, %v; want %s", raw, err, text)
	}
}
