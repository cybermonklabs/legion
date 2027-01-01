//go:build natslive

package native_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type tokenAnswerVector struct {
	Name    string `json:"name"`
	Answer  string `json:"answer"`
	Decoded *struct {
		Scope             string   `json:"scope"`
		ReadOnly          bool     `json:"read_only"`
		ApproveOnly       bool     `json:"approve_only"`
		Projects          []string `json:"projects"`
		Owner             string   `json:"owner"`
		BindingGeneration uint64   `json:"binding_generation"`
		OnBehalfOf        string   `json:"on_behalf_of"`
		Member            string   `json:"member"`
	} `json:"decoded"`
	SID     string `json:"sid"`
	Ctx     string `json:"ctx"`
	Refused bool   `json:"refused"`
}

func (v tokenAnswerVector) want(t *testing.T) native.TokenAnswer {
	t.Helper()
	if v.Decoded == nil {
		t.Fatal("the vector is neither decoded nor refused")
	}
	return native.TokenAnswer(*v.Decoded)
}

func TestTokenAnswerVectors(t *testing.T) {
	t.Parallel()
	var vectors struct {
		Answers []tokenAnswerVector `json:"answers"`
	}
	var contexts struct {
		Vectors []contextVector `json:"vectors"`
	}
	readVectors(t, "token-answer", &vectors)
	readVectors(t, "context", &contexts)
	for _, vector := range vectors.Answers {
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
			if want := vector.want(t); !reflect.DeepEqual(answer, want) {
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
				if row.SID == vector.SID && row.Scope == answer.Scope && row.ReadOnly == answer.ReadOnly && slices.Equal(row.Projects, answer.Projects) && row.Owner == answer.Owner && row.BindingGeneration.String() == strconv.FormatUint(answer.BindingGeneration, 10) && row.OnBehalfOf == answer.OnBehalfOf && row.Member == answer.Member {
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
	answer := native.TokenAnswer{Scope: "projects", Projects: []string{"INFRA", "LEGION"}, OnBehalfOf: "person:alex@example.com"}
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
	for _, member := range []string{"Full", "restricted"} {
		bad = answer
		bad.Member = member
		if raw, err := native.EncodeTokenAnswer(bad); err == nil {
			t.Errorf("EncodeTokenAnswer of member %q = %s, want a refusal", member, raw)
		}
	}
	for _, text := range []string{"", "person:alex example", "person:al\u00e9x@example.com", "person:\xff", "person:" + strings.Repeat("a", 506)} {
		bad = answer
		bad.OnBehalfOf = text
		raw, err := native.EncodeTokenAnswer(bad)
		if err == nil {
			t.Errorf("EncodeTokenAnswer of on_behalf_of %q = %s, want a refusal", text, raw)
		} else if text != "" && strings.Contains(err.Error(), text) {
			t.Errorf("the refusal %q quotes the on_behalf_of that it refuses", err)
		}
	}
}

func TestTheAuthorityInAnAnswerToASignInIsReadByItsValues(t *testing.T) {
	t.Parallel()
	var vectors struct {
		Answers []tokenAnswerVector `json:"sign_in_answers"`
	}
	readVectors(t, "token-answer", &vectors)
	for _, vector := range vectors.Answers {
		t.Run(vector.Name, func(t *testing.T) {
			var answer struct {
				Authority json.RawMessage `json:"authority"`
			}
			var authority native.TokenAnswer
			err := json.Unmarshal([]byte(vector.Answer), &answer)
			if err == nil {
				err = json.Unmarshal(answer.Authority, &authority)
			}
			if vector.Refused {
				if err == nil {
					t.Fatalf("taken as %+v, want refused", authority)
				}
				return
			}
			if want := vector.want(t); err != nil || !reflect.DeepEqual(authority, want) {
				t.Fatalf("authority = %+v, %v; want %+v", authority, err, want)
			}
			if ctx, err := authority.ContextID(vector.SID); err != nil || ctx != vector.Ctx {
				t.Fatalf("ContextID(%q) = %q, %v; want %q", vector.SID, ctx, err, vector.Ctx)
			}
			if !strings.HasPrefix(vector.Name, "a name with") {
				return
			}
			if written, err := json.Marshal(authority); err != nil || string(written) != string(answer.Authority) {
				t.Fatalf("Go's JSON writer writes %s, %v; the vector holds %s", written, err, answer.Authority)
			}
		})
	}
}
