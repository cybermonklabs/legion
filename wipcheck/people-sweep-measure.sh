#!/usr/bin/env bash
# people-sweep-measure.sh [RUN]: how long each clean-up of the broker takes with a plan kept from a small table and with a new one; prints rows "M|..."
cat > packages/envoy/internal/cipher/oauthstore/zz_measure_test.go <<'EOF'
package oauthstore_test

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

type target struct {
	what, table, key, cond, order string
	insert                        string // %[1]s prefix, %[2]s expiry, %[3]s how many
	gone                          string
	own                           string
	limit                         bool
	setup                         []string
}

func measured() []target {
	const e = "expires_at <= now()"
	gone := "now() - interval '1 second'"
	return []target{
		{what: "device codes", table: "oauth_device_codes", key: "signature", cond: "expires_at < now() - interval '1 hour'", gone: "now() - interval '2 hours'", insert: `insert into oauth_device_codes (signature, user_code_signature, request, expires_at) select md5('%[1]s'||i), md5('u%[1]s'||i), '{}', %[2]s from generate_series(1,%[3]d) i`},
		{what: "DPoP proofs", table: "oauth_dpop_proofs", key: "jti, htu", cond: e, gone: gone, insert: `insert into oauth_dpop_proofs (jti, htu, expires_at) select md5('%[1]s'||i), 'https://broker.example/v1/oauth/token', %[2]s from generate_series(1,%[3]d) i`},
		{what: "DPoP nonces", table: "oauth_dpop_nonces", key: "nonce", cond: e, gone: gone, insert: `insert into oauth_dpop_nonces (nonce, expires_at) select md5('%[1]s'||i), %[2]s from generate_series(1,%[3]d) i`},
		{what: "access tokens", table: "oauth_access_tokens", key: "signature", cond: e, gone: gone, insert: `insert into oauth_access_tokens (signature, request_id, request, expires_at) select md5('%[1]s'||i), md5('r%[1]s'||i), '{}', %[2]s from generate_series(1,%[3]d) i`},
		{what: "narrowed access tokens", table: "oauth_narrowed_access_tokens", key: "signature", cond: e, gone: gone, insert: `insert into oauth_narrowed_access_tokens (signature, request_id, request, expires_at, jwk_thumbprint) select md5('%[1]s'||i), md5('r%[1]s'||i), '{}', %[2]s, md5('k%[1]s'||i) from generate_series(1,%[3]d) i`},
		{what: "session bindings", table: "oauth_session_bindings", key: "session", cond: e, gone: gone, insert: `insert into oauth_session_bindings (session, principal, expires_at) select md5('%[1]s'||i), 'p', %[2]s from generate_series(1,%[3]d) i`},
		{what: "exchanged JWT ids", table: "oauth_exchange_jtis", key: "jti", cond: e, gone: gone, insert: `insert into oauth_exchange_jtis (jti, expires_at) select md5('%[1]s'||i), %[2]s from generate_series(1,%[3]d) i`},
		{what: "pod sessions", table: "oauth_pod_sessions", key: "pod_uid, session", cond: e, gone: gone, insert: `insert into oauth_pod_sessions (pod_uid, session, expires_at) select md5('%[1]s'||i), md5('s%[1]s'||i), %[2]s from generate_series(1,%[3]d) i`},
		{what: "pane sessions", table: "oauth_pane_sessions", key: "machine, session", cond: e, gone: gone, insert: `insert into oauth_pane_sessions (machine, session, jkt, generation, expires_at) select 'machine-'||(i%%20), md5('s%[1]s'||i), 'k', 1, %[2]s from generate_series(1,%[3]d) i`},
		{what: "result grants", table: "result_grants", key: "id", cond: e, gone: gone, insert: `insert into result_grants (id, placeholder_sha256, subject, session, principal, scopes, extra, entry_digest, expires_at) select gen_random_uuid(), md5('%[1]s'||i), 's', 's', 'p', '{}', '{}', repeat('a',64), %[2]s from generate_series(1,%[3]d) i`},
		{what: "approve grants", table: "approve_grants", key: "id", cond: e, gone: gone, insert: `insert into approve_grants (id, placeholder_sha256, credential_id, subject, session, principal, scopes, extra, entry_digest, expires_at) select gen_random_uuid(), md5('%[1]s'||i), gen_random_uuid(), 's', 's', 'p', '{}', '{}', repeat('a',64), %[2]s from generate_series(1,%[3]d) i`},
		{what: "session lists (login)", table: "m_session_lists", key: "session", cond: "ends_at <= clock_timestamp()", order: "ends_at", gone: gone,
			setup:  []string{`create table m_session_lists (session text collate "C" primary key, id text not null, access text not null, projects text[] not null, identity text not null, ends_at timestamptz not null)`, `create index on m_session_lists (ends_at)`},
			insert: `insert into m_session_lists select md5('%[1]s'||i), 'id', 'a', '{}', 'i', %[2]s from generate_series(1,%[3]d) i`},
		{what: "session paths (login)", table: "m_session_paths", key: "session", cond: "not (path <> 'legacy' or used_at > clock_timestamp() - interval '31 days')", order: "used_at", gone: "now() - interval '40 days'",
			setup: []string{`create table m_session_paths (session text collate "C" primary key, path text not null, link text not null, set_at timestamptz not null, used_at timestamptz not null, holder text, programs text[], actor boolean not null default false)`,
				`create index on m_session_paths (used_at) where path = 'legacy'`},
			insert: `insert into m_session_paths select md5('%[1]s'||i), 'legacy', 'l', now(), %[2]s from generate_series(1,%[3]d) i`},
	}
}

func chosen(all ...string) []string {
	if one := os.Getenv("SWEEP_VARIANT"); one != "" {
		return []string{one}
	}
	return all
}

func variants(x target) map[string]string {
	order := x.order
	if order == "" {
		order = "expires_at"
	}
	k := x.key
	if strings.Contains(k, ",") {
		k = "(" + k + ")"
	}
	joined := make([]string, 0, 2)
	for _, c := range strings.Split(x.key, ", ") {
		joined = append(joined, "t."+c+" = over."+c)
	}
	return map[string]string{
		"5 materialized":     `with over as materialized (select ` + x.key + ` from ` + x.table + ` where ` + x.cond + ` order by ` + order + ` limit $1 for update skip locked) delete from ` + x.table + ` t using over where ` + strings.Join(joined, " and "),
		"1 today":            `delete from ` + x.table + ` where ` + k + ` in (select ` + x.key + ` from ` + x.table + ` where ` + x.cond + ` order by ` + order + ` limit $1) and ` + x.cond,
		"2 key, skip":        `delete from ` + x.table + ` where ` + k + ` in (select ` + x.key + ` from ` + x.table + ` where ` + x.cond + ` order by ` + order + ` limit $1 for update skip locked)`,
		"3 ctid array, skip": `delete from ` + x.table + ` where ctid = any(array(select ctid from ` + x.table + ` where ` + x.cond + ` order by ` + order + ` limit $1 for update skip locked))`,
		"4 ctid in, skip":    `delete from ` + x.table + ` where ctid in (select ctid from ` + x.table + ` where ` + x.cond + ` order by ` + order + ` limit $1 for update skip locked)`,
	}
}

func connected(t *testing.T) *pgx.Conn { return connectedTo(t, storetest.URL(t)) }

func connectedTo(t *testing.T, url string) *pgx.Conn {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(ctx) })
	must(t, conn, `set session_replication_role = replica`)
	return conn
}

func must(t *testing.T, conn *pgx.Conn, sql string, args ...any) {
	t.Helper()
	if _, err := conn.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func shape(t *testing.T, conn *pgx.Conn, explain string) string {
	t.Helper()
	rows, err := conn.Query(context.Background(), `explain (costs off) `+explain, pgx.QueryExecModeSimpleProtocol)
	if err != nil {
		return err.Error()
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err.Error()
	}
	var kept []string
	for _, l := range lines {
		l = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(l), "->"))
		for _, w := range []string{"Scan", "Loop", "Join", "Anti", "Semi"} {
			if strings.Contains(l, w) && !strings.Contains(l, ":") {
				kept = append(kept, l)
				break
			}
		}
	}
	return strings.Join(kept, " > ")
}

func timed(t *testing.T, conn *pgx.Conn, table string, args []any, sql string, before ...string) (time.Duration, string, int64) {
	t.Helper()
	ctx := context.Background()
	must(t, conn, `begin`)
	must(t, conn, `set local statement_timeout = '40s'`)
	for _, b := range before {
		must(t, conn, b)
	}
	at := time.Now()
	tag, err := conn.Exec(ctx, sql, args...)
	took := time.Since(at)
	if err != nil {
		must(t, conn, `rollback`)
		return took, "over 40 s", 0
	}
	var read string
	if err := conn.QueryRow(ctx, `select to_char(seq_tup_read + coalesce(idx_tup_fetch, 0), 'FM999,999,999,999') from pg_stat_xact_user_tables where relname = $1`, pgx.QueryExecModeExec, table).Scan(&read); err != nil {
		read = err.Error()
	}
	must(t, conn, `rollback`)
	return took, read, tag.RowsAffected()
}

func TestMeasureTheCleanUps(t *testing.T) {
	const backlog = 43400
	for _, x := range measured() {
		for _, name := range chosen("1 today", "2 key, skip", "3 ctid array, skip", "4 ctid in, skip", "5 materialized") {
			sql := variants(x)[name]
			for _, c := range []struct {
				name           string
				live           int
				kept, analyzed bool
			}{{"kept, 20 live", 20, true, false}, {"kept, 1000 live", 1000, true, false}, {"new, 20 live", 20, false, false}, {"new, never analyzed", 0, false, false}, {"new, 43400 live", backlog, false, false}, {"new, analyzed", 20, false, true}} {
				if c.name == "new, analyzed" && name != "1 today" || (c.live == 1000 || c.live == backlog) && x.what != "DPoP proofs" && x.what != "access tokens" {
					continue
				}
				t.Run(fmt.Sprintf("%s/%s/%s", x.what, name, c.name), func(t *testing.T) {
					conn := connected(t)
					for _, s := range x.setup {
						must(t, conn, s)
					}
					must(t, conn, `alter table `+x.table+` set (autovacuum_enabled = false)`)
					if c.live > 0 {
						must(t, conn, fmt.Sprintf(x.insert, "live", "now() + interval '1 hour'", c.live))
						must(t, conn, `analyze `+x.table)
					}
					args, explain := []any{pgx.QueryExecModeExec, 1000}, strings.ReplaceAll(sql, "$1", "1000")
					var generic int64 = -1
					if c.kept {
						args = []any{1000}
						for range 7 {
							must(t, conn, sql, 1000)
						}
						var statement string
						if err := conn.QueryRow(context.Background(), `select name, generic_plans from pg_prepared_statements where statement = $1`, pgx.QueryExecModeExec, sql).Scan(&statement, &generic); err != nil {
							t.Fatal(err)
						}
						explain = `execute ` + pgx.Identifier{statement}.Sanitize() + `(1000)`
					}
					must(t, conn, fmt.Sprintf(x.insert, "gone", x.gone, backlog))
					if c.analyzed {
						must(t, conn, `analyze `+x.table)
					}
					took, read, deleted := timed(t, conn, x.table, args, sql)
					fmt.Printf("M|%s|%s|%s|generic %d|%.3f s|read %s|deleted %d|%s\n", x.what, name, c.name, generic, took.Seconds(), read, deleted, shape(t, conn, explain))
				})
			}
		}
	}
}

func TestModes(t *testing.T) {
	const backlog = 43400
	ctx := context.Background()
	run := func(t *testing.T, conn *pgx.Conn, mode, sql string, arg any) (time.Duration, int64) {
		t.Helper()
		began := time.Now()
		if mode == "unnamed" {
			tag, err := conn.Exec(ctx, sql, pgx.QueryExecModeExec, arg)
			if err != nil {
				t.Fatal(err)
			}
			return time.Since(began), tag.RowsAffected()
		}
		var both pgx.Batch
		both.Queue(`select set_config('plan_cache_mode', 'force_custom_plan', true)`)
		var deleted int64
		both.Queue(sql, arg).Exec(func(tag pgconn.CommandTag) error { deleted = tag.RowsAffected(); return nil })
		if err := conn.SendBatch(ctx, &both).Close(); err != nil {
			t.Fatal(err)
		}
		return time.Since(began), deleted
	}
	after := func(t *testing.T, conn *pgx.Conn, sql string) string {
		t.Helper()
		var kept, custom int64
		if err := conn.QueryRow(ctx, `select coalesce(sum(generic_plans), 0), coalesce(sum(custom_plans), 0) from pg_prepared_statements where statement = $1`, pgx.QueryExecModeExec, sql).Scan(&kept, &custom); err != nil {
			t.Fatal(err)
		}
		var setting string
		if err := conn.QueryRow(ctx, `show plan_cache_mode`, pgx.QueryExecModeExec).Scan(&setting); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("kept %d, custom %d, setting afterwards %s", kept, custom, setting)
	}
	for _, mode := range []string{"unnamed", "batch"} {
		for _, x := range measured() {
			sql := variants(x)["5 materialized"]
			for _, live := range []int{0, 1, 2} {
				t.Run(fmt.Sprintf("%s/%s/%d", mode, x.what, live), func(t *testing.T) {
					conn := connected(t)
					for _, q := range x.setup {
						must(t, conn, q)
					}
					must(t, conn, `alter table `+x.table+` set (autovacuum_enabled = false)`)
					must(t, conn, fmt.Sprintf(x.insert, "live", "now() + interval '1 hour'", live))
					must(t, conn, `analyze `+x.table)
					for range 7 {
						run(t, conn, mode, sql, 1000)
					}
					must(t, conn, fmt.Sprintf(x.insert, "gone", x.gone, backlog))
					took, deleted := run(t, conn, mode, sql, 1000)
					fmt.Printf("M|mode %s|%s|%d live|%.3f s|deleted %d|%s\n", mode, x.what, live, took.Seconds(), deleted, after(t, conn, sql))
				})
			}
		}
		for _, live := range []int{1, 2} {
			t.Run(fmt.Sprintf("%s/refresh/%d", mode, live), func(t *testing.T) {
				const insert = `insert into oauth_refresh_tokens (signature, request_id, request, expires_at) select md5('%s'||i), md5('r%s'||i), '{}', %s from generate_series(1,%d) i`
				const sql = `with spent as materialized (select t.signature from oauth_refresh_tokens t where t.signature = any($1)
					and (not t.active or t.expires_at <= now() or t.grace_until < now())
					and not exists (select 1 from oauth_refresh_tokens r where r.request_id = t.request_id
						and coalesce(r.grace_until, 'infinity') >= now() and r.active and r.expires_at > now())
					for update of t skip locked)
					delete from oauth_refresh_tokens t using spent where t.signature = spent.signature`
				conn := connected(t)
				oldest := func() []string {
					rows, _ := conn.Query(ctx, `select signature from oauth_refresh_tokens order by expires_at limit 1000`, pgx.QueryExecModeExec)
					s, err := pgx.CollectRows(rows, pgx.RowTo[string])
					if err != nil {
						t.Fatal(err)
					}
					return s
				}
				must(t, conn, `alter table oauth_refresh_tokens set (autovacuum_enabled = false)`)
				must(t, conn, fmt.Sprintf(insert, "live", "live", "now() + interval '1 day'", live))
				must(t, conn, `analyze oauth_refresh_tokens`)
				for range 7 {
					run(t, conn, mode, sql, oldest())
				}
				must(t, conn, fmt.Sprintf(insert, "gone", "gone", "now() - interval '1 second'", backlog))
				took, deleted := run(t, conn, mode, sql, oldest())
				fmt.Printf("M|mode %s|refresh tokens|%d live|%.3f s|deleted %d|%s\n", mode, live, took.Seconds(), deleted, after(t, conn, sql))
			})
		}
		t.Run(mode+"/cascade", func(t *testing.T) {
			x := measured()[3]
			sql := variants(x)["5 materialized"]
			url := storetest.URL(t)
			seed, conn := connectedTo(t, url), connectedTo(t, url)
			must(t, conn, `set session_replication_role = origin`)
			must(t, seed, `alter table oauth_access_tokens set (autovacuum_enabled = false)`)
			must(t, seed, `alter table oauth_actor_access_tokens set (autovacuum_enabled = false)`)
			add := func(prefix, ends string, n int) {
				must(t, seed, fmt.Sprintf(x.insert, prefix, ends, n))
				must(t, seed, fmt.Sprintf(`insert into oauth_actor_access_tokens (binding_id, signature) select gen_random_uuid(), md5('%s'||i) from generate_series(1,%d) i`, prefix, n))
			}
			add("live", "now() + interval '1 hour'", 20)
			must(t, seed, `analyze oauth_access_tokens, oauth_actor_access_tokens`)
			for i := range 8 {
				add(fmt.Sprintf("early%d-", i), x.gone, 3)
				run(t, conn, mode, sql, 1000)
			}
			add("gone", x.gone, backlog)
			took, deleted := run(t, conn, mode, sql, 1000)
			fmt.Printf("M|mode %s|access tokens with an actor's|20 live|%.3f s|deleted %d|%s\n", mode, took.Seconds(), deleted, after(t, conn, sql))
		})
	}
}

func TestSmallTables(t *testing.T) {
	const backlog = 43400
	for _, x := range measured() {
		if x.what != "DPoP proofs" && x.what != "access tokens" {
			continue
		}
		for _, name := range chosen("2 key, skip", "3 ctid array, skip", "4 ctid in, skip", "5 materialized") {
			sql := variants(x)[name]
			for _, live := range []int{1, 2, 3, 5, 10, 50, 100, 300, 5000} {
				for _, mode := range []string{"kept", "new", "forced"} {
					t.Run(fmt.Sprintf("%s/%s/%d/%s", x.what, name, live, mode), func(t *testing.T) {
						conn := connected(t)
						must(t, conn, `alter table `+x.table+` set (autovacuum_enabled = false)`)
						must(t, conn, fmt.Sprintf(x.insert, "live", "now() + interval '1 hour'", live))
						must(t, conn, `analyze `+x.table)
						args := []any{1000}
						if mode == "new" {
							args = []any{pgx.QueryExecModeExec, 1000}
						}
						var before []string
						if mode == "forced" {
							before = []string{`select set_config('plan_cache_mode', 'force_custom_plan', true)`}
						}
						for range 7 {
							must(t, conn, sql, args...)
						}
						explain := strings.ReplaceAll(sql, "$1", "1000")
						if mode == "kept" {
							var statement string
							if err := conn.QueryRow(context.Background(), `select name from pg_prepared_statements where statement = $1`, pgx.QueryExecModeExec, sql).Scan(&statement); err != nil {
								t.Fatal(err)
							}
							explain = `execute ` + pgx.Identifier{statement}.Sanitize() + `(1000)`
						}
						must(t, conn, fmt.Sprintf(x.insert, "gone", x.gone, backlog))
						took, read, deleted := timed(t, conn, x.table, args, sql, before...)
						fmt.Printf("M|small %s|%s|%d live|%s|%.3f s|read %s|deleted %d|%s\n", x.what, name, live, mode, took.Seconds(), read, deleted, shape(t, conn, explain))
					})
				}
			}
		}
	}
}

func TestMeasureTheRefreshDelete(t *testing.T) {
	const backlog = 43400
	const rule = `(not t.active or t.expires_at <= now() or t.grace_until < now())
	and not exists (select 1 from oauth_refresh_tokens r where r.request_id = t.request_id
		and coalesce(r.grace_until, 'infinity') >= now() and r.active and r.expires_at > now())`
	insert := `insert into oauth_refresh_tokens (signature, request_id, request, expires_at) select md5('%s'||i), md5('r%s'||i), '{}', %s from generate_series(1,%d) i`
	for _, v := range []struct{ name, sql string }{
		{"1 today", `delete from oauth_refresh_tokens t where signature = any($1) and ` + rule},
		{"2 key, skip", `delete from oauth_refresh_tokens where signature in (select signature from oauth_refresh_tokens t where signature = any($1) and ` + rule + ` for update skip locked)`},
		{"3 ctid array, skip", `delete from oauth_refresh_tokens where ctid = any(array(select t.ctid from oauth_refresh_tokens t where signature = any($1) and ` + rule + ` for update skip locked))`},
		{"4 ctid in, skip", `delete from oauth_refresh_tokens where ctid in (select t.ctid from oauth_refresh_tokens t where signature = any($1) and ` + rule + ` for update skip locked)`},
	} {
		for _, c := range []struct {
			name string
			live int
			kept bool
		}{{"kept, 20 live", 20, true}, {"kept, 1000 live", 1000, true}, {"new, 20 live", 20, false}, {"new, never analyzed", 0, false}, {"new, 43400 live", backlog, false}} {
			t.Run(v.name+"/"+c.name, func(t *testing.T) {
				ctx, conn := context.Background(), connected(t)
				must(t, conn, `alter table oauth_refresh_tokens set (autovacuum_enabled = false)`)
				if c.live > 0 {
					must(t, conn, fmt.Sprintf(insert, "live", "live", "now() + interval '1 day'", c.live))
					must(t, conn, `analyze oauth_refresh_tokens`)
				}
				signatures := func() []string {
					rows, _ := conn.Query(ctx, `select signature from oauth_refresh_tokens order by expires_at, signature limit 1000`, pgx.QueryExecModeExec)
					s, err := pgx.CollectRows(rows, pgx.RowTo[string])
					if err != nil {
						t.Fatal(err)
					}
					return s
				}
				var generic int64 = -1
				if c.kept {
					for range 7 {
						must(t, conn, v.sql, signatures())
					}
					if err := conn.QueryRow(ctx, `select generic_plans from pg_prepared_statements where statement = $1`, pgx.QueryExecModeExec, v.sql).Scan(&generic); err != nil {
						t.Fatal(err)
					}
				}
				must(t, conn, fmt.Sprintf(insert, "gone", "gone", "now() - interval '1 second'", backlog))
				args := []any{signatures()}
				if !c.kept {
					args = append([]any{pgx.QueryExecModeExec}, args...)
				}
				took, read, deleted := timed(t, conn, "oauth_refresh_tokens", args, v.sql)
				fmt.Printf("M|refresh tokens|%s|%s|generic %d|%.3f s|read %s|deleted %d\n", v.name, c.name, generic, took.Seconds(), read, deleted)
			})
		}
	}
}

func TestMeasureTheActorTokensOfADeletedAccessToken(t *testing.T) {
	const backlog = 43400
	x := measured()[3]
	for _, c := range []struct {
		name, sql string
		mode      []any
		before    []string
	}{
		{"today", variants(x)["1 today"], nil, nil},
		{"new plan of the statement alone", variants(x)["4 ctid in, skip"], []any{pgx.QueryExecModeExec}, nil},
		{"force_custom_plan for the transaction", variants(x)["4 ctid in, skip"], nil, []string{`set local plan_cache_mode = force_custom_plan`}},
	} {
		t.Run(c.name, func(t *testing.T) {
			url := storetest.URL(t)
			seed, conn := connectedTo(t, url), connectedTo(t, url)
			must(t, conn, `set session_replication_role = origin`)
			must(t, seed, `alter table oauth_access_tokens set (autovacuum_enabled = false)`)
			must(t, seed, `alter table oauth_actor_access_tokens set (autovacuum_enabled = false)`)
			actor := func(prefix string, n int) {
				must(t, seed, fmt.Sprintf(`insert into oauth_actor_access_tokens (binding_id, signature) select gen_random_uuid(), md5('%s'||i) from generate_series(1,%d) i`, prefix, n))
			}
			must(t, seed, fmt.Sprintf(x.insert, "live", "now() + interval '1 hour'", 20))
			actor("live", 20)
			must(t, seed, `analyze oauth_access_tokens, oauth_actor_access_tokens`)
			for i := range 8 {
				must(t, seed, fmt.Sprintf(x.insert, fmt.Sprintf("warm%d-", i), x.gone, 3))
				actor(fmt.Sprintf("warm%d-", i), 3)
				must(t, conn, `begin`)
				for _, b := range c.before {
					must(t, conn, b)
				}
				must(t, conn, c.sql, append(append([]any{}, c.mode...), 1000)...)
				must(t, conn, `commit`)
			}
			must(t, seed, fmt.Sprintf(x.insert, "gone", x.gone, backlog))
			actor("gone", backlog)
			took, read, deleted := timed(t, conn, "oauth_actor_access_tokens", append(append([]any{}, c.mode...), 1000), c.sql, c.before...)
			fmt.Printf("M|access tokens of an actor|%s|generic ?|%.3f s|read of the actor's table %s|deleted %d\n", c.name, took.Seconds(), read, deleted)
		})
	}
}

func TestMeasureTheOtherJoinedCleanUps(t *testing.T) {
	const google = `delete from google_account_live_tokens where account in (
			select account from google_account_live_tokens
			where expires_at <= statement_timestamp()
			for update skip locked)`
	const serving = `delete from broker_serving where process in (
			select process from broker_serving
			where last_serving_at < (select max(last_serving_at) from broker_serving) - $1::interval
			for update skip locked)`
	const placeholders = `delete from airlock_placeholders p using grants g
		where g.id = p.grant_id and (g.revoked_at <= now() - make_interval(secs => $1)
			or (g.expires_at is not null and g.expires_at <= now() - make_interval(secs => $1)))`
	for _, x := range []struct {
		what, table, sql string
		args             []any
		live, gone       string
		analyze          string
	}{
		{"Google tokens", "google_account_live_tokens", google, nil,
			`insert into google_account_live_tokens select 'live'||i, gen_random_uuid(), gen_random_uuid(), false, now() + interval '1 hour' from generate_series(1,%d) i`,
			`insert into google_account_live_tokens select 'gone'||i, gen_random_uuid(), gen_random_uuid(), false, now() - interval '1 hour' from generate_series(1,%d) i`, ""},
		{"serving processes", "broker_serving", serving, []any{time.Hour},
			`insert into broker_serving (process, last_serving_at, not_serving_after) select gen_random_uuid(), now(), interval '1 minute' from generate_series(1,%d) i`,
			`insert into broker_serving (process, last_serving_at, not_serving_after) select gen_random_uuid(), now() - interval '1 day', interval '1 minute' from generate_series(1,%d) i`, ""},
		{"placeholders of ended grants", "airlock_placeholders", placeholders, []any{86400.0}, os.Getenv("SWEEP_PLACEHOLDERS_LIVE"), os.Getenv("SWEEP_PLACEHOLDERS_GONE"), ", grants"},
	} {
		for _, backlog := range []int{100, 1000, 43400} {
			t.Run(fmt.Sprintf("%s/%d", x.what, backlog), func(t *testing.T) {
				if x.live == "" {
					t.Skip("no rows given")
				}
				conn := connected(t)
				seed := func(form string, n int) {
					for _, s := range strings.Split(form, ";;") {
						must(t, conn, strings.ReplaceAll(s, "%d", fmt.Sprint(n)))
					}
				}
				must(t, conn, `alter table `+x.table+` set (autovacuum_enabled = false)`)
				seed(x.live, 20)
				must(t, conn, `analyze `+x.table+x.analyze)
				for range 7 {
					must(t, conn, x.sql, x.args...)
				}
				var statement string
				var generic int64
				if err := conn.QueryRow(context.Background(), `select name, generic_plans from pg_prepared_statements where statement = $1`, pgx.QueryExecModeExec, x.sql).Scan(&statement, &generic); err != nil {
					t.Fatal(err)
				}
				seed(x.gone, backlog)
				took, read, deleted := timed(t, conn, x.table, x.args, x.sql)
				fmt.Printf("M|%s|today|kept, 20 live, %d to delete|generic %d|%.3f s|read %s|deleted %d\n", x.what, backlog, generic, took.Seconds(), read, deleted)
			})
		}
	}
}
EOF
one() { echo "insert into grants (id, request_id, enrollment_id, expires_at) select md5('$1'||i)::uuid, gen_random_uuid(), gen_random_uuid(), $2 from generate_series(1,%d) i;;insert into airlock_placeholders (placeholder_sha256, placeholder, grant_id, name, slot) select md5('$1'||i), 'p', md5('$1'||i)::uuid, 'N', '' from generate_series(1,%d) i"; }
export SWEEP_PLACEHOLDERS_LIVE="$(one live "now() + interval '1 day'")" SWEEP_PLACEHOLDERS_GONE="$(one gone "now() - interval '3 days'")"
cd packages/envoy
psql "$BROKER_TEST_DATABASE_URL" -XAtc "select version()" 2>/dev/null
go test -tags testhooks -count=1 -timeout 40m -run "${1:-TestMeasure}" ./internal/cipher/oauthstore/ -v 2>&1 | grep -E "^M\||^--- |FAIL|panic|^ok|_test.go:[0-9]+:|cannot|undefined"
echo "SWEEP_MEASURE_EXIT ${PIPESTATUS[0]}"
