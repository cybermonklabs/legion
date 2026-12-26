package itemblocks

import (
	"errors"
	"strings"
	"testing"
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
	var cap *CapExceeded
	if err := CheckMeasured("body", strings.Repeat("x", 32001), "ordinary"); !errors.As(err, &cap) {
		t.Fatalf("measured growth = %v, want CapExceeded", err)
	}
	var count *CountExceeded
	if err := CheckMeasured("body", strings.Repeat("x\n\n", 32769), ask); !errors.As(err, &count) {
		t.Fatalf("count precedence = %v, want CountExceeded", err)
	}
}
