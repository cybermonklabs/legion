package store

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

//nolint:paralleltest // it installs process-wide lock histograms.
func TestAQueuedOwnerLockIsTimedByTheServer(t *testing.T) {
	database := openTestStore(t)
	ctx := testwait.Context(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('TIM', 'Timing', 'alice@example.com');
		insert into issues (key, number, project_key, rank, title, created_by) values ('TIM-1', 1, 'TIM', 'a', 'One', '{}')`); err != nil {
		t.Fatal(err)
	}
	met := metrics.New()
	advisorystore.Instrument(met)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	batch := NewWriteBatch(ctx)
	batch.Queue("run before the lock", `select pg_sleep(2)`)
	var project string
	QueueOwnerRow(&batch, IssueOwner("TIM-1"), &project)
	if err := batch.Send(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if project != "TIM" {
		t.Errorf("owner row callback read project %q, want TIM", project)
	}
	count, seconds := -1, -1.0
	for line := range strings.SplitSeq(string(met.Text("envoy_dispatch_advisory_lock_wait_seconds")), "\n") {
		if value, ok := strings.CutPrefix(line, `envoy_dispatch_advisory_lock_wait_seconds_count{lock="owner-lock/issue"} `); ok {
			count, err = strconv.Atoi(value)
		} else if value, ok := strings.CutPrefix(line, `envoy_dispatch_advisory_lock_wait_seconds_sum{lock="owner-lock/issue"} `); ok {
			seconds, err = strconv.ParseFloat(value, 64)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if count != 1 || seconds < 0 || seconds >= 1 {
		t.Errorf("queued lock behind two seconds of work observed %d waits, %g seconds; want once below one second", count, seconds)
	}
}
