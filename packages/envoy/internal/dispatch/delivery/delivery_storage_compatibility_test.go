package delivery

import (
	"context"
	"errors"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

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
	exec(`insert into merge_bot_judgements(repo,judgement) values($1,10)`, repo)
	exec(`insert into merge_bot_outcome_claims(repo,claimed_at) values($1,$2)`, repo, t0)
	exec(`insert into merge_bot_staging_claims(repo,claimed_at,half_cursor_at,half_cursor_id,half_cursor_ordinal)
		values($1,$2,$3,'00000000-0000-4000-8000-000000000010',1)`, repo, t0, t1)
	exec(`insert into merge_bot_tree_claims(repo,claimed_at) values($1,$2)`, repo, t0)
	const copied = 20261226224918
	recorded := func() (held bool) {
		t.Helper()
		if err := pool.QueryRow(ctx, `select exists (select from schema_migrations where version=$1)`, copied).Scan(&held); err != nil {
			t.Fatal(err)
		}
		return held
	}
	var refused *pgconn.PgError
	if err := database.Migrate(ctx); !errors.As(err, &refused) || refused.Code != pgerrcode.ObjectNotInPrerequisiteState ||
		!strings.Contains(refused.Message, "start the Dispatch release before this one") {
		t.Fatalf("migrate with an attribution nobody copied = %v; want the refusal that names the release to start", err)
	}
	var kept bool
	if err := pool.QueryRow(ctx, `select a.merge_sha='old-merge' and a.deploy_id=9801 and pr.deploy_id is null
		from pull_request_deploys a join delivery_pull_requests pr on lower(pr.repo)=a.repo and pr.number=a.number`).Scan(&kept); err != nil || !kept || recorded() {
		t.Fatalf("after the refusal: attribution kept = %t (%v), version recorded = %t; want it kept and not recorded", kept, err, recorded())
	}
	fill := func(want int64) {
		t.Helper()
		var n int64
		if err := pool.QueryRow(ctx, `select delivery_fill_deploys(500)`).Scan(&n); err != nil || n != want {
			t.Fatalf("the earlier release's attribution fill = %d, %v; want %d", n, err, want)
		}
	}
	fill(1)
	if err := database.Migrate(ctx); err != nil || !recorded() {
		t.Fatalf("migrate once the earlier release copied the attribution = %v, recorded = %t", err, recorded())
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
	fill(0)
	var title string
	if err := pool.QueryRow(ctx, `select title from delivery_pull_requests where repo=$1 and number=7`, repo).Scan(&title); err != nil || title != "kept title" {
		t.Fatalf("unrelated title = %q, %v; want kept title", title, err)
	}

	for _, marker := range []struct {
		kind, table, columns string
	}{
		{"judgement", "merge_bot_judgements", "judgement,null::timestamptz,null::timestamptz,null::uuid,null::bigint"},
		{"outcome", "merge_bot_outcome_claims", "null::bigint,claimed_at,null::timestamptz,null::uuid,null::bigint"},
		{"staging", "merge_bot_staging_claims", "null::bigint,claimed_at,half_cursor_at,half_cursor_id,half_cursor_ordinal::bigint"},
		{"tree", "merge_bot_tree_claims", "null::bigint,claimed_at,null::timestamptz,null::uuid,null::bigint"},
	} {
		t.Run(marker.kind, func(t *testing.T) {
			check := func(present bool, judgement any, claimed, cursor any, id any, ordinal any) {
				t.Helper()
				for _, statement := range []string{
					`select (judgement,claimed_at,half_cursor_at,half_cursor_id,half_cursor_ordinal) is not distinct from
					($3::bigint,$4::timestamptz,$5::timestamptz,$6::uuid,$7::bigint) from merge_bot_marks where repo=$1 and kind=$2`,
					`select (j,c,h,i,o) is not distinct from ($3::bigint,$4::timestamptz,$5::timestamptz,$6::uuid,$7::bigint)
					from (select ` + marker.columns + ` from ` + marker.table + ` where repo=$1 and $2::text is not null) v(j,c,h,i,o)`,
				} {
					var equal bool
					err := pool.QueryRow(ctx, statement, repo, marker.kind, judgement, claimed, cursor, id, ordinal).Scan(&equal)
					if !present && errors.Is(err, pgx.ErrNoRows) {
						continue
					}
					if !present || err != nil || !equal {
						t.Fatalf("%s marker present=%t equal=%t error=%v; want present=%t and every field equal", marker.kind, !errors.Is(err, pgx.ErrNoRows), equal, err, present)
					}
				}
			}
			values := func(step int) (judgement any, claimed, cursor any, id any, ordinal any) {
				if marker.kind == "judgement" {
					return int64(10 + step), nil, nil, nil, nil
				}
				claimed = t0.Add(time.Duration(step) * time.Minute)
				if marker.kind == "staging" && step%2 == 0 {
					return nil, claimed, t1.Add(time.Duration(step) * time.Minute), "00000000-0000-4000-8000-000000000010", int64(step + 1)
				}
				return nil, claimed, nil, nil, nil
			}
			j, c, h, id, n := values(0)
			check(true, j, c, h, id, n)
			writeOld := func(step int, upsert bool) {
				j, c, h, id, n = values(step)
				if marker.kind == "judgement" {
					if upsert {
						exec(`insert into `+marker.table+`(repo,judgement) values($1,$2) on conflict(repo) do update set judgement=excluded.judgement`, repo, j)
					} else {
						exec(`update `+marker.table+` set judgement=$2 where repo=$1`, repo, j)
					}
				} else if marker.kind == "staging" {
					if upsert {
						exec(`insert into `+marker.table+`(repo,claimed_at,half_cursor_at,half_cursor_id,half_cursor_ordinal) values($1,$2,$3,$4,$5)
							on conflict(repo) do update set claimed_at=excluded.claimed_at,half_cursor_at=excluded.half_cursor_at,half_cursor_id=excluded.half_cursor_id,half_cursor_ordinal=excluded.half_cursor_ordinal`, repo, c, h, id, n)
					} else {
						exec(`update `+marker.table+` set claimed_at=$2,half_cursor_at=$3,half_cursor_id=$4,half_cursor_ordinal=$5 where repo=$1`, repo, c, h, id, n)
					}
				} else if upsert {
					exec(`insert into `+marker.table+`(repo,claimed_at) values($1,$2) on conflict(repo) do update set claimed_at=excluded.claimed_at`, repo, c)
				} else {
					exec(`update `+marker.table+` set claimed_at=$2 where repo=$1`, repo, c)
				}
				check(true, j, c, h, id, n)
			}
			writeOld(1, false)
			writeOld(2, true)
			writeOld(2, true)
			exec(`delete from `+marker.table+` where repo=$1`, repo)
			check(false, nil, nil, nil, nil, nil)
			writeOld(3, true)
			exec(`delete from merge_bot_marks where repo=$1 and kind=$2`, repo, marker.kind)
			check(false, nil, nil, nil, nil, nil)
			j, c, h, id, n = values(4)
			exec(`insert into merge_bot_marks(repo,kind,judgement,claimed_at,half_cursor_at,half_cursor_id,half_cursor_ordinal)
				values($1,$2,$3,$4,$5,$6,$7)`, repo, marker.kind, j, c, h, id, n)
			check(true, j, c, h, id, n)
			j, c, h, id, n = values(5)
			exec(`update merge_bot_marks set judgement=$3,claimed_at=$4,half_cursor_at=$5,half_cursor_id=$6,half_cursor_ordinal=$7
				where repo=$1 and kind=$2`, repo, marker.kind, j, c, h, id, n)
			check(true, j, c, h, id, n)
			j, c, h, id, n = values(6)
			for range 2 {
				exec(`insert into merge_bot_marks(repo,kind,judgement,claimed_at,half_cursor_at,half_cursor_id,half_cursor_ordinal)
					values($1,$2,$3,$4,$5,$6,$7) on conflict(repo,kind) do update
					set judgement=excluded.judgement,claimed_at=excluded.claimed_at,half_cursor_at=excluded.half_cursor_at,
					half_cursor_id=excluded.half_cursor_id,half_cursor_ordinal=excluded.half_cursor_ordinal`, repo, marker.kind, j, c, h, id, n)
				check(true, j, c, h, id, n)
			}
			exec(`delete from merge_bot_marks where repo=$1 and kind=$2`, repo, marker.kind)
			check(false, nil, nil, nil, nil, nil)
		})
	}
}
