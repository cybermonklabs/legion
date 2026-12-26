// Package issuestore owns typed issue-module SQL operations.
package issuestore

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var liftSeedTimeout = store.NewStatement("issues.seedLiftTimeout", `select set_config('statement_timeout', '0', true)`, store.Read)
var seedIssues = store.NewStatement("issues.seedIssues", `insert into issues (key, project_key, number, title, status, rank, priority, created_by, created_at, closed_at) select key, project, number, title, status, rank, priority, $1::jsonb, opened, closed from unnest($2::text[], $3::text[], $4::int[], $5::text[], $6::text[], $7::text[], $8::smallint[], $9::timestamptz[], $10::timestamptz[]) as seeded(key, project, number, title, status, rank, priority, opened, closed)`, store.Write)

// SeedIssues inserts synthetic issues in one transaction with statement_timeout lifted.
func SeedIssues(ctx context.Context, db *store.Pool, project string, actor json.RawMessage, keys, projects []string, numbers []int32, titles, statuses, ranks []string, priorities []*int16, opened []time.Time, closed []*time.Time) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the write of the issues of %s: %w", project, err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := liftSeedTimeout.Exec(ctx, tx); err != nil {
		return fmt.Errorf("lift the statement_timeout of the write of the issues of %s: %w", project, err)
	}
	if _, err := seedIssues.Exec(ctx, tx, actor, keys, projects, numbers, titles, statuses, ranks, priorities, opened, closed); err != nil {
		return fmt.Errorf("write the issues of %s: %w", project, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the write of the issues of %s: %w", project, err)
	}
	return nil
}
