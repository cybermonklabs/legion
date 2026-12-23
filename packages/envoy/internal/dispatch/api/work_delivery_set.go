package api

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var bindingHooks []func(context.Context, *server, pgx.Tx, engineIssue, model.Actor, []engineevent.EngineDeliveryPullRequest) error

func (s *server) putWorkDeliverySet(w http.ResponseWriter, r *http.Request) {
	body := v2Body[engineevent.EngineDeliverySetRequest](r)
	if !s.requireWorkSession(w, r) {
		return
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
		configured := make(map[string]bool)
		for _, binding := range bindings {
			allowed, found := configured[binding.Repo]
			if !found {
				allowed, err = delivery.ProjectConfiguresRepository(ctx, tx, issue.Project, binding.Repo)
				if err != nil {
					return zero, err
				}
				configured[binding.Repo] = allowed
			}
			if !allowed {
				return workBindingConflict()
			}
			var attribution *string
			err = tx.QueryRow(ctx, `select issue_key from pull_request_heads
				where lower(repo)=$1 and number=$2 and read_via is null
				order by (repo=$1) desc,repo limit 1`, binding.Repo, binding.Number).Scan(&attribution)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return zero, err
			}
			if attribution != nil && *attribution != binding.CarrierIssue {
				return workBindingConflict()
			}
			if binding.CarrierIssue != issue.Key {
				if attribution == nil {
					return workBindingConflict()
				}
				project, _, err := issueProject(ctx, tx, binding.CarrierIssue)
				if err != nil {
					return zero, err
				}
				if project != issue.Project {
					return workBindingConflict()
				}
			}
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
		for _, hook := range bindingHooks {
			if err := hook(ctx, s, tx, issue, actor, bindings); err != nil {
				return zero, err
			}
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
			set carrier_issue = case when $6 then excluded.carrier_issue else work_pr_bindings.carrier_issue end,
			    task_id = case when $6 then excluded.task_id else work_pr_bindings.task_id end
			where work_pr_bindings.issue_key = excluded.issue_key and ($6 or work_pr_bindings.task_id = excluded.task_id)`,
			binding.Repo, binding.Number, issue, binding.TaskID, binding.CarrierIssue, updateCarrier)
		if err != nil || tag.RowsAffected() == 0 {
			return false, err
		}
	}
	return true, nil
}
