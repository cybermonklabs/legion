package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
)

func TestA1CheckSettlementUsesTheRecordedRoundAndKeepsItSymbolic(t *testing.T) {
	r := newWorkReportRig(t)
	ctx := t.Context()
	const repo = "example/project"
	head := strings.Repeat("a", 40)
	if err := delivery.UpsertPullRequestHead(ctx, r.database.Pool, nil, delivery.PullRequestHead{
		Repo: repo, Number: 31, HeadSHA: head, HeadRef: "work", BaseRef: "main", State: "open", IssueKey: &r.issueKey,
		AttributionSource: "title", AttributionComplete: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.database.Pool.Exec(ctx, `with scope as (update issues set mode='a1',status='in_progress' where key=$1)
		insert into work_pr_bindings(repo,number,issue_key,task_id,carrier_issue) values ($2,31,$1,'implementation',$1)`, r.issueKey, repo); err != nil {
		t.Fatal(err)
	}
	requireWorkEngineStatus(t, r.postFact(t, r.credential(t, legionDaemonToken), r.fact("running", reportWorkerSession)), http.StatusOK)
	report := r.report()
	report["work_round"] = 3
	report["evidence"] = map[string]any{"end_commit": head, "pull_requests": []map[string]any{{"repo": repo, "number": 31, "head": head}}}
	requireWorkEngineStatus(t, r.postReport(t, r.worker, report), http.StatusOK)
	var artifact string
	if err := r.database.Pool.QueryRow(ctx, `select id::text from artifacts where issue_key=$1 order by id limit 1`, r.issueKey).Scan(&artifact); err != nil {
		t.Fatal(err)
	}
	computed := checkStatesComputed{artifact: &artifact, heads: []headStates{{repo: repo, head: head, pullRequests: []int{31},
		checks: []string{"manual", "ci"}, states: []checkStateAt{
			{check: "manual", state: "yes", version: 1},
			{check: "ci", isCI: true, state: "no", reason: "fail", version: 1, ciCase: "failure", ciRun: "ci-run-701", ciLink: "https://github.com/example/project/runs/701"},
		}}}}
	settler := newCheckStatesSettler(Deps{Store: r.database, Events: events.NewBroker()}, nil, checkStatesSchedule{}, checkStatesHooks{})
	if err := settler.prepareEngineCheckStateHooks(ctx, r.issueKey, &computed); err != nil {
		t.Fatal(err)
	}
	if _, err := settler.publish(ctx, r.issueKey, nil, 0, computed); err != nil {
		t.Fatal(err)
	}
	var checks, failures json.RawMessage
	var owed int
	if err := r.database.Pool.QueryRow(ctx, `select
		(select engine_payload->'payload' from events where issue_key=$1 and type='work.round_outcome'),
		(select engine_payload->'payload' from events where issue_key=$1 and type='work.ci_failure'),
		(select count(*) from work_obligations where addressed_issue=$1)`, r.issueKey).Scan(&checks, &failures, &owed); err != nil {
		t.Fatal(err)
	}
	var outcome engineevent.WorkRoundOutcomeEngine
	var failure engineevent.WorkCIFailureEngine
	if err := json.Unmarshal(checks, &outcome.Payload); err != nil || outcome.Payload.WorkRound != 3 || outcome.Payload.Outcome != "pass" || outcome.Payload.ObligationID != nil {
		t.Fatalf("the passing non-CI check should decide round 3 without an obligation: %s (%v)", checks, err)
	}
	if err := json.Unmarshal(failures, &failure.Payload); err != nil || failure.Payload.WorkRound != 3 || owed != 0 {
		t.Fatalf("CI should notify the A1 cursor about round 3, and no obligation: %s, count=%d (%v)", failures, owed, err)
	}
}
