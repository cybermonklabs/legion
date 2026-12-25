package mergebotstore

import (
	"context"
	"encoding/json"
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
	_, err = s.pool.Exec(ctx, `insert into merge_bot_build_journal(repo,staging,push,kind,job,payload) values($1,$2,$3,$4,$5,$6)
on conflict (repo, staging, push, job, (payload->>'Worker'), (payload->>'WatchResource'),
 (payload#>>'{Watch,version}'), (coalesce(payload#>>'{Watch,snapshot}', 'false')), (coalesce(payload->>'UID', '')))
where kind = 'worker_watch' do nothing`,
		e.Repo, staging, push, e.Kind, e.Job, payload)
	return err
}

// BuildEvents is every event of one run, in the order of their writes, each at its recorded time.
func (s *Store) BuildEvents(ctx context.Context, repo string, staging uuid.UUID, push int) ([]mergebot.BuildEvent, error) {
	return s.buildEvents(ctx, `where repo=$1 and staging=$2 and push=$3 order by id`, repo, staging, push)
}

// BuildJobEvents is every event of the Job the API server named name, by its create's run key,
// and every event that names name itself, in the order of their writes.
func (s *Store) BuildJobEvents(ctx context.Context, repo, name string) ([]mergebot.BuildEvent, error) {
	return s.buildEvents(ctx, `where repo=$1 and job in ($2, coalesce((select c.job from merge_bot_build_journal c
 where c.repo=$1 and c.kind='job_created' and c.payload->>'Name'=$2 order by c.id limit 1), $2)) order by id`, repo, name)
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
