package delivery

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const finalizedObligationKind = "pull_request_finalized"

var finalizedActor = model.Actor{Kind: "system", ID: "pull-request-finalization"}

type FinalizedHook func(context.Context, pgx.Tx, string, engineevent.EngineWorkFinalized) ([]model.Event, error)

var finalizedHooks []FinalizedHook

// RegisterFinalizedHook registers a transaction participant at process initialization.
func RegisterFinalizedHook(hook FinalizedHook) {
	finalizedHooks = append(finalizedHooks, hook)
}

// FinalizeConfirmedMerge records the journal's merge in the head table before finalizing it.
// The caller publishes the returned events only after the journal transaction commits.
func FinalizeConfirmedMerge(ctx context.Context, tx pgx.Tx, broker *events.Broker, repo string, number int, headSHA, mergedCommit, baseRef string, mergedAt time.Time) ([]model.Event, error) {
	if _, err := tx.Exec(ctx, refs.PullRequestHeadLock, repo, number); err != nil {
		return nil, err
	}
	spelling, err := storedHeadSpelling(ctx, tx, repo, number)
	if err != nil {
		return nil, err
	}
	head := PullRequestHead{Repo: spelling, Number: number, HeadSHA: headSHA, State: "merged"}
	var storedSHA, state, storedCommit string
	err = tx.QueryRow(ctx, `select head_sha,state,merge_commit_sha,base_ref,head_ref,title,url
		from pull_request_heads where repo=$1 and number=$2`, spelling, number).
		Scan(&storedSHA, &state, &storedCommit, &head.BaseRef, &head.HeadRef, &head.Title, &head.URL)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	if state == "merged" && storedCommit != "" && head.BaseRef != "" {
		return finalizePullRequest(ctx, tx, broker, spelling, number)
	}
	if storedSHA != headSHA {
		head.BaseRef, head.HeadRef = "", ""
	}
	if baseRef != "" {
		head.BaseRef = baseRef
	}
	head.MergeCommitSHA = mergedCommit
	if !mergedAt.IsZero() {
		head.MergedAt = &mergedAt
	}
	if head.URL == "" {
		head.URL = fmt.Sprintf("https://github.com/%s/pull/%d", repo, number)
	}
	written, err := upsertPullRequestHeadInTx(ctx, tx, broker, head)
	if err != nil {
		return nil, err
	}
	return written.moved, nil
}

// FinalizePullRequest applies an observation already stored in the canonical head table.
// Open heads and replays are no-ops. Publish the returned events after committing tx.
func FinalizePullRequest(ctx context.Context, tx pgx.Tx, broker *events.Broker, repo string, number int) ([]model.Event, error) {
	if _, err := tx.Exec(ctx, refs.PullRequestHeadLock, repo, number); err != nil {
		return nil, err
	}
	return finalizePullRequest(ctx, tx, broker, repo, number)
}

func finalizePullRequest(ctx context.Context, tx pgx.Tx, broker *events.Broker, repo string, number int) ([]model.Event, error) {
	return finalizeObservedPullRequest(ctx, tx, broker, repo, number, false)
}

func finalizeObservedPullRequest(ctx context.Context, tx pgx.Tx, broker *events.Broker, repo string, number int, unavailable bool) ([]model.Event, error) {
	var issue *string
	var task *string
	var state, base, commit string
	err := tx.QueryRow(ctx, `select coalesce(b.issue_key,h.issue_key,f.issue_key),coalesce(b.task_id,f.task_id),h.state,h.base_ref,h.merge_commit_sha
		from pull_request_heads h left join work_pr_bindings b on b.repo=lower(h.repo) and b.number=h.number
		left join work_pr_finalized f on f.repo=lower(h.repo) and f.number=h.number and f.outcome='unread'
		where lower(h.repo)=lower($1) and h.number=$2 and h.read_via is null
		order by (h.repo=$1) desc,h.repo limit 1`, repo, number).Scan(&issue, &task, &state, &base, &commit)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && issue == nil) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if base == "" {
		return nil, nil
	}
	outcome := "closed_unmerged"
	var mergedCommit *string
	switch state {
	case "merged":
		if !commitid.Valid(commit) {
			return nil, nil
		}
		outcome, mergedCommit = "merged", &commit
	case "closed":
	default:
		return nil, nil
	}
	var unreadReason *string
	if state == "merged" && unavailable {
		outcome, mergedCommit = "unread", nil
		unreadReason = new("GitHub did not confirm the protected base")
	}
	repo = strings.ToLower(repo)
	var previous string
	err = tx.QueryRow(ctx, `select outcome from work_pr_finalized where repo=$1 and number=$2`, repo, number).Scan(&previous)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	if previous == "merged" || previous == outcome {
		return nil, nil
	}
	if err := store.LockOwner(ctx, tx, store.IssueOwner(*issue)); err != nil {
		return nil, err
	}
	var mode string
	var revision, runEpoch, modeEpoch int64
	var protected, inDeliverySet bool
	err = tx.QueryRow(ctx, `select i.mode, i.run_epoch, i.mode_epoch, coalesce(r.record_revision,0),
			$4 = 'merged' and exists (select 1 from repository_protected_bases where repo=$2 and base_ref=$5),
			exists (select 1 from work_delivery_sets ds, jsonb_array_elements(ds.pull_requests) pr
			        where ds.issue_key=i.key and ds.record_revision=r.record_revision
			          and lower(pr->>'repo')=$2 and pr->'number'=to_jsonb($3::bigint))
		from issues i left join work_records r on r.issue_key=i.key where i.key=$1`,
		*issue, repo, number, outcome, base).Scan(&mode, &runEpoch, &modeEpoch, &revision, &protected, &inDeliverySet)
	if err != nil {
		return nil, err
	}
	var obligationID *string
	var written []model.Event
	if mode == "a2" && outcome != "unread" {
		id, event, err := broker.OpenWorkObligation(ctx, tx, finalizedActor, engineevent.EngineWorkObligation{
			AddressedIssue: *issue, Kind: finalizedObligationKind, SourceKind: engineevent.EngineEventPullRequestFinalized,
			SourceID: fmt.Sprintf("%s#%d:%s", repo, number, outcome), SubjectIssue: issue, RecordRevision: revision,
		})
		if err != nil {
			return nil, err
		}
		if event.ID != 0 {
			written = append(written, event)
		}
		obligationID = &id
	}
	if _, err := tx.Exec(ctx, `insert into work_pr_finalized
		(issue_key,repo,number,task_id,outcome,merged_commit,base_ref,protected_base,obligation_id,unread_reason)
		values ($1,$2,$3,$4,$5,$6,$7,$8,$9::text::uuid,$10)
		on conflict (repo,number) do update set issue_key=excluded.issue_key, task_id=excluded.task_id,
			outcome=excluded.outcome, merged_commit=excluded.merged_commit, base_ref=excluded.base_ref,
			protected_base=excluded.protected_base, obligation_id=excluded.obligation_id, unread_reason=excluded.unread_reason`,
		*issue, repo, number, task, outcome, mergedCommit, base, protected, obligationID, unreadReason); err != nil {
		return nil, err
	}
	if task != nil && outcome != "unread" {
		if _, err := tx.Exec(ctx, `update work_tasks set last_movement_at=clock_timestamp()
			where issue_key=$1 and task_id=$2`, *issue, *task); err != nil {
			return nil, err
		}
	}
	fact := engineevent.EngineWorkFinalized{
		Repo: repo, Number: int64(number), TaskID: task, Outcome: outcome, MergedCommit: mergedCommit, BaseRef: &base,
		ProtectedBase: &protected, InDeliverySet: inDeliverySet, ObligationID: obligationID,
		UnreadReason: unreadReason,
	}
	var finalized engineevent.PullRequestFinalizedArchitect
	finalized.Payload.Repo, finalized.Payload.Number, finalized.Payload.TaskID = fact.Repo, fact.Number, fact.TaskID
	finalized.Payload.Outcome, finalized.Payload.MergedCommit, finalized.Payload.BaseRef = outcome, mergedCommit, base
	finalized.Payload.ProtectedBase, finalized.Payload.InDeliverySet, finalized.Payload.ObligationID = protected, inDeliverySet, obligationID
	finalized.Payload.UnreadReason = unreadReason
	row, err := events.EngineWorkEvent(model.Event{IssueKey: issue, Type: engineevent.EngineEventPullRequestFinalized,
		Actor: finalizedActor, Payload: finalized.Payload}, runEpoch, mode, modeEpoch)
	if err != nil {
		return nil, err
	}
	event, err := broker.Append(ctx, tx, row)
	if err != nil {
		return nil, err
	}
	written = append(written, event)
	if outcome == "unread" {
		return written, nil
	}
	for _, hook := range finalizedHooks {
		extra, err := hook(ctx, tx, *issue, fact)
		if err != nil {
			return nil, err
		}
		written = append(written, extra...)
	}
	return written, nil
}
