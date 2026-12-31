#!/usr/bin/env bash
# people-later-measure.sh: the check of a narrowed token's subject by plans kept from small tables ("N|"), and what one round of the refresh tokens' clean-up costs ("F|")
cd packages/envoy || exit 1
cat > internal/cipher/oauthstore/zz_export_test.go <<'GO'
package oauthstore

func AccessTokenRow(signature string) string { return accessTokenRow(signature) }
GO
cat > internal/cipher/oauthstore/zz_measure_test.go <<'GO'
package oauthstore_test

import (
	"context"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

func TestMeasureNarrowed(t *testing.T) {
	const many = 20000
	settings := []struct{ name, sql string }{
		{"today", ""},
		{"no full reads", `select set_config('enable_seqscan', 'off', true)`},
		{"new plan", `select set_config('plan_cache_mode', 'force_custom_plan', true)`},
	}
	single := oauthstore.AccessTokenRow("$1")
	list := `select t.position, state.request, state.active from unnest($1::text[]) with ordinality as t(signature, position)
		cross join lateral (` + oauthstore.AccessTokenRow("t.signature") + ` limit 1) state`
	for _, few := range []int{0, 1, 20, 300, many} {
		t.Run(fmt.Sprint(few), func(t *testing.T) {
			ctx := t.Context()
			url := storetest.URL(t)
			seed := poolWith(t, url, oneConnection)
			for _, table := range []string{"oauth_access_tokens", "oauth_narrowed_access_tokens", "launcher_credentials"} {
				execute(t, seed, `alter table `+table+` set (autovacuum_enabled = false)`)
			}
			fill := func(prefix string, rows int) {
				execute(t, seed, `insert into oauth_access_tokens (signature, request_id, request, expires_at) select $1||i, $1||i, '{}', now() + interval '1 hour' from generate_series(1, $2::int) i`, prefix, rows)
				execute(t, seed, `insert into oauth_narrowed_access_tokens (signature, request_id, request, expires_at, jwk_thumbprint, subject_signature) select 'n'||$1||i, $1||i, '{}', now() + interval '1 hour', 'k', $1||i from generate_series(1, $2::int) i`, prefix, rows)
			}
			fill("few", few)
			execute(t, seed, `analyze oauth_access_tokens, oauth_narrowed_access_tokens, launcher_credentials`)
			pools := map[string]*pgxpool.Pool{}
			look := func(setting, sql string, key any) {
				t.Helper()
				var both pgx.Batch
				if setting != "" {
					both.Queue(setting)
				}
				both.Queue(sql, key)
				if err := pools[setting].SendBatch(ctx, &both).Close(); err != nil {
					t.Fatal(err)
				}
			}
			for _, x := range settings {
				pools[x.sql] = poolWith(t, url, oneConnection)
				for range 8 {
					look(x.sql, single, "nfew1")
					look(x.sql, list, []string{"nfew1", "few1", "x"})
				}
			}
			prefix := "few"
			if few < many {
				prefix = "many"
				fill(prefix, many)
			}
			for _, x := range settings {
				for i := range 5 {
					look(x.sql, single, fmt.Sprintf("n%s%d", prefix, 9000+i))
					look(x.sql, list, []string{fmt.Sprintf("n%s%d", prefix, 9000+i)})
				}
				began := time.Now()
				for i := range 200 {
					look(x.sql, single, fmt.Sprintf("n%s%d", prefix, 1+i*(many/200)))
				}
				one := time.Since(began) / 200
				keys := make([]string, 1000)
				for i := range keys {
					keys[i] = fmt.Sprintf("n%s%d", prefix, 1+i*(many/1000))
				}
				began = time.Now()
				look(x.sql, list, keys)
				all := time.Since(began)
				var name, plan string
				if err := pools[x.sql].QueryRow(ctx, `select name from pg_prepared_statements where statement = $1`, pgx.QueryExecModeSimpleProtocol, single).Scan(&name); err != nil {
					t.Fatal(err)
				}
				rows, err := pools[x.sql].Query(ctx, `explain (costs off) execute "`+name+`" ('x')`, pgx.QueryExecModeSimpleProtocol)
				if err != nil {
					t.Fatal(err)
				}
				lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					t.Fatal(err)
				}
				for i, line := range lines {
					if strings.Contains(line, " subject") && i+1 < len(lines) {
						plan = strings.TrimSpace(line) + " / " + strings.TrimSpace(lines[i+1])
					}
				}
				fmt.Printf("N|kept from %d rows|%s|one narrowed token %.3f ms|1000 in one call %.4f s|%s\n", few, x.name, float64(one.Microseconds())/1000, all.Seconds(), plan)
			}
		})
	}
}

func TestMeasureRefreshRounds(t *testing.T) {
	const stored = 14500
	ctx := t.Context()
	url := storetest.URL(t)
	var bytes atomic.Int64
	pool := poolWith(t, url, func(config *pgxpool.Config) {
		oneConnection(config)
		dial := config.ConnConfig.DialFunc
		config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
			conn, err := dial(ctx, network, address)
			if err != nil {
				return nil, err
			}
			return countedConn{conn, &bytes}, nil
		}
	})
	execute(t, pool, `insert into oauth_refresh_tokens (signature, request_id, request, expires_at)
		select md5('a'||i)||md5('b'||i), md5('r'||i), jsonb_build_object('x', repeat(md5(i::text), 30)), now() + interval '1 day' + i * interval '1 second' from generate_series(1, $1::int) i`, stored)
	execute(t, pool, `vacuum analyze oauth_refresh_tokens`)
	const candidates = `select signature, expires_at from oauth_refresh_tokens
		where (expires_at, signature) > (coalesce($2::timestamptz, '-infinity'), $3) order by expires_at, signature limit $1`
	const remove = `delete from oauth_refresh_tokens t where signature = any($1)
		and (not t.active or t.expires_at <= now() or t.grace_until < now())
		and not exists (select 1 from oauth_refresh_tokens r where r.request_id = t.request_id
			and coalesce(r.grace_until, 'infinity') >= now() and r.active and r.expires_at > now())`
	page := func(signatures *[]string) (looked int, at time.Time, last string) {
		rows, err := pool.Query(ctx, candidates, 1000, nil, "")
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			if err := rows.Scan(&last, &at); err != nil {
				t.Fatal(err)
			}
			*signatures = append(*signatures, last)
		}
		if rows.Err() != nil {
			t.Fatal(rows.Err())
		}
		return len(*signatures), at, last
	}
	report := func(name string, round func()) {
		for range 8 {
			round()
		}
		before, began := bytes.Load(), time.Now()
		for range 50 {
			round()
		}
		fmt.Printf("F|%s|%d tokens, all stay|one round of 1000: %.2f ms, %d bytes\n", name, stored, float64((time.Since(began)/50).Microseconds())/1000, (bytes.Load()-before)/50)
	}
	report("main: read the signatures, send them back", func() {
		var signatures []string
		page(&signatures)
		if _, err := pool.Exec(ctx, remove, signatures); err != nil {
			t.Fatal(err)
		}
	})
	report("main: the read alone", func() {
		var signatures []string
		page(&signatures)
	})
	report("this change: one statement", func() {
		var both pgx.Batch
		both.Queue(oauthstore.SweepPlans)
		both.Queue(oauthstore.SweepRefreshPage, 1000, nil, "", nil)
		if err := pool.SendBatch(ctx, &both).Close(); err != nil {
			t.Fatal(err)
		}
	})
	rows, err := pool.Query(ctx, `explain (analyze, buffers) `+strings.NewReplacer("$1", "1000", "$2", "null", "$3", "''", "$4", "null").Replace(oauthstore.SweepRefreshPage), pgx.QueryExecModeSimpleProtocol)
	if err != nil {
		t.Fatal(err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range lines {
		fmt.Println("F|plan|" + line)
	}
}
GO
cat > internal/cipher/oauthstore/zz_debug_test.go <<'GO'
package oauthstore_test

import (
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
)

func debugPlan(t *testing.T, pool *pgxpool.Pool) {
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	print := func(db oauthstore.Querier, sql string) {
		rows, err := db.Query(t.Context(), sql, pgx.QueryExecModeSimpleProtocol)
		if err != nil {
			t.Fatal(err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range lines {
			fmt.Println("D|" + line)
		}
	}
	var name string
	if err := tx.QueryRow(t.Context(), `select name from pg_prepared_statements where statement like 'select t.position%'`, pgx.QueryExecModeSimpleProtocol).Scan(&name); err != nil {
		t.Fatal(err)
	}
	print(tx, `select format('generic %s custom %s', generic_plans, custom_plans) from pg_prepared_statements where statement like 'select t.position%'`)
	print(tx, `select set_config('enable_seqscan', 'off', true)`)
	print(tx, `explain (analyze, timing off, costs off) execute "`+name+`" (array['nobody','late','nobody else'])`)
	print(tx, `select format('%s: seq %s idx %s', relname, seq_tup_read, idx_tup_fetch) from pg_stat_user_tables where relname like 'oauth%tokens'`)
	print(tx, `select format('%s: scans %s read %s fetched %s', indexrelname, idx_scan, idx_tup_read, idx_tup_fetch) from pg_stat_user_indexes where relname like 'oauth%tokens' and idx_scan > 0`)
}
GO
sed -i 's/^\(\t*\)if rows := rowsRead() - before; rows != times {$/&\n\1\tdebugPlan(t, pool)/' internal/cipher/oauthstore/read_by_key_test.go; grep -c debugPlan internal/cipher/oauthstore/read_by_key_test.go
go test -tags testhooks -count=1 -run '^TestAReadByKeyFindsItsRowAfterTheTableFilled$' -v ./internal/cipher/oauthstore/ 2>&1 | grep -E '^D\||--- FAIL|_test.go:[0-9]+'
go vet -tags testhooks ./internal/cipher/oauthstore/ && go test -tags testhooks -count=1 -timeout 20m -run '^TestMeasure' -v ./internal/cipher/oauthstore/ 2>&1 | grep -E '^[NF]\||FAIL|panic|^ok|_test.go:[0-9]+|undefined|cannot'
rc=${PIPESTATUS[0]}; echo "LATER_EXIT $rc"; exit "$rc"
