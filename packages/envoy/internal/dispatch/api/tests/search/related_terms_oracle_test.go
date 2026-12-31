//go:build testhooks

package search_test

import (
	"context"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const searchTermItemsBeforeSnapshotsSQL = `
select i.search from issues i where i.project_key = {project}
union all
select v.search from artifacts a
  join lateral (select v.search from artifact_versions v where v.artifact_id = a.id order by v.number desc limit 1) v on true
 where a.kind = 'doc' and a.project_key = {project}
union all
select c.search from comments c
  left join issues i on i.key = c.issue_key
  left join artifacts a on a.id = c.artifact_id
 where coalesce(i.project_key, a.project_key) = {project}
union all
select k.search from asks k
  left join issues i on i.key = k.issue_key
  left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
 where coalesce(i.project_key, a.project_key) = {project}
union all
select m.search from messages m join issues i on i.key = m.issue_key where i.project_key = {project}`

var searchTermItemsBeforeSnapshotsTSStat = strings.ReplaceAll(searchTermItemsBeforeSnapshotsSQL, "{project}", "%1$L")

var searchTermStatsBeforeSnapshotsPrelude = []string{
	`insert into search_term_totals (project_key, items, refreshed_at) values ($1, 0, now())
on conflict (project_key) do nothing`,
	`select 1 from search_term_totals where project_key = $1 for update`,
	`delete from search_term_stats where project_key = $1`,
}

var searchTermStatsRebuildBeforeSnapshots = `
with stats as (
  insert into search_term_stats (project_key, lexeme, ndoc)
  select $1, word, ndoc from ts_stat(format($2::text, $1::text))
)
update search_term_totals
   set items = (select count(*) from (` + strings.ReplaceAll(searchTermItemsBeforeSnapshotsSQL, "{project}", "$1::text") + `
       ) items),
       refreshed_at = statement_timestamp()
 where project_key = $1
returning items`

func runMainSearchTermStatsRebuild(t *testing.T, database *store.Store, project string) int {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the old release's rebuild of %s: %v", project, err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	for _, statement := range searchTermStatsBeforeSnapshotsPrelude {
		if _, err := tx.Exec(ctx, statement, project); err != nil {
			t.Fatalf("the old release's rebuild of %s: %v", project, err)
		}
	}
	var items int
	if err := tx.QueryRow(ctx, searchTermStatsRebuildBeforeSnapshots, project, searchTermItemsBeforeSnapshotsTSStat).Scan(&items); err != nil {
		t.Fatalf("the old release's rebuild of %s: %v", project, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the old release's rebuild of %s: %v", project, err)
	}
	return items
}
