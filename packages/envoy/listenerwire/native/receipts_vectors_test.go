//go:build natslive

package native_test

import (
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// TestRoleReceiptAnswerVectors decodes the committed role receipt answers: success with the
// project's current position 30 for a new commit of receipt 30, success with the current position
// 40 for a same-pair resend of receipt 30, retry with its Retry-After interval, old-pair and
// old-holder refusals when the project's position is already 40, and answers the library must not
// act on. A success keeps the project's position, never the receipt's sequence, a refusal stays a
// refusal whatever the covered sequence, and each answer encodes back to its committed bytes.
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
			Refused bool `json:"refused"`
		} `json:"answers"`
	}
	readDeliveryVectors(t, "receipts.json", &vectors)
	if len(vectors.Answers) < 21 {
		t.Fatalf("receipts.json holds %d answers, fewer than when this was written", len(vectors.Answers))
	}
	for _, vector := range vectors.Answers {
		t.Run(vector.Name, func(t *testing.T) {
			answer, err := native.DecodeRoleReceiptAnswer([]byte(vector.Answer))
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
				if answer.Position != 0 || vector.Context.ReceiptSeq >= vector.Context.ProjectPosition {
					t.Fatalf("a refusal names position %d, or its receipt %d is not below the position %d", answer.Position, vector.Context.ReceiptSeq, vector.Context.ProjectPosition)
				}
			}
		})
	}
}
