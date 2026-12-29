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
	for _, unset := range unsetFields("RunCause", []mergebot.RunCause{first, causes[0]}) {
		t.Fatalf("%s is unset in every cause this test reads back, so the round trip does not carry it", unset)
	}
	for _, c := range causes {
		if inserted, err := s.RecordRunCause(t.Context(), c); err != nil || !inserted {
			t.Fatalf("RecordRunCause(%+v) = %t, %v", c, inserted, err)
		}
	}
	if written, err := s.RecordRunCause(t.Context(), first); err != nil || written {
		t.Fatalf("the same judgment again = %t, %v; want false, nil", written, err)
	}
	// A record that explains nothing gives way to one that explains something: a pass interrupted
	// between recording a cause and ending the staging leaves such a record for the next pass.
	// Every column the correction may write differs between the two, so an assignment left out of
	// the update fails here.
	provisional := mergebot.RunCause{Repo: repo, Run: 44, Attempt: 1, GroupSHA: "group-provisional",
		At: to.Add(-time.Microsecond), Verdict: "unknown", Tests: []string{"//pkg:provisional"},
		Cancelled: true, BaseRuns: []mergebot.BaseRun{{Run: 99, Attempt: 9}}}
	if written, err := s.RecordRunCause(t.Context(), provisional); err != nil || !written {
		t.Fatalf("a provisional cause = %t, %v; want true, nil", written, err)
	}
	// The correction carries a later time than the record it corrects. The row keeps the time it
	// was first recorded at, since that time decides which audit window reads the row, so a
	// rewrite of at would move a row out of the window that must read it.
	corrected := mergebot.RunCause{Repo: repo, Run: 44, Attempt: 1, GroupSHA: "group-corrected",
		At: to, Verdict: "splits", Named: []int{5}, BaseRuns: []mergebot.BaseRun{{Run: 21, Attempt: 3}},
		ReportJob: "report", ReportConclusion: "failure"}
	keptCause := corrected
	keptCause.At = provisional.At
	if written, err := s.RecordRunCause(t.Context(), corrected); err != nil || !written {
		t.Fatalf("the judgment correcting it = %t, %v; want true, nil", written, err)
	}
	// A record that names a cause stands: a later replay with less evidence erases nothing.
	erasing := corrected
	erasing.Verdict, erasing.ReportJob, erasing.ReportConclusion = "unknown", "", ""
	erasing.Named, erasing.BaseRuns = nil, nil
	if written, err := s.RecordRunCause(t.Context(), erasing); err != nil || written {
		t.Fatalf("a replay that explains less = %t, %v; want false, nil", written, err)
	}
	kept, err := s.RunCausesBetween(t.Context(), repo, keptCause.At, keptCause.At.Add(time.Microsecond))
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(kept, func(c mergebot.RunCause) bool { return c.Run == 44 })
	if at < 0 {
		t.Fatalf("the corrected cause is missing from %+v", kept)
	}
	row := kept[at]
	row.At = row.At.UTC()
	if len(row.Tests) == 0 {
		row.Tests = nil
	}
	if len(row.Named) == 0 {
		row.Named = nil
	}
	if !reflect.DeepEqual(row, keptCause) {
		t.Fatalf("the corrected cause reads %+v; want %+v", row, keptCause)
	}
	got, err := s.RunCausesBetween(t.Context(), repo, from, to)
	if err != nil {
		t.Fatal(err)
	}
	want := []mergebot.RunCause{first, causes[0], keptCause}
	_ = want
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

// unsetFields names the fields of the recorded causes that no cause carries a value for, walking
// into the structs a cause holds. A field no round trip carries would pass forever while the store
// dropped it, so a new field, nested or not, fails the test that calls this until a cause sets it.
func unsetFields[T any](name string, values []T) []string {
	var unset []string
	var walk func(path string, vs []reflect.Value)
	walk = func(path string, vs []reflect.Value) {
		if len(vs) == 0 {
			unset = append(unset, path+" (no value recorded)")
			return
		}
		switch vs[0].Kind() {
		case reflect.Struct:
			if vs[0].Type() == reflect.TypeFor[time.Time]() {
				break
			}
			for i := range vs[0].NumField() {
				fields := make([]reflect.Value, 0, len(vs))
				for _, v := range vs {
					fields = append(fields, v.Field(i))
				}
				walk(path+"."+vs[0].Type().Field(i).Name, fields)
			}
			return
		case reflect.Slice:
			var elements []reflect.Value
			for _, v := range vs {
				for i := range v.Len() {
					elements = append(elements, v.Index(i))
				}
			}
			if vs[0].Type().Elem().Kind() == reflect.Struct {
				walk(path+"[]", elements)
				return
			}
			vs = append(vs, elements...)
		}
		if !slices.ContainsFunc(vs, func(v reflect.Value) bool { return !v.IsZero() }) {
			unset = append(unset, path)
		}
	}
	values2 := make([]reflect.Value, 0, len(values))
	for _, v := range values {
		values2 = append(values2, reflect.ValueOf(v))
	}
	walk(name, values2)
	return unset
}
