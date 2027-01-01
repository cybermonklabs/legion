package legion

import "testing"

func TestAPlaceCountsEveryKeyTheLineNamesAsOneIssuesReadDoes(t *testing.T) {
	t.Parallel()
	admission := &Admission{Waiting: []string{"A-1", "A-2", "A-3", "A-4", "A-2"}}
	reported := map[string]bool{"A-2": true, "A-4": true, "A-5": true}
	line := NewWaitingLine(WaitingLineInput{
		Admission: admission,
		Issue: func(key string) (LineIssue, bool) {
			return LineIssue{Phase: "admitted"}, reported[key]
		},
		Tree: func(key string) (TreeNode, bool) { return TreeNode{}, false },
	})
	for _, key := range []string{"A-2", "A-4"} {
		want, _, _ := admission.Place(key)
		got := line.Place(key)
		if got == nil || *got != want {
			t.Errorf("the line places %s at %v; one issue's read places it at %d", key, placeText(got), want)
		}
	}
	for _, key := range []string{"A-1", "A-3", "A-5"} {
		if got := line.Place(key); got != nil {
			t.Errorf("the line places %s at %d, an issue that carries no card or that it does not name", key, *got)
		}
	}
}

func placeText(place *int) any {
	if place == nil {
		return "none"
	}
	return *place
}
