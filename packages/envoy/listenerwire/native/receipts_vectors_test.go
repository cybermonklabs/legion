//go:build natslive

package native_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
)

type receiptAnswerVector struct {
	Name    string `json:"name"`
	Answer  string `json:"answer"`
	Context *struct {
		ReceiptSeq      uint64 `json:"receipt_seq"`
		ProjectPosition uint64 `json:"project_position"`
	} `json:"context"`
	Decoded *struct {
		Outcome      string `json:"outcome"`
		ReceiptSeq   uint64 `json:"receipt_seq"`
		Position     uint64 `json:"position"`
		RetryAfterMs uint64 `json:"retry_after_ms"`
		Reason       string `json:"reason"`
	} `json:"decoded"`
	Hold          string      `json:"hold"`
	UnknownReason bool        `json:"unknown_reason"`
	Refused       bool        `json:"refused"`
	Splice        *byteSplice `json:"splice"`
}

func readReceiptAnswerVectors(t *testing.T) []receiptAnswerVector {
	t.Helper()
	var vectors struct {
		Answers []receiptAnswerVector `json:"answers"`
	}
	readVectors(t, "receipts", &vectors)
	atLeast(t, "answers", len(vectors.Answers), 44)
	return vectors.Answers
}

func TestRoleReceiptAnswerVectors(t *testing.T) {
	for _, vector := range readReceiptAnswerVectors(t) {
		t.Run(vector.Name, func(t *testing.T) {
			answer, err := native.DecodeRoleReceiptAnswer(spliced(vector.Answer, vector.Splice))
			if vector.Refused {
				if err == nil {
					t.Fatalf("taken as %+v, want refused", answer)
				}
				return
			}
			if err != nil {
				t.Fatalf("DecodeRoleReceiptAnswer: %v", err)
			}
			want := native.RoleReceiptAnswer{
				Outcome:      vector.Decoded.Outcome,
				ReceiptSeq:   vector.Decoded.ReceiptSeq,
				Position:     vector.Decoded.Position,
				RetryAfterMs: vector.Decoded.RetryAfterMs,
				Reason:       vector.Decoded.Reason,
			}
			if answer != want {
				t.Fatalf("answer = %+v, want %+v", answer, want)
			}
			hold := ""
			if answer.Outcome == native.ReceiptOutcomeRefused {
				hold = "keeps"
				if native.ReceiptRefusalEndsHold(answer.Reason) {
					hold = "ends"
				}
			}
			if vector.Hold != hold {
				t.Fatalf("the vector's hold is %q, and ReceiptRefusalEndsHold(%q) makes it %q", vector.Hold, answer.Reason, hold)
			}
			if vector.UnknownReason {
				return
			}
			encoded, err := native.EncodeRoleReceiptAnswer(answer)
			if err != nil || string(encoded) != vector.Answer {
				t.Fatalf("encoded %s (%v), want %s", encoded, err, vector.Answer)
			}
			if vector.Context == nil {
				return
			}
			switch answer.Outcome {
			case native.ReceiptOutcomeSuccess:
				if answer.Position != vector.Context.ProjectPosition {
					t.Fatalf("success position %d, want the project's current position %d, not the receipt's %d", answer.Position, vector.Context.ProjectPosition, vector.Context.ReceiptSeq)
				}
			case native.ReceiptOutcomeRefused:
				if vector.Context.ReceiptSeq >= vector.Context.ProjectPosition {
					t.Fatalf("a refusal's receipt %d is not below the project's position %d", vector.Context.ReceiptSeq, vector.Context.ProjectPosition)
				}
			}
		})
	}
}

func TestEncodeRoleReceiptAnswerRefusesAnUnknownReason(t *testing.T) {
	unknown := 0
	for _, vector := range readReceiptAnswerVectors(t) {
		if !vector.UnknownReason {
			continue
		}
		unknown++
		answer, err := native.DecodeRoleReceiptAnswer([]byte(vector.Answer))
		if err != nil || answer.Outcome != native.ReceiptOutcomeRefused {
			t.Fatalf("%s: decoded %+v (%v), want a refusal", vector.Name, answer, err)
		}
		if encoded, err := native.EncodeRoleReceiptAnswer(answer); err == nil || encoded != nil {
			t.Fatalf("%s: encoded %s, want the reason %q refused", vector.Name, encoded, answer.Reason)
		}
	}
	if unknown == 0 {
		t.Fatal("no vector holds a reason the encoder does not know")
	}
}

func TestJSONNestedPastTheDecoderDepth(t *testing.T) {
	nest := func(depth int) string { return strings.Repeat("[", depth) + strings.Repeat("]", depth) }
	answer := func(depth int) []byte {
		return []byte(`{"protocol":1,"outcome":"success","receipt_seq":1,"position":1,"x":` + nest(depth) + `}`)
	}
	gap := func(depth int) []byte { return []byte(`{"kind":"lost","first_seq":1,"x":` + nest(depth) + `}`) }
	if _, err := native.DecodeRoleReceiptAnswer(answer(9999)); err != nil {
		t.Fatalf("an answer nested 9999 deep: %v", err)
	}
	if _, err := native.DecodeRoleReceiptAnswer(answer(10000)); err == nil {
		t.Fatal("an answer nested 10000 deep was read")
	}
	if _, err := native.DecodeCatchupGap(gap(9999)); err != nil {
		t.Fatalf("a gap nested 9999 deep: %v", err)
	}
	if _, err := native.DecodeCatchupGap(gap(10000)); err == nil {
		t.Fatal("a gap nested 10000 deep was read")
	}
}
