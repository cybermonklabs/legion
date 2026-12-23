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

const currentDeliveryMembership = `exists (
	select from work_delivery_sets ds join work_records r using(issue_key),
		jsonb_array_elements(ds.pull_requests) pr
	where ds.issue_key=f.issue_key and ds.record_revision=r.record_revision
		and lower(pr->>'repo')=f.repo and pr->'number'=to_jsonb(f.number)
)`

// The binding's authored repository configuration grants authority; an attributed
// head or a merge-window row alone does not.
const configuredFinalizationBinding = `select b.issue_key,b.task_id
	from work_pr_bindings b join issues i on i.key=b.issue_key
	where b.repo=lower(h.repo) and b.number=h.number
		and exists (select from (` + configuredRepositories + `) c where c.project=i.project_key and c.repo=b.repo)`

type finalizationRef struct {
	repo   string
	number int
}

// RefreshFinalizedBindings follows binding reconciliation in the delivery-set transaction.
// The caller holds the issue owner lock and publishes the returned events after commit.
func RefreshFinalizedBindings(ctx context.Context, tx pgx.Tx, broker *events.Broker, issue string) ([]model.Event, error) {
	rows, err := tx.Query(ctx, `select repo,number from work_pr_bindings where issue_key=$1
		union select repo,number from work_pr_finalized where issue_key=$1 and task_id is not null order by repo,number`, issue)
	if err != nil {
		return nil, err
	}
	refs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (finalizationRef, error) {
		var ref finalizationRef
		err := row.Scan(&ref.repo, &ref.number)
		return ref, err
	})
	if err != nil {
		return nil, err
	}
	for i, ref := range refs {
		if i == 0 || refs[i-1].repo != ref.repo {
			if err := lockRepositoryProtection(ctx, tx, ref.repo); err != nil {
				return nil, err
			}
		}
	}
	var written []model.Event
	for _, ref := range refs {
		resolved, err := readFinalization(ctx, tx, ref.repo, ref.number)
		if err != nil {
			return nil, err
		}
		if resolved.state == "" {
			continue
		}
		if resolved.issue == nil || *resolved.issue != issue {
			// A dropped binding can leave the receipt with its carrier or with
			// no issue. Neither receives a new task or obligation from this request.
			if _, err := tx.Exec(ctx, `update work_pr_finalized set issue_key=$4,task_id=null,obligation_id=null
				where repo=$1 and number=$2 and issue_key=$3`, ref.repo, ref.number, issue, resolved.issue); err != nil {
				return nil, err
			}
			continue
		}
		more, err := writeFinalization(ctx, tx, broker, ref.repo, ref.number, resolved)
		if err != nil {
			return nil, err
		}
		written = append(written, more...)
	}
	return written, nil
}

type finalizationRead struct {
	issue, task         *string
	state, base, commit string
	bound               bool
}

func readFinalization(ctx context.Context, tx pgx.Tx, repo string, number int) (finalizationRead, error) {
	var f finalizationRead
	err := tx.QueryRow(ctx, `select coalesce(b.issue_key,h.issue_key,f.issue_key),b.task_id,h.state,h.base_ref,h.merge_commit_sha,b.issue_key is not null
		from pull_request_heads h left join lateral (`+configuredFinalizationBinding+`) b on true
		left join work_pr_finalized f on f.repo=lower(h.repo) and f.number=h.number and f.outcome='unread'
		where lower(h.repo)=lower($1) and h.number=$2 and h.read_via is null
		order by (h.repo=$1) desc,h.repo limit 1`, repo, number).Scan(&f.issue, &f.task, &f.state, &f.base, &f.commit, &f.bound)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return f, err
}

func lockHeadFinalization(ctx context.Context, tx pgx.Tx, repo string, number int, attributionOwners ...*string) (finalizationRead, error) {
	for {
		resolved, err := readFinalization(ctx, tx, repo, number)
		if err != nil || resolved.base == "" || resolved.state == "open" {
			return finalizationRead{}, err
		}
		save, err := tx.Begin(ctx)
		if err != nil {
			return finalizationRead{}, err
		}
		owners := make([]store.Owner, 0, 1+len(attributionOwners))
		for _, key := range attributionOwners {
			if key != nil {
				owners = append(owners, store.IssueOwner(*key))
			}
		}
		if resolved.issue != nil {
			owners = append(owners, store.IssueOwner(*resolved.issue))
		}
		err = store.LockOwners(ctx, save, owners...)
		if err == nil {
			err = lockRepositoryProtection(ctx, save, strings.ToLower(repo))
		}
		var current finalizationRead
		if err == nil {
			current, err = readFinalization(ctx, save, repo, number)
		}
		if err != nil {
			_ = save.Rollback(ctx)
			return finalizationRead{}, err
		}
		if sameText(resolved.issue, current.issue) {
			return current, save.Commit(ctx)
		}
		if err := save.Rollback(ctx); err != nil {
			return finalizationRead{}, err
		}
	}
}

func finalizePullRequest(ctx context.Context, tx pgx.Tx, broker *events.Broker, repo string, number int) ([]model.Event, error) {
	resolved, err := lockHeadFinalization(ctx, tx, repo, number)
	if err != nil {
		return nil, err
	}
	return writeFinalization(ctx, tx, broker, strings.ToLower(repo), number, resolved)
}

func writeFinalization(ctx context.Context, tx pgx.Tx, broker *events.Broker, repo string, number int, resolved finalizationRead) ([]model.Event, error) {
	issue, task := resolved.issue, resolved.task
	state, base, commit := resolved.state, resolved.base, resolved.commit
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
	if state == "merged" {
		unavailable, err := protectedBaseNeedsDefault(ctx, tx, repo, base)
		if err != nil {
			return nil, err
		}
		if unavailable {
			outcome, mergedCommit = "unread", nil
			unreadReason = new("GitHub did not confirm the protected base")
		}
	}
	var previous string
	var previousIssue, previousTask *string
	var previousProtected bool
	err := tx.QueryRow(ctx, `select outcome,issue_key,task_id,protected_base from work_pr_finalized
		where repo=$1 and number=$2`, repo, number).Scan(&previous, &previousIssue, &previousTask, &previousProtected)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	replay := previous == outcome || previous == "merged"
	if replay {
		if sameText(previousIssue, issue) && sameText(previousTask, task) {
			return nil, nil
		}
		if sameText(previousIssue, issue) || issue == nil {
			_, err := tx.Exec(ctx, `update work_pr_finalized set issue_key=$3,task_id=$4,
				obligation_id=case when issue_key=$3 then obligation_id end where repo=$1 and number=$2`,
				repo, number, issue, task)
			return nil, err
		}
		// A later close observation must not replace the proven merge.
		if err := tx.QueryRow(ctx, `select outcome,base_ref,merged_commit from work_pr_finalized where repo=$1 and number=$2`,
			repo, number).Scan(&outcome, &base, &mergedCommit); err != nil {
			return nil, err
		}
		if outcome != "unread" {
			unreadReason = nil
		}
	}
	if issue == nil {
		_, err := tx.Exec(ctx, `insert into work_pr_finalized (repo,number,outcome,merged_commit,base_ref,protected_base,unread_reason)
			values ($1,$2,$3,$4,$5,$3='merged' and exists (
				select from repository_protected_bases where repo=$1 and base_ref=$5),$6)
			on conflict (repo,number) do update set issue_key=null,task_id=null,obligation_id=null,
				outcome=excluded.outcome,merged_commit=excluded.merged_commit,base_ref=excluded.base_ref,
				protected_base=excluded.protected_base,unread_reason=excluded.unread_reason`,
			repo, number, outcome, mergedCommit, base, unreadReason)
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
	protected = protected || previousProtected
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
			outcome=excluded.outcome,merged_commit=excluded.merged_commit,base_ref=excluded.base_ref,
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
	finalized := engineevent.PullRequestFinalizedArchitect{RunEpoch: runEpoch, Mode: mode, ModeEpoch: modeEpoch}
	finalized.Payload.Repo, finalized.Payload.Number, finalized.Payload.TaskID = fact.Repo, fact.Number, fact.TaskID
	finalized.Payload.Outcome, finalized.Payload.MergedCommit, finalized.Payload.BaseRef = outcome, mergedCommit, base
	finalized.Payload.ProtectedBase, finalized.Payload.InDeliverySet, finalized.Payload.ObligationID = protected, inDeliverySet, obligationID
	finalized.Payload.UnreadReason = unreadReason
	projected := engineevent.PullRequestFinalizedEngine{RunEpoch: runEpoch, Mode: mode, ModeEpoch: modeEpoch}
	row := events.EngineWorkEvent(model.Event{IssueKey: issue, Type: engineevent.EngineEventPullRequestFinalized,
		Actor: finalizedActor}, finalized, projected)
	event, err := broker.Append(ctx, tx, row)
	if err != nil {
		return nil, err
	}
	written = append(written, event)
	if outcome == "unread" {
		return written, nil
	}
	extra, err := runFinalizedHooks(ctx, tx, *issue, fact)
	if err != nil {
		return nil, err
	}
	return append(written, extra...), nil
}

func runFinalizedHooks(ctx context.Context, tx pgx.Tx, issue string, fact engineevent.EngineWorkFinalized) ([]model.Event, error) {
	var written []model.Event
	for _, hook := range finalizedHooks {
		extra, err := hook(ctx, tx, issue, fact)
		if err != nil {
			return nil, err
		}
		written = append(written, extra...)
	}
	return written, nil
}
