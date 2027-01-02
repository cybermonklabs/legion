package changeplan

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going"
)

func TestReviewAFurtherChangeThatIsLikelierThanNothingMoreIsNotDroppedWithoutAWord(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		odds map[string]float64
	}{
		{"control: as likely as nothing more", map[string]float64{none: 0.5, changeIssue: 0.5}},
		{"1.38 times as likely as nothing more", map[string]float64{none: 0.42, changeIssue: 0.58}},
		{"1.47 times as likely as nothing more", map[string]float64{none: 0.405, changeIssue: 0.595}},
		{"control: 1.56 times as likely", map[string]float64{none: 0.39, changeIssue: 0.61}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := hearing(commenting("op:status"), `{"body":"`+commentSaid+`"}`)
			source.choices["route"], source.choices["status:DEMO-1"] = postComment, "done"
			source.odds = map[string]map[string]float64{"change:2": tc.odds}
			outcome, got := plannedChosen(t, source, Request{Words: "comment that it shipped on Monday", Page: going.Page{Issue: "DEMO-1", Project: "DEMO"}})
			said := strings.Join(*source.notes, "\n") + outcome.Question
			if len(got) != 2 && !strings.Contains(said, "Should I also") {
				t.Errorf("the plan is %s, and nothing asks about the further change (%q); want its row or a question", got, said)
			}
		})
	}
}
