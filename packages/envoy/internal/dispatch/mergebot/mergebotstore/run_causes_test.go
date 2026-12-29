package mergebotstore_test

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func TestRunCausesInsertOncePerAttemptAndReadWindowInOrder(t *testing.T) {
	t.Parallel()
	s, _ := openStore(t)
	repo := "cybermonklabs/legion"
	from, to := day.Add(time.Hour), day.Add(2*time.Hour)
	first := mergebot.RunCause{Repo: repo, Run: 41, Attempt: 1, GroupSHA: "group-a", At: from, Verdict: "leaves",
		Named: []int{7}, Tests: []string{"//pkg:test"}, Cancelled: true, BaseRuns: []mergebot.BaseRun{{Run: 17, Attempt: 2}},
		ReportJob: "report", ReportConclusion: "cancelled"}
	causes := []mergebot.RunCause{
		{Repo: repo, Run: 41, Attempt: 2, GroupSHA: "group-a", At: to.Add(-time.Microsecond), Verdict: "lands",
			BaseRuns: []mergebot.BaseRun{{Run: 18, Attempt: 1}}, ReportJob: "report", ReportConclusion: "failure"},
		{Repo: repo, Run: 42, Attempt: 1, GroupSHA: "group-b", At: to, Verdict: "unknown"},
		{Repo: repo, Run: 43, Attempt: 1, GroupSHA: "group-c", At: from.Add(-time.Microsecond), Verdict: "splits", Named: []int{8, 9}},
		{Repo: "cybermonklabs/other", Run: 41, Attempt: 1, GroupSHA: "other", At: from, Verdict: "runs_again"},
		first,
	}
	// A field the round trip never carries would pass forever while the store dropped it: every
	// field of RunCause must be set in the two causes this test reads back, so a new field fails
	// here until the insert, the read and this fixture carry it.
	readBack := []mergebot.RunCause{first, causes[0]}
	for i := range reflect.TypeFor[mergebot.RunCause]().NumField() {
		carried := slices.ContainsFunc(readBack, func(c mergebot.RunCause) bool { return !reflect.ValueOf(c).Field(i).IsZero() })
		if !carried {
			t.Fatalf("RunCause field %s is unset in every cause this test reads back, so the round trip does not carry it",
				reflect.TypeFor[mergebot.RunCause]().Field(i).Name)
		}
	}
	for _, c := range causes {
		if inserted, err := s.RecordRunCause(t.Context(), c); err != nil || !inserted {
			t.Fatalf("RecordRunCause(%+v) = %t, %v", c, inserted, err)
		}
	}
	if written, err := s.RecordRunCause(t.Context(), first); err != nil || written {
		t.Fatalf("the same judgment again = %t, %v; want false, nil", written, err)
	}
	// A pass interrupted between recording a cause and ending the staging leaves a record the next
	// pass must correct: the newer judgment replaces it.
	stale := causes[0]
	stale.Verdict, stale.ReportJob, stale.ReportConclusion = "unknown", "", ""
	if written, err := s.RecordRunCause(t.Context(), stale); err != nil || !written {
		t.Fatalf("a disagreeing judgment = %t, %v; want true, nil", written, err)
	}
	if written, err := s.RecordRunCause(t.Context(), causes[0]); err != nil || !written {
		t.Fatalf("the corrected judgment = %t, %v; want true, nil", written, err)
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
