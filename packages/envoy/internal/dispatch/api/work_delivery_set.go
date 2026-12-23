package api

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var bindingHooks []func(context.Context, *server, pgx.Tx, engineIssue, model.Actor, []engineevent.EngineDeliveryPullRequest) error

func (s *server) putWorkDeliverySet(w http.ResponseWriter, r *http.Request) {
	body := v2Body[engineevent.EngineDeliverySetRequest](r)
	if !s.requireWorkSession(w, r) {
		return
	}
	for _, binding := range body.PullRequests {
		if binding.Repo == "" || binding.Number <= 0 || binding.TaskID == "" || binding.CarrierIssue == "" {
			writeError(w, r, apicode.StatusWriteInput, "each delivery pull request needs its repository, number, task and carrier issue")
			return
		}
	}
	s.commitEngineRequest(w, r, r.PathValue("key"), engineRequest{
		ID: body.RequestID, Kind: "delivery_set", RunEpoch: body.RunEpoch,
		ModeEpoch: body.ModeEpoch, ExpectedRevision: body.ExpectedRevision,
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
		bound, err := bindWorkPullRequests(ctx, tx, issue.Key, bindings, true)
		if err != nil {
			return zero, err
		}
		if !bound {
			return workBindingConflict()
		}
		for _, binding := range bindings {
			if err := moveWorkTask(ctx, tx, issue.Key, binding.TaskID); err != nil {
				return zero, err
			}
		}
		if _, err := tx.Exec(ctx, `insert into work_delivery_sets (issue_key, record_revision, verification_version, delivers, pull_requests)
			values ($1,$2,$3,$4,$5) on conflict (issue_key) do update set record_revision = excluded.record_revision,
			verification_version = excluded.verification_version, delivers = excluded.delivers, pull_requests = excluded.pull_requests`,
			issue.Key, revision, body.VerificationVersion, body.Delivers, bindings); err != nil {
			return zero, err
		}
		for _, hook := range bindingHooks {
			if err := hook(ctx, s, tx, issue, actor, bindings); err != nil {
				return zero, err
			}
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

func bindWorkPullRequests(ctx context.Context, tx pgx.Tx, issue string, bindings []engineevent.EngineDeliveryPullRequest, updateCarrier bool) (bool, error) {
	// Different issues can name the same pull requests. Take their uniqueness locks in one order.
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
		tag, err := tx.Exec(ctx, `insert into work_pr_bindings (repo, number, issue_key, task_id, carrier_issue)
			values ($1,$2,$3,$4,$5) on conflict (repo, number) do update
			set carrier_issue = case when $6 then excluded.carrier_issue else work_pr_bindings.carrier_issue end
			where work_pr_bindings.issue_key = excluded.issue_key and work_pr_bindings.task_id = excluded.task_id`,
			binding.Repo, binding.Number, issue, binding.TaskID, binding.CarrierIssue, updateCarrier)
		if err != nil || tag.RowsAffected() == 0 {
			return false, err
		}
	}
	return true, nil
}
