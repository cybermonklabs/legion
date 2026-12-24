package cievents

import (
	"context"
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

// A job that completed failed, or that ran the refusal mark step, is owed one read of its log; a job
// that passed, or that skipped the mark step, is owed none; a second delivery of a completion owes
// nothing more and notifies no reader again. Mutants: the conclusion not checked (every job owed;
// fails); a skipped mark counted (fails); no notice (the listener hears nothing; fails).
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
	applyOwed(t, pool,
		completedJobDelivery(t, 7101, "failure", nil, 1),
		completedJobDelivery(t, 7102, "success", ran, 2),
		completedJobDelivery(t, 7103, "success", skipped, 3),
		completedJobDelivery(t, 7104, "success", nil, 4),
		completedJobDelivery(t, 7105, "cancelled", nil, 5),
		jobDeliveryOf(t, 7106, 8106, 1, strings.Repeat("c", 40), "in_progress", stamp(1), 6))
	want := map[int64]int64{7101: 8101, 7102: 8102}
	if got := owedJobs(t, pool); len(got) != len(want) || got[7101] != want[7101] || got[7102] != want[7102] {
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
	if notices != 2 {
		t.Fatalf("%d notices on %s, want 2", notices, JobLogOwedChannel)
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
	if got := owedJobs(t, pool); len(got) != 1 || got[7102] != 8102 {
		t.Fatalf("after a second delivery of job 7101 the unread jobs are %v, want only 7102", got)
	}
}
