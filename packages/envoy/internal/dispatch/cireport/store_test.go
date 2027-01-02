package cireport

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	issue       = "ACME-1"
	block       = "k1"
	repo        = "acme/widgets"
	head        = "1111111111111111111111111111111111111111"
	testA       = "//checks:a_test"
	testB       = "//checks:b_test"
	revision    = 18
	pullRequest = 12
)

func report(commit, kind string, run int64, attempt int) Report {
	r := Report{
		Project: "ACME", Repository: repo, RepositoryID: 1, RepositoryOwnerID: 10,
		Commit: commit, TestedCommit: commit, RunKind: kind, RunID: run, RunAttempt: attempt,
		Workflow: ".github/workflows/verify.yml", Publisher: "acme/widgets/.github/workflows/publisher.yml@refs/heads/main",
		Event: "push", Ref: "refs/heads/main", CheckRunID: run*100 + int64(attempt),
		PayloadSHA256: fmt.Sprintf("%064x", run*100+int64(attempt)), Payload: []byte(`{}`), Branch: "main",
	}
	if kind == "pull_request" {
		r.Event, r.Ref, r.PullRequest = "pull_request", fmt.Sprintf("refs/pull/%d/merge", pullRequest), pullRequest
	}
	return r
}

func binding(testID, outcome string, rev int) Binding {
	return Binding{Issue: issue, Block: block, TestID: testID, Outcome: outcome, Revision: rev, Branch: "main"}
}

func insert(t *testing.T, db *store.Store, r Report, bindings ...Binding) (int64, bool) {
	t.Helper()
	id, inserted, err := tryInsert(t, db, r, bindings...)
	if err != nil {
		t.Fatal(err)
	}
	return id, inserted
}

func tryInsert(t *testing.T, db *store.Store, r Report, bindings ...Binding) (id int64, inserted bool, err error) {
	t.Helper()
	err = pgx.BeginFunc(t.Context(), db.Pool, func(tx pgx.Tx) error {
		id, inserted, err = Insert(t.Context(), tx, r, bindings)
		return err
	})
	return id, inserted, err
}

// boundTests answers the tests of report id's bindings, in order.
func boundTests(t *testing.T, db *store.Store, id int64) []string {
	t.Helper()
	rows, err := db.Pool.Query(t.Context(), `select test_id from test_report_bindings where report_id = $1 order by test_id`, id)
	if err != nil {
		t.Fatal(err)
	}
	tests, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return tests
}

func TestAnIdenticalRetransmissionAddsNothing(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	r := report(head, "pull_request", 10, 1)
	id, added := insert(t, db, r, binding(testA, "pass", revision))
	if !added {
		t.Fatal("first delivery did not insert")
	}
	r.Repository = "Acme/Widgets"
	replayed, added := insert(t, db, r, binding(testB, "fail", revision))
	if added || replayed != id {
		t.Fatalf("replay gave (%d, %v), want (%d, false)", replayed, added, id)
	}
	if tests := boundTests(t, db, id); !slices.Equal(tests, []string{testA}) {
		t.Fatalf("replay changed the bindings to %v, want only %s", tests, testA)
	}
}

// A report and its bindings never change, but for the columns that row security keeps on a
// binding: a later fill of those keys into stored rows is not refused.
func TestAReportAndItsBindingsAreImmutable(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	id, _ := insert(t, db, report(head, "pull_request", 10, 1), binding(testA, "pass", revision))
	for _, stmt := range []string{
		"update test_reports set run_attempt = run_attempt + 1", "delete from test_reports",
		"update test_report_bindings set outcome = 'fail'", "delete from test_report_bindings",
		"update test_report_bindings set outcome = 'fail', project_key = 'ACME'",
	} {
		_, err := db.Pool.Exec(t.Context(), stmt)
		if err == nil || !strings.Contains(err.Error(), "immutable") {
			t.Errorf("%s: got %v, want the immutable report refusal", stmt, err)
		}
	}
	if _, err := db.Pool.Exec(t.Context(), `update test_report_bindings
		set project_key = 'ACME', target_project_key = 'ACME', target_owner_required = false, target_parties = '{}'`); err != nil {
		t.Errorf("a fill of a binding's row security keys was refused: %v", err)
	}
	var attempt int
	var outcome string
	if err := db.Pool.QueryRow(t.Context(), `select r.run_attempt, b.outcome from test_reports r join test_report_bindings b on b.report_id = r.id
		where r.id = $1`, id).Scan(&attempt, &outcome); err != nil || attempt != 1 || outcome != "pass" {
		t.Fatalf("the report reads attempt %d outcome %q (%v) after refused edits, want attempt 1 and pass", attempt, outcome, err)
	}
}

// A pull request's report keeps the number of its pull request, which no other report has: two
// pull requests with one head are tested at different merge commits.
func TestAPullRequestsReportKeepsItsNumber(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	pull, _ := insert(t, db, report(head, "pull_request", 10, 1))
	pushed, _ := insert(t, db, report(head, "main", 20, 1))
	stored := int64(pullRequest)
	for id, want := range map[int64]*int64{pull: &stored, pushed: nil} {
		var number *int64
		if err := db.Pool.QueryRow(t.Context(), `select pull_request from test_reports where id = $1`, id).Scan(&number); err != nil {
			t.Fatal(err)
		}
		if (number == nil) != (want == nil) || number != nil && *number != *want {
			t.Errorf("report %d keeps pull request %v, want %v", id, number, want)
		}
	}
	unnumbered := report(head, "pull_request", 30, 1)
	unnumbered.PullRequest = 0
	numbered := report(head, "main", 40, 1)
	numbered.PullRequest = pullRequest
	for name, r := range map[string]Report{"a pull request's report with no number": unnumbered, "a main report with a number": numbered} {
		if _, _, err := tryInsert(t, db, r); err == nil {
			t.Errorf("%s was stored", name)
		}
	}
}

func TestReplayReturnsTheOriginalReceipt(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	r := report(head, "pull_request", 10, 1)
	replay := func(wantID int64, wantReceipt string) {
		t.Helper()
		id, receipt, err := ReplayReceipt(t.Context(), db.Pool, r)
		if err != nil || id != wantID || string(receipt) != wantReceipt {
			t.Fatalf("replay = %d, %s, %v; want %d, %s", id, receipt, err, wantID, wantReceipt)
		}
	}
	replay(0, "")
	r.Receipt = []byte(`{"refused": 1}`)
	id, added := insert(t, db, r, binding(testA, "pass", revision))
	if !added {
		t.Fatal("first delivery did not insert")
	}
	r.Repository = "ACME/Widgets"
	r.Receipt = []byte(`{"refused": 0}`)
	if retried, added := insert(t, db, r); added || retried != id {
		t.Fatalf("replay gave (%d, %v), want (%d, false)", retried, added, id)
	}
	replay(id, `{"refused": 1}`)
	r.Project = "PRIVATE"
	replay(0, "")
	r.Project = "ACME"
	const transferredRepositoryOwnerID = 15_000_000_007
	r.RepositoryOwnerID = transferredRepositoryOwnerID
	replay(0, "")
	transferred, added := insert(t, db, r, binding(testA, "pass", revision))
	if !added || transferred == id {
		t.Fatalf("transfer gave (%d, %v); want a new row, not the former owner's row %d", transferred, added, id)
	}
	replay(transferred, `{"refused": 0}`)
}
