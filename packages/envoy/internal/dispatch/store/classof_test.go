package store

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/internal/sqlclass"
	pgquery "github.com/wasilibs/go-pgquery/parser"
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
	{"select nextval('seq'), set_config('statement_timeout', '5s', false), pg_notify('chan', '')", Read},
	{"select 'update things set stopped = true', \"delete\" from t", Read},
	{`select E'quote\'; truncate things;'`, Read},
	{"select $tag$delete from t; commit; 'unterminated and ( $tag$", Read},
	{"-- DELETE FROM nowhere\nselect 1 /* INSERT INTO somewhere /* or something */ */", Read},
	{"select 1 as \"lo_truncate64\"", Read},
	{"with lo_truncate64(x) as (values (1)) select x from lo_truncate64", Read},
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
	"RELEASE s", "ROLLBACK TO s", "PREPARE TRANSACTION 'x'", "COMMIT PREPARED 'x'", "ROLLBACK PREPARED 'x'",
}

func TestClassOfReadsEachStatementsClass(t *testing.T) {
	for _, row := range statementClassesCorpus {
		if got := ClassOf(row.sql); got != row.want {
			t.Errorf("ClassOf(%q) = %v, want %v", row.sql, got, row.want)
		}
		if err := RefuseTransactionControl(row.sql); err != nil {
			t.Errorf("%q was refused: %v", row.sql, err)
		}
	}
	for _, command := range transactionCommands {
		for _, sql := range []string{command, "select 'commit'; " + command + "; select 1"} {
			var refusal *TransactionControlError
			if err := RefuseTransactionControl(sql); !errors.As(err, &refusal) {
				t.Errorf("%q: refusal = %v, want *TransactionControlError", sql, err)
			}
		}
	}
	if err := RefuseTransactionControl("prepare statement_name as select 1"); err != nil {
		t.Errorf("SQL PREPARE without TRANSACTION is not transaction control: %v", err)
	}
}

func TestClassOfAgreesWithLibpgQuery(t *testing.T) {
	check := func(row classRow) {
		t.Helper()
		if got := ClassOf(row.sql); got != row.want {
			t.Errorf("ClassOf(%q) = %v, want %v", row.sql, got, row.want)
		}
		got, err := parsedClass(row.sql)
		if got != row.want {
			t.Errorf("libpg_query class for %q = %v (%v), want %v", row.sql, got, err, row.want)
		}
	}
	for _, row := range statementClassesCorpus {
		check(row)
	}
	for _, command := range transactionCommands {
		check(classRow{command, Write})
	}
	check(classRow{"select 1; rollback", Write})

	const corpus = "testdata/classof_sent.tsv"
	file, err := os.Open(corpus)
	if errors.Is(err, os.ErrNotExist) {
		return // W2 captures the statements that the server actually sends.
	}
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	r := csv.NewReader(file)
	r.Comma, r.Comment = '\t', '#'
	header, err := r.Read()
	if err != nil {
		t.Fatalf("%s header: %v", corpus, err)
	}
	textCol, classCol := slices.Index(header, "text"), slices.Index(header, "class")
	if textCol < 0 || classCol < 0 {
		t.Fatalf("%s needs text and class columns, got %q", corpus, header)
	}
	for {
		record, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("%s record %q: %v", corpus, record, err)
		}
		sql, written := record[textCol], record[classCol]
		matched := false
		for _, class := range []Class{Read, Lock, Write, Copy, Batch, Bookkeeping} {
			if written == class.String() {
				check(classRow{sql, class})
				matched = true
				break
			}
		}
		if !matched {
			t.Errorf("%s: %q has no recognized written class: %q", corpus, sql, written)
		}
	}
}

// parsedClass reads the parse tree, not the statement's spelling or ClassOf's token rules.
func parsedClass(sql string) (Class, error) {
	parsed, err := pgquery.ParseToJSON(sql)
	if err != nil {
		return Write, err
	}
	var tree struct {
		Stmts []struct{ Stmt map[string]any }
	}
	if err := json.Unmarshal([]byte(parsed), &tree); err != nil {
		return Batch, fmt.Errorf("decode parse tree: %w", err)
	}
	var p parsedEffects
	for _, stmt := range tree.Stmts {
		p.statement(stmt.Stmt)
	}
	switch {
	case p.write:
		return Write, nil
	case p.copy:
		return Copy, nil
	case p.bookkeeping:
		return Bookkeeping, nil
	case p.lock:
		return Lock, nil
	default:
		return Read, nil
	}
}

type parsedEffects struct{ write, copy, bookkeeping, lock bool }

func (p *parsedEffects) statement(stmt map[string]any) {
	for kind, payload := range stmt {
		fields, _ := payload.(map[string]any)
		switch kind {
		case "InsertStmt", "UpdateStmt", "DeleteStmt", "MergeStmt":
			p.target(fields["relation"])
		case "TruncateStmt":
			for _, relation := range fields["relations"].([]any) {
				p.target(relation.(map[string]any)["RangeVar"])
			}
		case "CopyStmt":
			from, _ := fields["is_from"].(bool)
			p.copy = p.copy || from
			p.write = p.write || !from
		case "LockStmt":
			p.lock = true
		case "SelectStmt", "VariableShowStmt", "VariableSetStmt":
		default:
			p.write = true
		}
		p.walk(payload)
	}
}

func (p *parsedEffects) target(node any) {
	relation, _ := node.(map[string]any)
	name, _ := relation["relname"].(string)
	if sqlclass.IsBookkeepingTable(name) {
		p.bookkeeping = true
	} else {
		p.write = true
	}
}

func (p *parsedEffects) walk(node any) {
	switch n := node.(type) {
	case []any:
		for _, child := range n {
			p.walk(child)
		}
	case map[string]any:
		for kind, child := range n {
			switch kind {
			case "CommonTableExpr":
				fields := child.(map[string]any)
				p.statement(fields["ctequery"].(map[string]any))
				continue
			case "LockingClause":
				p.lock = true
			case "FuncCall":
				fields := child.(map[string]any)
				names := fields["funcname"].([]any)
				last := names[len(names)-1].(map[string]any)["String"].(map[string]any)["sval"].(string)
				switch sqlclass.Call(last, migrationFunctionClass) {
				case Write:
					p.write = true
				case Lock:
					p.lock = true
				}
			}
			p.walk(child)
		}
	}
}

func TestTheClassCacheKeepsItsBound(t *testing.T) {
	cache := classCache{entries: make(map[string]sqlclass.Result)}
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
