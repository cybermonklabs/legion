package store

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/internal/sqlparse"
)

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
	{"select lo_truncate64(1, 2), pg_catalog.lo_from_bytea(0, ''::bytea)", Write},
	{"select loread(1, 2), lowrite(1, ''::bytea)", Write},
	{`select pg_catalog."lo_get"(12)`, Write},
	{"select * from public.owner_lock('exclusive', 1, array['owner'], 2.0, 3.0)", Lock},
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
	{"update request_keys set id = search_coverage_issue_refresh('A-1')", Write},
	{"with gone as (delete from request_keys returning id) insert into things select id from gone", Write},
	{"with gone as (delete from request_keys returning id) insert into request_key_steps select id from gone", Bookkeeping},
	{"update request_keys set x = 1; copy things from stdin", Copy},
}

var transactionCommands = []string{
	"BEGIN", "START /* a comment */ TRANSACTION", "COMMIT", "END", "ROLLBACK", "ABORT", "SAVEPOINT s",
	"eNd", "cOmMiT", "sTaRt /* mode */ TrAnSaCtIoN",
	"RELEASE s", "ROLLBACK TO s", "PREPARE TRANSACTION 'x'", "COMMIT PREPARED 'x'", "ROLLBACK PREPARED 'x'",
}

func TestClassOfReadsEachStatementsClass(t *testing.T) {
	t.Parallel()
	for _, row := range statementClassesCorpus {
		if got := ClassOf(row.sql); got != row.want {
			t.Errorf("ClassOf(%q) = %v, want %v", row.sql, got, row.want)
		}
		if _, err := checkedClass(row.sql, nil, false); err != nil {
			t.Errorf("%q was refused: %v", row.sql, err)
		}
	}
	for _, command := range transactionCommands {
		for _, sql := range []string{command, "select 'commit'; " + command + "; select 1"} {
			var refusal *TransactionControlError
			if _, err := checkedClass(sql, nil, false); !errors.As(err, &refusal) {
				t.Errorf("%q: refusal = %v, want *TransactionControlError", sql, err)
			}
		}
	}
	if _, err := checkedClass("prepare statement_name as select 1", nil, false); err != nil {
		t.Errorf("SQL PREPARE without TRANSACTION is not transaction control: %v", err)
	}
}

func TestRoutineBodiesKeepTransactionControlAtTheTopLevel(t *testing.T) {
	t.Parallel()
	for _, row := range statementClassesCorpus {
		if !strings.HasPrefix(strings.ToLower(row.sql), "create") {
			continue
		}
		if got, err := checkedClass(row.sql, nil, false); err != nil || got != Write {
			t.Errorf("routine definition: class = %v, error = %v for %q, want Write and no refusal", got, err, row.sql)
		}
		for _, command := range transactionCommands {
			sql := row.sql + "; /* after the routine */\n" + command + "; select 1"
			var refusal *TransactionControlError
			if _, err := checkedClass(sql, nil, false); !errors.As(err, &refusal) {
				t.Errorf("after routine: refusal = %v for %q, want *TransactionControlError", err, sql)
			} else if strings.Fields(refusal.Command)[0] != strings.Fields(command)[0] {
				t.Errorf("after routine: refused %q, want %q", refusal.Command, command)
			}
		}
	}
}

func TestClassOfAgreesWithLibpgQueryOnEachCase(t *testing.T) {
	t.Parallel()
	refused := []string{
		"select 'unterminated", `select "unterminated`, "select $tag$unterminated", "select 1 /* unterminated", "select (1", "telescope",
	}
	rows := slices.Clone(statementClassesCorpus)
	for _, command := range transactionCommands {
		rows = append(rows, classRow{command, Write})
	}
	for _, row := range append(rows, classRow{"select 1; rollback", Write}) {
		if got := ClassOf(row.sql); got != row.want {
			t.Errorf("ClassOf(%q) = %v, want %v", row.sql, got, row.want)
		}
		got, err := sqlparse.ClassOf(row.sql, MigrationFunctionClass)
		if got != row.want || (err != nil) != slices.Contains(refused, row.sql) {
			t.Errorf("libpg_query class for %q = %v (%v), want %v and a parse error %t", row.sql, got, err, row.want, slices.Contains(refused, row.sql))
		}
	}
}

func TestRecordedClassesAreEachCheckedOnce(t *testing.T) {
	t.Parallel()
	var recorded []recordedStatement
	for range 3 {
		for _, row := range statementClassesCorpus {
			if _, err := sqlparse.ClassOf(row.sql, MigrationFunctionClass); err == nil {
				recorded = append(recorded, recordedStatement{sql: row.sql, normalized: row.sql, class: row.want.String()})
			}
		}
	}
	last := len(recorded) - 1
	every := make([]int, len(recorded))
	for i := range every {
		every[i] = i + 1
	}
	unread := errors.New("the corpus ended early")
	for _, row := range []struct {
		name   string
		change func([]recordedStatement) []recordedStatement
		end    error
		faults []int
		whys   int
	}{
		{name: "each class agrees"},
		{name: "each class is wrong", faults: every, whys: 2, change: func(all []recordedStatement) []recordedStatement {
			for i := range all {
				all[i].normalized, all[i].class = "", Batch.String()
			}
			return all
		}},
		{name: "the last class is wrong", faults: []int{last + 1}, whys: 2, change: func(all []recordedStatement) []recordedStatement {
			all[last] = recordedStatement{sql: "select 'last'", class: Lock.String()}
			return all
		}},
		{name: "the last normalized text has another class", faults: []int{last + 1}, whys: 1, change: func(all []recordedStatement) []recordedStatement {
			all[last] = recordedStatement{sql: "select 'last'", normalized: "lock last_things", class: Read.String()}
			return all
		}},
		{name: "a write that the parser refuses", faults: []int{last + 1}, whys: 1, change: func(all []recordedStatement) []recordedStatement {
			all[last] = recordedStatement{sql: "telescope", class: Write.String()}
			return all
		}},
		{name: "one normalized text with two classes", faults: []int{last + 3}, whys: 1, change: func(all []recordedStatement) []recordedStatement {
			return append(all, recordedStatement{sql: "select 'first'", class: Read.String()}, recordedStatement{sql: "lock t", class: Lock.String()})
		}},
		{name: "an unknown class", faults: []int{1}, whys: 1, change: func(all []recordedStatement) []recordedStatement {
			all[0].normalized, all[0].class = "", "reads"
			return all
		}},
		{name: "no class", faults: []int{1}, whys: 1, change: func(all []recordedStatement) []recordedStatement {
			all[0].normalized, all[0].class = "", ""
			return all
		}},
		{name: "a corpus that cannot be read to its end", end: unread},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			statements := slices.Clone(recorded)
			if row.change != nil {
				statements = row.change(statements)
			}
			for _, workers := range []int{1, classWorkers} {
				rest := statements
				agreement, err := checkRecordedClasses(workers, func() (recordedStatement, error) {
					if len(rest) == 0 {
						return recordedStatement{}, cmp.Or(row.end, io.EOF)
					}
					next := rest[0]
					rest = rest[1:]
					return next, nil
				})
				if !errors.Is(err, row.end) {
					t.Errorf("%d workers: error = %v, want %v", workers, err, row.end)
				}
				if agreement.records != len(statements) || agreement.checked != len(statements) {
					t.Errorf("%d workers: read %d and checked %d of %d statements", workers, agreement.records, agreement.checked, len(statements))
				}
				var faults []int
				for _, fault := range agreement.faults {
					faults = append(faults, fault.record)
					if len(fault.why) != row.whys {
						t.Errorf("%d workers: record %d fails for %q, want %d causes", workers, fault.record, fault.why, row.whys)
					}
				}
				if !slices.Equal(faults, row.faults) {
					t.Errorf("%d workers: faults at %v, want %v: %v", workers, faults, row.faults, agreement.faults)
				}
			}
		})
	}
}

func TestTheClassCacheKeepsItsBound(t *testing.T) {
	t.Parallel()
	cache := classCache{entries: make(map[string]statementClass)}
	for i := range classCacheBound - 1 {
		cache.inspect(fmt.Sprintf("select %d", i))
	}
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			sql := fmt.Sprintf("update things set id = %d", i)
			if got := cache.inspect(sql).Class; got != Write {
				t.Errorf("%q: got %v, want Write", sql, got)
			}
		})
	}
	wg.Wait()
	const overflow = "select * from things for key share"
	for range 2 {
		if got := cache.inspect(overflow).Class; got != Lock {
			t.Errorf("%q: got %v past the cache bound, want Lock", overflow, got)
		}
	}
	if _, cached := cache.entries[overflow]; cached || len(cache.entries) != classCacheBound {
		t.Fatalf("cache past the bound: %d entries, overflow cached: %t", len(cache.entries), cached)
	}
}
