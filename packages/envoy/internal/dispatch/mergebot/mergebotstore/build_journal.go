package mergebotstore

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// stagingTester is the tester column of a staging: the GitHub tester's unless the bot named the
// build-service tester.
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
	_, err = s.pool.Exec(ctx, `insert into merge_bot_build_journal(repo,staging,push,kind,job,payload) values($1,$2,$3,$4,$5,$6)`,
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
		return e, nil
	})
}
