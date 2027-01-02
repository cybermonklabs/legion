package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/internal/sqlclass"
	"github.com/sjawhar/envoy/internal/dispatch/store/internal/sqlparse"
)

// ClassOf is what sql does to rows, read from its text alone. A text of several statements has the
// class of the one that does the most, and a text that the reader cannot read is a Write.
func ClassOf(sql string) Class {
	return sqlclass.Inspect(sql, MigrationFunctionClass).SentClass()
}

type classRow struct {
	sql  string
	want Class
}

var statementClassesCorpus = []classRow{
	{"select 1", Read},
	{"(select 1) union (select 2)", Read},
	{"values (1), (2)", Read},
	{"show transaction_read_only", Read},
	{"set statement_timeout = '5s'", Read},
	{"set local statement_timeout = '5s'", Read},
	{"set local transaction_read_only = off", Read},
	{"set role dispatch_reader", Read},
	{"reset statement_timeout", Read},
	{"set constraints all immediate", Write},
	{"set constraints some_fk deferred", Write},
	{"select nextval('seq'), set_config('statement_timeout', '5s', false), pg_notify('chan', '')", Read},
	{"select 'update things set stopped = true', \"delete\" from t", Read},
	{`select E'quote\'; truncate things;'`, Read},
	{"select $tag$delete from t; commit; 'unterminated and ( $tag$", Read},
	{"-- DELETE FROM nowhere\nselect 1 /* INSERT INTO somewhere /* or something */ */", Read},
	{"select 1 as \"lo_truncate64\"", Read},
	{"with lo_truncate64(x) as (values (1)) select x from lo_truncate64", Read},
	{"select 1 as into", Read},
	{"select t.into from t", Read},
	{"select 1 into made", Write},
	{"select t.as into made from t", Write},
	{"select 1 as as into made", Write},
	{"select 1 a\u017f into made", Write},
	{"select 1 as as, 2 as into", Read},
	{"select id INTO TEMP TABLE made from things where id = $1", Write},
	{"select id into unlogged public.made from things for update", Write},
	{"with picked as (select 1 as id) select id into made from picked", Write},
	{"select 1 into made union select 2", Write},
	{"(select 1 into made) union all (select 2)", Write},
	{"insert into things values ($1) returning id", Write},
	{"update public.things as t set id = 2 returning t.id", Write},
	{"delete from things where id = $1", Write},
	{"merge into things using changes on (things.id = changes.id) when matched then delete", Write},
	{"truncate table things", Write},
	{"with gone as (delete from things returning id) select * from gone", Write},
	{"with outer_cte as (with inner_cte as (insert into things values (1) returning id) select * from inner_cte) select * from outer_cte", Write},
	{"with recursive items(n) as (values (1) union all select n + 1 from items where n < 3) search depth first by n set seq cycle n set visited using path select * from items", Read},
	{"select search_coverage_issue_refresh('A-1')", Write},
	{"select public.search_coverage_issue_refresh('A-1')", Write},
	{`select public."search_coverage_issue_refresh"('A-1')`, Write},
	{"select coalesce(public.embeddings_enqueue('kind', 'id', 'text'), null)", Write},
	{"select items[1:search_coverage_issue_refresh('A-1')] from t", Write},
	{"select id::lo_type(3) from t", Read},
	{"select (t).search_coverage_issue_refresh, t.owner_lock from t", Write},
	{`select (t.row)[1]."owner_lock" from t`, Lock},
	{"select t.owner_lock from t", Lock},
	{"select owner_lock, t.id from t", Read},
	{"select lo_truncate64(1, 2), pg_catalog.lo_from_bytea(0, ''::bytea)", Write},
	{"select loread(1, 2), lowrite(1, ''::bytea)", Write},
	{`select pg_catalog."lo_get"(12)`, Write},
	{"select * from public.owner_lock('exclusive', 1, array['owner'], 2.0, 3.0)", Lock},
	{ownerKeysWait, Lock},
	{ownerKeysTry, Lock},
	{fmt.Sprintf(advisorystore.AdvisoryLine, "wanted.key", "hashtextextended(listed.arg, 0)"), Lock},
	{"select $1::text where pg_try_advisory_xact_lock(hashtext('turn'), 0)", Lock},
	{"select * from t for update nowait", Lock},
	{"select * from t for no key update", Lock},
	{"select * from t for share skip locked", Lock},
	{"select * from t for key share of t", Lock},
	{"with t as (select * from things for share) select * from t", Lock},
	{"lock table t in share mode", Lock},
	{"lock t", Lock},
	{"select pg_advisory_xact_lock(1)", Lock},
	{"select pg_try_advisory_lock_shared(1, 2), pg_advisory_xact_lock_shared(1)", Lock},
	{"select pg_advisory_lock(1), pg_try_advisory_xact_lock(1)", Lock},
	{"copy things (id) from stdin", Copy},
	{"copy (select id from things) to stdout", Write},
	{"call a_procedure()", Write},
	{"do $tag$ begin perform 1; end $tag$", Write},
	{"create function f() returns void language sql as $body$ delete from things $body$", Write},
	{"create function f() returns int language sql begin atomic select 1; end", Write},
	{"create function pg_temp.session_content_visible(session_id text, viewer jsonb) returns boolean language sql stable cost 0.0001 begin atomic select coalesce(($2->>'open')::boolean, false); end", Write},
	{"create or replace function f() returns int language sql begin atomic select case when true then case when false then 1 else 2 end else 3 end; end;", Write},
	{"create procedure p() language sql begin atomic select 1; select 2; end", Write},
	{"create or replace procedure p() language sql begin atomic end", Write},
	{"CrEaTe /* header */ Or RePlAcE PrOcEdUrE p() BeGiN -- body\n AtOmIc select 'end; commit', $body$case; end; rollback$body$, \"case\", item.case as end from item; /* ; end */ select 2; EnD;", Write},
	{"create function f() returns void language sql as $body$ begin atomic select 1; end $body$", Write},
	{"create view v as select begin atomic from item", Write},
	{"alter table things add column n int", Write},
	{"select 'unterminated", Write},
	{`select "unterminated`, Write},
	{"select $tag$unterminated", Write},
	{"select 1 /* unterminated", Write},
	{"select (1", Write},
	{"telescope", Write},
	{"select 1; select * from t for share", Lock},
	{"select pg_advisory_lock(1); copy things from stdin", Copy},
	{"copy things from stdin; update things set id = 1", Write},
	{"; -- delimiter and comment only", Read},
	{"insert into public.request_keys values (1) returning id", Bookkeeping},
	{`update only ("public"."request_key_steps") as s set moved = true`, Bookkeeping},
	{"delete from doc_conditional_edit_queue where id = 1", Bookkeeping},
	{"merge into request_keys using inputs on (request_keys.id = inputs.id) when matched then delete", Bookkeeping},
	{"truncate only request_keys, public.request_key_steps", Bookkeeping},
	{"truncate request_keys, things", Write},
	{"insert into archive.request_keys values (1)", Write},
	{"delete from dispatch.public.request_keys", Write},
	{`update "Public".request_keys set moved = true`, Write},
	{"update request_keys set id = search_coverage_issue_refresh('A-1')", Write},
	{"with gone as (delete from request_keys returning id) insert into things select id from gone", Write},
	{"with gone as (delete from request_keys returning id) insert into request_key_steps select id from gone", Bookkeeping},
	{"with gone as (delete from request_invocation_steps returning id) insert into request_invocations select id from gone", Bookkeeping},
	{"update request_keys set x = 1; copy things from stdin", Copy},
	{"begin", Write},
	{"select 'commit'; rollback to savepoint s; select 1", Write},
}

func TestClassOfReadsEachStatementsClass(t *testing.T) {
	t.Parallel()
	refused := []string{
		"select 'unterminated", `select "unterminated`, "select $tag$unterminated", "select 1 /* unterminated", "select (1", "telescope",
	}
	for _, row := range statementClassesCorpus {
		if got := ClassOf(row.sql); got != row.want {
			t.Errorf("ClassOf(%q) = %v, want %v", row.sql, got, row.want)
		}
		got, err := sqlparse.ClassOf(row.sql, MigrationFunctionClass)
		if got != row.want || (err != nil) != slices.Contains(refused, row.sql) {
			t.Errorf("libpg_query class for %q = %v (%v), want %v and a parse error %t", row.sql, got, err, row.want, slices.Contains(refused, row.sql))
		}
	}
}

func TestTransactionControlIsFoundAtTheTopLevelOfAText(t *testing.T) {
	t.Parallel()
	controlOf := func(sql string) string { return statementClasses.of(sql).control }
	commands := []string{
		"BEGIN", "START /* a comment */ TRANSACTION", "COMMIT", "END", "ROLLBACK", "ABORT", "SAVEPOINT s", "eNd",
		"RELEASE s", "ROLLBACK TO s", "PREPARE TRANSACTION 'x'", "COMMIT PREPARED 'x'", "ROLLBACK PREPARED 'x'",
	}
	for _, row := range statementClassesCorpus {
		if row.sql == "begin" || strings.Contains(row.sql, "; rollback to savepoint") {
			continue
		}
		if control := controlOf(row.sql); control != "" {
			t.Errorf("%q holds the command %q, want none", row.sql, control)
		}
		if !strings.HasPrefix(strings.ToLower(row.sql), "create") {
			continue
		}
		for _, command := range commands {
			sql := row.sql + "; /* after the routine */\n" + command + "; select 1"
			if control := controlOf(sql); control == "" || !strings.EqualFold(strings.Fields(control)[0], strings.Fields(command)[0]) {
				t.Errorf("%q holds the command %q, want %q", sql, control, command)
			}
		}
	}
	for _, command := range commands {
		if controlOf(command) == "" || controlOf("select 'commit'; "+command+"; select 1") == "" {
			t.Errorf("%q is not read as a command of a transaction", command)
		}
	}
	if control := controlOf("prepare transaction_name as select 1"); control != "" {
		t.Errorf("a PREPARE of a statement holds the command %q, want none", control)
	}
}
