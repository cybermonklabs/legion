package wordrecords

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
)

func TestTheRecordsClassifierClearsWordsForNonWordVerdicts(t *testing.T) {
	t.Parallel()
	for _, category := range []string{AgentQuestion, None} {
		t.Run(category, func(t *testing.T) {
			stand := modeltest.New(t, modeltest.Rule{Reply: modeltest.Reply{Text: `{"verdict":"` + category + `","words":["misleading reader word"]}`}})
			verdict, err := recordsModel(stand).Classify(t.Context(), Input(Text{}, "", Text{Kind: "comment", Text: "A test-owned input marker."}))
			if err != nil {
				t.Fatal(err)
			}
			if verdict.Model != "stand-in-records" || verdict.Verdict != category {
				t.Fatalf("verdict = %+v", verdict)
			}
			if verdict.Words == nil || len(verdict.Words) != 0 {
				t.Fatalf("words = %#v, want a non-nil empty slice for %s", verdict.Words, category)
			}
		})
	}
}
