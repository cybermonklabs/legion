package specresults

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/lockwaittest"
)

// readCommit is the commit every run of these tests ran at.
var readCommit = strings.Repeat("a", 40)

// pushRead is Dispatch's read of attempt 2 of push run 41 of ACME's default repository, which
// GitHub spells as its owner does.
func pushRead() RunRead {
	return RunRead{
		RunKey:  RunKey{Repository: "Example-Org/Example-Repo", RunID: 41, Attempt: 2},
		Project: "ACME", WorkflowPath: ".github/workflows/ci-results-push.yaml", Event: "push", HeadSHA: readCommit,
	}
}

// resultOf is the result of check, with verdict, that the job go-checks of the workflow read's run
// called reported: a row of read's run and attempt, at its commit.
func resultOf(read RunRead, check, verdict string) Row {
	return Row{
		Project: read.Project, Check: check, ProcedureDigest: "sha256:" + strings.Repeat("d", 64), Job: "go-checks",
		Run: oauthwire.Run{
			Repository: read.Repository, WorkflowRef: read.Repository + "/.github/workflows/ci-results.yaml@refs/heads/main",
			JobWorkflowSHA: strings.Repeat("b", 40), Ref: "refs/heads/topic", SHA: read.HeadSHA, EventName: read.Event,
			RunnerEnvironment: "github-hosted", Workflow: ".github/workflows/ci-results.yaml",
			ID: read.RunID, Attempt: read.Attempt, CheckRun: 970,
		},
		Verdict: verdict, Observed: "ok  \texample.com/m/p\t0.01s",
		Test: model.SpecCheckTest{Runner: "go", Selector: "example.com/m/p Test" + check, Job: "go-checks"},
	}
}

// committed runs write in a transaction of its own on database and commits it.
func committed(t *testing.T, database *store.Store, write func(tx pgx.Tx)) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	write(tx)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
}

// storedResults is how many rows spec_check_results holds.
func storedResults(t *testing.T, database *store.Store) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from spec_check_results`).Scan(&count); err != nil {
		t.Fatalf("count spec_check_results: %v", err)
	}
	return count
}

// readOf is the read recorded under key, failing the test where there is none.
func readOf(t *testing.T, database *store.Store, key RunKey) StoredRead {
	t.Helper()
	read, found, err := ReadOf(context.Background(), database.Pool, key)
	if err != nil || !found {
		t.Fatalf("ReadOf(%+v) = %v, %v: want the recorded read", key, found, err)
	}
	return read
}

// TestAFirstReadOfARunIsRecordedAndASecondWritesNothing: no read of a run is recorded before the
// first; the first records the run as recorded with the count of the results it wrote, under the
// repository in lower case; a second read of the same run and attempt, the repository spelled in
// another case, finds it read and writes no result and no refusal. Another attempt of the run is
// another read.
func TestAFirstReadOfARunIsRecordedAndASecondWritesNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	read := pushRead()
	if _, found, err := ReadOf(ctx, database.Pool, read.RunKey); err != nil || found {
		t.Fatalf("ReadOf before any read = %v, %v: want no read", found, err)
	}
	rows := []Row{resultOf(read, "P1", "pass"), resultOf(read, "P2", "fail")}
	committed(t, database, func(tx pgx.Tx) {
		results, alreadyRead, err := RecordRead(ctx, tx, read, rows)
		if err != nil || alreadyRead || len(results) != 2 {
			t.Fatalf("the first read = %d results, already read %v, %v: want the two results written", len(results), alreadyRead, err)
		}
	})
	stored := readOf(t, database, read.RunKey)
	want := StoredRead{
		RunRead: RunRead{
			RunKey:  RunKey{Repository: "example-org/example-repo", RunID: 41, Attempt: 2},
			Project: "ACME", WorkflowPath: ".github/workflows/ci-results-push.yaml", Event: "push", HeadSHA: readCommit,
		},
		Outcome: ReadRecorded, Results: 2, ReadAt: stored.ReadAt,
	}
	if stored != want || stored.ReadAt.IsZero() {
		t.Fatalf("the recorded read is\n%+v\nwant\n%+v", stored, want)
	}

	again := read
	again.Repository = "example-org/EXAMPLE-repo"
	committed(t, database, func(tx pgx.Tx) {
		results, alreadyRead, err := RecordRead(ctx, tx, again, []Row{resultOf(again, "P1", "pass")})
		if err != nil || !alreadyRead || results != nil {
			t.Fatalf("the second read = %d results, already read %v, %v: want it read already and nothing written", len(results), alreadyRead, err)
		}
		if alreadyRead, err := RefuseRead(ctx, tx, again, "CHECK_NOT_IN_FILES", "a refusal after the read"); err != nil || !alreadyRead {
			t.Fatalf("a refusal after the read = already read %v, %v: want it read already", alreadyRead, err)
		}
	})
	if held := storedResults(t, database); held != 2 {
		t.Fatalf("spec_check_results holds %d rows, want the first read's 2", held)
	}
	if after := readOf(t, database, read.RunKey); after != stored {
		t.Fatalf("the recorded read moved from\n%+v\nto\n%+v", stored, after)
	}

	third := read
	third.Attempt = 3
	committed(t, database, func(tx pgx.Tx) {
		results, alreadyRead, err := RecordRead(ctx, tx, third, []Row{resultOf(third, "P1", "pass")})
		if err != nil || alreadyRead || len(results) != 1 {
			t.Fatalf("a read of attempt 3 = %d results, already read %v, %v: want its one result written", len(results), alreadyRead, err)
		}
	})
	if held := storedResults(t, database); held != 3 {
		t.Fatalf("spec_check_results holds %d rows, want 3: attempt 3 is a read of its own", held)
	}
}

// TestTwoReadersOfOneRunAtOnceWriteItsResultsOnce: of two transactions that read one run and
// attempt at once, the second's write waits on the first's row, and once the first commits it
// finds the run read and writes nothing, so the run's results are written once. Control in the
// same test: where the first rolls back, the second, waiting the same way, writes the run's
// results itself.
func TestTwoReadersOfOneRunAtOnceWriteItsResultsOnce(t *testing.T) {
	t.Parallel()
	for _, first := range []struct {
		ends         string
		secondWrites bool
	}{{"commit", false}, {"rollback", true}} {
		t.Run("the first reader's "+first.ends, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := storetest.Open(t)
			read := pushRead()
			rows := []Row{resultOf(read, "P1", "pass"), resultOf(read, "P2", "pass")}

			one, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the first reader: %v", err)
			}
			defer func() { _ = one.Rollback(ctx) }()
			if _, alreadyRead, err := RecordRead(ctx, one, read, rows); err != nil || alreadyRead {
				t.Fatalf("the first reader = already read %v, %v: want it to claim the run", alreadyRead, err)
			}

			two, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the second reader: %v", err)
			}
			defer func() { _ = two.Rollback(ctx) }()
			var pid int32
			if err := two.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
				t.Fatalf("read the second reader's backend: %v", err)
			}
			type answer struct {
				results     []model.SpecCheckResult
				alreadyRead bool
				err         error
			}
			second := make(chan answer, 1)
			go func() {
				results, alreadyRead, err := RecordRead(ctx, two, read, rows)
				second <- answer{results, alreadyRead, err}
			}()
			testwait.Eventually(t, "the second reader waits on the first reader's row", func() bool {
				var waits bool
				if err := database.Pool.QueryRow(ctx, `
					select exists (select 1 from pg_stat_activity where pid = $1 and `+lockwaittest.WaitingOn("transactionid")+`)`,
					pid).Scan(&waits); err != nil {
					t.Fatalf("read whether the second reader waits: %v", err)
				}
				return waits
			})

			if first.ends == "commit" {
				err = one.Commit(ctx)
			} else {
				err = one.Rollback(ctx)
			}
			if err != nil {
				t.Fatalf("%s the first reader: %v", first.ends, err)
			}
			got := testwait.Receive(t, "the second reader's answer", second)
			if got.err != nil || got.alreadyRead == first.secondWrites || (len(got.results) == len(rows)) != first.secondWrites {
				t.Fatalf("the second reader = %d results, already read %v, %v: want it to write the results %v", len(got.results), got.alreadyRead, got.err, first.secondWrites)
			}
			if err := two.Commit(ctx); err != nil {
				t.Fatalf("commit the second reader: %v", err)
			}
			if held := storedResults(t, database); held != len(rows) {
				t.Fatalf("spec_check_results holds %d rows, want the run's %d once", held, len(rows))
			}
			if stored := readOf(t, database, read.RunKey); stored.Outcome != ReadRecorded || stored.Results != len(rows) {
				t.Fatalf("the recorded read is %+v, want it recorded with %d results", stored, len(rows))
			}
		})
	}
}

// TestARefusedReadKeepsItsCodeAndWords: a refused read is recorded with its code and its words as
// given, and no result; the record refuses a refusal with no code or no words, which writes
// nothing.
func TestARefusedReadKeepsItsCodeAndWords(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	read := pushRead()
	code, words := "CALLER_NOT_THE_SHAPE", "ci-results-push.yaml at "+readCommit+" holds 2 jobs, and the caller holds one job, ci-results"
	committed(t, database, func(tx pgx.Tx) {
		if alreadyRead, err := RefuseRead(ctx, tx, read, code, words); err != nil || alreadyRead {
			t.Fatalf("the refusal = already read %v, %v: want it recorded", alreadyRead, err)
		}
	})
	stored := readOf(t, database, read.RunKey)
	if stored.Outcome != ReadRefused || stored.Code != code || stored.Words != words || stored.Results != 0 {
		t.Fatalf("the refused read is %+v, want refused with %s, %q and no result", stored, code, words)
	}
	if held := storedResults(t, database); held != 0 {
		t.Fatalf("spec_check_results holds %d rows after a refusal, want none", held)
	}
	for _, refusal := range []struct{ name, code, words string }{{"no code", "", words}, {"no words", code, ""}} {
		other := read
		other.Attempt = 7
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		if _, err := RefuseRead(ctx, tx, other, refusal.code, refusal.words); err == nil || !strings.Contains(err.Error(), "spec_check_run_reads_reason") {
			t.Errorf("a refusal with %s: %v, want the table's reason check to refuse it", refusal.name, err)
		}
		_ = tx.Rollback(ctx)
		if _, found, err := ReadOf(ctx, database.Pool, other.RunKey); err != nil || found {
			t.Errorf("a refusal with %s left a read: %v, %v", refusal.name, found, err)
		}
	}
}

// TestAResultOfTheReadNamesTheReadAsItsRecorder: each result a read writes carries Dispatch's
// read as its recorder, whatever recorder its row named: the read's session, the principal of the
// run's workflow as a results token of it proves it, and the run and attempt read, under the
// repository in lower case. The row's session column holds the read's session, and the recorder
// as JSON holds the read beside the two members a release before it knows. A result of another
// run is refused before anything is written.
func TestAResultOfTheReadNamesTheReadAsItsRecorder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	read := pushRead()
	row := resultOf(read, "P1", "pass")
	row.Recorder = model.SpecCheckRecorder{Session: "ci-results:somebody", Principal: "workflow-results:somebody"}
	var written []model.SpecCheckResult
	committed(t, database, func(tx pgx.Tx) {
		results, alreadyRead, err := RecordRead(ctx, tx, read, []Row{row})
		if err != nil || alreadyRead {
			t.Fatalf("the read = already read %v, %v: want its result written", alreadyRead, err)
		}
		written = results
	})
	want := model.SpecCheckRecorder{
		Session:   "dispatch:ci-results-read",
		Principal: "workflow-results:Example-Org/Example-Repo/.github/workflows/ci-results.yaml",
		Read:      model.SpecCheckRead{Repository: "example-org/example-repo", RunID: "41", Attempt: 2},
	}
	if len(written) != 1 || written[0].Attestation.Predicate.Recorder != want {
		t.Fatalf("the read wrote %+v, want one result whose recorder is %+v", written, want)
	}
	var session, recorder string
	if err := database.Pool.QueryRow(ctx, `select session, attestation->'predicate'->>'recorder' from spec_check_results where id = $1`,
		written[0].ID).Scan(&session, &recorder); err != nil {
		t.Fatalf("read the stored row: %v", err)
	}
	if session != ReadSession {
		t.Fatalf("the row's session is %q, want %q", session, ReadSession)
	}
	// A release before the read member knows the recorder as its session and principal alone.
	var known struct{ Session, Principal string }
	var whole model.SpecCheckRecorder
	if err := json.Unmarshal([]byte(recorder), &known); err != nil || known.Session != want.Session || known.Principal != want.Principal {
		t.Fatalf("the stored recorder %s reads as %+v (%v) to a reader of its session and principal alone, want %+v", recorder, known, err, want)
	}
	if err := json.Unmarshal([]byte(recorder), &whole); err != nil || whole != want {
		t.Fatalf("the stored recorder %s reads as %+v (%v), want %+v", recorder, whole, err, want)
	}

	other := resultOf(read, "P2", "pass")
	other.Run.ID = 42
	later := read
	later.Attempt = 5
	other.Run.Attempt = 5
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, _, err := RecordRead(ctx, tx, later, []Row{resultOf(later, "P1", "pass"), other}); err == nil || !strings.Contains(err.Error(), "run 42") {
		t.Fatalf("a read holding a result of run 42 = %v, want it refused naming the run", err)
	}
	if _, found, err := ReadOf(ctx, tx, later.RunKey); err != nil || found {
		t.Fatalf("the refused write left a read: %v, %v", found, err)
	}
}
