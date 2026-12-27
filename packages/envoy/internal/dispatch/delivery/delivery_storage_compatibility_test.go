package delivery

import (
	"context"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestDeliveryStorageCutoverKeepsTheEarlierRows(t *testing.T) {
	t.Parallel()
	database := storetest.OpenFrom(t, "delivery relationship pre-cutover rows", func(databaseURL string) error {
		set := fstest.MapFS{}
		files := store.Migrations()
		entries, err := fs.ReadDir(files, "migrations")
		if err != nil {
			return err
		}
		for _, entry := range entries {
			version, _, _ := strings.Cut(entry.Name(), "_")
			if version >= "20261225000000" {
				continue
			}
			data, err := fs.ReadFile(files, "migrations/"+entry.Name())
			if err != nil {
				return err
			}
			set["migrations/"+entry.Name()] = &fstest.MapFile{Data: data}
		}
		prior, err := store.Open(context.Background(), databaseURL)
		if err != nil {
			return err
		}
		defer prior.Pool.Close()
		return prior.MigrateSet(context.Background(), set)
	})
	ctx := t.Context()
	pool := database.Pool
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	const repo = "acme/rolling"
	t0 := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Hour)
	for _, row := range []struct {
		id           int64
		program, sha string
	}{{9801, "first", strings.Repeat("a", 40)}, {9802, "second", strings.Repeat("b", 40)}} {
		exec(`insert into deploys(id,repo,program,commit_sha,deployed_at,source,recorded_by)
			values($1,$2,$3,$4,$5,'route','{"kind":"system","id":"test"}')`, row.id, repo, row.program, row.sha, t0)
	}
	exec(`insert into delivery_pull_requests(repo,number,title,url,author,merged_at)
		values($1,7,'kept title','https://github.com/acme/rolling/pull/7','author',$2)`, repo, t0)
	exec(`insert into pull_request_deploys(repo,number,merge_sha,deploy_id,attributed_at)
		values($1,7,'old-merge',9801,$2)`, repo, t0)
	exec(`insert into merge_bot_judgements(repo,judgement) values($1,10)`, repo)
	exec(`insert into merge_bot_outcome_claims(repo,claimed_at) values($1,$2)`, repo, t0)
	exec(`insert into merge_bot_staging_claims(repo,claimed_at,half_cursor_at,half_cursor_id,half_cursor_ordinal)
		values($1,$2,$3,'00000000-0000-4000-8000-000000000010',1)`, repo, t0, t1)
	exec(`insert into merge_bot_tree_claims(repo,claimed_at) values($1,$2)`, repo, t0)
	if err := database.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var kept bool
	if err := pool.QueryRow(ctx, `select (title,deploy_id,deploy_merge_sha,deploy_attributed_at)
		is not distinct from ('kept title'::text,9801::bigint,'old-merge'::text,$2::timestamptz)
		from delivery_pull_requests where repo=$1 and number=7`, repo, t0).Scan(&kept); err != nil || !kept {
		t.Errorf("the pull request keeps its title and its deploy: %t, %v; want true", kept, err)
	}
	for _, mark := range []struct {
		kind                                string
		judgement, claimed, at, id, ordinal any
	}{
		{kind: "judgement", judgement: int64(10)},
		{kind: "outcome", claimed: t0},
		{kind: "staging", claimed: t0, at: t1, id: "00000000-0000-4000-8000-000000000010", ordinal: int64(1)},
		{kind: "tree", claimed: t0},
	} {
		if err := pool.QueryRow(ctx, `select (judgement,claimed_at,half_cursor_at,half_cursor_id,half_cursor_ordinal)
			is not distinct from ($3::bigint,$4::timestamptz,$5::timestamptz,$6::uuid,$7::bigint)
			from merge_bot_marks where repo=$1 and kind=$2`,
			repo, mark.kind, mark.judgement, mark.claimed, mark.at, mark.id, mark.ordinal).Scan(&kept); err != nil || !kept {
			t.Errorf("the %s mark keeps every field: %t, %v; want true", mark.kind, kept, err)
		}
	}
}
