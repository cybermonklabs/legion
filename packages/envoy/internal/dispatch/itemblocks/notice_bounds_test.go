package itemblocks

import (
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestMeasuredBodiesKeepSubmittedDecisionChecks(t *testing.T) {
	t.Parallel()
	const ask = ":::ask{urgency=\"med\"}\nWhich transport?\n\n- A: first\n- B: second\n:::"
	for _, body := range []string{ask, "\ufeff" + ask, strings.ReplaceAll(ask, "\n", "\r")} {
		var decision *DecisionBlock
		if err := CheckDecisionBlocks("body", body); !errors.As(err, &decision) {
			t.Errorf("decision-only check = %v, want DecisionBlock", err)
		}
		if err := CheckMeasured("body", "measured prose", body); !errors.As(err, &decision) {
			t.Errorf("measured check = %v, want submitted DecisionBlock", err)
		}
	}
	if err := CheckMeasured("body", "ordinary", strings.Repeat("x", 32001)); err != nil {
		t.Fatalf("generated source growth = %v, want measured bounds", err)
	}
	if err := CheckMeasured("body", ask, "ordinary"); err != nil {
		t.Fatalf("measured decision syntax = %v, want submitted semantics only", err)
	}
	var cap *CapExceeded
	if err := CheckMeasured("body", strings.Repeat("x", 32001), "ordinary"); !errors.As(err, &cap) {
		t.Fatalf("measured growth = %v, want CapExceeded", err)
	}
	var count *CountExceeded
	if err := CheckMeasured("body", strings.Repeat("x\n\n", 32769), ask); !errors.As(err, &count) {
		t.Fatalf("count precedence = %v, want CountExceeded", err)
	}
	t.Run("submitted decision past the element budget", func(t *testing.T) {
		const headings = pmdoc.MaxDocumentElements/4 + 1
		body := strings.Repeat("# a\n\n", headings) + ask
		if _, err := pmdoc.Parse(body); !errors.Is(err, pmdoc.ErrTooManyElements) {
			t.Fatalf("submitted parse = %v, want the element-budget refusal", err)
		}
		for _, submitted := range []string{body, "\ufeff" + body, strings.ReplaceAll(body, "\n", "\r")} {
			var decision *DecisionBlock
			err := CheckMeasured("body", "ordinary", submitted)
			if !errors.As(err, &decision) || decision.Field != "body" || decision.Position != headings+1 || decision.Type != "ask" {
				t.Errorf("measured check = %v, want submitted ask at block %d", err, headings+1)
			}
			if err := CheckDecisionBlocks("body", submitted); !errors.As(err, &decision) || decision.Position != headings+1 || decision.Type != "ask" {
				t.Errorf("decision-only check = %v, want submitted ask at block %d", err, headings+1)
			}
		}
	})
}
