package mergebotstore

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

const buildCleanupOpenStagings = `(c.repo, c.staging) in (select g.repo, g.id from merge_bot_stagings g
 where g.repo=$1 and g.tester='build' and g.build_jobs_cleaned_at is null)`

const buildJobToDelete = `(c.kind='job_created' and not exists (select from merge_bot_build_journal d where d.repo=c.repo and d.job=c.job and d.id>c.id
     and d.kind in ('job_deleted','refusal') and d.payload->>'Name'=c.payload->>'Name')
  or c.kind='job_lost' and c.payload ? 'UID' and c.payload ? 'Name' and not exists (select from merge_bot_build_journal d
     where d.repo=c.repo and d.job=c.job and d.id>c.id and d.kind in ('job_deleted','refusal') and d.payload->>'Name'=c.payload->>'Name')
  or c.kind='job_intent' and not exists (select from merge_bot_build_journal b where b.repo=c.repo and b.job=c.job and b.id>c.id
     and (b.kind in ('job_created','refusal') or b.kind='job_lost' and b.payload ? 'UID')))
 and (exists (select from merge_bot_staging_pushes p where (p.repo,p.staging)=(c.repo,c.staging) and p.n>c.push)
  or exists (select from merge_bot_staging_cancels x where (x.repo,x.staging,x.n)=(c.repo,c.staging,c.push))
  or exists (select from merge_bot_stagings g join merge_bot_staging_pushes p on (p.repo,p.staging)=(g.repo,g.id)
     where (g.repo,g.id)=(c.repo,c.staging) and (g.ended_at is not null or g.verdict is not null) and p.n=c.push))
 and not exists (select from merge_bot_build_journal r where (r.repo,r.staging,r.push)=(c.repo,c.staging,c.push)
  and r.kind='result' and r.payload->>'Result' in ('passed','failed'))`

const buildJobsToDeleteWhere = `c where c.repo=$1 and ` + buildCleanupOpenStagings + `
 and ` + buildJobToDelete + `
 order by c.id`

// BuildJobsToDelete lists, in the order of their writes, the events that name each Job that a build
// run of repo left on the manager after the run ended with no pass or failure: a newer push replaced
// its push, the push's lost work is stored, or its staging has its verdict or ended. A main build,
// whose push comes after its staging's last, is not listed. For a Job whose UID the journal binds, by
// Dispatch's create (job_created) or a lost Job with its name and UID (job_lost), it lists that event
// until the journal holds a delete or a refused delete of that name. For an intent whose create the
// journal binds to no UID, as a create that got no answer, it lists the intent, whose run token names
// the Job, until the journal binds a UID to it or refuses it. It reads the journal of the build
// stagings whose cleanup is open alone, those that MarkBuildJobsCleaned has not marked, so its cost
// follows the stagings in flight and not every build that the repository ran.
func (s *Store) BuildJobsToDelete(ctx context.Context, repo string) ([]mergebot.BuildEvent, error) {
	return s.buildEvents(ctx, buildJobsToDeleteWhere, repo)
}

// MarkBuildJobsCleaned closes the cleanup of each build staging of repo that ended and whose journal
// holds no event that BuildJobsToDelete would list, so that BuildJobsToDelete reads its journal no
// more. No event that it would list can follow the mark: the journal refuses the record of a Job of
// a push whose run ended, and a create in flight keeps its intent listed until the journal binds its
// Job's UID, whose event is listed until a delete or a refusal of that name, or refuses it, which it
// does only once the manager holds no Job with its run token for the end grace after the intent. A
// staging with a verdict that is still in flight, as one that lands, stays open until it ends.
func (s *Store) MarkBuildJobsCleaned(ctx context.Context, repo string) error {
	_, err := s.pool.Exec(ctx, `update merge_bot_stagings s set build_jobs_cleaned_at=now()
 where s.repo=$1 and s.tester='build' and s.build_jobs_cleaned_at is null and s.ended_at is not null
 and not exists (select from merge_bot_build_journal c where (c.repo,c.staging)=(s.repo,s.id) and `+buildJobToDelete+`)`, repo)
	return err
}
