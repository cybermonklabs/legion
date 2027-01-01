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

// UnfinishedBuildIntents lists the Job intents of each run with no result whose staging is in
// flight or whose main build is recorded, so a new process watches their Jobs from its start.
func (s *Store) UnfinishedBuildIntents(ctx context.Context) ([]mergebot.BuildEvent, error) {
	return s.buildEvents(ctx, `i where i.kind='job_intent'
		and not exists (select 1 from merge_bot_build_journal r where (r.repo,r.staging,r.push)=(i.repo,i.staging,i.push) and r.kind='result')
		and (exists (select 1 from merge_bot_stagings s where (s.repo,s.id)=(i.repo,i.staging) and s.ended_at is null)
			or exists (select 1 from merge_bot_build_journal m where (m.repo,m.staging,m.push)=(i.repo,i.staging,i.push) and m.kind='main_intent'))
		order by i.id`)
}

const landBuildStaging = `s.tester='build' and s.started_mode='land' and s.ended_mode='land'`

const lastStagingPush = `(select max(p.n) from merge_bot_staging_pushes p where (p.repo,p.staging)=(s.repo,s.id))`

const confirmedLandingMerge = `select 1 from merge_bot_merges a where (a.repo,a.staging)=(s.repo,s.id) and a.confirmed_at is not null`

const laterMemberFirst = `order by (select e.o from jsonb_array_elements(s.members) with ordinality e(m,o)
	where e.m->>'number'=a.layers->(-1)->>'number' and e.m->>'head'=a.layers->(-1)->>'head') desc nulls last, a.id desc`

// confirmedLastLayer is the last layer that the staging's landing merged, of the member latest in the
// staging: the top layer of a confirmed merge, or the top merged layer of a stack that GitHub merged
// only in part, whose row holds the stack's failure.
const confirmedLastLayer = `lateral (
	select l->>'commit' as commit, l->>'parent' as parent, l->>'tree' as tree
	from merge_bot_merges a cross join lateral jsonb_array_elements(a.layers) l
	where (a.repo,a.staging)=(s.repo,s.id) and (a.confirmed_at is not null
		or (a.action='failure_posted' and a.refused_kind<>'merged_outside_landing' and l->>'commit'<>''))
	order by (select e.o from jsonb_array_elements(s.members) with ordinality e(m,o)
		where e.m->>'number'=l->>'number' and e.m->>'head'=l->>'head') desc nulls last, a.id desc
	limit 1
) landed`

const boundMainBuildIntent = `i.kind='main_intent' and i.job='' and i.push>1 and i.push=` + lastStagingPush + `+1
	and landed.commit<>'' and landed.parent<>'' and landed.tree<>'' and landed.commit<>landed.parent
	and i.payload->>'main_commit'=landed.commit and i.payload->>'main_base'=landed.parent and i.payload->>'main_tree'=landed.tree`

func appendConfirmedMainIntent(ctx context.Context, tx pgx.Tx, id int64, at time.Time) error {
	return appendMainIntent(ctx, tx, at, `from merge_bot_merges confirmed join merge_bot_stagings s on (s.repo,s.id)=(confirmed.repo,confirmed.staging)`,
		`confirmed.id=$1 and `+everyStagingMemberMerged, id)
}

func appendFinishedMainIntent(ctx context.Context, tx pgx.Tx, repo string, staging uuid.UUID) error {
	var at time.Time
	if err := tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&at); err != nil {
		return err
	}
	return appendMainIntent(ctx, tx, at, `from merge_bot_stagings s`, openSuccessfulLanding+` and not (`+everyStagingMemberMerged+`)
		and landed.commit<>'' and landed.parent<>'' and landed.tree<>'' and landed.commit<>landed.parent`, repo, staging)
}

// noUnsettledLandingMerge: no merge of the staging waits for GitHub's answer, so none of its
// landing moves main past the landing's last merge any more.
const noUnsettledLandingMerge = `not exists (select 1 from merge_bot_merges u where (u.repo,u.staging)=(s.repo,s.id)
	and u.confirmed_at is null and u.action in ('merge','success_posted'))`

const settledMergeStaging = `from merge_bot_merges settled join merge_bot_stagings s on (s.repo,s.id)=(settled.repo,settled.staging)`

// noLandingMergeOutside: GitHub made no merge of the staging's landing outside it (merged_outside_landing:
// a commit that is no squash on the merge before, or a squash without the landing's trailers). The
// landing fails at such a merge, so it is the landing's last, and no squash the landing tested is
// the main after it.
const noLandingMergeOutside = `not exists (select 1 from merge_bot_merges o where (o.repo,o.staging)=(s.repo,s.id)
	and o.refused_kind='merged_outside_landing')`

// appendDiscardedMainIntent writes the main build intent of the last merge of a landing that failed
// or drained after some of its members merged, once no merge of it waits for GitHub's answer (spec
// R6: the deployment's full run tests the new main after the last merge). The staging is the one
// that where names in from, with args. A landing that merged nothing, whose last merge names no
// parent or tree, or that GitHub merged outside the landing, owes none.
func appendDiscardedMainIntent(ctx context.Context, tx pgx.Tx, from, where string, args ...any) error {
	var at time.Time
	if err := tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&at); err != nil {
		return err
	}
	return appendMainIntent(ctx, tx, at, from, where+` and s.discarded_at is not null and `+noUnsettledLandingMerge+` and `+noLandingMergeOutside+`
		and landed.commit<>'' and landed.parent<>'' and landed.tree<>'' and landed.commit<>landed.parent`, args...)
}

// appendFailedMainIntent writes the main build intent of the last merge of a failed landing whose
// members each merged or left, where one left. A landing where none left wrote it at its last
// member's confirmation (appendConfirmedMainIntent).
func appendFailedMainIntent(ctx context.Context, tx pgx.Tx, repo string, staging uuid.UUID) error {
	var at time.Time
	if err := tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&at); err != nil {
		return err
	}
	return appendMainIntent(ctx, tx, at, `from merge_bot_stagings s`, `s.repo=$1 and s.id=$2 and s.ended_at is null and s.landing_failure<>''
		and s.verdict in ('passed','lands') and `+everyStagingMemberSettled+` and not (`+everyStagingMemberMerged+`)
		and landed.commit<>'' and landed.parent<>'' and landed.tree<>'' and landed.commit<>landed.parent`, repo, staging)
}

func appendMainIntent(ctx context.Context, tx pgx.Tx, at time.Time, from, where string, args ...any) error {
	e := mergebot.BuildEvent{Kind: mergebot.BuildMainIntent, At: at.UTC()}
	err := tx.QueryRow(ctx, `select s.repo, s.id, p.n+1, coalesce(landed.commit,''), coalesce(landed.parent,''), coalesce(landed.tree,'')
		`+from+`
		cross join `+confirmedLastLayer+`
		cross join lateral (select `+lastStagingPush+` as n) p
		where `+where+` and p.n>0 and `+landBuildStaging,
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

const mainBuildIntentScope = boundMainBuildIntent + ` and ` + landBuildStaging + ` and (` + everyStagingMemberSettled + ` or s.discarded_at is not null)`

const replayableBuildResultSQL = `(coalesce(payload->>'Result', '') not in ('passed','failed')
	or payload->'bound' is not distinct from 'true'::jsonb)`

const acceptedMainBuildResult = `join lateral (
	select r.id,r.job,r.payload from merge_bot_build_journal r
	where (r.repo,r.staging,r.push)=(i.repo,i.staging,i.push) and r.kind='result'
		and ` + replayableBuildResultSQL + `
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

// RecordBuildCause returns the first cause recorded for an accepted failed run, as the journal
// keeps it, the first time too.
func (s *Store) RecordBuildCause(ctx context.Context, e mergebot.BuildEvent) (mergebot.Cause, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return mergebot.Cause{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := advisorystore.LockMergeBotStagingStart(e.Repo).Exec(ctx, tx); err != nil {
		return mergebot.Cause{}, err
	}
	var result string
	var resultID int64
	if err := tx.QueryRow(ctx, `select id,payload->>'Result' from merge_bot_build_journal
		where repo=$1 and staging=$2 and push=$3 and kind='result' and `+replayableBuildResultSQL+` order by id limit 1`,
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
