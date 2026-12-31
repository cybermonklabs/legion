package mergebotstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

func stagingTester(tester string) string {
	if tester == mergebot.TesterBuild {
		return mergebot.TesterBuild
	}
	return mergebot.TesterGitHub
}

const appendBuildEventSQL = `insert into merge_bot_build_journal(repo,staging,push,kind,job,payload) values($1,$2,$3,$4,$5,$6)`

// AppendBuildEvent inserts one event of the build-service tester's journal. Rows are never
// updated or deleted. A start of a Job of a staging in flight (mergebot.BuildStartKinds) first
// takes the staging's row FOR KEY SHARE, in the insert's transaction: it waits while a stalled end
// holds the row (transition's FOR UPDATE), so the end's check of the journal either sees the start
// or comes before it (stagingProgressMatches). A Job's intent and its create take the row the same
// way, and under it the store refuses them (mergebot.ErrBuildRunEnded), writing nothing, where the
// push's lost work is stored, a newer push replaced it, or the staging ended: a loss at the test
// limit (ObserveUnendedTest) either reads them or comes before them, and no Job of an ended run
// starts beside the next push's or after its staging. A result of a staging in flight takes the
// row FOR NO KEY UPDATE, so a loss either reads it or comes before it, and two results are written
// one after the other. A main build's events, whose push comes after the staging's last, are never
// refused, and where its staging ended they wait for nothing. Under a staging step's lease it
// writes only while that lease's generation stands (duty.BeginFenced, duty.ExecFenced).
func (s *Store) AppendBuildEvent(ctx context.Context, e mergebot.BuildEvent) error {
	payload, err := json.Marshal(e)
	if err != nil {
		return err
	}
	var staging *uuid.UUID
	var push *int
	if e.Staging != uuid.Nil {
		staging, push = &e.Staging, &e.Push
	}
	query := appendBuildEventSQL
	if e.Kind == mergebot.BuildJobIntent {
		query += " on conflict do nothing"
	}
	launch := e.Kind == mergebot.BuildJobIntent || e.Kind == mergebot.BuildJobCreated
	lock := ""
	switch {
	case staging == nil:
	case launch || slices.Contains(mergebot.BuildStartKinds, e.Kind):
		lock = rowLockKeyShare
	case e.Kind == mergebot.BuildResult:
		lock = rowLockNoKeyUpdate
	}
	if lock != "" {
		return inTx(ctx, s.beginFenced, func(tx pgx.Tx) error {
			if _, err := lockInFlightStaging(ctx, tx, e.Repo, e.Staging, lock); err != nil {
				return err
			}
			if launch {
				var ended bool
				if err := tx.QueryRow(ctx, `select exists(select from merge_bot_staging_pushes p where p.repo=$1 and p.staging=$2 and p.n>$3)
					or exists(select from merge_bot_staging_cancels c where c.repo=$1 and c.staging=$2 and c.n=$3)
					or exists(select from merge_bot_stagings s join merge_bot_staging_pushes p on (p.repo,p.staging)=(s.repo,s.id)
						where s.repo=$1 and s.id=$2 and s.ended_at is not null and p.n=$3)`,
					e.Repo, e.Staging, e.Push).Scan(&ended); err != nil {
					return err
				}
				if ended {
					return mergebot.ErrBuildRunEnded
				}
			}
			tag, err := tx.Exec(ctx, query, e.Repo, staging, push, e.Kind, e.Job, payload)
			if err == nil && tag.RowsAffected() == 0 {
				return mergebot.ErrBuildJobIntentExists
			}
			return err
		})
	}
	tag, err := duty.ExecFenced(ctx, s.pool, query, e.Repo, staging, push, e.Kind, e.Job, payload)
	if err == nil && tag.RowsAffected() == 0 {
		return mergebot.ErrBuildJobIntentExists
	}
	return err
}

// ObserveUnendedTest stores work as the lost work of push n of staging id with run, the newest
// push, with reason, the reason of the push after it, for a started test that has no result at its
// test limit, as ObserveCancels does with no named pull requests, and answers whether it stored it.
// Another bot can write after the caller judged the test due, so the store judges again from what
// it holds under the staging's row: it stores nothing where the push's run completed
// (completed_at), where the staging has a verdict, as a staging that lands keeps its row in flight,
// or where a bot read the push's build within mergebot.StagingStallAfter (build_read_at). For a
// build, it reads the push's journal and stores nothing where build.Due answers that the build is
// not due; it appends build.Result where the journal holds no result. A start of a Job, a read
// stamp and a result of a staging in flight each take the staging's row first (AppendBuildEvent,
// RecordBuildResult, RecordBuildRead), so each is read here or comes after the lost work, and the
// store then refuses the push's verdict (EndStaging). It takes no advisory lock: RecordBuildResult
// takes the lock of a staging's start before the row, so a loss that took that lock after the row
// could deadlock with it.
func (s *Store) ObserveUnendedTest(ctx context.Context, repo string, id uuid.UUID, n int, run int64, work, reason string, build *mergebot.UnendedBuild) (bool, error) {
	return s.transition(ctx, repo, id, n, run, func(tx pgx.Tx) (bool, error) {
		var refused bool
		var now time.Time
		err := tx.QueryRow(ctx, `select p.completed_at is not null or s.verdict is not null
				or coalesce(p.build_read_at > now()-$4::bigint*interval '1 microsecond', false), now()
			from merge_bot_staging_pushes p join merge_bot_stagings s on (s.repo,s.id)=(p.repo,p.staging)
			where p.repo=$1 and p.staging=$2 and p.n=$3 and p.sent_at is not null`,
			repo, id, n, mergebot.StagingStallAfter.Microseconds()).Scan(&refused, &now)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && refused {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if build != nil {
			rows, err := tx.Query(ctx, `select payload, recorded_at from merge_bot_build_journal where repo=$1 and staging=$2 and push=$3 order by id`, repo, id, n)
			if err != nil {
				return false, err
			}
			events, err := pgx.CollectRows(rows, scanBuildEvent)
			if err != nil {
				return false, err
			}
			due, held := build.Due(events, now)
			if !due {
				return false, nil
			}
			if !held {
				e := build.Result
				e.Repo, e.Staging, e.Push, e.Kind = repo, id, n, mergebot.BuildResult
				payload, err := json.Marshal(e)
				if err != nil {
					return false, err
				}
				if _, err := tx.Exec(ctx, appendBuildEventSQL, repo, id, n, e.Kind, e.Job, payload); err != nil {
					return false, err
				}
			}
		}
		_, ok, err := observeCancels(ctx, tx, repo, id, n, run, []string{work}, []int{}, reason)
		return ok, err
	})
}

// BuildEvents is every event of one run, in the order of their writes, each at its recorded time.
func (s *Store) BuildEvents(ctx context.Context, repo string, staging uuid.UUID, push int) ([]mergebot.BuildEvent, error) {
	return s.buildEvents(ctx, `where repo=$1 and staging=$2 and push=$3 order by id`, repo, staging, push)
}

// UnfinishedBuildIntents lists the Job intents of each run with no result whose staging is in
// flight or whose main build is recorded, so a new process watches their Jobs from its start.
func (s *Store) UnfinishedBuildIntents(ctx context.Context) ([]mergebot.BuildEvent, error) {
	return s.buildEvents(ctx, `i where i.kind='job_intent'
		and not exists (select 1 from merge_bot_build_journal r where (r.repo,r.staging,r.push)=(i.repo,i.staging,i.push) and r.kind='result')
		and (exists (select 1 from merge_bot_stagings s where (s.repo,s.id)=(i.repo,i.staging) and s.ended_at is null)
			or exists (select 1 from merge_bot_build_journal m where (m.repo,m.staging,m.push)=(i.repo,i.staging,i.push) and m.kind='main_intent'))
		order by i.id`)
}

// BuildSendClaim is the claim (duty.TakeClaim) that one process at a time holds while it counts the
// build tester's running part Jobs and creates the parts that MaxRunningParts allows (TryBuildSend).
const BuildSendClaim = "merge-bot-build-send"

// BuildSendLimit bounds one send under BuildSendClaim: its reads of the journal and the manager
// and its creates of part Jobs.
const BuildSendLimit = 2 * time.Minute

const (
	buildSendClaimMargin = 15 * time.Second
	buildSendClaimEnd    = 5 * time.Second
)

// TryBuildSend runs send while this process holds BuildSendClaim, within BuildSendLimit, so the
// processes that share a database send part Jobs one at a time. Where another process holds the
// claim it runs nothing and answers false at once. The claim is a row of duty_holds and not a lock
// of a session, so no connection is held while send reads and writes through the pool
// (poolguard.ErrNestedAcquire). It lasts BuildSendLimit and 15 seconds from its take: a create
// still under way when the limit ends the send lands before another process can take the claim, and
// a process that stops in a send keeps the others from sending for that long at most.
func (s *Store) TryBuildSend(ctx context.Context, send func(context.Context) error) (bool, error) {
	claim, took, err := duty.TakeClaim(ctx, s.pool, BuildSendClaim, BuildSendLimit+buildSendClaimMargin)
	if !took && err == nil {
		return false, nil
	}
	defer func() {
		ending, cancel := context.WithTimeout(context.WithoutCancel(ctx), buildSendClaimEnd)
		defer cancel()
		if err := claim.End(ending, s.pool); err != nil {
			slog.Default().Warn("dispatch: merge bot: the claim of a send of build part Jobs stays until its time runs out", "error", err)
		}
	}()
	if err != nil {
		return false, err
	}
	return true, store.Within(ctx, slog.Default(), BuildSendLimit, "the merge bot's send of build part Jobs", send)
}

const landBuildStaging = `s.tester='build' and s.started_mode='land' and s.ended_mode='land'`

const lastStagingPush = `(select max(p.n) from merge_bot_staging_pushes p where (p.repo,p.staging)=(s.repo,s.id))`

// lastLandingMember is the number and head of the last member of staging s that did not leave its
// landing (landingDeparted): the member whose merge is the landing's last squash.
const lastLandingMember = `(select m->>'number', m->>'head' from jsonb_array_elements(s.members) with ordinality x(m,ord)
	where not (` + landingDeparted + `) order by ord desc limit 1)`

const confirmedLastLayer = `lateral (
	select a.layers->(-1)->>'commit' as commit, a.layers->(-1)->>'parent' as parent, a.layers->(-1)->>'tree' as tree
	from merge_bot_merges a
	where (a.repo,a.staging)=(s.repo,s.id) and a.confirmed_at is not null
		and (a.layers->(-1)->>'number', a.layers->(-1)->>'head') = ` + lastLandingMember + `
	order by a.id desc limit 1
) landed`

const boundMainBuildIntent = `i.kind='main_intent' and i.job='' and i.push>1 and i.push=` + lastStagingPush + `+1
	and landed.commit<>'' and landed.parent<>'' and landed.tree<>'' and landed.commit<>landed.parent
	and i.payload->>'main_commit'=landed.commit and i.payload->>'main_base'=landed.parent and i.payload->>'main_tree'=landed.tree`

func appendConfirmedMainIntent(ctx context.Context, tx pgx.Tx, id int64, at time.Time) error {
	e := mergebot.BuildEvent{Kind: mergebot.BuildMainIntent, At: at.UTC()}
	err := tx.QueryRow(ctx, `select s.repo, s.id, p.n+1, coalesce(landed.commit,''), coalesce(landed.parent,''), coalesce(landed.tree,'')
		from merge_bot_merges confirmed join merge_bot_stagings s on (s.repo,s.id)=(confirmed.repo,confirmed.staging)
		left join `+confirmedLastLayer+` on true
		cross join lateral (select `+lastStagingPush+` as n) p
		where confirmed.id=$1 and p.n>0 and `+landBuildStaging+` and `+allStagingMembersConfirmed,
		id).Scan(&e.Repo, &e.Staging, &e.Push, &e.MainCommit, &e.MainBase, &e.MainTree)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if e.MainCommit == "" || e.MainBase == "" || e.MainTree == "" || e.MainCommit == e.MainBase {
		return fmt.Errorf("the final confirmed layer of %s staging %s needs a commit, its first parent, and its tree", e.Repo, e.Staging)
	}
	payload, err := json.Marshal(e)
	if err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, appendBuildEventSQL+` on conflict (repo,staging,push) where kind='main_intent' do nothing`,
		e.Repo, e.Staging, e.Push, e.Kind, e.Job, payload)
	if err != nil || tag.RowsAffected() == 1 {
		return err
	}
	var same bool
	if err := tx.QueryRow(ctx, `select coalesce(job='' and payload->>'main_commit'=$4
		and payload->>'main_base'=$5 and payload->>'main_tree'=$6, false)
		from merge_bot_build_journal where (repo,staging,push)=($1,$2,$3) and kind='main_intent'`,
		e.Repo, e.Staging, e.Push, e.MainCommit, e.MainBase, e.MainTree).Scan(&same); err != nil {
		return err
	}
	if !same {
		return fmt.Errorf("main build intent for %s staging %s push %d names a different subject", e.Repo, e.Staging, e.Push)
	}
	return nil
}

const mainBuildIntentFrom = `from merge_bot_build_journal i
	join merge_bot_stagings s on (s.repo,s.id)=(i.repo,i.staging)
	cross join ` + confirmedLastLayer

const mainBuildIntentScope = boundMainBuildIntent + ` and ` + landBuildStaging + ` and ` + allStagingMembersConfirmed

const acceptedMainBuildResult = `join lateral (
	select r.id,r.job,r.payload from merge_bot_build_journal r
	where (r.repo,r.staging,r.push)=(i.repo,i.staging,i.push) and r.kind='result'
	order by r.id limit 1
) r on r.id>i.id and r.job='' and r.payload->>'Result' in ('passed','failed')
	and r.payload->>'main_commit'=i.payload->>'main_commit' and r.payload->>'main_base'=i.payload->>'main_base'
	and r.payload->>'main_tree'=i.payload->>'main_tree'`

// MainBuildIntents lists a staging's recorded main build intents, including runs that have not ended.
func (s *Store) MainBuildIntents(ctx context.Context, repo string, staging uuid.UUID) ([]mergebot.BuildEvent, error) {
	return s.buildEvents(ctx, `where repo=$1 and staging=$2 and kind='main_intent' order by id`, repo, staging)
}

// NextMainBuild gives the oldest confirmed landing still owed a main build result.
func (s *Store) NextMainBuild(ctx context.Context, repo string) (mergebot.BuildEvent, bool, error) {
	rows, err := s.pool.Query(ctx, `select i.payload,i.recorded_at `+mainBuildIntentFrom+`
		where i.repo=$1 and `+mainBuildIntentScope+`
		and not exists (select 1 from merge_bot_build_journal r
			where (r.repo,r.staging,r.push)=(i.repo,i.staging,i.push) and r.kind='result')
		order by i.id limit 1`, repo)
	if err != nil {
		return mergebot.BuildEvent{}, false, err
	}
	intent, err := pgx.CollectOneRow(rows, scanBuildEvent)
	if errors.Is(err, pgx.ErrNoRows) {
		return mergebot.BuildEvent{}, false, nil
	}
	return intent, err == nil, err
}

// MainBuildRunsAt lists accepted main builds at exactly commit, oldest first.
func (s *Store) MainBuildRunsAt(ctx context.Context, repo, commit string) ([]mergebot.BuildRunRef, error) {
	rows, err := s.pool.Query(ctx, `select i.staging,i.push `+mainBuildIntentFrom+` `+acceptedMainBuildResult+`
		where i.repo=$1 and i.payload->>'main_commit'=$2 and `+mainBuildIntentScope+` order by i.id`, repo, commit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergebot.BuildRunRef, error) {
		var ref mergebot.BuildRunRef
		err := row.Scan(&ref.Staging, &ref.Push)
		return ref, err
	})
}

// BuildJobEvents is every event of the Job the API server named name, by its create's run key,
// and every event that names name itself, in the order of their writes.
func (s *Store) BuildJobEvents(ctx context.Context, repo, name string) ([]mergebot.BuildEvent, error) {
	return s.buildEvents(ctx, `where repo=$1 and job in ($2, coalesce((select c.job from merge_bot_build_journal c
 where c.repo=$1 and c.kind='job_created' and c.payload->>'Name'=$2 order by c.id limit 1), $2)) order by id`, repo, name)
}

var errEarlierBuildResult = errors.New("an earlier result of the run stands")

// firstBuildResultRow reads a run's accepted result, its first result row, where $1, $2 and $3
// are the run's repository, staging and push.
const firstBuildResultRow = `from merge_bot_build_journal
	where repo=$1 and staging=$2 and push=$3 and kind='result' order by id limit 1`

// RecordBuildResult records e, a result of its run, where the run has no accepted result yet, and
// reports whether it did. A run's accepted result is its first result row. A step whose result was
// not recorded continues with the accepted one (BuildEvents), so two steps of one run never act on
// two results. It writes under the lock that RecordBuildCause and the start of a staging take, and
// under a staging step's lease only while that lease's generation stands. Under that lock it takes
// the row of a staging in flight FOR NO KEY UPDATE, as AppendBuildEvent does for a result, so a
// loss at the test limit (ObserveUnendedTest), which holds the row and takes no advisory lock,
// either reads the result or comes before it. A main build's result, whose staging ended, waits for
// no row. A process from before this lock appends its result without it; where that result comes in
// between the check and the insert, the read of the first result after the insert finds it, and
// this call records nothing and answers false. That read makes the gap smaller but does not close
// it: a result of such a process that commits after the read, at an earlier id, is still the
// accepted one.
func (s *Store) RecordBuildResult(ctx context.Context, e mergebot.BuildEvent) (bool, error) {
	if e.Kind != mergebot.BuildResult || e.Staging == uuid.Nil {
		return false, fmt.Errorf("the event %q of %s staging %s push %d is not a build result of a staging", e.Kind, e.Repo, e.Staging, e.Push)
	}
	payload, err := json.Marshal(e)
	if err != nil {
		return false, err
	}
	recorded := false
	err = inTx(ctx, s.beginFenced, func(tx pgx.Tx) error {
		if _, err := advisorystore.LockMergeBotStagingStart(e.Repo).Exec(ctx, tx); err != nil {
			return err
		}
		if _, err := lockInFlightStaging(ctx, tx, e.Repo, e.Staging, rowLockNoKeyUpdate); err != nil {
			return err
		}
		const first = `select id ` + firstBuildResultRow
		var accepted int64
		if err := tx.QueryRow(ctx, first, e.Repo, e.Staging, e.Push).Scan(&accepted); !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		var id int64
		if err := tx.QueryRow(ctx, appendBuildEventSQL+` returning id`, e.Repo, e.Staging, e.Push, e.Kind, e.Job, payload).Scan(&id); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, first, e.Repo, e.Staging, e.Push).Scan(&accepted); err != nil {
			return err
		}
		if accepted != id {
			return errEarlierBuildResult
		}
		recorded = true
		return nil
	})
	if errors.Is(err, errEarlierBuildResult) {
		return false, nil
	}
	return recorded && err == nil, err
}

// RecordBuildCause returns the first cause recorded after an accepted failed run's first result
// row, as the journal keeps it, the first time too: where there is none yet, it records e's.
// Under a staging step's lease it writes only while that lease's generation stands.
func (s *Store) RecordBuildCause(ctx context.Context, e mergebot.BuildEvent) (mergebot.Cause, error) {
	tx, err := s.beginFenced(ctx)
	if err != nil {
		return mergebot.Cause{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := advisorystore.LockMergeBotStagingStart(e.Repo).Exec(ctx, tx); err != nil {
		return mergebot.Cause{}, err
	}
	var result string
	var resultID int64
	if err := tx.QueryRow(ctx, `select id,payload->>'Result' `+firstBuildResultRow,
		e.Repo, e.Staging, e.Push).Scan(&resultID, &result); err != nil {
		return mergebot.Cause{}, err
	}
	if result != "failed" || e.Cause == nil {
		return mergebot.Cause{}, errors.New("a cause needs an accepted failed build result")
	}
	var data []byte
	err = tx.QueryRow(ctx, `select payload->'Cause' from merge_bot_build_journal
 where repo=$1 and staging=$2 and push=$3 and id>$4 and kind='evidence' and job='' and payload ? 'Cause' order by id limit 1`,
		e.Repo, e.Staging, e.Push, resultID).Scan(&data)
	if err == nil {
		var cause mergebot.Cause
		err = json.Unmarshal(data, &cause)
		return cause, err
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return mergebot.Cause{}, err
	}
	e.Kind, e.Job = mergebot.BuildEvidence, ""
	payload, err := json.Marshal(e)
	if err != nil {
		return mergebot.Cause{}, err
	}
	if _, err := tx.Exec(ctx, appendBuildEventSQL, e.Repo, e.Staging, e.Push, e.Kind, e.Job, payload); err != nil {
		return mergebot.Cause{}, err
	}
	var journaled mergebot.BuildEvent
	if err := json.Unmarshal(payload, &journaled); err != nil {
		return mergebot.Cause{}, err
	}
	return *journaled.Cause, tx.Commit(ctx)
}

func (s *Store) buildEvents(ctx context.Context, where string, args ...any) ([]mergebot.BuildEvent, error) {
	rows, err := s.pool.Query(ctx, `select payload, recorded_at from merge_bot_build_journal `+where, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanBuildEvent)
}

func scanBuildEvent(row pgx.CollectableRow) (mergebot.BuildEvent, error) {
	var payload []byte
	var at time.Time
	if err := row.Scan(&payload, &at); err != nil {
		return mergebot.BuildEvent{}, err
	}
	var e mergebot.BuildEvent
	if err := json.Unmarshal(payload, &e); err != nil {
		return mergebot.BuildEvent{}, err
	}
	if e.At.IsZero() {
		e.At = at
	}
	e.RecordedAt = at
	return e, nil
}
