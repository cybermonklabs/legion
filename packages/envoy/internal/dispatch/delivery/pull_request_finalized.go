package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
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
	if err := store.LockIssueDependencies(ctx, tx); err != nil {
		return nil, err
	}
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
	select from work_delivery_sets ds, jsonb_array_elements(ds.pull_requests) pr
	where ds.issue_key=f.issue_key and ds.invalidated_at_revision is null
		and lower(pr->>'repo')=f.repo and pr->'number'=to_jsonb(f.number)
)`

const bindingFitsAttribution = `exists (
	select from (` + configuredRepositories + `) c where c.project=i.project_key and c.repo=b.repo
) and (case when h.issue_key is null then b.carrier_issue=b.issue_key
	else b.carrier_issue=h.issue_key and carrier.project_key=i.project_key end)`

const finalizationBindingJoin = `
	from work_pr_bindings b join issues i on i.key=b.issue_key
	left join issues carrier on carrier.key=b.carrier_issue
	where b.repo=h.repo and b.number=h.number`

// LockDeliverySet holds every issue a binding can move a receipt to or from before
// taking repository locks, matching the merge and promotion writers.
func LockDeliverySet(ctx context.Context, tx pgx.Tx, issue string, bindings []engineevent.EngineDeliveryPullRequest) error {
	if err := store.LockIssueDependencies(ctx, tx); err != nil {
		return err
	}
	for {
		before, err := readDeliverySetLocks(ctx, tx, issue, bindings)
		if err != nil {
			return err
		}
		save, err := tx.Begin(ctx)
		if err != nil {
			return err
		}
		owners := make([]store.Owner, 0, len(before))
		owners = append(owners, store.IssueOwner(issue))
		for _, row := range before {
			if row.issue != "" {
				owners = append(owners, store.IssueOwner(row.issue))
			}
		}
		err = store.LockOwners(ctx, save, owners...)
		for i, row := range before {
			if err != nil {
				break
			}
			if i == 0 || row.repo != before[i-1].repo {
				err = lockRepositoryProtection(ctx, save, row.repo)
			}
		}
		var current []deliverySetLock
		if err == nil {
			current, err = readDeliverySetLocks(ctx, save, issue, bindings)
		}
		if err != nil {
			_ = save.Rollback(ctx)
			return err
		}
		if slices.Equal(before, current) {
			return save.Commit(ctx)
		}
		if err := save.Rollback(ctx); err != nil {
			return err
		}
	}
}

type deliverySetLock struct{ repo, issue string }

func readDeliverySetLocks(ctx context.Context, tx pgx.Tx, issue string, bindings []engineevent.EngineDeliveryPullRequest) ([]deliverySetLock, error) {
	rows, err := tx.Query(ctx, `with touched(repo,number) as (
		select repo,number from work_pr_bindings where issue_key=$1
		union select repo,number from work_pr_finalized where issue_key=$1 and task_id is not null
		union select lower(repo),number from jsonb_to_recordset($2::jsonb) pr(repo text,number bigint)
	)
	select distinct p.repo, coalesce(o.issue_key,'') from touched p left join lateral (
		select issue_key from work_pr_finalized where repo=p.repo and number=p.number
		union select issue_key from pull_request_heads where lower(repo)=p.repo and number=p.number and read_via is null
		union select issue_key from work_pr_bindings where repo=p.repo and number=p.number
	) o on true order by 1,2`, issue, bindings)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (deliverySetLock, error) {
		var lock deliverySetLock
		err := row.Scan(&lock.repo, &lock.issue)
		return lock, err
	})
}

// StorePullRequestBinding records the proposal even when it cannot claim the pull request.
// Its caller holds the repository lock and rolls back the set when there is a conflict.
func StorePullRequestBinding(ctx context.Context, tx pgx.Tx, issue string, pr engineevent.EngineDeliveryPullRequest) (bool, error) {
	var claims bool
	var occupied *bool
	err := tx.QueryRow(ctx, `select coalesce(`+bindingFitsAttribution+`, false),
		(select coalesce(`+bindingFitsAttribution+`,false) `+finalizationBindingJoin+` and b.claims_receipt and b.issue_key<>$3)
		from (values ($1::text,$2::bigint,$3::text,$4::text)) b(repo,number,issue_key,carrier_issue)
		join issues i on i.key=b.issue_key
		left join issues carrier on carrier.key=b.carrier_issue
		left join lateral (select repo,number,issue_key from pull_request_heads
			where lower(repo)=b.repo and number=b.number and read_via is null
			order by (repo=b.repo) desc,repo limit 1) head on true
		cross join lateral (select b.repo,b.number,head.issue_key) h`,
		pr.Repo, pr.Number, issue, pr.CarrierIssue).Scan(&claims, &occupied)
	if err != nil {
		return false, err
	}
	if claims && occupied != nil {
		if *occupied {
			return true, nil
		}
		if _, err := tx.Exec(ctx, `update work_pr_bindings set claims_receipt=false
			where repo=$1 and number=$2 and claims_receipt and issue_key<>$3`,
			pr.Repo, pr.Number, issue); err != nil {
			return false, err
		}
	}
	_, err = tx.Exec(ctx, `insert into work_pr_bindings(repo,number,issue_key,task_id,carrier_issue,claims_receipt)
		values ($1,$2,$3,$4,$5,$6) on conflict (repo,number,issue_key) do update set
		task_id=excluded.task_id,carrier_issue=excluded.carrier_issue,claims_receipt=excluded.claims_receipt`,
		pr.Repo, pr.Number, issue, pr.TaskID, pr.CarrierIssue, claims)
	return false, err
}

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
	type refresh struct {
		ref      finalizationRef
		resolved finalizationRead
	}
	var refreshes []refresh
	owners := []string{issue}
	var receiptOwners []store.Owner
	for _, ref := range refs {
		resolved, err := readFinalization(ctx, tx, ref.repo, ref.number)
		if err != nil {
			return nil, err
		}
		if resolved.state == "" || (resolved.issue == nil || *resolved.issue != issue) &&
			(resolved.previousIssue == nil || *resolved.previousIssue != issue) {
			continue
		}
		refreshes = append(refreshes, refresh{ref, resolved})
		for _, owner := range []*string{resolved.previousIssue, resolved.issue} {
			if owner != nil && *owner != issue {
				owners = append(owners, *owner)
				receiptOwners = append(receiptOwners, store.IssueOwner(*owner))
			}
		}
	}
	if err := store.LockOwners(ctx, tx, receiptOwners...); err != nil {
		return nil, err
	}
	if err := lockFinalizationProjects(ctx, tx, owners); err != nil {
		return nil, err
	}
	var written []model.Event
	for _, refresh := range refreshes {
		more, err := writeFinalization(ctx, tx, broker, refresh.ref.repo, refresh.ref.number, refresh.resolved)
		if err != nil {
			return nil, err
		}
		written = append(written, more...)
	}
	return written, nil
}

type finalizationRead struct {
	issue, task, previousIssue *string
	state, base, commit, head  string
}

func readFinalization(ctx context.Context, tx pgx.Tx, repo string, number int) (finalizationRead, error) {
	return readFinalizationForAttribution(ctx, tx, repo, number, nil, false)
}

func readFinalizationForAttribution(ctx context.Context, tx pgx.Tx, repo string, number int, attribution *string, replace bool) (finalizationRead, error) {
	var f finalizationRead
	err := tx.QueryRow(ctx, `select coalesce(b.issue_key,h.issue_key),b.task_id,h.state,h.base_ref,h.merge_commit_sha,f.issue_key,h.head_sha
		from (select lower(repo) as repo,number,state,base_ref,merge_commit_sha,head_sha,case when $4 then $3::text else issue_key end as issue_key
		      from pull_request_heads where lower(repo)=$1 and number=$2 and read_via is null
		      order by (repo=$1) desc,repo limit 1) h
		left join lateral (
			select candidate.issue_key,candidate.task_id from (
				select b.issue_key,b.task_id,b.claims_receipt,count(*) over () as fits
				`+finalizationBindingJoin+` and `+bindingFitsAttribution+`
			) candidate where candidate.claims_receipt or candidate.fits=1
		) b on true
		left join work_pr_finalized f on f.repo=$1 and f.number=$2`, strings.ToLower(repo), number, attribution, replace).
		Scan(&f.issue, &f.task, &f.state, &f.base, &f.commit, &f.previousIssue, &f.head)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return f, err
}

func lockHeadFinalization(ctx context.Context, tx pgx.Tx, repo string, number int, attributionOwners ...*string) (finalizationRead, error) {
	return lockFinalizationForHead(ctx, tx, repo, number, "", attributionOwners...)
}

func lockFinalizationForHead(ctx context.Context, tx pgx.Tx, repo string, number int, departureHead string, attributionOwners ...*string) (finalizationRead, error) {
	for {
		resolved, err := readFinalization(ctx, tx, repo, number)
		if err != nil || resolved.base == "" || (departureHead == "" && resolved.state == "open") ||
			(departureHead != "" && (resolved.state != "open" || resolved.head != departureHead)) {
			return finalizationRead{}, err
		}
		save, err := tx.Begin(ctx)
		if err != nil {
			return finalizationRead{}, err
		}
		keys := append(attributionOwners, resolved.previousIssue, resolved.issue)
		owners := make([]store.Owner, 0, len(keys))
		for _, key := range keys {
			if key != nil {
				owners = append(owners, store.IssueOwner(*key))
			}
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
		if sameText(resolved.issue, current.issue) && sameText(resolved.previousIssue, current.previousIssue) {
			if err := save.Commit(ctx); err != nil {
				return finalizationRead{}, err
			}
			issues := make([]string, 0, len(keys))
			for _, key := range keys {
				if key != nil {
					issues = append(issues, *key)
				}
			}
			return current, lockFinalizationProjects(ctx, tx, issues)
		}
		if err := save.Rollback(ctx); err != nil {
			return finalizationRead{}, err
		}
	}
}

func lockFinalizationProjects(ctx context.Context, tx pgx.Tx, issues []string) error {
	if len(issues) < 2 || !slices.ContainsFunc(issues[1:], func(issue string) bool { return issue != issues[0] }) {
		return nil
	}
	rows, err := tx.Query(ctx, `select distinct project_key from issues where key=any($1)`, issues)
	if err != nil {
		return err
	}
	projects, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	return events.LockEngineProjects(ctx, tx, projects)
}

func finalizePullRequest(ctx context.Context, tx pgx.Tx, broker *events.Broker, repo string, number int) ([]model.Event, error) {
	resolved, err := lockHeadFinalization(ctx, tx, repo, number)
	if err != nil {
		return nil, err
	}
	return writeFinalization(ctx, tx, broker, strings.ToLower(repo), number, resolved)
}

func FinalizeQueueDeparture(ctx context.Context, tx pgx.Tx, broker *events.Broker, repo string, number int, head string) ([]model.Event, error) {
	if head == "" {
		return nil, nil
	}
	resolved, err := lockFinalizationForHead(ctx, tx, repo, number, head)
	if err != nil || resolved.state == "" {
		return nil, err
	}
	resolved.state = "left_queue"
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
	case "left_queue":
		outcome = state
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
	var claimant *string
	if task != nil {
		claimant = issue
	}
	if _, err := tx.Exec(ctx, `update work_pr_bindings set claims_receipt=false
		where repo=$1 and number=$2 and claims_receipt and issue_key is distinct from $3`, repo, number, claimant); err != nil {
		return nil, err
	}
	if claimant != nil {
		if _, err := tx.Exec(ctx, `update work_pr_bindings set claims_receipt=true
			where repo=$1 and number=$2 and issue_key=$3 and not claims_receipt`, repo, number, claimant); err != nil {
			return nil, err
		}
	}
	var previous, previousBase string
	var previousIssue, previousTask, previousCommit, previousObligation *string
	var previousProtected bool
	var ownerRevision int64
	err := tx.QueryRow(ctx, `select outcome,issue_key,task_id,base_ref,merged_commit,protected_base,obligation_id::text,owner_revision
		from work_pr_finalized where repo=$1 and number=$2`, repo, number).
		Scan(&previous, &previousIssue, &previousTask, &previousBase, &previousCommit, &previousProtected, &previousObligation, &ownerRevision)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	if outcome == "left_queue" && (previous == "merged" || previous == "closed_unmerged") {
		return nil, nil
	}
	moved := !sameText(previousIssue, issue)
	if previous == outcome || previous == "merged" {
		if !moved {
			if sameText(previousTask, task) {
				return nil, nil
			}
			_, err := tx.Exec(ctx, `update work_pr_finalized set task_id=$3 where repo=$1 and number=$2`, repo, number, task)
			return nil, err
		}
		outcome, base, mergedCommit = previous, previousBase, previousCommit
		if outcome != "unread" {
			unreadReason = nil
		}
	}
	var written []model.Event
	if previous != "" && moved {
		ownerRevision++
	}
	if moved && previousIssue != nil && previousObligation != nil {
		event, err := cancelFinalizedObligation(ctx, tx, broker, *previousIssue, *previousObligation)
		if err != nil {
			return nil, err
		}
		if event.ID != 0 {
			written = append(written, event)
		}
	}
	var former engineevent.EngineWorkFinalized
	if moved && previousIssue != nil {
		former = engineevent.EngineWorkFinalized{
			Repo: repo, Number: int64(number), TaskID: previousTask, Outcome: previous,
			MergedCommit: previousCommit, BaseRef: &previousBase, ProtectedBase: &previousProtected, ObligationID: previousObligation,
		}
	}
	if issue == nil {
		if _, err := tx.Exec(ctx, `insert into work_pr_finalized
			(repo,number,outcome,merged_commit,base_ref,protected_base,owner_revision)
			values ($1,$2,$3,$4,$5,$6 or ($3='merged' and exists (
				select from repository_protected_bases where repo=$1 and base_ref=$5)),$7)
			on conflict (repo,number) do update set issue_key=null,task_id=null,obligation_id=null,
				outcome=excluded.outcome,merged_commit=excluded.merged_commit,base_ref=excluded.base_ref,
				protected_base=excluded.protected_base,owner_revision=excluded.owner_revision`,
			repo, number, outcome, mergedCommit, base, previousProtected, ownerRevision); err != nil {
			return nil, err
		}
		return refreshPreviousReceipt(ctx, tx, previousIssue, former, written)
	}
	var mode string
	var revision, runEpoch, modeEpoch int64
	var protected, inDeliverySet bool
	err = tx.QueryRow(ctx, `select i.mode, i.run_epoch, i.mode_epoch, coalesce(r.record_revision,0),
			$4 = 'merged' and exists (select 1 from repository_protected_bases where repo=f.repo and base_ref=$5),
			`+currentDeliveryMembership+`
		from (values ($1::text,$2::text,$3::bigint)) f(issue_key,repo,number)
		join issues i on i.key=f.issue_key left join work_records r on r.issue_key=i.key`,
		*issue, repo, number, outcome, base).Scan(&mode, &runEpoch, &modeEpoch, &revision, &protected, &inDeliverySet)
	if err != nil {
		return nil, err
	}
	protected = protected || previousProtected
	var obligationID *string
	if mode == "a2" && outcome != "unread" {
		sourceID := fmt.Sprintf("%s#%d:%s", repo, number, outcome)
		if ownerRevision != 0 {
			sourceID += fmt.Sprintf(":%d", ownerRevision)
		}
		id, event, err := broker.OpenWorkObligation(ctx, tx, finalizedActor, engineevent.EngineWorkObligation{
			AddressedIssue: *issue, Kind: finalizedObligationKind, SourceKind: engineevent.EngineEventPullRequestFinalized,
			SourceID: sourceID, SubjectIssue: issue, RecordRevision: revision,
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
		(issue_key,repo,number,task_id,outcome,merged_commit,base_ref,protected_base,obligation_id,owner_revision,unread_reason)
		values ($1,$2,$3,$4,$5,$6,$7,$8,$9::text::uuid,$10,$11)
		on conflict (repo,number) do update set issue_key=excluded.issue_key, task_id=excluded.task_id,
			outcome=excluded.outcome, merged_commit=excluded.merged_commit, base_ref=excluded.base_ref,
			protected_base=excluded.protected_base, obligation_id=excluded.obligation_id,
			owner_revision=excluded.owner_revision, unread_reason=excluded.unread_reason`,
		*issue, repo, number, task, outcome, mergedCommit, base, protected, obligationID, ownerRevision, unreadReason); err != nil {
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
	if commitid.Valid(resolved.head) {
		finalized.Payload.Head = &resolved.head
	}
	projected := engineevent.PullRequestFinalizedEngine{RunEpoch: runEpoch, Mode: mode, ModeEpoch: modeEpoch}
	row := events.EngineWorkEvent(model.Event{IssueKey: issue, Type: engineevent.EngineEventPullRequestFinalized,
		Actor: finalizedActor}, finalized, projected)
	event, err := broker.Append(ctx, tx, row)
	if err != nil {
		return nil, err
	}
	written = append(written, event)
	if mode == "a2" && task != nil {
		if _, err := tx.Exec(ctx, `insert into engine_session_recipients(event_id,session_id)
			select $1,r.session_id from work_session_requests r
			where r.issue_key=$2 and r.task_id=$3 and r.run_epoch=$4 and r.mode_epoch=$5
				and r.role='merger' and r.state='wanted' and nullif(r.session_id,'') is not null
			order by r.request_id limit 1`, event.ID, *issue, *task, runEpoch, modeEpoch); err != nil {
			return nil, err
		}
	}
	extra, err := runFinalizedHooks(ctx, tx, *issue, fact)
	if err != nil {
		return nil, err
	}
	written = append(written, extra...)
	if moved {
		return refreshPreviousReceipt(ctx, tx, previousIssue, former, written)
	}
	return written, nil
}

func cancelFinalizedObligation(ctx context.Context, tx pgx.Tx, broker *events.Broker, issue, id string) (model.Event, error) {
	const reason = "premise_stale"
	var mode string
	var runEpoch, modeEpoch int64
	err := tx.QueryRow(ctx, `update work_obligations o set state='cancelled',cancel_reason=$3
		from issues i where o.obligation_id=$1::text::uuid and o.addressed_issue=$2 and o.state='open'
			and i.key=o.addressed_issue returning i.mode,i.run_epoch,i.mode_epoch`, id, issue, reason).
		Scan(&mode, &runEpoch, &modeEpoch)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.Event{}, nil
	}
	if err != nil {
		return model.Event{}, err
	}
	architect := engineevent.WorkObligationCancelledArchitect{Mode: mode, RunEpoch: runEpoch, ModeEpoch: modeEpoch}
	architect.Payload.ObligationID, architect.Payload.Reason = id, reason
	architect.Payload.Detail = "The finalized pull request no longer belongs to this issue."
	engine := engineevent.WorkObligationCancelledEngine{Mode: mode, RunEpoch: runEpoch, ModeEpoch: modeEpoch}
	engine.Payload.ObligationID = id
	return broker.Append(ctx, tx, events.EngineWorkEvent(model.Event{
		IssueKey: &issue, Type: engineevent.EngineEventWorkObligationCancelled, Actor: finalizedActor,
	}, architect, engine))
}

func refreshPreviousReceipt(ctx context.Context, tx pgx.Tx, previousIssue *string, fact engineevent.EngineWorkFinalized, written []model.Event) ([]model.Event, error) {
	if previousIssue == nil {
		return written, nil
	}
	extra, err := runFinalizedHooks(ctx, tx, *previousIssue, fact)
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
