package mergebotstore_test

import (
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMergeBotMarksAndTheThreeTablesBeforeThemStayEqual(t *testing.T) {
	t.Parallel()
	const marksVersion = 20261229080701
	database := storetest.OpenThrough(t, storetest.MigrationBefore(t, marksVersion))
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
	exec(`insert into merge_bot_judgements(repo,judgement) values($1,10)`, repo)
	exec(`insert into merge_bot_outcome_claims(repo,claimed_at) values($1,$2)`, repo, t0)
	exec(`insert into merge_bot_staging_claims(repo,claimed_at,half_cursor_at,half_cursor_id,half_cursor_ordinal)
		values($1,$2,$3,'00000000-0000-4000-8000-000000000010',1)`, repo, t0, t1)
	if err := database.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	for _, marker := range []struct {
		kind, table, columns string
	}{
		{"judgement", "merge_bot_judgements", "judgement,null::timestamptz,null::timestamptz,null::uuid,null::bigint"},
		{"outcome", "merge_bot_outcome_claims", "null::bigint,claimed_at,null::timestamptz,null::uuid,null::bigint"},
		{"staging", "merge_bot_staging_claims", "null::bigint,claimed_at,half_cursor_at,half_cursor_id,half_cursor_ordinal::bigint"},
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
