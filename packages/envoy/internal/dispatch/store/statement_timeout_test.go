package store

import (
	"context"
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

func TestNamesARelationRecognizesOnlyRelationFreeSelects(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		sql   string
		names bool
	}{
		{`select pg_advisory_lock($1)`, false},
		{`select pg_advisory_lock(hashtext($1))`, false},
		{`select pg_advisory_lock(hashtextextended('dispatch/github/graphql:' || $1::bigint::text || ':' || $2::boolean::text, 0))`, false},
		{`select pg_advisory_xact_lock($1)`, false},
		{OwnerLockStatement, false},
		{ownersLock, false},
		{`select pg_advisory_xact_lock(hashtextextended('pull-request-link-read:' || lower($1) || '#' || number::text, 0))
			from (values ($2::bigint)) pr(number)`, false},
		{`select pg_advisory_xact_lock(key)
			from (select distinct hashtextextended('pull-request-link-read:' || lower($1) || '#' || number::text, 0) as key
				from unnest($2::bigint[]) as pr(number) order by key offset 0) keys`, false},
		{`perform pg_advisory_xact_lock(hashtext($1))`, false},
		{`SeLeCt 'from t', $$join t$$, E'from t', U&'join t' /* from t /* join t */ */ -- from t
			`, false},
		{`select 1 from public.owner_lock('exclusive', $1, $2::text[], 0, 0) as owner_lock`, false},
		{`select 1 from "public"."owner_lock"('exclusive', $1, $2::text[], 0, 0)`, false},
		{`select 1 from unnest($1) u, generate_series(1, 2) g`, false},
		{`select 1 from unnest($1) u join generate_series(1, 2) g on true`, false},
		{`select (select 1 from unnest($1)) where exists (select 1 from (values (1)) v(n))`, false},
		{`select 1 from unnest(array(select n from generate_series(1, 2) n))`, false},
		{`select 1 from (values (1), (2)) as "join"(n); -- from t`, false},
		{`select 'it''s from t'`, false},
		{`select n, count(*) from generate_series(1, 2) n group by n, n order by n, n`, false},
		{`select 1 from lateral (select 1 from unnest($1)) s`, false},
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
		if got := namesARelation(row.sql); got != row.names {
			t.Errorf("namesARelation(%q) = %t, want %t", row.sql, got, row.names)
		}
	}
}
