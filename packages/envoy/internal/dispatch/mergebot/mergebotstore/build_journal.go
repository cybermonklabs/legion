package mergebotstore

import (
	"context"
	"encoding/json"
	"errors"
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
	_, err = s.pool.Exec(ctx, appendBuildEventSQL,
		e.Repo, staging, push, e.Kind, e.Job, payload)
	return err
}

// BuildEvents is every event of one run, in the order of their writes, each at its recorded time.
func (s *Store) BuildEvents(ctx context.Context, repo string, staging uuid.UUID, push int) ([]mergebot.BuildEvent, error) {
	return s.buildEvents(ctx, `where repo=$1 and staging=$2 and push=$3 order by id`, repo, staging, push)
}

// BuildJobEvents is every event that names the Job, in the order of their writes.
func (s *Store) BuildJobEvents(ctx context.Context, repo, job string) ([]mergebot.BuildEvent, error) {
	return s.buildEvents(ctx, `where repo=$1 and job=$2 order by id`, repo, job)
}

// AcceptedStagingBuildRunsAt reads accepted builds at the exact staging commit.
func (s *Store) AcceptedStagingBuildRunsAt(ctx context.Context, repo, commit string) ([]mergebot.BuildRunRef, error) {
	rows, err := s.pool.Query(ctx, `select s.id, p.n from merge_bot_stagings s
 join merge_bot_staging_pushes p on p.repo=s.repo and p.staging=s.id
 join lateral (select j.payload->>'Result' as outcome from merge_bot_build_journal j
   where j.repo=p.repo and j.staging=p.staging and j.push=p.n and j.kind='result' order by j.id limit 1) r
   on r.outcome in ('passed','failed')
 where s.repo=$1 and s.sha=$2 and s.tester='build' and p.sent_at is not null
 order by s.id,p.n`, repo, commit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergebot.BuildRunRef, error) {
		var ref mergebot.BuildRunRef
		err := row.Scan(&ref.Staging, &ref.Push)
		return ref, err
	})
}

// RecordBuildCause returns the first cause recorded for an accepted failed run.
func (s *Store) RecordBuildCause(ctx context.Context, e mergebot.BuildEvent) (mergebot.Cause, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return mergebot.Cause{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var result string
	if err := tx.QueryRow(ctx, `select payload->>'Result' from merge_bot_build_journal
 where repo=$1 and staging=$2 and push=$3 and kind='result' order by id limit 1 for update`,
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
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergebot.BuildEvent, error) {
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
	})
}
