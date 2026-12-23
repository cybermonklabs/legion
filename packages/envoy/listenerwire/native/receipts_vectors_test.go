//go:build natslive

package native_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// TestRoleReceiptAnswerVectors decodes the committed role receipt answers: success with the
// project's current position 30 for a new commit of receipt 30, success with the current position
// 40 for a same-pair resend of receipt 30, retry with its Retry-After interval, old-pair and
// old-holder refusals when the project's position is already 40, and answers the library must not
// act on, one that is not UTF-8 among them. A success keeps the project's position, never the
// receipt's sequence, a refusal stays a refusal whatever the covered sequence, and each answer
// encodes back to its committed bytes.
func TestRoleReceiptAnswerVectors(t *testing.T) {
	var vectors struct {
		Answers []struct {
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
			Refused bool        `json:"refused"`
			Splice  *byteSplice `json:"splice"`
		} `json:"answers"`
	}
	readVectors(t, "receipts", &vectors)
	atLeast(t, "answers", len(vectors.Answers), 27)
	for _, vector := range vectors.Answers {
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

// TestJSONNestedPastTheDecoderDepth: encoding/json refuses a value nested more than 10000 levels
// deep, so DecodeRoleReceiptAnswer and DecodeCatchupGap read an unknown member nested 9999 deep and
// refuse one nested 10000 deep. The TypeScript twins answer the same (envoy-native-receipts.test.ts).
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
