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

func TestDeliveryStorageCutoverKeepsBothBuildsRows(t *testing.T) {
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
		return storetest.MigrateSet(context.Background(), prior, set)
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
	t1, t2 := t0.Add(time.Hour), t0.Add(2*time.Hour)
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
	if err := database.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	checkDeploy := func(number int, id int64, sha string, at time.Time) {
		t.Helper()
		var equal bool
		if err := pool.QueryRow(ctx, `select (pr.deploy_id,pr.deploy_merge_sha,pr.deploy_attributed_at)
			is not distinct from ($3::bigint,$4::text,$5::timestamptz)
			and (a.deploy_id,a.merge_sha,a.attributed_at) is not distinct from ($3::bigint,$4::text,$5::timestamptz)
			from delivery_pull_requests pr join pull_request_deploys a on a.repo=lower(pr.repo) and a.number=pr.number
			where pr.repo=$1 and pr.number=$2`, repo, number, id, sha, at).Scan(&equal); err != nil || !equal {
			t.Fatalf("PR %d attribution differs from (%d,%s,%v): %t, %v", number, id, sha, at, equal, err)
		}
	}
	checkCleared := func(number int, rowRemains bool) {
		t.Helper()
		var oldCount, newCount int
		if err := pool.QueryRow(ctx, `select
			(select count(*) from pull_request_deploys where repo=$1 and number=$2),
			(select count(*) from delivery_pull_requests where repo=$1 and number=$2
			and deploy_id is null and deploy_merge_sha is null and deploy_attributed_at is null)`, repo, number).Scan(&oldCount, &newCount); err != nil {
			t.Fatal(err)
		}
		want := 0
		if rowRemains {
			want = 1
		}
		if oldCount != 0 || newCount != want {
			t.Fatalf("PR %d cleared attribution: retained=%d current=%d; want 0,%d", number, oldCount, newCount, want)
		}
	}
	checkDeploy(7, 9801, "old-merge", t0)
	exec(`update pull_request_deploys set deploy_id=9802,merge_sha='older-update',attributed_at=$2 where repo=$1 and number=7`, repo, t1)
	checkDeploy(7, 9802, "older-update", t1)
	for range 2 {
		exec(`insert into pull_request_deploys(repo,number,merge_sha,deploy_id,attributed_at) values($1,7,'older-upsert',9801,$2)
			on conflict(repo,number) do update set merge_sha=excluded.merge_sha,deploy_id=excluded.deploy_id,attributed_at=excluded.attributed_at`, repo, t2)
		checkDeploy(7, 9801, "older-upsert", t2)
	}
	exec(`delete from pull_request_deploys where repo=$1 and number=7`, repo)
	checkCleared(7, true)
	exec(`update delivery_pull_requests set deploy_id=9802,deploy_merge_sha='newer-update',deploy_attributed_at=$2 where repo=$1 and number=7`, repo, t0)
	checkDeploy(7, 9802, "newer-update", t0)
	for range 2 {
		exec(`insert into delivery_pull_requests(repo,number,title,url,author,deploy_id,deploy_merge_sha,deploy_attributed_at)
			values($1,7,'kept title','https://github.com/acme/rolling/pull/7','author',9801,'newer-upsert',$2)
			on conflict(repo,number) do update set deploy_id=excluded.deploy_id,deploy_merge_sha=excluded.deploy_merge_sha,deploy_attributed_at=excluded.deploy_attributed_at`, repo, t1)
		checkDeploy(7, 9801, "newer-upsert", t1)
	}
	exec(`update delivery_pull_requests set deploy_id=null,deploy_merge_sha=null,deploy_attributed_at=null where repo=$1 and number=7`, repo)
	checkCleared(7, true)
	exec(`insert into delivery_pull_requests(repo,number,title,url,author,deploy_id,deploy_merge_sha,deploy_attributed_at)
		values($1,8,'new row','https://github.com/acme/rolling/pull/8','author',9802,'newer-insert',$2)`, repo, t2)
	checkDeploy(8, 9802, "newer-insert", t2)
	exec(`delete from delivery_pull_requests where repo=$1 and number=8`, repo)
	checkCleared(8, false)
	exec(`insert into pull_request_deploys(repo,number,merge_sha,deploy_id,attributed_at) values($1,8,'earlier-insert',9801,$2)`, repo, t0)
	exec(`insert into delivery_pull_requests(repo,number,title,url,author) values($1,8,'arrived later','https://github.com/acme/rolling/pull/8','author')`, repo)
	checkDeploy(8, 9801, "earlier-insert", t0)
	var title string
	if err := pool.QueryRow(ctx, `select title from delivery_pull_requests where repo=$1 and number=7`, repo).Scan(&title); err != nil || title != "kept title" {
		t.Fatalf("unrelated title = %q, %v; want kept title", title, err)
	}
}
