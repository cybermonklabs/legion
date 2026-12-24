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
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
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
		valid, err := s.deliveryCheckHeld(ctx, tx, issue.Key, body)
		if err != nil {
			return zero, err
		}
		if !valid {
			return workDeliverySetRefusal("delivery_check_not_in_verification")
		}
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
			held, err := storeWorkPRContributors(ctx, tx, issue.Key, binding)
			if err != nil {
				return zero, err
			}
			if !held {
				return workDeliverySetRefusal("unresolved_contributing_task")
			}
		}
		if _, err := tx.Exec(ctx, `delete from work_pr_bindings b where b.issue_key=$1
		    and not exists (select 1 from jsonb_to_recordset($2::jsonb) pr(repo text, number bigint)
		                   where pr.repo=b.repo and pr.number=b.number)`, issue.Key, bindings); err != nil {
			return zero, err
		}
		if _, err := tx.Exec(ctx, `insert into work_delivery_sets
			(issue_key, record_revision, verification_version, delivers, pull_requests, delivery_check)
			values ($1,$2,$3,$4,$5,$6) on conflict (issue_key) do update set record_revision = excluded.record_revision,
			verification_version = excluded.verification_version, delivers = excluded.delivers, pull_requests = excluded.pull_requests,
			delivery_check = excluded.delivery_check, invalidated_at_revision = null`,
			issue.Key, revision, body.VerificationVersion, body.Delivers, bindings, body.DeliveryCheck); err != nil {
			return zero, err
		}
		refreshed, err := delivery.RefreshFinalizedBindings(ctx, tx, s.deps.Events, issue.Key)
		if err != nil {
			return zero, err
		}
		if pending, ok := ctx.Value(engineCommitEventsKey{}).(*[]model.Event); ok {
			*pending = append(*pending, refreshed...)
		}
		if err := s.runBindingHooks(ctx, tx, issue, actor); err != nil {
			return zero, err
		}
		if err := s.refreshEngineCloseBasis(ctx, tx, issue.Key, actor); err != nil {
			return zero, err
		}
		return committedWorkResult(engineevent.EngineRequestDeliverySetResult{RecordRevision: revision})
	})
}

func workBindingConflict() (engineevent.EngineHTTPAnswer, error) {
	return workDeliverySetRefusal("pull_request_bound_twice")
}

func workDeliverySetRefusal(detail string) (engineevent.EngineHTTPAnswer, error) {
	answer := engineAnswerRefused("plan_cannot_run")
	result, err := encodeJSON(engineevent.EngineRequestPlanCannotRunResult{Detail: detail})
	answer.Result = result
	return answer, err
}

func (s *server) deliveryCheckHeld(ctx context.Context, tx pgx.Tx, issue string, set engineevent.EngineDeliverySetRequest) (bool, error) {
	if set.Delivers != "no_repository_change" {
		return set.DeliveryCheck == nil, nil
	}
	if set.DeliveryCheck == nil {
		return false, nil
	}
	artifact, held, err := s.verificationDocument(ctx, tx, issue, "")
	if err != nil || !held {
		return false, err
	}
	review, err := docs.NewestReview(ctx, tx, artifact.ID)
	if err != nil || review == nil || review.State != "approved" || int64(review.Version) != set.VerificationVersion {
		return false, err
	}
	stored, err := versions.Text(ctx, tx, artifact.ID, review.Version)
	if errors.Is(err, pgx.ErrNoRows) || stored.File {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	_, blocks, err := docs.VersionBlocks(stored)
	return slices.ContainsFunc(blocks, func(block model.ArtifactBlock) bool {
		return block.Type == "check" && block.ID == *set.DeliveryCheck
	}), err
}

func storeWorkPRContributors(ctx context.Context, tx pgx.Tx, issue string, pr engineevent.EngineDeliveryPullRequest) (bool, error) {
	if _, err := tx.Exec(ctx, `delete from work_pr_contributors where issue_key=$1 and repo=$2 and number=$3`, issue, pr.Repo, pr.Number); err != nil {
		return false, err
	}
	if pr.ContributingTasks == nil || len(*pr.ContributingTasks) == 0 {
		return true, nil
	}
	var resolved bool
	err := tx.QueryRow(ctx, `with requested as (
		select distinct coalesce(need.issue_key,$1) as issue_key, need.task_id
		from jsonb_to_recordset($5::jsonb) need(issue_key text,task_id text)
		where (coalesce(need.issue_key,$1), need.task_id) <> ($1,$4)
	), additions as (
		insert into work_pr_contributors(repo,number,issue_key,source_issue,task_id)
		select $2,$3,owner.key,r.issue_key,r.task_id from requested r
		join work_tasks t using(issue_key,task_id)
		join issues source on source.key=r.issue_key
		join issues owner on owner.key=$1 and owner.project_key=source.project_key
		returning task_id
	) select (select count(*) from requested)=(select count(*) from additions)`,
		issue, pr.Repo, pr.Number, pr.TaskID, *pr.ContributingTasks).Scan(&resolved)
	return resolved, err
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
		if binding.ContributingTasks != nil {
			var explicit bool
			if err := tx.QueryRow(ctx, `select exists (select 1 from work_delivery_sets ds,
				jsonb_to_recordset(ds.pull_requests) pr(repo text,number bigint)
				where ds.issue_key=$1 and pr.repo=$2 and pr.number=$3)`, issue, binding.Repo, binding.Number).Scan(&explicit); err != nil {
				return false, err
			}
			if !explicit {
				resolved, err := storeWorkPRContributors(ctx, tx, issue, binding)
				if err != nil {
					return false, err
				}
				if !resolved {
					return false, planActionRefusal("unresolved_contributing_task")
				}
			}
		}
	}
	return true, nil
}
