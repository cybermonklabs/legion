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

func TestOneOwnerStatementRecordsCreatedAndExistingKeysSeparately(t *testing.T) {
	pool := testPool(t, true)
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
	for _, keys := range [][]string{
		{"issue:ACME-1", "issue:ACME-2"},
		{"issue:ACME-2", "issue:ACME-1"},
	} {
		ctx := CreatedOwner(t.Context(), "issue:ACME-1")
		tx, err := pool.Begin(ctx)
		must(t, err)
		defer func() { _ = tx.Rollback(t.Context()) }()
		rows, err := OwnerLocks(Exclusive, keys).Query(ctx, tx)
		must(t, err)
		rows.Close()
		must(t, rows.Err())
		_, err = LockIssueRank("ACME").Exec(ctx, tx)
		must(t, err)
		must(t, tx.Commit(ctx))
	}
	stopRecording()
	records, _, err := ReadRecords(dir)
	must(t, err)
	var followed int
	for _, record := range records {
		classes := func(takes []Taken) []string {
			var out []string
			for _, take := range takes {
				out = append(out, take.Class)
			}
			slices.Sort(out)
			return out
		}
		want := []string{OwnerIssue.Name, OwnerIssue.Name + createdSuffix}
		slices.Sort(want)
		takes := classes(record.Takes)
		if slices.Contains(takes, IssueRank.Name) {
			followed++
			if held := classes(record.Held); !slices.Equal(held, want) {
				t.Errorf("rank take holds %v, want both owner classes %v", held, want)
			}
		} else if !slices.Equal(takes, want) {
			t.Errorf("owner take records %v, want both owner classes %v", takes, want)
		}
	}
	if followed != 2 {
		t.Fatalf("recorded %d rank takes after mixed owner statements, want both input orders", followed)
	}
}
