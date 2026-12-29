package mergebotstore_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
)

func TestRunCausesInsertOncePerAttemptAndReadWindowInOrder(t *testing.T) {
	t.Parallel()
	s, _ := openStore(t)
	repo := "cybermonklabs/legion"
	from, to := day.Add(time.Hour), day.Add(2*time.Hour)
	first := mergebot.RunCause{Repo: repo, Run: 41, Attempt: 1, GroupSHA: "group-a", At: from, Verdict: "leaves", Named: []int{7}, Tests: []string{"//pkg:test"}, Cancelled: true}
	causes := []mergebot.RunCause{
		{Repo: repo, Run: 41, Attempt: 2, GroupSHA: "group-a", At: to.Add(-time.Microsecond), Verdict: "lands"},
		{Repo: repo, Run: 42, Attempt: 1, GroupSHA: "group-b", At: to, Verdict: "unknown"},
		{Repo: repo, Run: 43, Attempt: 1, GroupSHA: "group-c", At: from.Add(-time.Microsecond), Verdict: "splits", Named: []int{8, 9}},
		{Repo: "cybermonklabs/other", Run: 41, Attempt: 1, GroupSHA: "other", At: from, Verdict: "runs_again"},
		first,
	}
	for _, c := range causes {
		if inserted, err := s.RecordRunCause(t.Context(), c); err != nil || !inserted {
			t.Fatalf("RecordRunCause(%+v) = %t, %v", c, inserted, err)
		}
	}
	replacement := first
	replacement.Verdict, replacement.Named = "unknown", nil
	if inserted, err := s.RecordRunCause(t.Context(), replacement); err != nil || inserted {
		t.Fatalf("duplicate = %t, %v; want false, nil", inserted, err)
	}
	got, err := s.RunCausesBetween(t.Context(), repo, from, to)
	if err != nil {
		t.Fatal(err)
	}
	want := []mergebot.RunCause{first, causes[0]}
	for i := range got {
		got[i].At = got[i].At.UTC()
		if len(got[i].Named) == 0 {
			got[i].Named = nil
		}
		if len(got[i].Tests) == 0 {
			got[i].Tests = nil
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("RunCausesBetween = %+v; want %+v", got, want)
	}
	if none, err := s.RunCausesBetween(t.Context(), "cybermonklabs/none", from, to); err != nil || none == nil || len(none) != 0 {
		t.Fatalf("empty window = %#v, %v", none, err)
	}
}
