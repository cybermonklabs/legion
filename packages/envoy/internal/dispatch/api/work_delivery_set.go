package api

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) putWorkDeliverySet(w http.ResponseWriter, r *http.Request) {
	body := v2Body[engineevent.EngineDeliverySetRequest](r)
	if !s.requireWorkSession(w, r) {
		return
	}
	s.commitEngineRequest(w, r, r.PathValue("key"), engineRequest{
		ID: body.RequestID, Kind: "delivery_set", RunEpoch: body.RunEpoch,
		ModeEpoch: body.ModeEpoch, ExpectedRevision: body.ExpectedRevision,
		DeliveryBindings: workList(body.PullRequests),
		AuthorityEpoch:   &body.AuthorityEpoch,
	}, func(_ context.Context, _ pgx.Tx, issue engineIssue, actor model.Actor) (string, error) {
		return workCustodianReason(issue, actor), nil
	}, func(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor) (engineevent.EngineHTTPAnswer, error) {
		var zero engineevent.EngineHTTPAnswer
		revision, applied, err := advanceWorkRecord(ctx, tx, issue.Key, body.ExpectedRecordRevision)
		if err != nil {
			return zero, err
		}
		if !applied {
			return engineAnswerRefused("record_revision_moved"), nil
		}
		bindings := workList(body.PullRequests)
		for i := range bindings {
			bindings[i].Repo = strings.ToLower(bindings[i].Repo)
		}
		slices.SortFunc(bindings, func(a, b engineevent.EngineDeliveryPullRequest) int {
			if order := cmp.Compare(a.Repo, b.Repo); order != 0 {
				return order
			}
			return cmp.Compare(a.Number, b.Number)
		})
		for i, binding := range bindings {
			if i > 0 && bindings[i-1].Repo == binding.Repo && bindings[i-1].Number == binding.Number {
				return workBindingConflict()
			}
			conflict, err := delivery.StorePullRequestBinding(ctx, tx, issue.Key, binding)
			if err != nil {
				return zero, err
			}
			if conflict {
				return workBindingConflict()
			}
			if err := moveWorkTask(ctx, tx, issue.Key, binding.TaskID); err != nil {
				return zero, err
			}
		}
		if _, err := tx.Exec(ctx, `delete from work_pr_bindings b where b.issue_key=$1
		    and not exists (select 1 from jsonb_to_recordset($2::jsonb) pr(repo text, number bigint)
		                   where pr.repo=b.repo and pr.number=b.number)`, issue.Key, bindings); err != nil {
			return zero, err
		}
		if _, err := tx.Exec(ctx, `insert into work_delivery_sets (issue_key, record_revision, verification_version, delivers, pull_requests)
			values ($1,$2,$3,$4,$5) on conflict (issue_key) do update set record_revision = excluded.record_revision,
			verification_version = excluded.verification_version, delivers = excluded.delivers, pull_requests = excluded.pull_requests,
			invalidated_at_revision = null`,
			issue.Key, revision, body.VerificationVersion, body.Delivers, bindings); err != nil {
			return zero, err
		}
		refreshed, err := delivery.RefreshFinalizedBindings(ctx, tx, s.deps.Events, issue.Key)
		if err != nil {
			return zero, err
		}
		if pending, ok := ctx.Value(engineCommitEventsKey{}).(*[]model.Event); ok {
			*pending = append(*pending, refreshed...)
		}
		if err := s.refreshEngineCloseBasis(ctx, tx, issue.Key, actor); err != nil {
			return zero, err
		}
		return committedWorkResult(engineevent.EngineRequestDeliverySetResult{RecordRevision: revision})
	})
}

func workBindingConflict() (engineevent.EngineHTTPAnswer, error) {
	answer := engineAnswerRefused("plan_cannot_run")
	result, err := encodeJSON(engineevent.EngineRequestPlanCannotRunResult{Detail: "pull_request_bound_twice"})
	answer.Result = result
	return answer, err
}

func bindPlannedPullRequests(ctx context.Context, tx pgx.Tx, issue string, bindings []engineevent.EngineDeliveryPullRequest) (bool, error) {
	slices.SortFunc(bindings, func(a, b engineevent.EngineDeliveryPullRequest) int {
		if order := cmp.Compare(a.Repo, b.Repo); order != 0 {
			return order
		}
		return cmp.Compare(a.Number, b.Number)
	})
	for i, binding := range bindings {
		if i > 0 && bindings[i-1].Repo == binding.Repo && bindings[i-1].Number == binding.Number {
			return false, nil
		}
		tag, err := tx.Exec(ctx, `insert into work_pr_bindings (repo, number, issue_key, task_id, carrier_issue, claims_receipt)
			select $1,$2,$3,$4,$5,false
			where not exists (select from work_pr_bindings
				where repo=$1 and number=$2 and issue_key<>$3 and claims_receipt)
			on conflict (repo, number, issue_key) do update
			set carrier_issue = work_pr_bindings.carrier_issue
			where work_pr_bindings.task_id = excluded.task_id`,
			binding.Repo, binding.Number, issue, binding.TaskID, binding.CarrierIssue)
		if err != nil || tag.RowsAffected() == 0 {
			return false, err
		}
	}
	return true, nil
}
