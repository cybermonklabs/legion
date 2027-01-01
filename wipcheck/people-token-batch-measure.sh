#!/usr/bin/env bash
# people-token-batch-measure.sh: how long the lookup of many tokens takes by a plan kept from a small table, with this change and without its setting; prints rows "T|..."
cat > packages/envoy/internal/cipher/oauthstore/zz_measure_test.go <<'GO'
package oauthstore_test

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"authelia.com/provider/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

func TestMeasureManyTokens(t *testing.T) {
	const many = 20000
	side := os.Getenv("SIDE")
	for _, few := range []int{0, 1, 20, 300, many} {
		t.Run(fmt.Sprint(few), func(t *testing.T) {
			ctx := t.Context()
			url := storetest.URL(t)
			seed, err := pgx.Connect(ctx, url)
			if err != nil {
				t.Fatal(err)
			}
			defer seed.Close(context.Background())
			do := func(sql string, args ...any) {
				t.Helper()
				if _, err := seed.Exec(ctx, sql, args...); err != nil {
					t.Fatalf("%s: %v", sql, err)
				}
			}
			for _, table := range []string{"oauth_access_tokens", "oauth_narrowed_access_tokens"} {
				do(`alter table ` + table + ` set (autovacuum_enabled = false)`)
			}
			pool := poolWith(t, url, oneConnection)
			s := oauthstore.New(pool)
			if err := s.CreateAccessTokenSession(pinIssuer(t, s, ctx), "issued", exchangeRequest(t, s, "request")); err != nil {
				t.Fatal(err)
			}
			do(`create table model as select request from oauth_access_tokens`)
			do(`delete from oauth_access_tokens`)
			fill := func(prefix string, rows int) {
				do(`insert into oauth_access_tokens (signature, request_id, request, expires_at) select $1||i, $1||i, (select request from model), now() + interval '1 hour' from generate_series(1, $2::int) i`, prefix, rows)
				do(`insert into oauth_narrowed_access_tokens (signature, request_id, request, expires_at, jwk_thumbprint) select 'n'||$1||i, $1||i, (select request from model), now() + interval '1 hour', 'k' from generate_series(1, $2::int) i`, prefix, rows)
			}
			fill("few", few)
			do(`vacuum analyze oauth_access_tokens, oauth_narrowed_access_tokens`)
			look := func(prefix string, tokens int) time.Duration {
				t.Helper()
				signatures := make([]string, tokens)
				for i := range signatures {
					signatures[i] = fmt.Sprintf("%s%d", prefix, i*(many/tokens)+1)
				}
				began := time.Now()
				read, err := s.GetAccessTokenSessions(ctx, signatures, func() oauth2.Session { return oauthstore.NewExchangeSession() })
				took := time.Since(began)
				if err != nil {
					t.Fatal(err)
				}
				for i, one := range read {
					if one.Err != nil && prefix != "nobody" {
						t.Fatalf("token %d: %v", i, one.Err)
					}
				}
				return took
			}
			for range 8 {
				look("nobody", 3)
			}
			plan := func() string {
				var name string
				if err := pool.QueryRow(ctx, `select name from pg_prepared_statements where statement like 'select t.position%'`, pgx.QueryExecModeSimpleProtocol).Scan(&name); err != nil {
					return err.Error()
				}
				rows, err := pool.Query(ctx, `explain (costs off) execute "`+name+`" (array['a','b'])`, pgx.QueryExecModeSimpleProtocol)
				if err != nil {
					return err.Error()
				}
				lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					return err.Error()
				}
				for i := range lines {
					lines[i] = strings.TrimSpace(lines[i])
				}
				return strings.Join(lines, " / ")
			}
			prefix := "few"
			if few < many {
				prefix = "many"
				fill(prefix, many)
			}
			var seqBefore, seqAfter [2]int
			count := func(into *[2]int) {
				if _, err := pool.Exec(ctx, `select pg_stat_force_next_flush()`, pgx.QueryExecModeSimpleProtocol); err != nil {
					t.Fatal(err)
				}
				if err := seed.QueryRow(ctx, `select sum(seq_tup_read)::bigint, sum(coalesce(idx_tup_fetch, 0))::bigint from pg_stat_user_tables where relname like 'oauth%access_tokens'`).Scan(&into[0], &into[1]); err != nil {
					t.Fatal(err)
				}
			}
			count(&seqBefore)
			first := look(prefix, 1000)
			count(&seqAfter)
			all := []time.Duration{first}
			for range 4 {
				all = append(all, look(prefix, 1000))
			}
			slices.Sort(all)
			five := look(prefix, 5000)
			fmt.Printf("T|%s|plan kept from %d rows, now %d|1000 tokens: median of 5 %.4f s, slowest %.4f s, rows of full reads %d, by an index %d|5000 tokens: %.4f s|1000 unknown tokens: %.4f s|%s\n",
				side, few, many, all[2].Seconds(), all[4].Seconds(), seqAfter[0]-seqBefore[0], seqAfter[1]-seqBefore[1], five.Seconds(), look("nobody", 1000).Seconds(), plan())
		})
	}
}
GO
bad=0
run() {
  (cd packages/envoy && SIDE="$1" go test -tags testhooks -count=1 -timeout 20m -v -run '^TestMeasureManyTokens$' ./internal/cipher/oauthstore/ 2>&1 | grep -E '^T\||FAIL|panic|^ok|_test.go:[0-9]+|undefined|cannot'; exit "${PIPESTATUS[0]}") || bad=1
}
run "this change"
patch -p1 < packages/envoy/internal/cipher/oauth/testdata/mutants/nats-sweep-tokens-looked-up-with-an-old-plan.patch || bad=1
run "without the setting, as on main"
echo "TOKENS_EXIT $bad"; exit "$bad"
