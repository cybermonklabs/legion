package verification

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// The owed-mark tests of this file hold the queue to one row per issue: an input write moves the
// row's generation, and the writer settles only the generation it read. They also hold the writer's
// scope: a writer whose App or repositories differ from the ones the queue was last prepared for
// marks every open pull request of its scope before it serves any.

// wRepo2 is the second repository of a writer of two.
const wRepo2 = "o/s"

// otherApp is a GitHub App that no run of the fake GitHub is posted as.
const otherApp = int64(5341240)

// writerOf is a writer of app on repos that has made no pass yet, as a process is at its start.
func (r *writerRig) writerOf(app int64, repos ...string) *Writer {
	entries := make(RepoEntries, 0, len(repos))
	for _, repo := range repos {
		entries = append(entries, RepoEntry{Repo: repo, Project: "ACME"})
	}
	return &Writer{AppID: app, Pool: r.db.Pool, Reader: r.reader, Publisher: r.publisher, Repos: entries, Log: r.writer.Log, Clock: r.clock}
}

// passOf runs one pass of w on a lease connection of its own, as Run does each time it holds the
// lease.
func (r *writerRig) passOf(w *Writer) {
	r.t.Helper()
	ctx := r.t.Context()
	lease, err := r.db.Pool.Acquire(ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	defer lease.Release()
	w.pass(ctx, lease)
}

// roundErr runs one round of w and answers its error, for a round that the test cuts short.
func (r *writerRig) roundErr(w *Writer) error {
	r.t.Helper()
	ctx := r.t.Context()
	lease, err := r.db.Pool.Acquire(ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	defer lease.Release()
	_, err = w.round(ctx, lease)
	return err
}

// pullIn writes an open head row of number in repo at head for issue.
func (r *writerRig) pullIn(repo string, number int, head, issue string) {
	r.t.Helper()
	r.exec(`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key)
		values ($1, $2, $3, $4, 'main', 'open', $5)`, repo, number, head, fmt.Sprintf("feature/%d", number), issue)
}

// passIn makes number of issue in repo pass at head: a passing check k1 and the assignee's
// acceptance of that repository's pull request there.
func (r *writerRig) passIn(repo, issue string, number int, head string) {
	r.reader.mu.Lock()
	defer r.reader.mu.Unlock()
	r.reader.checks[pullKey(issue, number)] = []Check{agentPass("k1", head)}
	steps := slices.DeleteFunc(r.reader.steps[issue], func(step workflowstore.StepRead) bool {
		return step.PullRequest != nil && step.PullRequest.Number == number
	})
	r.reader.steps[issue] = append(steps, workflowstore.StepRead{Step: workflowstore.Step{
		ID: fmt.Sprintf("accept-%d", number), Kind: workflowstore.StepKindStep, Role: workflowstore.RoleAcceptance, Generation: 1,
		PullRequest: &workflowstore.StepPullRequest{Repo: repo, Number: number}, Result: workflowstore.ResultPassed,
		EndCommit: head, MadeBy: owner}})
}

// failReads makes every read of issue's step records fail, or read again where err is nil.
func (r *writerRig) failReads(issue string, err error) {
	r.reader.mu.Lock()
	defer r.reader.mu.Unlock()
	if err == nil {
		delete(r.reader.fail, issue)
		return
	}
	r.reader.fail[issue] = err
}

func (r *writerRig) readsSoFar() int {
	r.reader.mu.Lock()
	defer r.reader.mu.Unlock()
	return r.reader.reads
}

// postedAt answers whether Published reads the run at head of repo as posted.
func (r *writerRig) postedAt(repo, head string) bool {
	r.t.Helper()
	_, _, posted, err := Published(r.t.Context(), r.db.Pool, repo, head)
	if err != nil {
		r.t.Fatalf("Published(%s, %s): %v", repo, head, err)
	}
	return posted
}

type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// inputWrite writes the check state check of issue at #1's head on q: an input of the issue's
// decision, whose trigger marks the issue owed in the write's own transaction.
func inputWrite(t *testing.T, q execer, issue, check string) {
	t.Helper()
	if _, err := q.Exec(t.Context(), `insert into check_states (issue_key, repo, head_sha, check_block_id, check_artifact_id, check_version, state, event_seq)
		values ($1, $2, $3, $4, gen_random_uuid(), 1, 'no', 1)`, issue, wRepo, head1, check); err != nil {
		t.Fatalf("write the check state %s of %s: %v", check, issue, err)
	}
}

// owedRow is what verification_owed holds for one issue: how many rows, and the identity,
// generation, failures and due state of the newest. The generation reads 0 where the table has no
// such column.
type owedRow struct {
	rows     int
	id, gen  int64
	failures int
	due      bool
}

func markOn(t *testing.T, q store.Queryer, issue string) owedRow {
	t.Helper()
	rows, err := q.Query(t.Context(), `
		select count(*) over (), id, coalesce((to_jsonb(o) ->> 'gen')::bigint, 0), failures, due_at <= now()
		from verification_owed o where issue_key = $1 order by id desc limit 1`, issue)
	if err != nil {
		t.Fatalf("read the mark of %s: %v", issue, err)
	}
	defer rows.Close()
	var row owedRow
	for rows.Next() {
		if err := rows.Scan(&row.rows, &row.id, &row.gen, &row.failures, &row.due); err != nil {
			t.Fatalf("read the mark of %s: %v", issue, err)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the mark of %s: %v", issue, err)
	}
	return row
}

func (r *writerRig) markOf(issue string) owedRow {
	r.t.Helper()
	return markOn(r.t, r.db.Pool, issue)
}

// refuseOwedInserts makes every insert into verification_owed fail until the function it answers
// runs. A refused statement stands for a process that stops at that statement.
func (r *writerRig) refuseOwedInserts() (restore func()) {
	r.t.Helper()
	r.exec(`create function refuse_owed_insert() returns trigger language plpgsql as $$
		begin
			raise exception 'the test refuses this insert into verification_owed';
		end $$`)
	r.exec(`create trigger refuse_owed_insert before insert on verification_owed
		for each row execute function refuse_owed_insert()`)
	return func() {
		r.t.Helper()
		r.exec(`drop trigger refuse_owed_insert on verification_owed`)
		r.exec(`drop function refuse_owed_insert()`)
	}
}

func (r *writerRig) wantConclusion(head, want, why string) {
	r.t.Helper()
	if got := r.conclusion(head); got != want {
		r.t.Fatalf("%s: the run at %s reads %q, want %q", why, head, got, want)
	}
}

// TestRepeatedInputWritesKeepOneMarkPerIssue checks that committed inputs advance a single mark,
// reset its backoff, and leave no trace on rollback.
func TestRepeatedInputWritesKeepOneMarkPerIssue(t *testing.T) {
	r := newWriterRig(t)
	r.writer.Repos = nil
	r.clearMarks()
	writes := []struct {
		name, issue, sql string
	}{
		{"a check state of " + issue1, issue1, `insert into check_states (issue_key, repo, head_sha, check_block_id, check_artifact_id, check_version, state, event_seq)
			values ('ACME-1', 'o/r', '1111111111111111111111111111111111111111', 'k1', gen_random_uuid(), 1, 'no', 1)`},
		{"a check state of " + issue2, issue2, `insert into check_states (issue_key, repo, head_sha, check_block_id, check_artifact_id, check_version, state, event_seq)
			values ('ACME-2', 'o/r', '2222222222222222222222222222222222222222', 'k1', gen_random_uuid(), 1, 'no', 1)`},
		{"the check state of " + issue1 + " set to yes", issue1, `update check_states set state = 'yes', event_seq = 2
			where issue_key = 'ACME-1' and check_block_id = 'k1'`},
		{"a pull request of " + issue2 + " opened", issue2, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key)
			values ('o/r', 2, '2222222222222222222222222222222222222222', 'feature/2', 'main', 'open', 'ACME-2')`},
		{"a second check state of " + issue1, issue1, `insert into check_states (issue_key, repo, head_sha, check_block_id, check_artifact_id, check_version, state, event_seq)
			values ('ACME-1', 'o/r', '1111111111111111111111111111111111111111', 'k2', gen_random_uuid(), 1, 'no', 1)`},
	}
	gens := map[string]int64{issue1: -1, issue2: -1}
	for _, write := range writes {
		r.exec(write.sql)
		row := r.markOf(write.issue)
		if row.rows != 1 {
			t.Fatalf("after %s, %s holds %d marks, want one row", write.name, write.issue, row.rows)
		}
		if row.gen <= gens[write.issue] {
			t.Fatalf("after %s, %s's mark is at generation %d, as before; want the write to move it", write.name, write.issue, row.gen)
		}
		gens[write.issue] = row.gen
	}

	r.exec(`update verification_owed set failures = 3, due_at = now() + interval '1 hour' where issue_key = $1`, issue1)
	inputWrite(t, r.db.Pool, issue1, "k3")
	if row := r.markOf(issue1); row.rows != 1 || row.failures != 0 || !row.due {
		t.Fatalf("a write that marked %s in its backoff left %+v, want one row due now with no failure", issue1, row)
	}

	before := r.markOf(issue1)
	tx, err := r.db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	inputWrite(t, tx, issue1, "k4")
	inside := markOn(t, tx, issue1)
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if inside != before {
		t.Fatalf("before commit %s's mark reads %+v, want it as before, %+v", issue1, inside, before)
	}
	if after := r.markOf(issue1); after != before {
		t.Fatalf("a write that rolled back left %s's mark at %+v, want it as before, %+v", issue1, after, before)
	}
	if n := r.count(`select count(*) from check_states where issue_key = $1 and check_block_id = 'k4'`, issue1); n != 0 {
		t.Fatalf("a write that rolled back left %d check states", n)
	}

	r.passOf(r.writer)
	for _, issue := range []string{issue1, issue2} {
		if row := r.markOf(issue); row.rows != 1 || row.gen < gens[issue] {
			t.Fatalf("a writer with no repository left %s's mark at %+v, want it kept", issue, row)
		}
	}
}

// TestAnInputDuringARoundStaysOwedAfterItsSettlement: a round reads the mark of #1's issue, and
// after both reads of the evidence a failing check lands on another connection, whose write marks
// the issue again. The write moves the round's row rather than adding one. Whether the round served
// the issue or failed it, its settlement leaves the new version due at once with no failure, and
// the next round posts the failure.
func TestAnInputDuringARoundStaysOwedAfterItsSettlement(t *testing.T) {
	t.Run("a round that served the issue", func(t *testing.T) {
		r := newWriterRig(t)
		r.pull(1, head1, issue1)
		r.reader.pass(issue1, 1, head1)
		r.clearMarks()
		r.owe(issue1)
		var during owedRow
		r.publisher.before = func(context.Context, *pgxpool.Conn) {
			r.reader.failCheck(issue1, 1, head1)
			inputWrite(t, r.db.Pool, issue1, "k9")
			during = r.markOf(issue1)
		}
		r.round()
		r.publisher.before = nil
		if during.rows != 1 {
			t.Fatalf("the input written during the round left %d marks of %s, want its one row", during.rows, issue1)
		}
		r.wantConclusion(head1, "", "the input invalidated the queued success before it was sent")
		if after := r.markOf(issue1); after.rows != 1 || after.gen != during.gen || after.failures != 0 || !after.due {
			t.Fatalf("after the served round %s's mark reads %+v, want the input's generation %d left due with no failure", issue1, after, during.gen)
		}
		r.round()
		r.wantConclusion(head1, "failure", "the round after the input")
	})

	t.Run("a round that failed the issue", func(t *testing.T) {
		r := newWriterRig(t)
		r.pull(1, head1, issue1)
		r.reader.pass(issue1, 1, head1)
		r.clearMarks()
		r.owe(issue1)
		var during owedRow
		// The second read of the round runs with the reader's lock held: the hook sets its maps
		// directly.
		r.reader.onRead[2] = func() {
			inputWrite(t, r.db.Pool, issue1, "k9")
			during = r.markOf(issue1)
			r.reader.checks[pullKey(issue1, 1)] = []Check{{ID: "k1", State: "no", Reason: "failed"}}
			r.reader.fail[issue1] = errors.New("the step records are unreadable")
		}
		r.round()
		if during.rows != 1 {
			t.Fatalf("the input written during the round left %d marks of %s, want its one row", during.rows, issue1)
		}
		if after := r.markOf(issue1); after.rows != 1 || after.gen != during.gen || after.failures != 0 || !after.due {
			t.Fatalf("after the failed round %s's mark reads %+v, want the input's generation %d left due with no failure", issue1, after, during.gen)
		}
		r.failReads(issue1, nil)
		r.round()
		r.wantConclusion(head1, "failure", "the round after the input")
	})
}

// TestASettlementLeavesARowRecreatedUnderTheSameKey: while a round posts, the row it read is deleted
// and the issue marked again: a new row under the same key, at the first generation again. The
// round's settlement names the row it read, so it leaves the new one.
func TestASettlementLeavesARowRecreatedUnderTheSameKey(t *testing.T) {
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.reader.pass(issue1, 1, head1)
	r.clearMarks()
	r.owe(issue1)
	first := r.markOf(issue1)
	var again owedRow
	r.publisher.before = func(context.Context, *pgxpool.Conn) {
		r.exec(`delete from verification_owed where issue_key = $1`, issue1)
		r.owe(issue1)
		again = r.markOf(issue1)
	}
	r.round()
	r.publisher.before = nil
	if again.rows != 1 || again.id == first.id || again.gen != first.gen {
		t.Fatalf("the recreated mark reads %+v, want one new row at the first row's generation %d", again, first.gen)
	}
	if after := r.markOf(issue1); after.rows != 1 || after.id != again.id {
		t.Fatalf("settling the deleted row %d left %+v, want the recreated row %d", first.id, after, again.id)
	}
}

// TestAMarkOutlivesAPassCutShort: a mark stays owed where its pass ends before the publisher
// confirms the post, and where a success the publisher found superseded cannot be marked again.
func TestAMarkOutlivesAPassCutShort(t *testing.T) {
	// The holder loses its lease connection after it stored the decision and before the publisher
	// posts. The standby booted earlier, so its pass repairs nothing at boot: it serves the mark alone.
	t.Run("a holder that lost its lease before the post", func(t *testing.T) {
		r := newWriterRig(t)
		r.pull(1, head1, issue1)
		r.reader.failCheck(issue1, 1, head1)
		holder, standby := r.writerOf(wApp, wRepo), r.writerOf(wApp, wRepo)
		r.clearMarks()
		r.owe(issue1)
		r.passOf(holder)
		r.passOf(standby)
		r.wantConclusion(head1, "failure", "the first post")
		r.reader.pass(issue1, 1, head1)
		r.owe(issue1)
		r.publisher.before = func(ctx context.Context, lease *pgxpool.Conn) {
			r.publisher.before = nil
			var ended bool
			if err := r.db.Pool.QueryRow(ctx, `select pg_terminate_backend($1, 5000)`, int32(lease.Conn().PgConn().PID())).Scan(&ended); err != nil || !ended {
				t.Errorf("end the holder's lease connection: ended %t, %v", ended, err)
			}
		}
		r.passOf(holder)
		r.publisher.before = nil
		r.wantConclusion(head1, "failure", "the holder that lost its lease before the post")
		if row := r.markOf(issue1); row.rows != 1 {
			t.Fatalf("after the holder lost its lease before the post, %s holds %d marks, want its mark kept", issue1, row.rows)
		}
		r.passOf(standby)
		r.wantConclusion(head1, "success", "the standby's pass")
		if n := r.marks(issue1); n != 0 {
			t.Fatalf("the standby left %d marks of %s, want none", n, issue1)
		}
	})

	// The settlement update fails after a newer revision supersedes the queued success.
	t.Run("a superseded success whose settlement was cut short", func(t *testing.T) {
		r := newWriterRig(t)
		r.pull(1, head1, issue1)
		r.reader.pass(issue1, 1, head1)
		r.clearMarks()
		r.owe(issue1)
		var restore func()
		r.publisher.before = func(ctx context.Context, lease *pgxpool.Conn) {
			r.exec(`insert into verification_decisions (repo, number, head_sha, issue_key, pass, legion_pr, counted, missing)
				values ($1, 1, $2, $3, false, false, '[]', '[{"kind":"check","detail":"k1 reads no"}]')`, wRepo, head1, issue1)
			r.exec(`create function refuse_owed_update() returns trigger language plpgsql as $$
				begin raise exception 'refused the mark settlement update'; end $$`)
			r.exec(`create trigger refuse_owed_update before update on verification_owed
				for each row execute function refuse_owed_update()`)
			restore = func() { r.exec(`drop trigger refuse_owed_update on verification_owed`) }
		}
		err := r.roundErr(r.writer)
		r.publisher.before = nil
		if restore == nil {
			t.Fatalf("the round handed the publisher nothing (round: %v)", err)
		}
		restore()
		var refusal *pgconn.PgError
		if !errors.As(err, &refusal) || refusal.Message != "refused the mark settlement update" {
			t.Fatalf("settlement returned %v, want the injected update error", err)
		}
		r.wantConclusion(head1, "", "the superseded success")
		if row := r.markOf(issue1); row.rows != 1 || !row.due {
			t.Fatalf("a superseded success whose settlement was cut short left %s's mark at %+v (round: %v), want it owed and due", issue1, row, err)
		}
		r.reader.failCheck(issue1, 1, head1)
		r.round()
		r.wantConclusion(head1, "failure", "the next pass served the interrupted settlement's mark")
		if r.marks(issue1) != 0 {
			t.Fatal("the retry left the mark owed")
		}
	})
}

// TestEachHeadThatReturnsToTheScopeIsDecidedAgain: a writer whose GitHub App or repositories differ
// from the ones the queue was last prepared for marks every open pull request of its own before it
// serves any, in the transaction that records its scope, so a change made while a head was out of
// the scope is decided when it returns. A head outside the recorded scope, or whose issue is owed,
// reads unpublished meanwhile. A restart with the scope unchanged and nothing owed marks nothing.
func TestEachHeadThatReturnsToTheScopeIsDecidedAgain(t *testing.T) {
	// twoRepositories posts a success at #1's head in wRepo and #2's head in wRepo2, both of issue1,
	// and then lets #2 fail while a writer of wRepo alone runs.
	twoRepositories := func(t *testing.T) *writerRig {
		r := newWriterRig(t)
		r.pull(1, head1, issue1)
		r.pullIn(wRepo2, 2, head2, issue1)
		r.reader.pass(issue1, 1, head1)
		r.passIn(wRepo2, issue1, 2, head2)
		r.clearMarks()
		r.owe(issue1)
		r.passOf(r.writerOf(wApp, wRepo, wRepo2))
		r.wantConclusion(head1, "success", "the writer of both repositories")
		r.wantConclusion(head2, "success", "the writer of both repositories")
		r.reader.failCheck(issue1, 2, head2)
		inputWrite(t, r.db.Pool, issue1, "k9")
		r.passOf(r.writerOf(wApp, wRepo))
		if n := r.marks(issue1); n != 0 {
			t.Fatalf("the writer of %s alone left %d marks of %s, want its mark served", wRepo, n, issue1)
		}
		return r
	}

	t.Run("a writer on, off and on again", func(t *testing.T) {
		r := newWriterRig(t)
		r.pull(1, head1, issue1)
		r.reader.pass(issue1, 1, head1)
		r.clearMarks()
		r.owe(issue1)
		r.passOf(r.writerOf(wApp, wRepo))
		r.wantConclusion(head1, "success", "the first writer")
		r.reader.failCheck(issue1, 1, head1)
		inputWrite(t, r.db.Pool, issue1, "k9")
		if r.postedAt(wRepo, head1) {
			t.Fatalf("while no writer runs and %s is owed, #1's head reads its old success posted; want unpublished", issue1)
		}
		r.passOf(r.writerOf(wApp, wRepo))
		r.wantConclusion(head1, "failure", "the writer on again")
	})

	t.Run("a repository removed from the scope and returned", func(t *testing.T) {
		r := twoRepositories(t)
		if r.postedAt(wRepo2, head2) {
			t.Fatalf("with %s outside the writer's scope, #2's head reads its old success posted; want unpublished: no writer keeps it", wRepo2)
		}
		var pending []bool
		r.publisher.before = func(context.Context, *pgxpool.Conn) {
			pending = append(pending, r.postedAt(wRepo2, head2))
		}
		r.passOf(r.writerOf(wApp, wRepo, wRepo2))
		r.publisher.before = nil
		r.wantConclusion(head2, "failure", "the writer once "+wRepo2+" returned to its scope")
		if len(pending) == 0 || pending[0] {
			t.Fatalf("before the returned head was posted Published read it posted %v, want unpublished while its issue is owed", pending)
		}
	})

	t.Run("a return whose marks fail records no scope", func(t *testing.T) {
		r := twoRepositories(t)
		restore := r.refuseOwedInserts()
		r.passOf(r.writerOf(wApp, wRepo, wRepo2))
		restore()
		r.wantConclusion(head2, "success", "the writer whose marks were refused")
		r.passOf(r.writerOf(wApp, wRepo, wRepo2))
		r.wantConclusion(head2, "failure", "the next writer of both repositories")
	})

	t.Run("an App switched and back, the other App stopped before it served", func(t *testing.T) {
		r := newWriterRig(t)
		r.pull(1, head1, issue1)
		r.reader.pass(issue1, 1, head1)
		r.clearMarks()
		r.owe(issue1)
		r.passOf(r.writerOf(wApp, wRepo))
		r.wantConclusion(head1, "success", "App A's writer")
		r.reader.failCheck(issue1, 1, head1)
		inputWrite(t, r.db.Pool, issue1, "k9")
		r.failReads(issue1, errors.New("the process stopped"))
		r.passOf(r.writerOf(otherApp, wRepo))
		r.failReads(issue1, nil)
		if r.postedAt(wRepo, head1) {
			t.Fatalf("while App B's writer holds the scope, App A's success at #1's head reads posted; want unpublished")
		}
		r.passOf(r.writerOf(wApp, wRepo))
		r.wantConclusion(head1, "failure", "App A's writer once it returned")
	})

	t.Run("a restart with the scope unchanged and nothing owed", func(t *testing.T) {
		r := newWriterRig(t)
		r.pull(1, head1, issue1)
		r.pull(2, head2, issue2)
		r.reader.pass(issue1, 1, head1)
		r.reader.failCheck(issue2, 2, head2)
		r.clearMarks()
		r.owe(issue1)
		r.owe(issue2)
		r.passOf(r.writerOf(wApp, wRepo))
		reads, handed := r.readsSoFar(), len(r.publisher.handed())
		r.passOf(r.writerOf(wApp, wRepo))
		if got := r.readsSoFar(); got != reads {
			t.Fatalf("a restart with nothing changed read the evidence %d times, want none", got-reads)
		}
		if got := len(r.publisher.handed()); got != handed {
			t.Fatalf("a restart with nothing changed handed the publisher %d posts, want none", got-handed)
		}
		if n := r.count(`select count(*) from verification_owed`); n != 0 {
			t.Fatalf("a restart with nothing changed left %d marks, want none", n)
		}
	})
}

// TestABootCatchUpServesAnIssueThatIsAlreadyOwed: a writer's first pass marks every open pull
// request of its scope through the one upsert that input writes use, so an issue that is already
// owed keeps its one row, and the pass serves it.
func TestABootCatchUpServesAnIssueThatIsAlreadyOwed(t *testing.T) {
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.reader.pass(issue1, 1, head1)
	r.clearMarks()
	r.owe(issue1)
	r.passOf(r.writerOf(wApp, wRepo))
	r.wantConclusion(head1, "success", "the first pass")
	if n := r.marks(issue1); n != 0 {
		t.Fatalf("the first pass left %d marks of %s, want none", n, issue1)
	}
}

// TestPublishedAnswersNotPostedOutsideTheWritersScope: Published answers posted only for a run of the
// GitHub App the writer's scope records, at a repository of that scope, while no issue that owns a
// pull request open at the head is owed, whether or not that mark is due yet.
func TestPublishedAnswersNotPostedOutsideTheWritersScope(t *testing.T) {
	r := newOwedRig(t)
	r.exec(t, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key)
		values ('acme/widgets', 10, '{a}', 'feature/ten', 'main', 'open', 'OWE-1')`)
	r.postRun(t, publishedRepo, owedHeadA, "Dispatch verification", "success", 5, true)
	r.exec(t, `delete from verification_owed`)
	if got := r.published(t, publishedRepo, owedHeadA); got.posted {
		t.Fatalf("with no writer scope recorded Published answers %+v, want posted false: no writer keeps the run", got)
	}
	for _, c := range []struct {
		name    string
		app     int64
		repos   string
		backoff bool
		want    bool
	}{
		{name: "the writer's App and repository", app: 42, repos: "{acme/widgets}", want: true},
		{name: "another App's writer", app: 43, repos: "{acme/widgets}"},
		{name: "a writer of other repositories", app: 42, repos: "{acme/gadgets}"},
		{name: "the owning issue's mark in its backoff", app: 42, repos: "{acme/widgets}", backoff: true},
	} {
		r.exec(t, `delete from verification_owed`)
		r.exec(t, `delete from verification_writer_scope`)
		if _, err := r.db.Pool.Exec(t.Context(), `insert into verification_writer_scope (app_id, repos) values ($1, $2::text[])`, c.app, c.repos); err != nil {
			t.Fatal(err)
		}
		if c.backoff {
			r.exec(t, `select verification_owe('OWE-1')`)
			r.exec(t, `update verification_owed set failures = 2, due_at = now() + interval '1 hour' where issue_key = 'OWE-1'`)
		}
		if got := r.published(t, publishedRepo, owedHeadA); got.posted != c.want || got.conclusion != "success" || got.revision != 5 {
			t.Errorf("%s: Published answers %+v, want success at revision 5, posted %t", c.name, got, c.want)
		}
	}
}

func TestASupersededHeadDoesNotResetAnotherHeadsFailureBackoff(t *testing.T) {
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.pull(2, head2, issue1)
	r.reader.pass(issue1, 1, head1)
	r.reader.pass(issue1, 2, head2)
	r.reader.onRead[3] = func() { r.reader.fail[issue1] = errors.New("the second head's evidence is unreadable") }
	r.publisher.before = func(context.Context, *pgxpool.Conn) {
		r.exec(`insert into verification_decisions (repo, number, head_sha, issue_key, pass, legion_pr, counted, missing)
			values ($1, 1, $2, $3, false, false, '[]', '[{"kind":"check","detail":"retracted"}]')`, wRepo, head1, issue1)
	}
	r.round()
	r.wantConclusion(head1, "", "the queued success was superseded")
	if mark := r.markOf(issue1); mark.rows != 1 || mark.failures != 1 || mark.due {
		t.Fatalf("superseded and failed heads left the shared issue's mark %+v, want one failure and a retry later", mark)
	}
}

func TestCatchUpDoesNotWakeAnotherWriter(t *testing.T) {
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.clearMarks()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	listener, err := r.db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Release()
	if _, err := listener.Exec(ctx, `listen dispatch_verification_owed`); err != nil {
		t.Fatal(err)
	}
	r.catchUp(r.writer)
	if n := r.marks(issue1); n != 1 {
		t.Fatalf("catch-up marked %d issues, want one", n)
	}
	r.exec(`select pg_notify('dispatch_verification_owed', 'sentinel')`)
	got, err := listener.Conn().WaitForNotification(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got.Payload != "sentinel" {
		t.Fatalf("catch-up emitted a notification before the sentinel: %+v", got)
	}
}

func TestFailedSharedHeadPlanningIsNotRetriedWithinTheRound(t *testing.T) {
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.pull(2, head1, issue2)
	r.reader.pass(issue1, 1, head1)
	r.reader.pass(issue2, 2, head1)
	r.reader.onRead[1] = func() { r.reader.fail[issue1] = errors.New("the head's first read failed") }
	r.reader.onRead[2] = func() { delete(r.reader.fail, issue1) }
	r.round()
	if reads := r.readsSoFar(); reads != 1 || len(r.github.Posted()) != 0 {
		t.Fatalf("a failed head read was retried in the same round: %d evidence reads, %d posts", reads, len(r.github.Posted()))
	}
	for _, issue := range []string{issue1, issue2} {
		if mark := r.markOf(issue); mark.rows != 1 || mark.failures != 1 {
			t.Fatalf("the failed shared head left %s at %+v, want one failed mark", issue, mark)
		}
	}
	r.clock.Advance(time.Minute)
	r.round()
	r.wantConclusion(head1, "success", "the following round could read both pull requests")
}
