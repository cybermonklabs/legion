package mergebotstore

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

func (s *Store) WithMainFailureWriter(write func(context.Context, string, mergebot.MainFailureBatch, map[string]string) error) *Store {
	copy := *s
	copy.mainFailureWriter = write
	return &copy
}

// RecordMainFailures writes a batch's failures on main's failure document, or for a flaky batch
// each flaky test of a staging's second run (R5), at the batch's commit.
func (s *Store) RecordMainFailures(ctx context.Context, repo string, batch mergebot.MainFailureBatch, failures map[string]string) error {
	if len(failures) == 0 {
		return nil
	}
	if s.mainFailureWriter == nil {
		return errors.New("the merge bot's main failure document is not configured")
	}
	return s.mainFailureWriter(ctx, repo, batch, failures)
}

const outsideFailureAction = `a.confirmed_at is null and a.action='failure_posted' and a.refused_kind='merged_outside_landing'`

const noLaterMemberStayed = `not exists (select 1 from jsonb_array_elements(s.members) with ordinality later(m,o)
	where later.o > (select e.o from jsonb_array_elements(s.members) with ordinality e(m,o)
		where e.m->>'number'=last_layer->>'number' and e.m->>'head'=last_layer->>'head')
	and not ` + stagingMemberLeft + `)`

const allFailureLayersObserved = `not exists (select 1 from jsonb_array_elements(s.members) m
	where not ` + stagingMemberLeft + ` and not exists (select 1 from merge_bot_merges a cross join lateral jsonb_array_elements(a.layers) l
		where (a.repo,a.staging)=(s.repo,s.id) and l->>'commit'<>''
		and l->>'number'=m->>'number' and l->>'head'=m->>'head'
		and (a.confirmed_at is not null or (` + outsideFailureAction + ` and l->>'parent'<>'' and l->>'tree'<>''))))`

// landedStagingMerge is the last layer that a staging's landing merged: the landing of a group
// that merged whole, or the auto-merge outside the landing that took the last member that stayed.
const landedStagingMerge = `cross join lateral (
		select last_layer->>'commit' as commit, last_layer->>'tree' as tree
		from merge_bot_merges a cross join lateral (select a.layers->(-1) as last_layer) tail
		where (a.repo,a.staging)=(s.repo,s.id)
			and ((a.confirmed_at is not null and s.discarded_at is null and s.landing_failure=''
				and s.verdict in ('passed','lands') and ` + everyStagingMemberSettled + `)
				or (` + noLaterMemberStayed + `
				and s.landing_failure<>'' and last_layer->>'commit'<>'' and last_layer->>'parent'<>''
				and ` + outsideFailureAction + ` and ` + allFailureLayersObserved + `))
		` + laterMemberFirst + ` limit 1
	) landed`

const groupMainFailureFrom = `from merge_bot_build_journal j
	join merge_bot_stagings s on (s.repo,s.id)=(j.repo,j.staging)
	join lateral (
		select id,payload from merge_bot_build_journal r
		where (r.repo,r.staging,r.push)=(j.repo,j.staging,j.push) and r.kind='result'
		order by r.id limit 1
	) accepted on accepted.id<j.id and accepted.payload->>'Result'='failed'
	` + landedStagingMerge

// githubMainFailureFrom is a GitHub staging with its last push, the cause of that push's run at
// the staging commit from the run's newest attempt, and the last layer its landing merged.
const githubMainFailureFrom = `from merge_bot_stagings s
	join merge_bot_staging_pushes p on (p.repo,p.staging)=(s.repo,s.id) and p.n=` + lastStagingPush + `
	cross join lateral (
		select c.verdict,c.tests from merge_bot_run_causes c
		where (c.repo,c.run,c.group_sha)=(s.repo,p.run,s.sha)
		order by c.attempt desc limit 1
	) cause
	` + landedStagingMerge

// githubMainFailureScope is a GitHub staging of land mode whose group merged with failed tests
// that no member can have caused (verdict lands, spec R5): those tests go on main's record. A
// landing that failed after its last remaining member merged outside it at the tested tree
// (landedStagingMerge) counts too: the discard of its staging rewrote its verdict, and the run's
// cause still holds lands.
const githubMainFailureScope = `s.tester='github' and s.started_mode='land' and s.ended_mode='land'
	and s.ended_at is not null and (s.verdict='lands' or s.landing_failure<>'') and landed.tree=s.tree
	and cause.verdict='lands' and cardinality(cause.tests)>0`

const groupMainFailureScope = `j.kind='evidence' and j.job='' and j.payload->'Cause'->'Targets'->0->>'Label'<>''
	and ` + landBuildStaging + ` and s.ended_at is not null and landed.tree=s.tree and j.push=` + lastStagingPush

const acceptedMainFailure = `r.payload->>'Result'='failed' and r.payload->'Cause'->'Targets'->0->>'Label'<>''`

const flakyTestFrom = `from merge_bot_staging_pushes p
	join merge_bot_stagings s on (s.repo,s.id)=(p.repo,p.staging)
	join lateral (
		select r.id,r.payload from merge_bot_build_journal r
		where (r.repo,r.staging,r.push)=(p.repo,p.staging,p.n) and r.kind='result'
		order by r.id limit 1
	) accepted on accepted.payload->>'Result' in ('passed','failed')`

const flakyTestScope = `p.named_of is not null and s.tester='build'`

// PendingMainFailureRecords lists the accepted runs whose failures, or whose flaky tests, main's
// failure document still owes, after the journal row after.
func (s *Store) PendingMainFailureRecords(ctx context.Context, repo string, after int64, limit int) ([]mergebot.MainFailureBatch, error) {
	rows, err := s.pool.Query(ctx, `with owed(id,group_id,staging,push,commit,tree,main,flaky,named_of,base_sha,named) as (
		select j.id,s.group_id,j.staging,j.push,landed.commit,s.tree,false,false,0::bigint,''::text,null::text[]
		`+groupMainFailureFrom+`
		where j.repo=$1 and j.id>$2 and `+groupMainFailureScope+`
		union all
		select r.id,s.group_id,i.staging,i.push,landed.commit,landed.tree,true,false,0::bigint,''::text,null::text[]
		`+mainBuildIntentFrom+` `+acceptedMainBuildResult+`
		where i.repo=$1 and r.id>$2 and `+mainBuildIntentScope+` and `+acceptedMainFailure+`
		union all
		select accepted.id,s.group_id,p.staging,p.n,coalesce(s.sha,''),coalesce(s.tree,''),false,true,p.named_of,s.base_sha,p.named
		`+flakyTestFrom+`
		where p.repo=$1 and accepted.id>$2 and `+flakyTestScope+`
		)
		select o.id,o.group_id,o.staging,o.push,o.commit,o.tree,o.main,o.flaky,o.named_of,o.base_sha,o.named from owed o
		where not exists (select 1 from merge_bot_build_journal written
			where (written.repo,written.staging,written.push)=($1,o.staging,o.push)
				and written.kind='evidence' and written.job=''
				and written.payload ? (case when o.flaky then 'FlakyWritten' else 'MainFailureWritten' end))
		order by o.id limit $3`, repo, after, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergebot.MainFailureBatch, error) {
		var batch mergebot.MainFailureBatch
		err := row.Scan(&batch.ID, &batch.Group, &batch.Run.Staging, &batch.Run.Push, &batch.Commit, &batch.Tree, &batch.Main,
			&batch.Flaky, &batch.FirstRun, &batch.BaseSHA, &batch.Named)
		return batch, err
	})
}

// PendingGitHubMainFailureRecords lists up to limit GitHub stagings whose group merged in land mode
// with failed tests that no member can have caused (spec R5) and whose tests main's record does not
// hold yet, the earliest end first. Each batch names its run and those tests.
func (s *Store) PendingGitHubMainFailureRecords(ctx context.Context, repo string, limit int) ([]mergebot.MainFailureBatch, error) {
	rows, err := s.pool.Query(ctx, `select s.group_id,s.id,p.n,landed.commit,s.tree,p.run,cause.tests
		`+githubMainFailureFrom+`
		where s.repo=$1 and `+githubMainFailureScope+`
			and not exists (select 1 from merge_bot_build_journal written
				where (written.repo,written.staging,written.push)=(s.repo,s.id,p.n)
					and written.kind='evidence' and written.job='' and written.payload ? 'MainFailureWritten')
		order by s.ended_at,s.id limit $2`, repo, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergebot.MainFailureBatch, error) {
		var batch mergebot.MainFailureBatch
		err := row.Scan(&batch.Group, &batch.Run.Staging, &batch.Run.Push, &batch.Commit, &batch.Tree, &batch.GitHubRun, &batch.Tests)
		return batch, err
	})
}

// AcknowledgeMainFailureRecord records once that main's failure document holds a batch's failures,
// or the flaky tests of a flaky batch.
func (s *Store) AcknowledgeMainFailureRecord(ctx context.Context, repo string, batch mergebot.MainFailureBatch) error {
	run := batch.Run
	if batch.Flaky {
		return s.acknowledgeRecord(ctx, repo, run, `select 1 `+flakyTestFrom+`
		where (p.repo,p.staging,p.n)=($1,$2,$3) and `+flakyTestScope, mergebot.BuildEvent{FlakyWritten: true}, "FlakyWritten")
	}
	return s.acknowledgeRecord(ctx, repo, run, `select 1 `+groupMainFailureFrom+`
		where (j.repo,j.staging,j.push)=($1,$2,$3) and `+groupMainFailureScope+`
		union all
		select 1 `+mainBuildIntentFrom+` `+acceptedMainBuildResult+`
		where (i.repo,i.staging,i.push)=($1,$2,$3) and `+mainBuildIntentScope+` and `+acceptedMainFailure+`
		union all
		select 1 `+githubMainFailureFrom+`
		where (s.repo,s.id,p.n)=($1,$2,$3) and `+githubMainFailureScope+`
		limit 1`, mergebot.BuildEvent{MainFailureWritten: true}, "MainFailureWritten")
}

func (s *Store) acknowledgeRecord(ctx context.Context, repo string, run mergebot.BuildRunRef, pending string, e mergebot.BuildEvent, written string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := advisorystore.LockMergeBotStagingStart(repo).Exec(ctx, tx); err != nil {
		return err
	}
	var owed int
	if err := tx.QueryRow(ctx, pending, repo, run.Staging, run.Push).Scan(&owed); err != nil {
		return err
	}
	var done bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from merge_bot_build_journal
		where repo=$1 and staging=$2 and push=$3 and kind='evidence' and job='' and payload ? $4)`, repo, run.Staging, run.Push, written).Scan(&done); err != nil {
		return err
	}
	if done {
		return nil
	}
	e.Repo, e.Staging, e.Push, e.Kind = repo, run.Staging, run.Push, mergebot.BuildEvidence
	payload, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, appendBuildEventSQL, repo, run.Staging, run.Push, e.Kind, e.Job, payload); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
