package itemblocks

import (
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestDecisionBlocksAreReadAsCheckReadsThem(t *testing.T) {
	t.Parallel()
	const ask = ":::ask{urgency=\"med\"}\nWhich transport?\n\n- A: first\n- B: second\n:::"
	const headings = pmdoc.MaxDocumentElements/4 + 1
	for _, row := range []struct {
		name string
		body string
		want bool
	}{
		{"plain ask", ask, true},
		{"lone carriage return ask", strings.ReplaceAll(ask, "\n", "\r"), true},
		{"source BOM before fence", "\ufeff~~~\n\n" + ask + "\n\n~~~", false},
		{"reader BOM before ask", "\ufeff" + ask, true},
		{"lone carriage return", "prose\r\r" + strings.ReplaceAll(ask, "\n", "\r"), true},
		{"fenced example", "~~~\n\n" + ask + "\n\n~~~", false},
		{"element fallback", strings.Repeat("# a\n\n", headings) + ask, true},
		{"marked element fallback", "\ufeff" + strings.Repeat("# a\n\n", headings) + ask, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			var ordinary, decision *DecisionBlock
			ordinaryErr := Check(t.Context(), nil, "body", row.body)
			decisionErr := CheckDecisionBlocks(t.Context(), nil, "body", row.body)
			if got := errors.As(ordinaryErr, &ordinary); got != row.want {
				t.Fatalf("ordinary decision = %v (%v), want %v", got, ordinaryErr, row.want)
			}
			if got := errors.As(decisionErr, &decision); got != row.want {
				t.Fatalf("decision-only = %v (%v), want %v", got, decisionErr, row.want)
			}
			if !row.want {
				return
			}
			if *ordinary != *decision {
				t.Fatalf("decision-only = %#v, ordinary = %#v", decision, ordinary)
			}
			pastUnits := row.body + "\n\n" + strings.Repeat("x", 32001)
			if err := CheckDecisionBlocks(t.Context(), nil, "body", pastUnits); !errors.As(err, &decision) {
				t.Fatalf("decision past the unit bound = %v, want DecisionBlock", err)
			}
		})
	}
	t.Run("lone carriage return element fallback", func(t *testing.T) {
		body := strings.ReplaceAll(strings.Repeat("# a\n\n", headings)+ask, "\n", "\r")
		var decision *DecisionBlock
		if err := CheckDecisionBlocks(t.Context(), nil, "body", body); !errors.As(err, &decision) || decision.Field != "body" || decision.Position != headings+1 || decision.Type != "ask" {
			t.Fatalf("decision-only check = %v, want ask at block %d", err, headings+1)
		}
	})
}
