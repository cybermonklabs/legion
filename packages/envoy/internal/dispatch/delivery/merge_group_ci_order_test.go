package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestANewMergeGroupAndABatchOfItsCIRowsDoNotDeadlock(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo = "octo-org/octo-repo"
	commit := sha("7")
	claimMarkExec(t, pool, `insert into ci_check_suites (stub, check_suite_id, repo, head_sha, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
		select true, n, $1, $2, now(), now(), 1, 1, 'seed' from generate_series(9101, 9102) n`, repo, commit)
	claimMarkExec(t, pool, `insert into ci_check_runs (stub, check_run_id, repo, head_sha, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
		values (true, 9201, $1, $2, now(), now(), 1, 1, 'seed')`, repo, commit)
	claimMarkExec(t, pool, `insert into ci_workflow_runs (run_id, run_attempt, check_suite_id, repo, head_sha, path, event, status, updated_at,
		first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
		values (9301, 1, 9101, $1, $2, 'ci.yml', 'push', 'queued', now(), now(), now(), 1, 1, 'seed')`, repo, commit)
	var raws []cievents.Raw
	for i, message := range []struct{ kind, body string }{
		{contracts.GithubCheckSuite, fmt.Sprintf(`{"action":"completed","repository":{"id":1,"full_name":%q,"default_branch":"main"},"check_suite":{"id":9101,"head_sha":%q,"status":"completed","conclusion":"success","updated_at":"2026-12-29T01:00:00Z","app":{"id":15368,"slug":"github-actions"}}}`, repo, commit)},
		{contracts.GithubCheckSuite, fmt.Sprintf(`{"action":"completed","repository":{"id":1,"full_name":%q,"default_branch":"main"},"check_suite":{"id":9102,"head_sha":%q,"status":"completed","conclusion":"success","updated_at":"2026-12-29T01:00:00Z","app":{"id":15368,"slug":"github-actions"}}}`, repo, commit)},
		{contracts.GithubWorkflowRun, fmt.Sprintf(`{"action":"completed","repository":{"full_name":%q,"default_branch":"main"},"workflow_run":{"id":9301,"run_attempt":1,"check_suite_id":9101,"head_sha":%q,"path":"ci.yml","event":"push","head_branch":"feature","status":"completed","conclusion":"success","updated_at":"2026-12-29T01:00:00Z","run_started_at":"2026-12-29T00:00:00Z"}}`, repo, commit)},
	} {
		envelope := ciEnvelope(message.kind, fmt.Sprintf("group-order-%d", i), message.body)
		data, err := json.Marshal(envelope)
		if err != nil {
			t.Fatal(err)
		}
		raw := cievents.Raw{Stream: bus.Stream, Subject: envelope.Topic, Data: data, StreamEpoch: 2, StreamSeq: uint64(i + 10), PublishedAt: time.Now()}
		if _, err := cievents.Decode(raw); err != nil {
			t.Fatal(err)
		}
		raws = append(raws, raw)
	}
	group := crossingWriter{"the first record of the merge group", func(ctx context.Context, pool *store.Pool) error {
		_, err := RecordWindowEnvelope(ctx, pool, []string{repo}, fmt.Sprintf(`{"kind":"merge_group","action":"checks_requested","repo":%q,"head_sha":%q,"head_ref":"refs/heads/gh-readonly-queue/main/pr-11-base","base_sha":"base"}`, repo, commit))
		return err
	}}
	batch := crossingWriter{"the CI batch", func(ctx context.Context, pool *store.Pool) error {
		return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			results, err := cievents.ApplyBatch(ctx, tx, cievents.NewRegistry(cievents.CheckSuiteHandler(), cievents.WorkflowRunHandler()), raws)
			if err != nil {
				return err
			}
			for _, result := range results {
				if result.Parked != "" || result.Refused != "" {
					return fmt.Errorf("message was not applied: parked %q, refused %q: %w", result.Parked, result.Refused, result.Err)
				}
			}
			return nil
		})
	}}
	if !crossBehindALock(t, pool, `select 1 from ci_check_runs where check_run_id = 9201 for update`, group, batch) {
		t.Fatal("the batch ended before the group, so the writers did not cross")
	}
	var groups int
	if err := pool.QueryRow(ctx, `select count(*) from merge_window_merge_groups where repo = $1 and head_sha = $2`, repo, commit).Scan(&groups); err != nil || groups != 1 {
		t.Errorf("groups after both writes: %d, %v; want one", groups, err)
	}
}
