package pgmigrate

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func lockReaderCatalog(t *testing.T) *pgx.Conn {
	t.Helper()
	dsn := os.Getenv("DISPATCH_TEST_DATABASE_URL")
	if dsn == "" {
		dsn = os.Getenv("LEGION_TEST_PG_DSN")
	}
	if dsn == "" {
		t.Skip("set DISPATCH_TEST_DATABASE_URL or LEGION_TEST_PG_DSN to an isolated PostgreSQL 18 test server")
	}
	return connect(t, context.Background(), testdb.DatabaseOn(t, dsn, "", "lock_readers"))
}

func TestStatementLocksBoundsEachStatementByTheLastSetBeforeIt(t *testing.T) {
	t.Parallel()
	conn := lockReaderCatalog(t)
	ctx := context.Background()
	if _, err := conn.Exec(ctx, `create table things(id int); create function configured() returns void language sql set lock_timeout = '0' as $$ select 1 $$`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `create function changes_timeout() returns void language sql as $$ select set_config('lock_timeout','0',true) $$; create function plpgsql_changes_timeout() returns void language plpgsql as $$ begin set local lock_timeout = '0'; end $$`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, before string
		known        bool
		bound        time.Duration
	}{
		{"runner_default", "", true, LockTimeout},
		{"local_500", "set local lock_timeout = '500ms';", true, 500 * time.Millisecond},
		{"session_600", "set session lock_timeout = '600ms';", true, 600 * time.Millisecond},
		{"zero", "set lock_timeout = 0;", true, 0},
		{"set_config_unknown", "select set_config('lock_timeout', '500ms', true);", false, 0},
		{"reset", "reset lock_timeout;", false, 0},
		{"reset_all", "reset all;", false, 0},
		{"default", "set lock_timeout = default;", false, 0},
		{"discard", "discard all;", false, 0},
		{"do_set", "do $$ begin set local lock_timeout = '600ms'; end $$;", false, 0},
		{"dynamic_execute", "do $$ begin execute 'select 1'; end $$;", false, 0},
		{"function_configuration", "select configured();", false, 0},
		{"called_sql_set", "select changes_timeout();", false, 0},
		{"called_plpgsql_set", "select plpgsql_changes_timeout();", false, 0},
		{"explicit_set_restores_known", "reset lock_timeout; select set_config('lock_timeout','0',true); set local lock_timeout = '500ms';", true, 500 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statements, err := StatementLocks(ctx, conn, tc.before+"alter table things add column note text", LockTimeout)
			if err != nil {
				t.Fatal(err)
			}
			s, request, ok := MatchStatementLock(statements, "things", "AccessExclusiveLock")
			if !ok {
				t.Fatal("no things AccessExclusiveLock request")
			}
			if request.Timeout.Known != tc.known || request.Timeout.Duration != tc.bound {
				t.Errorf("%s: timeout = %+v, want known=%v duration=%v", s.Text, request.Timeout, tc.known, tc.bound)
			}
			if !tc.known && request.Timeout.Reason == "" {
				t.Error("unknown bound has no reason")
			}
		})
	}
	t.Run("dynamic_then_explicit_set_restores_known", func(t *testing.T) {
		statements, err := StatementLocks(ctx, conn, `do $$ begin execute 'select 1'; end $$; set local lock_timeout='500ms'; alter table things add column note text`, LockTimeout)
		if err != nil {
			t.Fatal(err)
		}
		last := statements[len(statements)-1]
		if !last.Timeout.Known || last.Timeout.Duration != 500*time.Millisecond {
			t.Errorf("last statement bound = %+v", last.Timeout)
		}
		for _, request := range last.Requests {
			if !request.Timeout.Known || request.Timeout.Duration != 500*time.Millisecond {
				t.Errorf("restored request = %+v", request)
			}
		}
	})
}

func TestStatementLocksMatchesRelationAndMode(t *testing.T) {
	t.Parallel()
	conn := lockReaderCatalog(t)
	ctx := context.Background()
	_, err := conn.Exec(ctx, `create table a(id int primary key); create table b(id int references a on delete cascade); create index a_idx on a(id); create function fill_b() returns trigger language plpgsql as $$ begin insert into b values (new.id); return new; end $$; create trigger fill_b after insert on a for each row execute function fill_b()`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, "create view a_view as select * from a"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `create table update_parent(id int primary key);
		create table update_cascade(id int references update_parent on delete no action on update cascade);
		create table update_default(id int default 0 references update_parent on delete no action on update set default);
		create table update_noaction(id int references update_parent on delete cascade on update no action);
		create table update_null(id int references update_parent on delete no action on update set null)`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sql, relation, mode, text string
		writes, rowLocks                []string
	}{
		{"select_then_set_then_alter", "select * from a; set local lock_timeout = '500ms'; alter table a add column x int", "a", "AccessExclusiveLock", "alter table", nil, nil},
		{"drop_index", "drop index a_idx", "a", "AccessExclusiveLock", "drop index", nil, nil},
		{"concurrent_index", "create index concurrently other_idx on a(id)", "a", "ShareUpdateExclusiveLock", "create index", nil, nil},
		{"alter_index", "alter index a_idx rename to renamed_idx", "a", "ShareUpdateExclusiveLock", "alter index", nil, nil},
		{"foreign_key_ddl", "alter table b add constraint another_fk foreign key(id) references a(id)", "b", "ShareRowExclusiveLock", "alter table", nil, nil},
		{"trigger", "insert into a values(1)", "b", "RowExclusiveLock", "insert into", []string{"a", "b"}, nil},
		{"foreign_key", "insert into b values(1)", "a", "RowShareLock", "insert into", []string{"b"}, []string{"a"}},
		{"foreign_key_cascade", "delete from a", "b", "RowExclusiveLock", "delete from", []string{"a", "b"}, nil},
		{"foreign_key_update_cascade", "update update_parent set id=2", "update_cascade", "RowExclusiveLock", "update", []string{"update_cascade", "update_default", "update_null", "update_parent"}, nil},
		{"foreign_key_update_default", "update update_parent set id=2", "update_default", "RowExclusiveLock", "update", []string{"update_cascade", "update_default", "update_null", "update_parent"}, nil},
		{"foreign_key_update_noaction", "update update_parent set id=2", "update_noaction", "RowShareLock", "update", []string{"update_cascade", "update_default", "update_null", "update_parent"}, nil},
		{"foreign_key_update_null", "update update_parent set id=2", "update_null", "RowExclusiveLock", "update", []string{"update_cascade", "update_default", "update_null", "update_parent"}, nil},
		{"insert_select", "insert into b select id from a", "a", "AccessShareLock", "insert into", []string{"b"}, []string{"a"}},
		{"copy_from", `copy "a" ( "id" ) from stdin binary;`, "b", "RowExclusiveLock", "copy", []string{"a", "b"}, nil},
		{"copy_to", "copy a to stdout", "a", "AccessShareLock", "copy", []string{}, nil},
		{"row_locks", "select * from a join b using(id) for update of a for share of b", "a", "RowShareLock", "select", nil, []string{"a", "b"}},
		{"aliased_row_lock", "select * from a as target for update of target", "a", "RowShareLock", "select", nil, []string{"a"}},
		{"pending_index", "create index pending_idx on a(id); drop index pending_idx", "a", "AccessExclusiveLock", "drop index", nil, nil},
		{"write_through_view", "update a_view set id=2", "a", "RowExclusiveLock", "update", []string{"a", "a_view"}, nil},
		{"row_lock_through_view", "select * from a_view for share", "a", "RowShareLock", "select", nil, []string{"a", "a_view"}},
		{"lock_table", "lock table a, b in share row exclusive mode", "b", "ShareRowExclusiveLock", "lock table", nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statements, err := StatementLocks(ctx, conn, tc.sql, LockTimeout)
			if err != nil {
				t.Fatal(err)
			}
			s, request, ok := MatchStatementLock(statements, tc.relation, tc.mode)
			if !ok || !strings.Contains(s.Text, tc.text) {
				t.Fatalf("match = %+v, %+v, %v", s, request, ok)
			}
			if len(s.Reasons) != 0 {
				t.Errorf("resolved SQL selected a fallback: %v", s.Reasons)
			}
			if tc.name == "select_then_set_then_alter" && request.Timeout.Duration != 500*time.Millisecond {
				t.Errorf("ALTER bound = %+v", request.Timeout)
			}
			if tc.writes != nil && !slices.Equal(s.Writes, tc.writes) {
				t.Errorf("writes = %v, want %v", s.Writes, tc.writes)
			}
			if tc.rowLocks != nil && !slices.Equal(s.RowLocks, tc.rowLocks) {
				t.Errorf("row locks = %v, want %v", s.RowLocks, tc.rowLocks)
			}
		})
	}
	t.Run("created_relations", func(t *testing.T) {
		statements, err := StatementLocks(ctx, conn, "create table fresh(id int); alter table fresh add column x int; alter table a add column x int", LockTimeout)
		if err != nil {
			t.Fatal(err)
		}
		_, fresh, ok := MatchStatementLock(statements, "fresh", "AccessExclusiveLock")
		if !ok || !fresh.Created {
			t.Fatalf("new relation = %+v, found=%v", fresh, ok)
		}
		_, existing, ok := MatchStatementLock(statements, "a", "AccessExclusiveLock")
		if !ok || existing.Created {
			t.Fatalf("existing relation = %+v, found=%v", existing, ok)
		}
	})
	t.Run("unexplained_mode_is_unknown", func(t *testing.T) {
		statements, err := StatementLocks(ctx, conn, "select * from a", LockTimeout)
		if err != nil {
			t.Fatal(err)
		}
		_, request, ok := MatchStatementLock(statements, "a", "AccessExclusiveLock")
		if ok || request.Timeout.Known || !strings.Contains(request.Timeout.Reason, "a") {
			t.Fatalf("unexplained request = %+v found=%v", request, ok)
		}
	})
	t.Run("identifier_boundaries", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			parts    pgx.Identifier
			relation string
		}{
			{"leading_digit", pgx.Identifier{"1a"}, `"1a"`},
			{"reserved_keyword", pgx.Identifier{"select"}, `"select"`},
			{"column_name_keyword", pgx.Identifier{"between"}, `"between"`},
			{"type_function_keyword", pgx.Identifier{"join"}, `"join"`},
			{"unreserved_keyword", pgx.Identifier{"source"}, "source"},
			{"embedded_dot", pgx.Identifier{"a.b"}, `"a.b"`},
			{"escaped_quote", pgx.Identifier{`a"b`}, `"a""b"`},
			{"escaped_quote_and_dot", pgx.Identifier{`a".b`}, `"a"".b"`},
			{"mixed_case", pgx.Identifier{"Mixed"}, `"Mixed"`},
			{"schema_qualification", pgx.Identifier{"lock_names", "target"}, "lock_names.target"},
			{"leading_digit_schema", pgx.Identifier{"1schema", "select"}, `"1schema"."select"`},
			{"schema_embedded_dot", pgx.Identifier{"schema.with.dot", "table.with.dot"}, `"schema.with.dot"."table.with.dot"`},
			{"schema_escaped_quote", pgx.Identifier{`schema"part`, `table"part`}, `"schema""part"."table""part"`},
			{"public_qualification", pgx.Identifier{"public", "1public"}, `"1public"`},
			{"public_dot_inside_name", pgx.Identifier{"public.target"}, `"public.target"`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if len(tc.parts) == 2 {
					if _, err := conn.Exec(ctx, "create schema if not exists "+pgx.Identifier{tc.parts[0]}.Sanitize()); err != nil {
						t.Fatal(err)
					}
				}
				identifier := tc.parts.Sanitize()
				statements, err := StatementLocks(ctx, conn, "create table "+identifier+"(id int); alter table "+identifier+" add column note text", LockTimeout)
				if err != nil {
					t.Fatal(err)
				}
				for _, statement := range statements {
					if len(statement.Reasons) != 0 || len(statement.Requests) != 1 {
						t.Fatalf("new relation requests = %+v, fallback reasons = %v", statement.Requests, statement.Reasons)
					}
					request := statement.Requests[0]
					if request.Relation != tc.relation || !request.Created {
						t.Errorf("new relation = %+v, want %s marked created", request, tc.relation)
					}
				}
				if _, err := conn.Exec(ctx, "create table "+identifier+"(id int)"); err != nil {
					t.Fatal(err)
				}
				statements, err = StatementLocks(ctx, conn, "set local lock_timeout='500ms'; alter table "+identifier+" add column note text", LockTimeout)
				if err != nil {
					t.Fatal(err)
				}
				statement, request, ok := MatchStatementLock(statements, tc.relation, "AccessExclusiveLock")
				if !ok || request.Created || !request.Timeout.Known || request.Timeout.Duration != 500*time.Millisecond || len(statement.Reasons) != 0 {
					t.Errorf("existing relation = %+v, matched=%v, fallback reasons=%v", request, ok, statement.Reasons)
				}
				index := pgx.Identifier{`1.index"part`}
				if len(tc.parts) == 2 {
					index = pgx.Identifier{tc.parts[0], index[0]}
				}
				statements, err = StatementLocks(ctx, conn, "create index "+pgx.Identifier{index[len(index)-1]}.Sanitize()+" on "+identifier+"(id); drop index "+index.Sanitize(), LockTimeout)
				if err != nil {
					t.Fatal(err)
				}
				statement, request, ok = MatchStatementLock(statements, tc.relation, "AccessExclusiveLock")
				if !ok || request.Created || len(statement.Reasons) != 0 {
					t.Errorf("pending index target = %+v, matched=%v, fallback reasons=%v", request, ok, statement.Reasons)
				}
				function := pgx.Identifier{`1.function"part`}
				if len(tc.parts) == 2 {
					function = pgx.Identifier{tc.parts[0], function[0]}
				}
				reading, err := RelationsRead(ctx, conn, "create function "+function.Sanitize()+"() returns int language sql as $$ select id from "+identifier+" $$; select "+function.Sanitize()+"()")
				if err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(reading.Relations, []string{tc.relation}) || len(reading.Reasons) != 0 {
					t.Errorf("quoted function relations = %v, fallback reasons=%v", reading.Relations, reading.Reasons)
				}
			})
		}
	})
}

func TestWrittenByFunctionsFollowsTriggerBodies(t *testing.T) {
	t.Parallel()
	conn := lockReaderCatalog(t)
	ctx := context.Background()
	_, err := conn.Exec(ctx, `create table source(id int); create table audit(id int); create table leaf(id int); create function leaf_write() returns void language sql as $$ insert into leaf values (1) $$; create function audit_write() returns trigger language plpgsql as $$ begin if new.id > 0 then insert into audit values(new.id); perform leaf_write(); end if; return new; end $$; create trigger audit_write after insert on source for each row execute function audit_write()`)
	if err != nil {
		t.Fatal(err)
	}
	statements, err := StatementLocks(ctx, conn, "insert into source values(1)", LockTimeout)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"audit", "leaf", "source"}; !slices.Equal(statements[0].Writes, want) {
		t.Errorf("writes = %v, want %v", statements[0].Writes, want)
	}
	if len(statements[0].Functions) != 2 {
		t.Errorf("called functions = %v", statements[0].Functions)
	}
	t.Run("new_function_and_trigger", func(t *testing.T) {
		statements, err := StatementLocks(ctx, conn, `create function pending_trigger() returns trigger language plpgsql as $$ begin update leaf set id = new.id; return new; end $$; create trigger pending_trigger after update on source for each row execute function pending_trigger(); update source set id=2`, LockTimeout)
		if err != nil {
			t.Fatal(err)
		}
		if want := []string{"leaf", "source"}; !slices.Equal(statements[len(statements)-1].Writes, want) {
			t.Errorf("pending trigger writes = %v, want %v", statements[len(statements)-1].Writes, want)
		}
	})
	t.Run("ddl_event_trigger", func(t *testing.T) {
		_, err := conn.Exec(ctx, `create function record_ddl() returns event_trigger language plpgsql as $$ begin insert into audit values(1); end $$; create event trigger record_ddl on ddl_command_end when tag in ('ALTER TABLE') execute function record_ddl()`)
		if err != nil {
			t.Fatal(err)
		}
		statements, err := StatementLocks(ctx, conn, "alter table source add column extra int", LockTimeout)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(statements[0].Writes, []string{"audit"}) {
			t.Errorf("DDL trigger writes = %v", statements[0].Writes)
		}
	})
}

func TestRelationsReadResolvesViewsAndCalledFunctions(t *testing.T) {
	t.Parallel()
	conn := lockReaderCatalog(t)
	ctx := context.Background()
	_, err := conn.Exec(ctx, `create table a(id int); create table b(id int); create view av as select * from a; create function inner_read() returns int language sql as $$ select count(*)::int from b $$; create function outer_read(n int) returns int language plpgsql as $$ begin perform inner_read(); if n > 0 then return outer_read(n-1); end if; return 0; end $$; create function dynamic_read(t text) returns void language plpgsql as $$ begin execute 'select * from ' || t; end $$`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `create function atomic_read() returns bigint language sql begin atomic select count(*) from a; end`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sql string
		want      []string
		dynamic   bool
	}{
		{"view_and_recursive_call", "select outer_read(1) from av", []string{"a", "av", "b"}, false},
		{"cte_is_not_a_relation", "with picked as (select * from a) select * from picked", []string{"a"}, false},
		{"cte_self_name_keeps_base_read", "with a as (select * from a) select * from a", []string{"a"}, false},
		{"cte_scope_keeps_outer_relation", "select * from b where exists (with b as (select * from a) select * from b)", []string{"a", "b"}, false},
		{"sql_standard_body", "select atomic_read()", []string{"a"}, false},
		{"builtin_window_and_aggregate", "select lag(id) over (order by id), count(*) over () from a", []string{"a"}, false},
		{"definitions_in_this_transaction", "create function pending() returns int language sql as $$ select count(*)::int from b $$; select pending()", []string{"b"}, false},
		{"pending_overloads", "create function pending(n int) returns int language sql as $$ select count(*)::int from a $$; create function pending(n text) returns int language sql as $$ select count(*)::int from b $$; select pending(1)", []string{"a", "b"}, false},
		{"view_in_this_transaction", "create view pending_view as select * from b; select * from pending_view", []string{"b", "pending_view"}, false},
		{"dynamic_selects_every_table", "select dynamic_read('a')", []string{"a", "b"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := RelationsRead(ctx, conn, tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got.Relations, tc.want) {
				t.Errorf("relations = %v, want %v", got.Relations, tc.want)
			}
			if (len(got.Reasons) > 0) != tc.dynamic {
				t.Errorf("fallback reasons = %v", got.Reasons)
			}
		})
	}
}

func TestLockBodyFixtures(t *testing.T) {
	t.Parallel()
	tested := map[string]bool{}
	for _, tc := range []struct {
		name             string
		operations       []string
		dynamic, timeout bool
	}{
		{"insert", []string{"INSERT things"}, false, false},
		{"update", []string{"UPDATE things"}, false, false},
		{"delete", []string{"DELETE things"}, false, false},
		{"merge", []string{"MERGE things", "READ source"}, false, false},
		{"perform", []string{"READ things"}, false, false},
		{"nested_call", []string{"CALL nested"}, false, false},
		{"if", []string{"INSERT things", "UPDATE other"}, false, false},
		{"loop", []string{"DELETE things"}, false, false},
		{"case", []string{"INSERT things", "DELETE other"}, false, false},
		{"exception", []string{"INSERT things", "UPDATE other"}, false, false},
		{"execute", nil, true, true},
		{"recursive_call", []string{"CALL fixture"}, false, false},
		{"function_configuration", []string{"READ things"}, false, true},
		{"assignment", []string{"READ things"}, false, false},
		{"row_lock", []string{"ROW LOCK things"}, false, false},
		{"set_timeout", []string{"UPDATE things"}, false, true},
	} {
		tested[tc.name] = true
		t.Run(tc.name, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join("testdata", "lock-bodies", tc.name+".json"))
			if err != nil {
				t.Fatal(err)
			}
			sql, err := os.ReadFile(filepath.Join("testdata", "lock-bodies", tc.name+".sql"))
			if err != nil {
				t.Fatal(err)
			}
			body, err := readLockBodyJSON(data)
			if err != nil {
				t.Fatal(err)
			}
			operations, err := lockBodyOperations(body)
			if err != nil {
				t.Fatal(err)
			}
			slices.Sort(operations)
			want := slices.Clone(tc.operations)
			slices.Sort(want)
			if !slices.Equal(operations, want) {
				t.Errorf("operations = %v, want %v", operations, want)
			}
			if body.dynamic != tc.dynamic {
				t.Errorf("dynamic = %v, want %v", body.dynamic, tc.dynamic)
			}
			if got := body.timeoutUnknown || functionTextConfiguresTimeout(string(sql)); got != tc.timeout {
				t.Errorf("timeout unknown = %v, want %v", got, tc.timeout)
			}
		})
	}
	for _, extension := range []string{".sql", ".json"} {
		files, err := filepath.Glob(filepath.Join("testdata", "lock-bodies", "*"+extension))
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			if !tested[strings.TrimSuffix(filepath.Base(file), extension)] {
				t.Errorf("fixture %s has no named behavior row", file)
			}
		}
	}
}
func functionTextConfiguresTimeout(sql string) bool {
	statements, ok := parseStatements(sql)
	if !ok {
		return true
	}
	for _, s := range statements {
		f := s.tree.GetCreateFunctionStmt()
		if f == nil {
			continue
		}
		for _, config := range lockFunctionFromStatement(f, s.text).config {
			if strings.HasPrefix(config, "lock_timeout=") {
				return true
			}
		}
	}
	return false
}

func lockBodyOperations(body lockBody) ([]string, error) {
	var operations []string
	for _, s := range body.statements {
		raw := rawStatementLocks(s)
		if raw.unknown != "" {
			return nil, fmt.Errorf("%s", raw.unknown)
		}
		for _, request := range raw.requests {
			operation := ""
			switch {
			case request.write == insertsRows|updatesRows|deletesRows:
				operation = "MERGE"
			case request.write&insertsRows != 0:
				operation = "INSERT"
			case request.write&updatesRows != 0:
				operation = "UPDATE"
			case request.write&deletesRows != 0:
				operation = "DELETE"
			case request.rowLock:
				operation = "ROW LOCK"
			case request.read:
				operation = "READ"
			}
			if operation != "" {
				operations = append(operations, operation+" "+request.name)
			}
		}
		for _, call := range raw.calls {
			operations = append(operations, "CALL "+identifierName(call.name))
		}
	}
	slices.Sort(operations)
	return slices.Compact(operations), nil
}
