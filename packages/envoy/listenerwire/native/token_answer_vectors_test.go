//go:build natslive

// The token answer vectors, packages/contracts/fixtures/envoy-native/token-answer.json, which
// src/envoy-native-token.test.ts runs too.

package native_test

import (
	"reflect"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// Each valid answer decodes to its fields and encodes back to its exact text, and an answer with a
// session names the context id it gives that session, which is the one context.json gives the
// same session, scope, read_only, projects, owner and binding generation, whatever its
// approve_only; each refused answer is refused, an unsorted project list, a project named twice, a
// field twice, a missing or malformed approve_only, a missing binding_generation, an owner of ""
// and every text but the encoder's among them; and the encoder refuses an answer the decoder
// refuses.
func TestTokenAnswerVectors(t *testing.T) {
	t.Parallel()
	var vectors struct {
		Answers []struct {
			Name    string `json:"name"`
			Answer  string `json:"answer"`
			Decoded *struct {
				AdmissionProfile        string   `json:"admission_profile"`
				AdmissionProfileVersion string   `json:"admission_profile_version"`
				Scope                   string   `json:"scope"`
				ReadOnly                bool     `json:"read_only"`
				ApproveOnly             bool     `json:"approve_only"`
				Projects                []string `json:"projects"`
				Owner                   string   `json:"owner"`
				BindingGeneration       uint64   `json:"binding_generation"`
			} `json:"decoded"`
			SID     string `json:"sid"`
			Ctx     string `json:"ctx"`
			Refused bool   `json:"refused"`
		} `json:"answers"`
	}
	var contexts struct {
		Vectors []contextVector `json:"vectors"`
	}
	readVectors(t, "token-answer", &vectors)
	readVectors(t, "context", &contexts)
	atLeast(t, "token answers", len(vectors.Answers), 67)
	withSession := 0
	for _, vector := range vectors.Answers {
		if vector.SID != "" {
			withSession++
		}
		t.Run(vector.Name, func(t *testing.T) {
			answer, err := native.DecodeTokenAnswer([]byte(vector.Answer))
			if vector.Refused {
				if err == nil {
					t.Fatalf("taken as %+v, want refused", answer)
				}
				return
			}
			if err != nil {
				t.Fatalf("DecodeTokenAnswer: %v", err)
			}
			if vector.Decoded == nil {
				t.Fatal("the vector is neither decoded nor refused")
			}
			want := native.TokenAnswer{
				AdmissionProfile:        vector.Decoded.AdmissionProfile,
				AdmissionProfileVersion: vector.Decoded.AdmissionProfileVersion,
				Scope:                   vector.Decoded.Scope,
				ReadOnly:                vector.Decoded.ReadOnly,
				ApproveOnly:             vector.Decoded.ApproveOnly,
				Projects:                vector.Decoded.Projects,
				Owner:                   vector.Decoded.Owner,
				BindingGeneration:       vector.Decoded.BindingGeneration,
			}
			if !reflect.DeepEqual(answer, want) {
				t.Fatalf("answer = %+v, want %+v", answer, want)
			}
			encoded, err := native.EncodeTokenAnswer(answer)
			if err != nil || string(encoded) != vector.Answer {
				t.Fatalf("encoded %s (%v), want %s", encoded, err, vector.Answer)
			}
			if vector.SID == "" {
				return
			}
			found := false
			for _, row := range contexts.Vectors {
				if row.SID == vector.SID && row.Scope == answer.Scope && row.ReadOnly == answer.ReadOnly && slices.Equal(row.Projects, answer.Projects) && row.Owner == answer.Owner && row.BindingGeneration.String() == strconv.FormatUint(answer.BindingGeneration, 10) {
					found = true
					if row.Ctx != vector.Ctx {
						t.Fatalf("context.json gives %s, the vector %s", row.Ctx, vector.Ctx)
					}
				}
			}
			if !found {
				t.Fatalf("context.json holds no vector of session %s and this answer", vector.SID)
			}
			if ctx, err := answer.ContextID(vector.SID); err != nil || ctx != vector.Ctx {
				t.Fatalf("ContextID(%q) = %q, %v; want %q", vector.SID, ctx, err, vector.Ctx)
			}
		})
	}
	atLeast(t, "token answers with a session", withSession, 8)
	answer := native.TokenAnswer{AdmissionProfile: "native", AdmissionProfileVersion: "1", Scope: "projects", Projects: []string{"INFRA", "LEGION"}}
	for name, projects := range map[string][]string{
		"projects out of bytewise order": {"LEGION", "INFRA"},
		"a project named twice":          {"INFRA", "INFRA"},
		"a lowercase project":            {"infra"},
	} {
		bad := answer
		bad.Projects = projects
		if raw, err := native.EncodeTokenAnswer(bad); err == nil {
			t.Errorf("EncodeTokenAnswer of %s = %s, want a refusal", name, raw)
		}
	}
	bad := answer
	bad.Scope = "person approve"
	if raw, err := native.EncodeTokenAnswer(bad); err == nil {
		t.Errorf("EncodeTokenAnswer of a scope of two words = %s, want a refusal", raw)
	}
	bad = answer
	bad.Owner = "Legion-infra"
	if raw, err := native.EncodeTokenAnswer(bad); err == nil {
		t.Errorf("EncodeTokenAnswer of an owner with an upper-case letter = %s, want a refusal", raw)
	}
	bad = answer
	bad.BindingGeneration = native.JSONSequenceMax + 1
	if raw, err := native.EncodeTokenAnswer(bad); err == nil {
		t.Errorf("EncodeTokenAnswer of binding generation 2^53 = %s, want a refusal", raw)
	}
}
