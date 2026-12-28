package cievents

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func completedJobDelivery(t *testing.T, id int64, conclusion string, steps []map[string]any, delivery uint64) Message {
	t.Helper()
	job := map[string]any{"id": id, "run_id": id + 1000, "run_attempt": 1, "head_sha": strings.Repeat("c", 40),
		"status": "completed", "conclusion": conclusion, "started_at": githubTime(stamp(1)), "completed_at": githubTime(stamp(2)),
		"steps": steps}
	return deliveryOf(t, contracts.GithubWorkflowJob, mustJSON(t, map[string]any{
		"action": "completed", "workflow_job": job, "repository": testRepository("main"),
	}), delivery)
}

func applyOwed(t *testing.T, pool *store.Pool, msgs ...Message) {
	t.Helper()
	for _, msg := range msgs {
		tx, err := pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := JobLogOwedHandler().Apply(t.Context(), tx, msg); err != nil {
			_ = tx.Rollback(t.Context())
			t.Fatalf("apply job %d's message: %v", msg.StreamSeq, err)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

func owedJobs(t *testing.T, pool *store.Pool) map[int64]int64 {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select job_id, run_id from ci_job_logs_owed where repo = $1 and read_at is null`, testRepo)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	owed := map[int64]int64{}
	for rows.Next() {
		var job, run int64
		if err := rows.Scan(&job, &run); err != nil {
			t.Fatal(err)
		}
		owed[job] = run
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return owed
}

// A job that completed failed or timed out, that was cancelled after a step ran, or that ran the
// refusal mark step, is owed one read of its log; a job that passed, or that skipped the mark step,
// or that was cancelled before any step ran, is owed none; a second delivery of a completion owes
// nothing more and notifies no reader again. Mutants: the conclusion not checked (every job owed;
// fails); a skipped mark counted (fails); no notice (the listener hears nothing; fails); timed_out
// or a cancelled job that ran a step left out (7107 or 7108 not owed; fails).
func TestAFailedJobOrOneThatRanTheRefusalMarkIsOwedOneReadOfItsLog(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	listener, err := pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Release()
	if _, err := listener.Exec(t.Context(), `listen `+JobLogOwedChannel); err != nil {
		t.Fatal(err)
	}
	ran := []map[string]any{{"name": "Set up job", "conclusion": "success"}, {"name": RefusalMarkStep, "conclusion": "success"}}
	skipped := []map[string]any{{"name": "Set up job", "conclusion": "success"}, {"name": RefusalMarkStep, "conclusion": "skipped"}}
	started := []map[string]any{{"name": "Set up job", "conclusion": "success"}, {"name": "Run the tests", "conclusion": "cancelled"}}
	unstarted := []map[string]any{{"name": "Set up job", "conclusion": "skipped"}}
	applyOwed(t, pool,
		completedJobDelivery(t, 7101, "failure", nil, 1),
		completedJobDelivery(t, 7102, "success", ran, 2),
		completedJobDelivery(t, 7103, "success", skipped, 3),
		completedJobDelivery(t, 7104, "success", nil, 4),
		completedJobDelivery(t, 7105, "cancelled", unstarted, 5),
		jobDeliveryOf(t, 7106, 8106, 1, strings.Repeat("c", 40), "in_progress", stamp(1), 6),
		completedJobDelivery(t, 7107, "timed_out", nil, 8),
		completedJobDelivery(t, 7108, "cancelled", started, 9))
	want := map[int64]int64{7101: 8101, 7102: 8102, 7107: 8107, 7108: 8108}
	if got := owedJobs(t, pool); !maps.Equal(got, want) {
		t.Fatalf("owed jobs %v, want %v", got, want)
	}
	notices := 0
	for {
		wait, cancel := context.WithTimeout(t.Context(), time.Second)
		_, err := listener.Conn().WaitForNotification(wait)
		cancel()
		if err != nil {
			break
		}
		notices++
	}
	if notices != 4 {
		t.Fatalf("%d notices on %s, want 4", notices, JobLogOwedChannel)
	}
	if _, err := pool.Exec(t.Context(), `update ci_job_logs_owed set read_at = now() where job_id = 7101`); err != nil {
		t.Fatal(err)
	}
	applyOwed(t, pool, completedJobDelivery(t, 7101, "failure", nil, 7))
	wait, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, err := listener.Conn().WaitForNotification(wait); err == nil {
		t.Fatal("a second delivery of job 7101's completion notified the reader again")
	}
	if got := owedJobs(t, pool); !maps.Equal(got, map[int64]int64{7102: 8102, 7107: 8107, 7108: 8108}) {
		t.Fatalf("after a second delivery of job 7101 the unread jobs are %v, want 7102, 7107 and 7108", got)
	}
}

// receiptJob is a completed job whose steps are a set-up step that ran, then each named step with
// its conclusion.
func receiptJob(t *testing.T, id int64, conclusion string, delivery uint64, steps ...[2]string) Message {
	t.Helper()
	ran := []map[string]any{{"name": "Set up job", "conclusion": "success"}}
	for _, step := range steps {
		ran = append(ran, map[string]any{"name": step[0], "conclusion": step[1]})
	}
	return completedJobDelivery(t, id, conclusion, ran, delivery)
}

// A job's refusal receipt, the last step's name as GitHub expanded it ("github-rate-refusals <n>
// whole|lost", or "github-rate-refusals unknown" where the count was not taken), read from the
// delivery with no GitHub call, decides which logs are downloaded: a failed job always; any job
// whose receipt counts a refusal, says lost or says unknown; no other passing or cancelled job. A job
// cancelled after a step ran with no receipt (a job past its timeout arrives cancelled) is owed an
// unread line with no download. A receipt GitHub did not expand, or a receipt step that did not run,
// is no receipt. Each row carries the receipt and the job's start and end. Mutants: m-R6a (the
// receipt not read: job 7303 not owed; fails); m-R6b (a cancelled job with no receipt downloaded:
// job 7307 download true; fails); m-R6c ("0 whole" suppressing a failed job: 7302 not owed; fails).
func TestAJobsReceiptDecidesWhetherItsLogIsDownloaded(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	const unexpanded = "github-rate-refusals ${{ steps.github-rate-refusals.outputs.receipt || 'unknown' }}"
	ran := func(name string) [2]string { return [2]string{name, "success"} }
	work := [2]string{"Run the tests", "cancelled"}
	applyOwed(t, pool,
		receiptJob(t, 7301, "failure", 1),
		receiptJob(t, 7302, "failure", 2, ran("github-rate-refusals 0 whole")),
		receiptJob(t, 7303, "success", 3, ran("github-rate-refusals 2 whole")),
		receiptJob(t, 7304, "success", 4, ran("github-rate-refusals 0 lost")),
		receiptJob(t, 7305, "success", 5, ran("github-rate-refusals 0 whole")),
		receiptJob(t, 7306, "success", 6),
		receiptJob(t, 7307, "cancelled", 7, work),
		receiptJob(t, 7308, "cancelled", 8, work, ran("github-rate-refusals 1 whole")),
		receiptJob(t, 7309, "cancelled", 9, work, ran("github-rate-refusals 0 whole")),
		receiptJob(t, 7310, "cancelled", 10, work, ran("github-rate-refusals unknown")),
		receiptJob(t, 7311, "success", 11, ran(unexpanded)),
		receiptJob(t, 7312, "cancelled", 12, work, [2]string{unexpanded, ""}),
		completedJobDelivery(t, 7313, "cancelled", []map[string]any{{"name": "Set up job", "conclusion": "skipped"}}, 13),
		receiptJob(t, 7314, "success", 14, [2]string{"github-rate-refusals 3 whole", "skipped"}),
		receiptJob(t, 7315, "timed_out", 15, ran("github-rate-refusals 0 whole")))
	rows, err := pool.Query(t.Context(), `select job_id, download, coalesce(receipt, ''), job_started_at, job_completed_at
		from ci_job_logs_owed where repo = $1`, testRepo)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[int64]string{}
	for rows.Next() {
		var job int64
		var download bool
		var receipt string
		var started, completed time.Time
		if err := rows.Scan(&job, &download, &receipt, &started, &completed); err != nil {
			t.Fatal(err)
		}
		if !started.Equal(stamp(1)) || !completed.Equal(stamp(2)) {
			t.Errorf("job %d's row carries the times %s and %s, want the job's %s and %s", job, started, completed, stamp(1), stamp(2))
		}
		got[job] = fmt.Sprintf("%v %s", download, receipt)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := map[int64]string{
		7301: "true ",
		7302: "true 0 whole",
		7303: "true 2 whole",
		7304: "true 0 lost",
		7307: "false ",
		7308: "true 1 whole",
		7310: "true unknown",
		7312: "false ",
		7315: "true 0 whole",
	}
	if !maps.Equal(got, want) {
		t.Errorf("owed rows %v, want %v", got, want)
	}
}
