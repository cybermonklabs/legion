package mergebotstore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// stagingPassedAtSQL is when staging s's run passed: tested_at, or ended_at for a passing
// staging that ended before tested_at was recorded. It is null for a staging that never passed.
const stagingPassedAtSQL = `coalesce(s.tested_at,case when s.verdict in ('passed','lands') then s.ended_at end)`

// runVerdicts are the ends that a run's result gives a staging.
var runVerdicts = []mergebot.StagingVerdict{mergebot.StagingPassed, mergebot.StagingLands, mergebot.StagingLeaves, mergebot.StagingSplits, mergebot.StagingUnknown}

// Every read returns the database clock in the statement that reads its state.
// Pushes and cancellation counts are read in the same snapshot as their parent.
const stagingSelectHead = `select now(), s.repo, s.id, s.group_id,
 coalesce(s.half_of, '00000000-0000-0000-0000-000000000000'::uuid), s.base_sha, `
const stagingSelectColumns = `
 coalesce(s.sha,''), coalesce(s.tree,''), s.commits, s.retried,
 coalesce(s.verdict,''), s.halves, s.started_at, coalesce(s.started_mode,''), s.ended_at, coalesce(s.ended_mode,''), ` + stagingPassedAtSQL + `, s.tested_at, s.refs_deleted_at, s.consumed_halves, s.tester, s.built_at,
 coalesce((select jsonb_agg(jsonb_build_object('N',p.n,'Ref',p.ref,'Reason',p.reason,
 'IntendedAt',p.intended_at,'SentAt',p.sent_at,'CompletedAt',p.completed_at,'BuildReadAt',p.build_read_at,'Run',coalesce(p.run,0),'HasRetry',p.retry <> '[]'::jsonb,'TimedOut',p.timed_out,
 'Cancelled',(select jsonb_agg(c.work order by c.work) from merge_bot_staging_cancels c where c.repo=p.repo and c.staging=p.staging and c.n=p.n),
 'CancelReason',coalesce(p.cancel_reason,(select 'outside_cancel' from merge_bot_staging_cancels c where c.repo=p.repo and c.staging=p.staging and c.n=p.n limit 1)),
 'CancelNamed',p.cancel_named_pull_requests`
const stagingSelectSuffix = `) order by p.n)
 from merge_bot_staging_pushes p where p.repo=s.repo and p.staging=s.id),'[]'::jsonb),
 coalesce((select jsonb_object_agg(c.work,c.n) from
 (select work,count(*) as n from merge_bot_staging_cancels where repo=s.repo and staging=s.id group by work)c),'{}'::jsonb)
 from merge_bot_stagings s `

const stagingSelectPrefix = stagingSelectHead + `s.members,` + stagingSelectColumns

const stagingSelect = stagingSelectPrefix + stagingSelectSuffix

const stagingHistoryPushes = `,'Retry',p.retry,'BaseRuns',coalesce(
 (select c.base_runs from merge_bot_run_causes c where c.repo=p.repo and c.run=p.run and c.attempt=1 and c.group_sha=s.sha),'[]'::jsonb),
 'StoredCancelReason',p.cancel_reason,
 'CancelWorks',(select jsonb_agg(jsonb_build_object('Work',c.work,'Run',c.run,'ObservedAt',c.observed_at) order by c.work)
 from merge_bot_staging_cancels c where c.repo=p.repo and c.staging=p.staging and c.n=p.n)`

const stagingHistorySelect = stagingSelectPrefix + stagingHistoryPushes + stagingSelectSuffix

const activeStagingSelect = stagingSelectHead + `case when s.started_members is not null and s.built_at > $2 then s.started_members else s.members end,` +
	stagingSelectColumns + stagingHistoryPushes + stagingSelectSuffix

type stagingRead struct {
	staging mergebot.Staging
	now     time.Time
}

func scanStaging(row pgx.CollectableRow) (stagingRead, error) {
	var r stagingRead
	var ended, tested, recorded, deleted, built *time.Time
	var members []memberRow
	s := &r.staging
	err := row.Scan(&r.now, &s.Repo, &s.ID, &s.Group, &s.HalfOf, &s.BaseSHA, &members, &s.SHA, &s.Tree, &s.Commits, &s.Retried, &s.Verdict, &s.Halves, &s.StartedAt, &s.StartedMode, &ended, &s.EndedMode, &tested, &recorded, &deleted, &s.ConsumedHalves, &s.Tester, &built, &s.Pushes, &s.Cancels)
	s.Members = membersOf(members)
	if ended != nil {
		s.EndedAt = *ended
	}
	if tested != nil {
		s.TestedAt = *tested
	}
	if recorded != nil {
		s.TestRecordedAt = *recorded
	}
	if deleted != nil {
		s.RefsDeletedAt = *deleted
	}
	if built != nil {
		s.BuiltAt = *built
	}
	return r, err
}
func (s *Store) stagings(ctx context.Context, query string, args ...any) ([]stagingRead, error) {
	return readStagings(ctx, s.pool, query, args...)
}

func readStagings(ctx context.Context, q store.Queryer, query string, args ...any) ([]stagingRead, error) {
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanStaging)
}

// oneStaging is the first staging where names, if any.
func (s *Store) oneStaging(ctx context.Context, where string, args ...any) (stagingRead, bool, error) {
	rows, err := s.stagings(ctx, stagingSelect+where, args...)
	if err != nil || len(rows) == 0 {
		return stagingRead{}, false, err
	}
	return rows[0], true, nil
}

// stagingList collects the query's stagings without their read times.
func (s *Store) stagingList(ctx context.Context, query string, args ...any) ([]mergebot.Staging, error) {
	rows, err := s.stagings(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	out := make([]mergebot.Staging, len(rows))
	for i, r := range rows {
		out[i] = r.staging
	}
	return out, nil
}
func (s *Store) DayStagings(ctx context.Context, repo string, day time.Time) ([]mergebot.Staging, error) {
	from, to := dayBounds(day)
	return s.stagingList(ctx, stagingHistorySelect+`where s.repo=$1 and s.started_at >= $2 and s.started_at < $3 order by s.started_at,s.id`, repo, from, to)
}

// StagingMembers is the pull requests of repo's stagings ids, each with the rank that the staging recorded.
func (s *Store) StagingMembers(ctx context.Context, repo string, ids []uuid.UUID) ([]mergebot.Member, error) {
	rows, err := s.pool.Query(ctx, `select members from merge_bot_stagings where repo=$1 and id=any($2)`, repo, ids)
	if err != nil {
		return nil, err
	}
	members, err := pgx.CollectRows(rows, pgx.RowTo[[]memberRow])
	return membersOf(slices.Concat(members...)), err
}

// StartStaging starts staging. A half's start (HalfOf) consumes its half of the split and records
// drops, each a member the half's selection or a read of its head left out, as departures of the
// split, in the same transaction (consumeStartedHalfTx). Any other start takes no drops.
func (s *Store) StartStaging(ctx context.Context, staging mergebot.Staging, drops []mergebot.StagingDrop) (bool, error) {
	if staging.ID.Version() != 7 || len(staging.Members) == 0 {
		return false, errors.New("staging needs a version-7 id and members")
	}
	if staging.HalfOf == uuid.Nil && len(drops) > 0 {
		return false, errors.New("only a half's start records drops of its split")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// Serialize starts even when the preceding in-flight row ends between reads.
	if _, err = advisorystore.LockMergeBotStagingStart(staging.Repo).Exec(ctx, tx); err != nil {
		return false, err
	}
	members := memberRowsOf(staging.Members)
	// A member whose GitHub facts hold no rules (null) has no facts the window can judge now: a
	// ruleset wake drops them until a readiness read under the rules GitHub applies now, as does a
	// read whose rules read failed. Nor does a member whose facts row holds no GitHub facts at all
	// (github_readiness SQL null, or JSON that is not an object): bool_or skips a SQL null, so the
	// check answers false for it, never null. The judgment the bot holds read them under rules that
	// may have changed, so no staging starts until the window judges the member again. Nor does one
	// start where a member's facts of the judged rules' branch were read again under rules of another
	// Version (HeldRulesVersion) since the judgment: the judgment chose the group by other facts.
	// Facts that hold no rules key are read. The members' facts rows stay locked shared, in key order
	// as the wake locks them, until the start commits: a wake that commits first is read here, and
	// one that commits after waits for the start.
	var unread bool
	if err = tx.QueryRow(ctx, `with held as (
			select coalesce(jsonb_typeof(f.github_readiness), 'null') <> 'object'
				or coalesce(f.github_readiness->'rules' = 'null'::jsonb
					or $4 <> '' and f.github_readiness->'rules'->>'ref' = $3
						and f.github_readiness->'rules'->'checks'->>'Version' is distinct from $4, false) as unread
			from pull_request_window_facts f
			where f.repo = lower($1) and f.number in (select (m->>'number')::int from jsonb_array_elements($2::jsonb) m)
			order by f.number for share of f)
		select coalesce(bool_or(unread), false) from held`,
		staging.Repo, members, staging.HeldRulesRef, staging.HeldRulesVersion).Scan(&unread); err != nil || unread {
		return false, err
	}
	if staging.RequireCurrentGroup {
		// The group must be the current judgment's, and the starting bot must hold that judgment:
		// it compared the rules of the judgment it holds with the rules GitHub applies now.
		var current bool
		err = tx.QueryRow(ctx, `select d.judgement > 0 and d.judgement = j.judgement and j.judgement = $2
			and coalesce(nullif(p.pending,''),p.completed) = d.input
			from merge_window_decision_inputs d join merge_window_passes p on p.repo=d.repo
			join merge_bot_marks j on j.repo=d.repo and j.kind='judgement'
			where d.repo=$1 for share of d,p,j`, staging.Repo, staging.HeldJudgement).Scan(&current)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil || !current {
			return false, err
		}
		var latest uuid.UUID
		err = tx.QueryRow(ctx, `select id from merge_bot_groups where repo=$1
			order by judgement desc,pass_at desc,id desc limit 1`, staging.Repo).Scan(&latest)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil || latest != staging.Group {
			return false, err
		}
	}
	// An ending active row may publish a unit hold. Observe that ending before
	// checking holds, rather than waiting on the unique index after stale reads.
	var active uuid.UUID
	err = tx.QueryRow(ctx, `select id from merge_bot_stagings where repo=$1 and ended_at is null for update`, staging.Repo).Scan(&active)
	if err == nil {
		return false, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}
	var half any
	if staging.HalfOf != uuid.Nil {
		half = staging.HalfOf
	}
	holds, err := mergebot.ReadStagingHolds(ctx, holdReader{tx}, staging.Repo, staging.Members)
	if err != nil {
		return false, err
	}
	if len(mergebot.EligibleAfterStagingHolds(staging.Members, staging.BaseSHA, holds)) != len(staging.Members) {
		return false, nil
	}
	if landed, err := landedHeads(ctx, tx, staging.Repo, staging.Members); err != nil || len(landed) > 0 {
		return false, err
	}
	var deadline any
	if at, ok := ctx.Deadline(); ok {
		deadline = at
	}
	// The latest staging that ended on a result stands for the same contents at the same base,
	// except for land, which lands only a staging it started and that ended in land: land tests
	// again what another mode tested, and what passed in drain, which landed nothing.
	tag, err := tx.Exec(ctx, `insert into merge_bot_stagings(repo,id,group_id,half_of,base_sha,members,commits,started_mode,tester)
 select $1,$2,$3,$4,$5,$6,'[]'::jsonb,nullif($7,''),$8 where ($9::timestamptz is null or clock_timestamp() < $9) and not exists (
 select 1 from (select s.base_sha,s.members,s.started_mode,s.ended_mode,s.tester from merge_bot_stagings s where s.repo=$1 and `+stagingResult+` order by s.ended_at desc,s.id desc limit 1) e
 where e.base_sha=$5 and e.tester=$8 and ($7<>'land' or (e.started_mode='land' and e.ended_mode='land')) and (select jsonb_agg(jsonb_build_array(m->'number',m->'head') order by ord) from jsonb_array_elements(e.members) with ordinality x(m,ord))=
 (select jsonb_agg(jsonb_build_array(m->'number',m->'head') order by ord) from jsonb_array_elements($6::jsonb) with ordinality x(m,ord)))
 on conflict do nothing`, staging.Repo, staging.ID, staging.Group, half, staging.BaseSHA, members, staging.StartedMode, stagingTester(staging.Tester), deadline)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() != 1 {
		return false, nil
	}
	if staging.HalfOf != uuid.Nil {
		claimed, err := consumeStartedHalfTx(ctx, tx, staging, drops)
		if err != nil || !claimed {
			return false, err
		}
	}
	if err = tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}
func (s *Store) InFlightStaging(ctx context.Context, repo string) (mergebot.Staging, time.Time, bool, error) {
	r, found, err := s.oneStaging(ctx, `where s.repo=$1 and s.ended_at is null`, repo)
	return r.staging, r.now, found, err
}

// transition locks the parent before checking the newest push and its run. Every
// staging writer takes this lock, so a stale pod cannot change a later state.
func (s *Store) transition(ctx context.Context, repo string, id uuid.UUID, n int, run int64, apply func(pgx.Tx) (bool, error)) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var ended *time.Time
	err = tx.QueryRow(ctx, `select ended_at from merge_bot_stagings where repo=$1 and id=$2 for update`, repo, id).Scan(&ended)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if ended != nil {
		return false, nil
	}
	if n >= 0 {
		var newest int
		var current int64
		err = tx.QueryRow(ctx, `select coalesce(max(n),0),coalesce((select run from merge_bot_staging_pushes where repo=$1 and staging=$2 order by n desc limit 1),0) from merge_bot_staging_pushes where repo=$1 and staging=$2`, repo, id).Scan(&newest, &current)
		if err != nil {
			return false, err
		}
		if newest != n || current != run {
			return false, nil
		}
	}
	ok, err := apply(tx)
	if err != nil || !ok {
		return ok, err
	}
	if err = tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

// RecordStagingBuild records the staging commit of staging id, which has none yet, with left, the
// departures of the members that the build left out: in the same transaction each of them leaves
// the staging's members and its departure is recorded, so the staging holds exactly the members of
// its commit. The staging records when the build was recorded, read under its lock, and, where left
// names a member, the members it started with, and the merge window's journal records the end of
// each departed member's group at that time. A departure that names no Dispatch issue is stored
// with an empty Test: a server of the release before finds its member in no member of the staging
// and would show its Test to every reader, and StagingLeft.Evidence gives the text from its Files
// or Named. It returns false if another writer already recorded the build.
func (s *Store) RecordStagingBuild(ctx context.Context, repo string, id uuid.UUID, sha, tree string, commits []string, left ...mergebot.StagingLeft) (bool, error) {
	if sha == "" || tree == "" || len(commits) == 0 {
		return false, errors.New("empty staging build")
	}
	return s.transition(ctx, repo, id, 0, 0, func(tx pgx.Tx) (bool, error) {
		var members []memberRow
		err := tx.QueryRow(ctx, `select members from merge_bot_stagings where repo=$1 and id=$2 and sha is null`, repo, id).Scan(&members)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}

		numbers := make([]int, 0, len(left))
		heads := make([]string, 0, len(left))
		departed := make(map[int]bool, len(left))
		for _, l := range left {
			if departed[l.Number] || !matchesStagingDeparture(members, l) {
				return false, fmt.Errorf("staging %s has an invalid build departure for #%d at %s", id, l.Number, l.Head)
			}
			numbers = append(numbers, l.Number)
			heads = append(heads, l.Head)
			departed[l.Number] = true
		}
		kept := 0
		for _, m := range members {
			if departed[m.Number] {
				continue
			}
			if departed[m.Lower] {
				return false, fmt.Errorf("staging %s keeps #%d without its lower layer #%d", id, m.Number, m.Lower)
			}
			kept++
		}
		if len(commits) != kept {
			return false, fmt.Errorf("staging %s has %d build commits for %d kept members", id, len(commits), kept)
		}
		var built time.Time
		err = tx.QueryRow(ctx, `update merge_bot_stagings set sha=$3,tree=$4,commits=$5,built_at=clock_timestamp(),
			started_members=case when cardinality($6::int[]) > 0 then members end,
			members=(select coalesce(jsonb_agg(m order by ord),'[]'::jsonb) from jsonb_array_elements(members) with ordinality x(m,ord)
				where (m->>'number')::int <> all($6::int[]))
			where repo=$1 and id=$2 and sha is null returning built_at`, repo, id, sha, tree, commits, numbers).Scan(&built)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		stored := slices.Clone(left)
		for i := range stored {
			if stored[i].IssueKey == "" {
				stored[i].Test = ""
			}
		}
		if err := insertStagingLeft(ctx, tx, repo, id, stored); err != nil {
			return false, err
		}
		if _, err := tx.Exec(ctx, `insert into merge_window_events (repo,number,head,kind,source,source_id,event_at)
			select $1,l.number,l.head,'group_ended','dispatch',$2::text,$5 from unnest($3::int[],$4::text[]) l(number,head)
			on conflict do nothing`, repo, id.String(), numbers, heads, built); err != nil {
			return false, err
		}
		return true, nil
	})
}

// IntendPush records the intent of push n of staging id, numbered from 1 and the one after the
// newest push, after, under the staging's tester's prefix. A stale intent answers false with no
// error in transition, before its number is checked.
func (s *Store) IntendPush(ctx context.Context, repo string, id uuid.UUID, after int, expectRun int64, push mergebot.StagingPush) (bool, error) {
	return s.transition(ctx, repo, id, after, expectRun, func(tx pgx.Tx) (bool, error) {
		if push.N != after+1 {
			return false, errors.New("staging push has another number or ref")
		}
		var sha *string
		var tester string
		if err := tx.QueryRow(ctx, `select sha,tester from merge_bot_stagings where repo=$1 and id=$2`, repo, id).Scan(&sha, &tester); err != nil {
			return false, err
		}
		if push.Ref != conflicts.StagingRef(mergebot.StagingRefPrefix(tester), id.String(), push.N) {
			return false, errors.New("staging push has another number or ref")
		}
		if sha == nil {
			return false, nil
		}
		if push.Reason == mergebot.PushRetry || push.HasRetry {
			return false, errors.New("the merge bot does not start keyed retries")
		}
		tag, err := tx.Exec(ctx, `insert into merge_bot_staging_pushes(repo,staging,n,ref,reason) values($1,$2,$3,$4,$5) on conflict do nothing`, repo, id, push.N, push.Ref, push.Reason)
		return tag.RowsAffected() == 1, err
	})
}
func (s *Store) MarkPushSent(ctx context.Context, repo string, id uuid.UUID, n int) (bool, error) {
	return s.transition(ctx, repo, id, -1, 0, func(tx pgx.Tx) (bool, error) {
		tag, err := tx.Exec(ctx, `update merge_bot_staging_pushes set sent_at=now() where repo=$1 and staging=$2 and n=$3 and sent_at is null and n=(select max(n) from merge_bot_staging_pushes where repo=$1 and staging=$2)`, repo, id, n)
		return tag.RowsAffected() == 1, err
	})
}

// RecordStagingRun binds run to push n of staging id, the newest push, sent and with no run. It
// refuses a push whose lost work the bot stored: the recovery that stored it goes on against the
// push as it was, with no run, so a run that a pod which read the push earlier finds is not bound.
func (s *Store) RecordStagingRun(ctx context.Context, repo string, id uuid.UUID, n int, run int64) (bool, error) {
	if run <= 0 {
		return false, errors.New("staging run has no identity")
	}
	return s.transition(ctx, repo, id, n, 0, func(tx pgx.Tx) (bool, error) {
		tag, err := tx.Exec(ctx, `update merge_bot_staging_pushes p set run=$4 where repo=$1 and staging=$2 and n=$3 and run is null and sent_at is not null
 and not exists(select from merge_bot_staging_cancels c where c.repo=p.repo and c.staging=p.staging and c.n=p.n)`, repo, id, n, run)
		return tag.RowsAffected() == 1, err
	})
}

// ObserveCancels stores works as the lost work of push n of staging id with run, the newest push,
// with named, the pull requests their departures name, and reason, the reason of the push after
// it, and answers how often each work of the staging was lost. The first lost work stored for a
// push is its recovery: a call with other works, names or reason, as from a pod that read the push
// before that store, stores nothing and answers false, so the caller reads the stored recovery.
// The reason and names are the push's own, stored once with that first lost work. Lost work that
// an earlier build stored has neither: its reason reads as an outside cancel's, and its names as
// not known.
// A push with a stored timeout has a result, so a call for it stores nothing and answers false,
// unless a pod of an earlier build, which reads no timeout, stored lost work for it: the caller then
// goes on with that lost work, which a stop before the next push would otherwise leave standing.
func (s *Store) ObserveCancels(ctx context.Context, repo string, id uuid.UUID, n int, run int64, works []string, named []int, reason string) (map[string]int, bool, error) {
	var counts map[string]int
	ok, err := s.transition(ctx, repo, id, n, run, func(tx pgx.Tx) (bool, error) {
		var ok bool
		var err error
		counts, ok, err = observeCancels(ctx, tx, repo, id, n, run, works, named, reason)
		return ok, err
	})
	return counts, ok, err
}

func observeCancels(ctx context.Context, tx pgx.Tx, repo string, id uuid.UUID, n int, run int64, works []string, named []int, reason string) (map[string]int, bool, error) {
	works = slices.Compact(slices.Sorted(slices.Values(works)))
	var stored []string
	var same, timedOut bool
	if err := tx.QueryRow(ctx, `select coalesce((select array_agg(c.work) from merge_bot_staging_cancels c where c.repo=$1 and c.staging=$2 and c.n=$3),'{}'),
 coalesce(p.cancel_reason,'outside_cancel')=$4 and p.cancel_named_pull_requests is not distinct from $5::integer[], p.timed_out is not null
 from merge_bot_staging_pushes p where p.repo=$1 and p.staging=$2 and p.n=$3`, repo, id, n, reason, named).Scan(&stored, &same, &timedOut); err != nil {
		return nil, false, err
	}
	if timedOut && len(stored) == 0 {
		return nil, false, nil
	}
	slices.Sort(stored)
	if len(stored) > 0 && (!same || !slices.Equal(stored, works)) {
		return nil, false, nil
	}
	if _, err := tx.Exec(ctx, `insert into merge_bot_staging_cancels(repo,staging,n,run,work) select $1,$2,$3,$4,work from unnest($5::text[]) work on conflict do nothing`, repo, id, n, run, works); err != nil {
		return nil, false, err
	}
	if len(stored) == 0 {
		if _, err := tx.Exec(ctx, `update merge_bot_staging_pushes set cancel_reason=$4,cancel_named_pull_requests=$5::integer[] where repo=$1 and staging=$2 and n=$3`, repo, id, n, reason, named); err != nil {
			return nil, false, err
		}
	}
	rows, err := tx.Query(ctx, `select work,count(*) from merge_bot_staging_cancels where repo=$1 and staging=$2 group by work`, repo, id)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	counts := map[string]int{}
	for rows.Next() {
		var work string
		var count int
		if err := rows.Scan(&work, &count); err != nil {
			return nil, false, err
		}
		counts[work] = count
	}
	return counts, true, rows.Err()
}

// EndStaging ends staging id with verdict, its departures and its halves, in mode. A passing
// verdict keeps the staging in flight to land only when it ends in land and land started it: a
// staging another mode started was built at that mode's group size, so it ends with no landing,
// and its members are staged again. A verdict read from a run does not end a staging whose push
// expectPush has stored lost work: a pod that read the run before that store leaves the push to its
// recovery. The other ends still end it. Before the first push, an end whose departures name a
// number and head the staging no longer holds ends nothing: its reader read the members before the
// build left some out. A conflict verdict ends only a staging with no build.
//
// A thrice-cancelled end also writes cooldown_count, which no read of this build takes: the
// release before decides its waits by it while this release rolls out. The count is the number of
// stalled or thrice-cancelled ends in a row of the same members in the same order, this end
// included, at most 4. The release after this one stops writing it, and the release after that
// drops it (store README, "Rolling releases").
func (s *Store) EndStaging(ctx context.Context, repo string, id uuid.UUID, expectPush int, expectRun int64, verdict mergebot.StagingVerdict, left []mergebot.StagingLeft, halves [][]int, mode string) (bool, error) {
	return s.transition(ctx, repo, id, expectPush, expectRun, func(tx pgx.Tx) (bool, error) {
		if lost, err := runVerdictAfterLostWork(ctx, tx, repo, id, expectPush, verdict); err != nil || lost {
			return false, err
		}
		if expectPush == 0 && len(left) > 0 {
			var members []memberRow
			if err := tx.QueryRow(ctx, `select members from merge_bot_stagings where repo=$1 and id=$2`, repo, id).Scan(&members); err != nil {
				return false, err
			}
			for _, l := range left {
				if !matchesStagingDeparture(members, l) {
					return false, nil
				}
			}
		}
		count := 0
		if verdict == mergebot.StagingCancelledThrice {
			var err error
			count, err = nextStagingCooldownCount(ctx, tx, repo, id)
			if err != nil {
				return false, err
			}
		}
		tag, err := tx.Exec(ctx, `update merge_bot_stagings set verdict=$3,halves=$4,hold_count=0,cooldown_count=$5,
			ended_at=case when $6='land' and started_mode='land' and $3 in ('passed','lands') then null else now() end,
			tested_at=case when $3 in ('passed','lands') then now() else tested_at end,ended_mode=$6
			where repo=$1 and id=$2 and verdict is null and ($3<>'conflict' or sha is null)`, repo, id, verdict, halves, count, mode)
		if err != nil || tag.RowsAffected() != 1 {
			return false, err
		}
		if err := insertStagingLeft(ctx, tx, repo, id, left); err != nil {
			return false, err
		}
		if verdict == mergebot.StagingPassed || verdict == mergebot.StagingLands {
			if _, err := tx.Exec(ctx, `select pg_notify($1, '')`, delivery.MergeWindowRefreshChannel); err != nil {
				return false, err
			}
		}
		return true, nil
	})
}

func matchesStagingDeparture(members []memberRow, left mergebot.StagingLeft) bool {
	return slices.ContainsFunc(members, func(m memberRow) bool { return m.Number == left.Number && m.Head == left.Head })
}

func stagingLeftRow(repo string, staging uuid.UUID, l mergebot.StagingLeft) []any {
	return []any{repo, staging, l.Number, l.Head, l.IssueKey, l.Reason, l.Run, l.Test, text.StorableReplacement(l.Log), l.Named}
}

func insertStagingLeft(ctx context.Context, tx pgx.Tx, repo string, id uuid.UUID, left []mergebot.StagingLeft) error {
	for _, l := range left {
		if _, err := tx.Exec(ctx, `insert into merge_bot_staging_left(repo,staging,number,head,issue_key,reason,run,test,log,named_pull_requests,files,file_count)
			values($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,nullif($12::int,0))`, append(stagingLeftRow(repo, id, l), l.Files, l.FileCount)...); err != nil {
			return err
		}
	}
	return nil
}

// runVerdictAfterLostWork answers whether verdict is a run's and push n of staging id holds stored
// lost work.
func runVerdictAfterLostWork(ctx context.Context, tx pgx.Tx, repo string, id uuid.UUID, n int, verdict mergebot.StagingVerdict) (bool, error) {
	if !slices.Contains(runVerdicts, verdict) {
		return false, nil
	}
	var lost bool
	err := tx.QueryRow(ctx, `select exists(select from merge_bot_staging_cancels where repo=$1 and staging=$2 and n=$3)`, repo, id, n).Scan(&lost)
	return lost, err
}

func (s *Store) Staging(ctx context.Context, repo string, id uuid.UUID) (mergebot.Staging, bool, error) {
	r, found, err := s.oneStaging(ctx, `where s.repo=$1 and s.id=$2`, repo, id)
	return r.staging, found, err
}
func (s *Store) StagingRefsToDelete(ctx context.Context, repo string, keep time.Duration) ([]mergebot.Staging, error) {
	return s.stagingList(ctx, stagingSelect+`where s.repo=$1 and s.ended_at < now()-$2::bigint*interval '1 microsecond' and s.refs_deleted_at is null order by s.ended_at,s.id limit 20`, repo, keep.Microseconds())
}
func (s *Store) RecordStagingRefsDeleted(ctx context.Context, repo string, id uuid.UUID) error {
	_, err := s.pool.Exec(ctx, `update merge_bot_stagings set refs_deleted_at=now() where repo=$1 and id=$2 and ended_at is not null and refs_deleted_at is null`, repo, id)
	return err
}
func (s *Store) ClaimStagingStep(ctx context.Context, repo string, interval time.Duration) (bool, error) {
	return s.claimStep(ctx, repo, "staging", interval)
}
