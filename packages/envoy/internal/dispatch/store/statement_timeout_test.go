package store

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestStatementTimeoutSettingWritesWholeMilliseconds(t *testing.T) {
	t.Parallel()
	for bound, want := range map[time.Duration]string{
		15 * time.Second:               "set local statement_timeout = 15000",
		time.Minute:                    "set local statement_timeout = 60000",
		90 * time.Second:               "set local statement_timeout = 90000",
		2*time.Minute + 40*time.Second: "set local statement_timeout = 160000",
		500 * time.Microsecond:         "set local statement_timeout = 1",
		0:                              "set local statement_timeout = 1",
	} {
		if got := StatementTimeoutSetting(bound); got != want {
			t.Errorf("StatementTimeoutSetting(%v) = %q, want %q", bound, got, want)
		}
	}

	t.Run("Postgres takes it", func(t *testing.T) {
		ctx := context.Background()
		tx, err := openTestStore(t).Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		minute := StatementTimeoutSetting(time.Minute)
		if _, err := tx.Exec(ctx, minute); err != nil {
			t.Fatalf("%s: %v", minute, err)
		}
		var held string
		if err := tx.QueryRow(ctx, "show statement_timeout").Scan(&held); err != nil {
			t.Fatalf("show statement_timeout: %v", err)
		}
		if held != "1min" {
			t.Errorf("after %s the transaction holds statement_timeout %q, want 1min", minute, held)
		}
		under := StatementTimeoutSetting(500 * time.Microsecond)
		if _, err := tx.Exec(ctx, under); err != nil {
			t.Errorf("%s: %v", under, err)
		}
	})
}

func TestMayDependOnRelationRecognizesOnlyKnownSafeLockSQL(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		sql     string
		depends bool
	}{
		{`select pg_catalog.pg_advisory_lock($1)`, false},
		{`select pg_catalog.pg_advisory_lock(pg_catalog.hashtext($1))`, false},
		{`select pg_catalog.pg_advisory_lock(` + graphQLSlotSQLKey + `)`, false},
		{`select pg_catalog.pg_advisory_xact_lock($1)`, false},
		{OwnerLockStatement, false},
		{ownersLock, false},
		{ownerLock, false},
		{ownersLockShared, false},
		{ownersTryLock, false},
		{`select pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtextextended(
			'pull-request-link-read:' OPERATOR(pg_catalog.||) pg_catalog.lower($1)
				OPERATOR(pg_catalog.||) '#' OPERATOR(pg_catalog.||) number::pg_catalog.text, 0))
			from (values ($2::pg_catalog.int8)) pr(number)`, false},
		{`select pg_catalog.pg_advisory_xact_lock(key)
			from (select distinct pg_catalog.hashtextextended(
				'pull-request-link-read:' OPERATOR(pg_catalog.||) pg_catalog.lower($1)
					OPERATOR(pg_catalog.||) '#' OPERATOR(pg_catalog.||) number::pg_catalog.text, 0) as key
				from pg_catalog.unnest($2::pg_catalog.int8[]) as pr(number) order by key offset 0) keys`, false},
		{`select pg_catalog.pg_advisory_xact_lock(key)
			from (select distinct pg_catalog.hashtextextended(
				'pull-request-link-read:' OPERATOR(pg_catalog.||) pg_catalog.lower(pr.repo)
					OPERATOR(pg_catalog.||) '#' OPERATOR(pg_catalog.||) number::pg_catalog.text, 0) as key
				from rows from (pg_catalog.unnest($1::pg_catalog.text[]),
					pg_catalog.unnest($2::pg_catalog.int8[])) as pr(repo, number)
				order by key offset 0) keys`, false},
		{`perform pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext($1))`, false},
		{`select pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext(pg_catalog.btrim($1)))`, false},
		{`select pg_catalog.count(pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('owner'),
			pg_catalog.hashtext(lost.login))) from (
				select distinct tied.login from pg_catalog.unnest($1::pg_catalog.text[]) as tied(login)
				order by tied.login offset 0) as lost`, false},
		{`SeLeCt 'from t', $$join t$$, E'from t', U&'join t' /* from t /* join t */ */ -- from t
			`, false},
		{`select 1 from public.owner_lock('exclusive', $1, $2::pg_catalog.text[], 0, 0) as owner_lock`, false},
		{`select 1 from "public"."owner_lock"('exclusive', $1, $2::pg_catalog.text[], 0, 0)`, false},
		{`select 1 from public.owner_lock('exclusive', $1, $2::custom_type[], 0, 0)`, true},
		{`select 1 from public.owner_lock('exclusive', $1, $2::pg_catalog.text[], unknown_window(), 0)`, true},
		{`select 1 from other.owner_lock('exclusive', $1, $2::pg_catalog.text[], 0, 0)`, true},
		{`SeLeCt PG_CATALOG.PG_ADVISORY_LOCK(PG_CATALOG.HASHTEXT($1))`, false},
		{`select 1 from pg_catalog.unnest($1::pg_catalog.text[]) u`, false},
		{`select 1 from rows from (pg_catalog.unnest($1::pg_catalog.text[]),
			pg_catalog.unnest($2::pg_catalog.int8[])) as u(repo, number)`, false},
		{`select 1 from unnest($1) u, generate_series(1, 2) g`, true},
		{`select 1 from unnest($1) u join generate_series(1, 2) g on true`, true},
		{`select (select 1 from unnest($1)) where exists (select 1 from (values (1)) v(n))`, true},
		{`select 1 from unnest(array(select n from generate_series(1, 2) n))`, true},
		{`select 1 from (values (1), (2)) as "join"(n); -- from t`, false},
		{`select 'it''s from t'`, false},
		{`select n, count(*) from generate_series(1, 2) n group by n, n order by n, n`, true},
		{`select 1 from lateral (select 1 from unnest($1)) s`, true},
		{`select pg_catalog.pg_advisory_lock($1), pg_catalog.pg_advisory_lock($2)`, false},
		{`select pg_catalog.pg_advisory_lock(k) from unknown_lock_keys()`, true},
		{`select pg_catalog.pg_advisory_lock(unknown_lock_key())`, true},
		{`select pg_catalog.pg_advisory_lock(k) from public.unknown_lock_keys()`, true},
		{`select pg_catalog.pg_advisory_lock(k) from pg_catalog.unknown_lock_keys()`, true},
		{`select pg_catalog.pg_advisory_lock(k) from pg_catalog.jsonb_populate_record(NULL::t, '{"k":1}')`, true},
		{`select pg_catalog.pg_advisory_lock((ROW(1)::t).k)`, true},
		{`select pg_catalog.pg_advisory_lock(($1::t).k)`, true},
		{`select pg_catalog.pg_advisory_lock($1::custom_key_type)`, true},
		{`select pg_catalog.pg_advisory_lock(k) from pg_catalog.unnest($1::t[]) k`, true},
		{`select pg_catalog.pg_advisory_lock(k) from pg_catalog.unnest($1) k`, true},
		{`select pg_catalog.pg_advisory_lock(t.k) from (values (1)) v("offset")
			join (values (1)) w(n) on v.offset = w.n, t`, true},
		{`select pg_catalog.pg_advisory_lock(t.k) from (values (1)) v("limit")
			join (values (1)) w(n) on v.limit = w.n, t`, true},
		{`select pg_catalog.pg_advisory_lock(t.k) from (values (1)) v("order")
			join (values (1)) w(n) on v.order = w.n, t`, true},
		{`select pg_catalog.pg_advisory_lock($1::public.bigint)`, true},
		{`select pg_catalog.pg_advisory_lock($1::"BIGINT")`, true},
		{`select pg_catalog.pg_advisory_lock($1::pg_catalog.int8)`, false},
		{`select "pg_catalog"."pg_advisory_lock"($1)`, false},
		{`select pg_catalog."PG_ADVISORY_LOCK"($1)`, true},
		{`select public.pg_advisory_lock($1)`, true},
		{`select pg_advisory_lock($1)`, true},
		{`select pg_catalog.pg_advisory_lock(hashtext($1))`, true},
		{`select pg_catalog.pg_advisory_lock($1::text::bigint)`, true},
		{`select pg_catalog.pg_advisory_lock($1::int8)`, true},
		{`select pg_catalog.pg_advisory_lock($1::"bigint")`, true},
		{`select pg_catalog.pg_advisory_lock(pg_catalog.hashtext('key:' || $1))`, true},
		{`select pg_catalog.pg_advisory_lock(pg_catalog.hashtext('key:' OPERATOR(public.||) $1))`, true},
		{`select 1 from unnest($1::pg_catalog.text[]) u`, true},
		{`select 1 from public.unnest($1::pg_catalog.text[]) u`, true},
		{`select pg_catalog.pg_advisory_lock(pg_catalog.hashtext(($1::pg_catalog.text) OPERATOR(pg_catalog.||) $2))`, false},
		{`select pg_catalog.pg_advisory_lock(1) U&"alias"`, true},
		{`select pg_catalog.count(*)`, true},
		{`select count(pg_catalog.pg_advisory_xact_lock(1))`, true},
		{`select 1 from rows from (pg_catalog.unnest($1::custom_type[])) r`, true},
		{`select 1 from pg_catalog.unnest($1::pg_catalog.text[], $2::pg_catalog.int8[]) r`, true},
		{`select pg_catalog.pg_advisory_lock(` + strings.Repeat("(", 17) + `1` + strings.Repeat(")", 17) + `)`, true},
		{`select ` + strings.Repeat(`1, `, 256) + `1`, true},
		{`select 1 from t where id = $1 for update`, true},
		{`table t for update`, true},
		{`lock table t`, true},
		{`update t set n = 1`, true},
		{`insert into t values (1)`, true},
		{`merge into t using u on true when matched then delete`, true},
		{`delete from t`, true},
		{`select 1 from unnest($1) u join t on true`, true},
		{`select 1 from (select id from t) s for update`, true},
		{`select 1 from unnest($1) u, t`, true},
		{`with c as (select id from t) select * from c`, true},
		{`select (select id from t)`, true},
		{`select 1 where exists (select id from t)`, true},
		{`select 1 from unnest(array(select id from t))`, true},
		{`select pg_advisory_xact_lock(k) from unnest(array(select id from t)) u(k)`, true},
		{`select 1 from (values ((select id from t))) v(n)`, true},
		{`select 1 from unnest($1) u join unnest($2) v on true, t`, true},
		{`select 1 from "join"`, true},
		{`select 1 from U&"t"`, true},
		{`select 1 from only(t)`, true},
		{`select 1 from (table t) s`, true},
		{`select 1 from (unnest($1)) u`, true},
		{`select 1 into t`, true},
		{`select 1 union table t`, true},
		{`select 1; select 1 from t`, true},
		{`select 'unfinished`, true},
		{`select $$unfinished`, true},
		{`select /* unfinished`, true},
		{`select $1junk`, true},
		{`select (1`, true},
		{`select 1)`, true},
		{`select 1 from`, true},
		{`select 1 from public.`, true},
		{`select 1 from unnest($1),`, true},
		{`select 1 from unnest($1) as`, true},
		{`select 1 from unnest($1) alias extra`, true},
		{`select (delete from t)`, true},
		{`select (update t set n = 1)`, true},
		{`select (with c as (select id from t) select 1)`, true},
		{`select 1 from (select) s`, true},
		{`select 1 from (values) v`, true},
		{`select`, true},
		{`select (select)`, true},
		{`select 1 where exists (select)`, true},
		{`select '\'`, true},
		{`"select" pg_advisory_lock($1)`, true},
		{``, true},
		{`-- select 1`, true},
	} {
		if got := mayDependOnRelation(row.sql); got != row.depends {
			t.Errorf("mayDependOnRelation(%q) = %t, want %t", row.sql, got, row.depends)
		}
	}
}
