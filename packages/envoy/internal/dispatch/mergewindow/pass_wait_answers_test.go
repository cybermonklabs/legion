package mergewindow_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// If this test fails because it is brittle, delete it.
func TestAPassWhoseProjectStaysBusyRecordsItsRetry(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const repo = "cybermonklabs/legion"
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee, default_repo) values ('ACME', 'Acme', 'alice', $1)`,
		`insert into merge_window_passes (repo) values ($1)`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement, repo); err != nil {
			t.Fatal(err)
		}
	}
	lease, err := storetest.SecondProcess(t, database).Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	deadlines, ended := clocktest.New(time.Now()), make(chan struct{})
	evaluator := &mergewindow.Evaluator{Pool: database.Pool, Clock: deadlines}
	storetest.AnswerAfterWait(t, database, func(ctx context.Context, tx pgx.Tx) error {
		return store.LockOwner(ctx, tx, store.ProjectOwner("ACME"))
	}, func() time.Time {
		defer close(ended)
		return mergewindow.FinishPass(evaluator, lease, repo, "the judged input", true, time.Time{}, 0, false, nil)
	}, func(*store.Store) error {
		deadlines.Advance(5 * time.Second)
		<-ended
		return nil
	})
	var retries, completed bool
	var failures int
	if err := database.Pool.QueryRow(t.Context(), `select retry_at is not null, failures, coalesce(completed, '') <> '' from merge_window_passes where repo = $1`,
		repo).Scan(&retries, &failures, &completed); err != nil {
		t.Fatal(err)
	}
	if !retries || failures != 1 || completed {
		t.Errorf("the pass that could not tell its project has a retry=%t, %d failures and is complete=%t; want true, 1 and false", retries, failures, completed)
	}
}
