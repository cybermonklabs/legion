package workflowstore

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const issueCheckWaitsSQL = `
	select w.id::text, w.session, w.claim, w.generation, w.waiting_on, w.wake_at,
	       w.check_artifact::text, w.verification_version, w.check_block, w.check_version,
	       w.repo, w.pull, w.repository_id, w.pull_request_id, w.merge_sha,
	       origin.created_at, origin.id, w.superseded, coalesce(holder.session, ''), coalesce(holder.claim, ''),
	       coalesce(w.result_source, case when result.verdict = 'pass' then result.id end),
	       case when result.verdict = 'pass' then result.created_at end,
	       coalesce(w.deadline_receipt, 0), coalesce(w.result_receipt, 0), w.ended_at
	from workflow_issue_check_waits w
	join events origin on origin.id = w.declaration_event and origin.issue_key = w.issue_key
	left join lateral (
		select h.session, h.claim from issue_role_session_holders h
		where h.issue_key = w.issue_key and h.role = 'architect' and h.daemon_proven and h.claim <> ''
		order by h.works_step desc, h.recorded_at desc, h.session desc limit 1
	) holder on true
	left join lateral (
		select e.id, e.created_at, r.verdict
		from check_results r
		join events e on e.issue_key = w.issue_key and e.seq = r.event_seq and e.type = 'result.recorded'
			and e.payload->>'result_id' = r.id::text
		where r.check_issue_key = w.issue_key and r.check_artifact_id = w.check_artifact
		  and e.payload->>'when' = 'after_merge'
		  and r.check_block_id = w.check_block and r.check_version = w.check_version and r.check_sha256 = w.check_sha256
		  and r.commit_repo = w.repo and r.commit_sha = w.merge_sha
		  and not r.ci_absent and r.ci_superseded = 0 and e.seq > origin.seq
		  and not exists (select from check_result_retractions rr where rr.result_id = r.id)
		order by e.seq desc limit 1
	) result on true
	where w.issue_key = $1 and ($2::uuid is null or w.id = $2)
	order by w.declaration_event`

// IssueCheckWaits reads standing delivery and wait receipts in the workflow's snapshot.
func (w *TaskWorkflow) IssueCheckWaits(ctx context.Context, q store.Queryer, id *string) ([]report.IssueCheckWait, error) {
	rows, err := q.Query(ctx, issueCheckWaitsSQL, w.Issue, id)
	if err != nil {
		return nil, fmt.Errorf("read issue check waits of %s: %w", w.Issue, err)
	}
	defer rows.Close()
	var waits []report.IssueCheckWait
	for rows.Next() {
		var held report.IssueCheckWait
		var verificationVersion int
		var repositoryID, pullID int64
		var superseded bool
		var resultEvent *int64
		if err := rows.Scan(&held.ID, &held.Session, &held.Claim, &held.Generation, &held.WaitingOn, &held.WakeAt,
			&held.CheckArtifact, &verificationVersion, &held.Check, &held.CheckVersion,
			&held.Repository, &held.PullRequest, &repositoryID, &pullID, &held.Merge,
			&held.DeclaredAt, &held.DeclarationEvent, &superseded, &held.CurrentSession, &held.CurrentClaim,
			&resultEvent, &held.ResultAt, &held.DeadlineReceipt, &held.ResultReceipt, &held.EndedAt); err != nil {
			return nil, fmt.Errorf("read an issue check wait of %s: %w", w.Issue, err)
		}
		held.Issue = w.Issue
		held.Current = w.Open && !superseded && held.ResultReceipt == 0 && held.CheckArtifact == w.verificationArtifact &&
			verificationVersion == w.verificationVersion && w.IssueCheckWaitPull(held.Repository, held.PullRequest, held.Merge, repositoryID, pullID) != nil
		if resultEvent != nil {
			held.ResultEvent = *resultEvent
		}
		waits = append(waits, held)
	}
	return waits, rows.Err()
}

func (w *TaskWorkflow) IssueCheckWaitPull(repository string, number int, merge string, repositoryID, pullID int64) *TaskPull {
	for pull := range w.pullObservations() {
		facts := w.pullFacts(pull)
		if pull.Repository == repository && pull.Number == number && pull.Merge == merge && pull.Protected &&
			facts.repositoryID == repositoryID && facts.pullRequestID == pullID {
			return pull
		}
	}
	return nil
}

// InsertIssueCheckWait supersedes the last declaration for this delivery and check under the issue lock.
func (w *TaskWorkflow) InsertIssueCheckWait(ctx context.Context, tx pgx.Tx, held report.IssueCheckWait, pull TaskPull, digest string) error {
	if _, err := tx.Exec(ctx, `update workflow_issue_check_waits set superseded = true
		where issue_key = $1 and check_artifact = $2 and check_block = $3 and repo = $4 and pull = $5 and merge_sha = $6
		  and not superseded and result_receipt is null`, w.Issue, held.CheckArtifact, held.Check, held.Repository, held.PullRequest, held.Merge); err != nil {
		return err
	}
	facts := w.pullFacts(&pull)
	_, err := tx.Exec(ctx, `
		insert into workflow_issue_check_waits (issue_key, id, declaration_event, session, claim, generation, waiting_on, wake_at,
			check_artifact, verification_version, check_block, check_version, check_sha256, repo, pull, repository_id, pull_request_id, merge_sha)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18)`,
		w.Issue, held.ID, held.DeclarationEvent, held.Session, held.Claim, held.Generation, held.WaitingOn, held.WakeAt,
		held.CheckArtifact, w.verificationVersion, held.Check, held.CheckVersion, digest,
		held.Repository, held.PullRequest, facts.repositoryID, facts.pullRequestID, held.Merge)
	return err
}

// AcknowledgeIssueCheckWait stores a checked wake and preserves the first completion time.
func AcknowledgeIssueCheckWait(ctx context.Context, tx pgx.Tx, issue, id string, event int64, endedAt time.Time, source int64, deadline bool) error {
	_, err := tx.Exec(ctx, `update workflow_issue_check_waits
		set deadline_receipt = case when $5 then $3 else deadline_receipt end,
		    result_receipt = case when $5 then result_receipt else $3 end,
		    result_source = case when $5 then result_source else $6 end,
		    ended_at = coalesce(ended_at, $4)
		where issue_key = $1 and id = $2`, issue, id, event, endedAt, deadline, source)
	return err
}
