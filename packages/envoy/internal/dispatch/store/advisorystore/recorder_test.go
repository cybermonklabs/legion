package advisorystore

import (
	"slices"
	"strings"
	"testing"
)

// The recorder writes each take with what its connection holds at that moment, as the tracer
// keeps it: a rollback to a savepoint ends the holds taken after it, and the call site is the
// write's own.
func TestTheRecorderWritesEachTakeWithWhatItsConnectionHolds(t *testing.T) {
	pool := testPool(t, false)
	dir := recordInto(t)

	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	must(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = LockSpecTerms("ACME-1").Exec(ctx, tx)
	must(t, err)
	_, err = tx.Exec(ctx, "savepoint sp_1")
	must(t, err)
	_, err = LockIssueRank("ACME").Exec(ctx, tx)
	must(t, err)
	_, err = tx.Exec(ctx, "rollback to savepoint sp_1")
	must(t, err)
	_, err = LockPersonMarks("alice", Exclusive).Exec(ctx, tx)
	must(t, err)
	must(t, tx.Commit(ctx))
	stopRecording()

	records, binaries, err := ReadRecords(dir)
	must(t, err)
	if len(binaries) != 1 {
		t.Fatalf("the records name the binaries %v, want this test binary alone", binaries)
	}
	type line struct {
		takes, held []string
	}
	var got []line
	for _, r := range records {
		var l line
		for _, taken := range r.Takes {
			l.takes = append(l.takes, taken.Class)
			if !strings.Contains(taken.Site, "store/advisorystore/recorder_test.go:") {
				t.Errorf("%s was taken at %q, want this test's own line", taken.Class, taken.Site)
			}
		}
		for _, held := range r.Held {
			l.held = append(l.held, held.Class)
		}
		got = append(got, l)
	}
	want := []line{
		{takes: []string{SpecTerms.Name}},
		{takes: []string{IssueRank.Name}, held: []string{SpecTerms.Name}},
		{takes: []string{PersonMarks.Name}, held: []string{SpecTerms.Name}},
	}
	if !slices.EqualFunc(got, want, func(a, b line) bool {
		return slices.Equal(a.takes, b.takes) && slices.Equal(a.held, b.held)
	}) {
		t.Fatalf("the records read %+v, want %+v", got, want)
	}
}

// recordInto turns the recorder on, into a directory of t's own, and answers that directory. t's
// cleanup turns it off, and on again into the directory it wrote to before, where it was on.
func recordInto(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	recorder.mu.Lock()
	wasOn, wasDir := recorder.on.Load(), recorder.dir
	recorder.mu.Unlock()
	startRecording(dir)
	t.Cleanup(func() {
		stopRecording()
		if wasOn {
			startRecording(wasDir)
		}
	})
	return dir
}
