//go:build testhooks

package legion_test

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestPullFreeTestingPlacementsReadsOneSnapshotAcrossTake(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "work", "role": "implementer", "merges": false},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"work"}},
		map[string]any{"id": "late", "role": "tester", "attests": []string{"work"}})
	const head = apitest.TaskWorkflowHead
	producer := f.Worker(t, "session-snapshot-producer")
	work := f.Take(t, "work", f.Team)
	f.ReportFor(t, work, f.ConfirmRevision(t, work, producer, head), producer,
		report.Facts{Summary: "Produced pull-free work", Commit: head, Body: "{}"})
	test := f.Take(t, "test", f.Team)
	f.ConfirmRevision(t, test, f.Worker(t, "session-snapshot-tester"), head)

	var late string
	pool := &testerSnapshotPool{Pool: f.Database.Pool, beforeInputs: func() {
		if late != "" {
			t.Fatal("the snapshot attempted to read inputs more than once")
		}
		late = f.Take(t, "late", f.Team)
	}}
	defer func() {
		if failure := recover(); failure != nil {
			t.Errorf("fact read panicked after signed Take committed attempt %q between queries: %v", late, failure)
		}
	}()
	placements, err := workflowstore.PullFreeTestingPlacements(t.Context(), pool, f.Issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	if late == "" {
		t.Fatal("the signed Take did not run at the attempt/input boundary")
	}
	if len(placements) != 1 || placements[0].Repository != apitest.SettlementRepo ||
		placements[0].Revision != head || placements[0].PullRequest != 0 {
		t.Fatalf("the read must keep only the prior pull-free placement, got %+v", placements)
	}
	fresh := apitest.TaskAttemptIn(t, f.Workflow(t), late)
	if len(fresh.Inputs) != 1 || fresh.Inputs[0] != (report.AttemptInput{Attempt: work, Attests: true}) {
		t.Fatalf("the next snapshot did not see the signed Take and input: %+v", fresh)
	}
}

type testerSnapshotPool struct {
	*store.Pool
	beforeInputs func()
}

func (p *testerSnapshotPool) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	p.interleave(sql)
	return p.Pool.Query(ctx, sql, args...)
}

func (p *testerSnapshotPool) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	tx, err := p.Pool.BeginTx(ctx, options)
	if err != nil {
		return nil, err
	}
	return testerSnapshotTx{Tx: tx, pool: p}, nil
}

func (p *testerSnapshotPool) interleave(sql string) {
	if strings.Contains(sql, "select attempt::text, input_attempt::text, attests from workflow_task_attempt_inputs") {
		p.beforeInputs()
	}
}

type testerSnapshotTx struct {
	pgx.Tx
	pool *testerSnapshotPool
}

func (tx testerSnapshotTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	tx.pool.interleave(sql)
	return tx.Tx.Query(ctx, sql, args...)
}
