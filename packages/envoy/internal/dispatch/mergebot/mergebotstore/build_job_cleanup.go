package mergebotstore

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

const buildCleanupOpenStagings = `(c.repo, c.staging) in (select g.repo, g.id from merge_bot_stagings g
 where g.repo=$1 and g.tester='build' and g.build_jobs_cleaned_at is null)`

var buildJobToDelete = `((c.kind='job_created' or c.kind='job_lost' and c.payload ? 'UID' and c.payload ? 'Name')
     and not exists (select from merge_bot_build_journal d where d.repo=c.repo and d.job=c.job and d.id>c.id
     and d.kind in ('job_deleted','refusal') and d.payload->>'Name'=c.payload->>'Name')
  or c.kind='job_intent' and not exists (select from merge_bot_build_journal b where b.repo=c.repo and b.job=c.job and b.id>c.id
     and (b.kind in ('job_created','refusal','job_deleted') or b.kind='job_lost' and b.payload ? 'UID')))
 and ` + pushRunEnded("c.repo", "c.staging", "c.push") + `
 and coalesce((select r.payload->>'Result' from merge_bot_build_journal r where (r.repo,r.staging,r.push)=(c.repo,c.staging,c.push)
  and r.kind='result' order by r.id limit 1), 'none') not in ('passed','failed')`

var buildJobsToDeleteWhere = `c where c.repo=$1 and ` + buildCleanupOpenStagings + `
 and ` + buildJobToDelete + `
 order by c.id`

func pushRunEnded(repo, staging, push string) string {
	return `(exists (select from merge_bot_staging_pushes p where p.repo=` + repo + ` and p.staging=` + staging + ` and p.n>` + push + `)
 or exists (select from merge_bot_staging_cancels x where x.repo=` + repo + ` and x.staging=` + staging + ` and x.n=` + push + `)
 or exists (select from merge_bot_stagings g join merge_bot_staging_pushes p on (p.repo,p.staging)=(g.repo,g.id)
    where g.repo=` + repo + ` and g.id=` + staging + ` and (g.ended_at is not null or g.verdict is not null) and p.n=` + push + `))`
}

// BuildJobsToDelete lists, in the order of their writes, the events that name each Job that a build
// run of repo left on the manager after the run ended with no pass or failure as its first result,
// the result that the bots act on (mergebot.UnendedBuild.Due, BuildTester.Read): a newer push replaced
// its push, the push's lost work is stored, or its staging has its verdict or ended. A main build,
// whose push comes after its staging's last, is not listed. For a Job whose UID the journal binds, by
// Dispatch's create (job_created) or a lost Job with its name and UID (job_lost), it lists that event
// until the journal holds a delete or a refused delete of that name. For an intent whose create the
// journal binds to no UID, as a create that got no answer, it lists the intent, whose run token names
// the Job, until the journal binds a UID to it, refuses it, or holds the delete of its Job by the
// create's answer, as after a refused create whose name and UID the journal could not record. It
// reads the journal of the build stagings whose cleanup is open alone, those that
// MarkBuildJobsCleaned has not marked, so its cost follows the stagings in flight and not every build
// that the repository ran.
func (s *Store) BuildJobsToDelete(ctx context.Context, repo string) ([]mergebot.BuildEvent, error) {
	return s.buildEvents(ctx, buildJobsToDeleteWhere, repo)
}

// MarkBuildJobsCleaned closes the cleanup of each build staging of repo that ended and whose journal
// holds no event that BuildJobsToDelete would list, so that BuildJobsToDelete reads its journal no
// more. A staging with a verdict that is still in flight, as one that lands, stays open until it
// ends. The journal refuses the record of a Job of a push whose run ended, and a create in flight
// keeps its intent listed until the journal binds its Job's UID or refuses it. An event that binds a
// Job's name and UID can still follow the close, where a create reached the manager after the
// journal refused its intent once the manager held no Job with its run token for the end grace: its
// append reopens the staging (AppendBuildEvent). The close takes each ended staging's row FOR NO KEY
// UPDATE, skipping a row that another transaction holds, and reads the journal in a later statement
// of its transaction, so it reads each event that such an append, which takes the row first,
// committed, and such an append that waited for the close reopens what it closed.
func (s *Store) MarkBuildJobsCleaned(ctx context.Context, repo string) error {
	return pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select id from merge_bot_stagings
 where repo=$1 and tester='build' and build_jobs_cleaned_at is null and ended_at is not null
 order by id for no key update skip locked`, repo)
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		if err != nil || len(ids) == 0 {
			return err
		}
		_, err = tx.Exec(ctx, `update merge_bot_stagings s set build_jobs_cleaned_at=now() where s.repo=$1 and s.id=any($2)
 and not exists (select from merge_bot_build_journal c where (c.repo,c.staging)=(s.repo,s.id) and `+buildJobToDelete+`)`, repo, ids)
		return err
	})
}
