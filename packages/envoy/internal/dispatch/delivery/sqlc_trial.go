package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydb"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type trialDB struct {
	store.Queryer
	lastArg any // Preserve a caller's int LIMIT or the text passed to PostgreSQL's UUID parser.
}

func (db trialDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, errors.New("delivery sqlc trial: Exec is not supported")
}

func (db trialDB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return db.Queryer.Query(ctx, sql, db.queryArgs(args)...)
}

func (db trialDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return db.Queryer.QueryRow(ctx, sql, db.queryArgs(args)...)
}

func (db trialDB) queryArgs(args []any) []any {
	// The affected generated methods put their inferred int32 LIMIT or
	// pgtype.UUID last. Pass the original value to PostgreSQL instead.
	if db.lastArg != nil {
		args[len(args)-1] = db.lastArg
	}
	return args
}

func branchCommitFromRow(row deliverydb.ReadBranchCommitRow) BranchCommit {
	return BranchCommit(row)
}

func changeFromRow(row deliverydb.ChangesSinceRow) Change {
	return Change(row)
}

func changeCursorFromRow(row deliverydb.ChangesHeadRow) ChangeCursor {
	return ChangeCursor{Seq: row.Seq, At: &row.At}
}

func deployFromRow(row deliverydb.CurrentDeployRow) (model.Deploy, error) {
	deploy := model.Deploy{
		ID: row.ID, Repo: row.Repo, Program: row.Program, Commit: row.CommitSha,
		DeployedAt: row.DeployedAt, Source: row.Source, RunID: row.RunID, RunAttempt: row.RunAttempt,
		URL: row.Url, RecordedAt: row.RecordedAt,
	}
	if err := json.Unmarshal(row.RecordedBy, &deploy.RecordedBy); err != nil {
		return model.Deploy{}, err
	}
	return deploy, nil
}

func sessionGroupFromRow(row deliverydb.GetSessionGroupRow) (SessionGroup, error) {
	// pgx decodes a PostgreSQL array scanned into any as []any.
	values, ok := row.Coalesce.([]any)
	if !ok {
		return SessionGroup{}, fmt.Errorf("decode session group sessions: want text[], got %T", row.Coalesce)
	}
	group := SessionGroup{
		ID: row.GID, Name: row.Name, Sessions: make([]string, len(values)),
		CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
	}
	for i, value := range values {
		session, ok := value.(string)
		if !ok {
			return SessionGroup{}, fmt.Errorf("decode session group session: want text, got %T", value)
		}
		group.Sessions[i] = session
	}
	if err := json.Unmarshal(row.CreatedBy, &group.CreatedBy); err != nil {
		return SessionGroup{}, fmt.Errorf("decode session group creator: %w", err)
	}
	if err := json.Unmarshal(row.UpdatedBy, &group.UpdatedBy); err != nil {
		return SessionGroup{}, fmt.Errorf("decode session group editor: %w", err)
	}
	return group, nil
}

func settingsFromRow(row deliverydb.GetSettingsRow) (DeliverySettings, error) {
	settings := DeliverySettings{
		DeployRepo: row.DeployRepo, DeployWorkflowPath: row.DeployWorkflowPath,
		ProductionJobNames: row.ProductionJobNames, ProductionApplyStepName: row.ProductionApplyStepName,
		PRChecksWorkflowPath: row.PrChecksWorkflowPath, PopulationAuthors: row.PopulationAuthors, ExcludedRepos: row.ExcludedRepos,
		StagingE2EJobName: row.StagingE2eJobName, StagingApplyJobName: row.StagingApplyJobName,
		PRChecksRollupJobName: row.PrChecksRollupJobName, LastEventAt: row.LastEventAt, LastReconcileAt: row.LastReconcileAt,
		LastError: row.LastError, UpdatedAt: row.UpdatedAt,
	}
	if err := json.Unmarshal(row.UpdatedBy, &settings.UpdatedBy); err != nil {
		return DeliverySettings{}, fmt.Errorf("decode delivery settings author: %w", err)
	}
	return settings, nil
}

func backfillProgressFromRow(row deliverydb.ReadBackfillProgressRow) backfillProgress {
	// The query excludes rows where began_at is null.
	return backfillProgress{through: row.Through, beganAt: *row.BeganAt, found: true}
}

func pullRequestFromRow(row deliverydb.ListPartialPullRequestsRow) DeliveryPullRequest {
	pr := DeliveryPullRequest{
		Repo: row.Repo, Number: row.Number, Title: row.Title, URL: row.Url, Author: row.Author,
		CreatedAt: row.CreatedAt, MergedAt: row.MergedAt, FirstCommitAt: row.FirstCommitAt,
		MergeCommitSHA: row.MergeCommitSha, Additions: row.Additions, Deletions: row.Deletions, Rework: row.Rework,
		IssueKey: row.IssueKey, Sessions: row.Sessions, Partial: row.Partial,
		UnfetchableAt: row.UnfetchableAt, UnfetchableReason: row.UnfetchableReason, UpdatedAt: row.UpdatedAt,
	}
	if row.AttributionTitleKeys != nil {
		pr.Attribution = &AttributionInputs{
			TitleKeys: row.AttributionTitleKeys, CitedIssues: row.AttributionCitedIssues,
			BranchKeys: row.AttributionBranchKeys, CommitKeys: row.AttributionCommitKeys,
			BodyTrailerKeys: row.AttributionBodyTrailerKeys, CommitTrailerKeys: row.AttributionCommitTrailerKeys,
		}
	}
	return pr
}

func pullRequestsFromRows[T deliverydb.ListPartialPullRequestsRow | deliverydb.ListUnreadAttributionPullRequestsRow |
	deliverydb.ListPullRequestsInWindowRow | deliverydb.ListRepoPullRequestsInWindowRow | deliverydb.ListPullRequestsMergedBeforeRow](rows []T) []DeliveryPullRequest {
	prs := make([]DeliveryPullRequest, len(rows))
	for i, row := range rows {
		prs[i] = pullRequestFromRow(deliverydb.ListPartialPullRequestsRow(row))
	}
	return prs
}

func runFromRow(row deliverydb.ListDeployRunsOnMainRow) DeliveryRun {
	return DeliveryRun{
		Repo: row.Repo, RunID: row.RunID, Kind: DeliveryRunKind(row.Kind), PRNumber: row.PrNumber,
		HeadSHA: row.HeadSha, HeadCommitAt: row.HeadCommitAt, StartedAt: row.StartedAt,
		CreatedAt: row.CreatedAt, CompletedAt: row.CompletedAt, Conclusion: (*DeliveryRunConclusion)(row.Conclusion),
		URL: row.Url, HeadBranch: row.HeadBranch, Event: row.Event, RunAttempt: row.RunAttempt,
	}
}

func runsFromRows[T deliverydb.ListDeployRunsOnMainRow | deliverydb.ListRunsStartedInRow](rows []T) []DeliveryRun {
	runs := make([]DeliveryRun, len(rows))
	for i, row := range rows {
		runs[i] = runFromRow(deliverydb.ListDeployRunsOnMainRow(row))
	}
	return runs
}

func jobFromRow(row deliverydb.DeliveryRunJob) DeliveryRunJob {
	return DeliveryRunJob{
		Repo: row.Repo, RunID: row.RunID, Name: row.Name, StartedAt: row.StartedAt, CompletedAt: row.CompletedAt,
		Conclusion: (*DeliveryJobConclusion)(row.Conclusion), ApplyStep: row.ApplyStep,
		ApplyStepConclusion: (*DeliveryJobConclusion)(row.ApplyStepConclusion),
	}
}

func staleHeadFromRow(row deliverydb.ListStalePullRequestHeadsUncheckedRow) PullRequestHead {
	return PullRequestHead{Repo: row.Repo, Number: row.Number}
}

func windowObservationFromRow(row deliverydb.RecordWindowObservationRow) (cistore.Summary, error) {
	var summary cistore.Summary
	err := json.Unmarshal(row.Settlement, &summary)
	return summary, err
}

func windowRepositoryFromRow(row deliverydb.MergeWindowRepository) WindowRepository {
	return WindowRepository{
		Repo: row.Repo, DefaultBranch: row.DefaultBranch, BaseSHA: row.BaseSha,
		RequiredChecks: row.RequiredChecks, ReadAt: row.ReadAt,
	}
}

func windowPullRequestFromRow(row deliverydb.ReadWindowPullRequestsHeadsRow) WindowPullRequest {
	p := WindowPullRequest{
		Head: PullRequestHead{
			Repo: row.Repo, Number: row.Number, HeadSHA: row.HeadSha, HeadRef: row.HeadRef, BaseRef: row.BaseRef,
			State: row.State, IssueKey: row.IssueKey, AttributionSource: row.AttributionSource,
			Title: row.Title, URL: row.Url, CheckedAt: row.CheckedAt,
		},
		cross: row.CrossRepository,
	}
	if row.HeadSha_2 == nil {
		return p
	}
	f := WindowFacts{
		HeadSHA: *row.HeadSha_2, Draft: row.Draft, Queued: row.Queued, StackHead: row.StackHead, StackBase: row.StackBase,
		StackNumber: row.StackNumber, StackBaseRef: row.StackBaseRef, Unread: row.Unread,
	}
	if row.HeadSha_3 != nil {
		f.ChecksHead, f.FailedChecks = *row.HeadSha_3, row.FailedChecks
	}
	if row.Unread_2 {
		f.Unread = append(f.Unread, mergewindow.UnreadChecks)
	}
	if row.Column15 != nil && *row.Column15 {
		f.Unread = append(f.Unread, mergewindow.UnreadQueue)
	}
	slices.Sort(f.Unread)
	f.Unread = slices.Compact(f.Unread)
	p.Facts = &f
	return p
}

func windowReviewFromRow(repo string, row deliverydb.ReadWindowPullRequestsReviewsRow) PullRequestReview {
	return PullRequestReview{
		Repo: repo, Number: row.Number, Reviewer: row.Reviewer, ReviewID: row.ReviewID,
		State: row.State, CommitSHA: row.CommitSha, SubmittedAt: row.SubmittedAt,
	}
}
