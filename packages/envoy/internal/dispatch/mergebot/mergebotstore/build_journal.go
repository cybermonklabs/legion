package mergebotstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func stagingTester(tester string) string {
	if tester == mergebot.TesterBuild {
		return mergebot.TesterBuild
	}
	return mergebot.TesterGitHub
}

const appendBuildEventSQL = `insert into merge_bot_build_journal(repo,staging,push,kind,job,payload) values($1,$2,$3,$4,$5,$6)`

// AppendBuildEvent inserts one event of the build-service tester's journal. Rows are never
// updated or deleted.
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
	tag, err := s.pool.Exec(ctx, query, e.Repo, staging, push, e.Kind, e.Job, payload)
	if err == nil && tag.RowsAffected() == 0 {
		return mergebot.ErrBuildJobIntentExists
	}
	return err
}

// BuildEvents is every event of one run, in the order of their writes, each at its recorded time.
func (s *Store) BuildEvents(ctx context.Context, repo string, staging uuid.UUID, push int) ([]mergebot.BuildEvent, error) {
	return s.buildEvents(ctx, `where repo=$1 and staging=$2 and push=$3 order by id`, repo, staging, push)
}

const landBuildStaging = `s.tester='build' and s.started_mode='land' and s.ended_mode='land'`

const lastStagingPush = `(select max(p.n) from merge_bot_staging_pushes p where (p.repo,p.staging)=(s.repo,s.id))`

const confirmedLandingMerge = `select 1 from merge_bot_merges a where (a.repo,a.staging)=(s.repo,s.id) and a.confirmed_at is not null`

// laterMemberFirst orders a staging's merge rows by the staging position of their last layer, so
// the first row is the group's last merge whichever members left.
const laterMemberFirst = `order by (select e.o from jsonb_array_elements(s.members) with ordinality e(m,o)
	where e.m->>'number'=a.layers->(-1)->>'number' and e.m->>'head'=a.layers->(-1)->>'head') desc nulls last, a.id desc`

const confirmedLastLayer = `lateral (
	select a.layers->(-1)->>'commit' as commit, a.layers->(-1)->>'parent' as parent, a.layers->(-1)->>'tree' as tree
	from merge_bot_merges a
	where (a.repo,a.staging)=(s.repo,s.id) and a.confirmed_at is not null
	` + laterMemberFirst + ` limit 1
) landed`

const boundMainBuildIntent = `i.kind='main_intent' and i.job='' and i.push>1 and i.push=` + lastStagingPush + `+1
	and landed.commit<>'' and landed.parent<>'' and landed.tree<>'' and landed.commit<>landed.parent
	and i.payload->>'main_commit'=landed.commit and i.payload->>'main_base'=landed.parent and i.payload->>'main_tree'=landed.tree`

func appendConfirmedMainIntent(ctx context.Context, tx pgx.Tx, id int64, at time.Time) error {
	return appendMainIntent(ctx, tx, at, `from merge_bot_merges confirmed join merge_bot_stagings s on (s.repo,s.id)=(confirmed.repo,confirmed.staging)`,
		`confirmed.id=$1`, id)
}

func appendLandingMainIntent(ctx context.Context, tx pgx.Tx, repo string, staging uuid.UUID) error {
	var at time.Time
	if err := tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&at); err != nil {
		return err
	}
	return appendMainIntent(ctx, tx, at, `from merge_bot_stagings s`, `(s.repo,s.id)=($1,$2) and exists (`+confirmedLandingMerge+`)`, repo, staging)
}

// appendMainIntent records the main build owed after the last confirmed merge of a landing
// whose every member merged or left.
func appendMainIntent(ctx context.Context, tx pgx.Tx, at time.Time, from, where string, args ...any) error {
	e := mergebot.BuildEvent{Kind: mergebot.BuildMainIntent, At: at.UTC()}
	err := tx.QueryRow(ctx, `select s.repo, s.id, p.n+1, coalesce(landed.commit,''), coalesce(landed.parent,''), coalesce(landed.tree,'')
		`+from+`
		left join `+confirmedLastLayer+` on true
		cross join lateral (select `+lastStagingPush+` as n) p
		where `+where+` and p.n>0 and `+landBuildStaging+` and `+everyStagingMemberSettled,
		args...).Scan(&e.Repo, &e.Staging, &e.Push, &e.MainCommit, &e.MainBase, &e.MainTree)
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

const mainBuildIntentScope = boundMainBuildIntent + ` and ` + landBuildStaging + ` and ` + everyStagingMemberSettled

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

// PredecessorBuildRunAt reads the recorded chain edge; an equal staging commit is not an edge.
func (s *Store) PredecessorBuildRunAt(ctx context.Context, follower mergebot.Staging) (mergebot.BuildRunRef, error) {
	var ref mergebot.BuildRunRef
	err := s.pool.QueryRow(ctx, `select p.id,b.n
		from merge_bot_stagings f
		join merge_bot_stagings p on p.repo=f.repo and p.id=(to_jsonb(f)->>'ahead')::uuid
		join merge_bot_staging_pushes b on (b.repo,b.staging)=(p.repo,p.id)
		where f.repo=$1 and f.id=$2 and f.base_sha=$3 and f.tester='build' and f.ended_at is null and f.discarded_at is null
			and p.id<>f.id and p.sha=f.base_sha and p.tester='build' and p.ended_at is null and p.discarded_at is null
			and b.n>0 and b.sent_at is not null and b.n=(select max(n) from merge_bot_staging_pushes where repo=p.repo and staging=p.id)
		`, follower.Repo, follower.ID, follower.BaseSHA).Scan(&ref.Staging, &ref.Push)
	if errors.Is(err, pgx.ErrNoRows) {
		return mergebot.BuildRunRef{}, nil
	}
	return ref, err
}

// BuildJobEvents is every event of the Job the API server named name, by its create's run key,
// and every event that names name itself, in the order of their writes.
func (s *Store) BuildJobEvents(ctx context.Context, repo, name string) ([]mergebot.BuildEvent, error) {
	return s.buildEvents(ctx, `where repo=$1 and job in ($2, coalesce((select c.job from merge_bot_build_journal c
 where c.repo=$1 and c.kind='job_created' and c.payload->>'Name'=$2 order by c.id limit 1), $2)) order by id`, repo, name)
}

// RecordBuildCause returns the first cause recorded for an accepted failed run.
func (s *Store) RecordBuildCause(ctx context.Context, e mergebot.BuildEvent) (mergebot.Cause, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return mergebot.Cause{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockStagingStarts(ctx, tx, e.Repo); err != nil {
		return mergebot.Cause{}, err
	}
	var result string
	if err := tx.QueryRow(ctx, `select payload->>'Result' from merge_bot_build_journal
		where repo=$1 and staging=$2 and push=$3 and kind='result' order by id limit 1`,
		e.Repo, e.Staging, e.Push).Scan(&result); err != nil {
		return mergebot.Cause{}, err
	}
	if result != "failed" || e.Cause == nil {
		return mergebot.Cause{}, errors.New("a cause needs an accepted failed build result")
	}
	var data []byte
	err = tx.QueryRow(ctx, `select payload->'Cause' from merge_bot_build_journal
 where repo=$1 and staging=$2 and push=$3 and kind='evidence' and job='' and payload ? 'Cause' order by id limit 1`,
		e.Repo, e.Staging, e.Push).Scan(&data)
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
	return *e.Cause, tx.Commit(ctx)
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
