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

func matchStatementLock(statements []StatementLock, relation, mode string) (StatementLock, RelationLockRequest, bool) {
	relation = canonicalRelationName(relation)
	for _, statement := range statements {
		for _, request := range statement.Requests {
			if request.Relation == relation && request.Mode == mode {
				return statement, request, true
			}
		}
	}
	return StatementLock{}, RelationLockRequest{Relation: relation, Mode: mode, Timeout: unknownLockTimeout("no statement explains " + relation + " " + mode)}, false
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
			s, request, ok := matchStatementLock(statements, "things", "AccessExclusiveLock")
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
			s, request, ok := matchStatementLock(statements, tc.relation, tc.mode)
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
		_, fresh, ok := matchStatementLock(statements, "fresh", "AccessExclusiveLock")
		if !ok || !fresh.Created {
			t.Fatalf("new relation = %+v, found=%v", fresh, ok)
		}
		_, existing, ok := matchStatementLock(statements, "a", "AccessExclusiveLock")
		if !ok || existing.Created {
			t.Fatalf("existing relation = %+v, found=%v", existing, ok)
		}
	})
	t.Run("unexplained_mode_is_unknown", func(t *testing.T) {
		statements, err := StatementLocks(ctx, conn, "select * from a", LockTimeout)
		if err != nil {
			t.Fatal(err)
		}
		_, request, ok := matchStatementLock(statements, "a", "AccessExclusiveLock")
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
				statement, request, ok := matchStatementLock(statements, tc.relation, "AccessExclusiveLock")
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
				statement, request, ok = matchStatementLock(statements, tc.relation, "AccessExclusiveLock")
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

func TestStatementLocksKeepsConcurrentDropIdentityAndAbsentNoop(t *testing.T) {
	t.Parallel()
	conn := lockReaderCatalog(t)
	ctx := context.Background()
	if _, err := conn.Exec(ctx, `create table things(id int);
		create table others(id int);
		create index things_idx on things(id);
		create index "1.index""part" on others(id);
		create schema "Drop.Schema";
		create table "Drop.Schema"."Table.Name"(id int);
		create index "1.index""part" on "Drop.Schema"."Table.Name"(id)`); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, target, table string
		absent              bool
	}{
		{"existing", "things_idx", "things", false},
		{"public_qualified", "public.things_idx", "things", false},
		{"quoted_public", `"1.index""part"`, "others", false},
		{"quoted_schema", `"Drop.Schema"."1.index""part"`, `"Drop.Schema"."Table.Name"`, false},
		{"absent", "missing_idx", "", true},
		{"absent_qualified_namesake", `"Drop.Schema".things_idx`, "", true},
		{"absent_quoted_schema", `"Drop.Schema"."Missing.Index"`, "", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			statements, err := StatementLocks(ctx, conn, "drop index concurrently if exists "+row.target, IndexBuildLockTimeout)
			if err != nil {
				t.Fatal(err)
			}
			if len(statements) != 1 {
				t.Fatalf("read %d statements, want one", len(statements))
			}
			statement := statements[0]
			wantName := strings.TrimPrefix(row.target, "public.")
			if statement.ConcurrentDrop != (ConcurrentIndexDrop{Name: wantName, Absent: row.absent}) {
				t.Errorf("concurrent-drop identity = %+v, want name %s absent %t", statement.ConcurrentDrop, wantName, row.absent)
			}
			if len(statement.Reasons) != 0 {
				t.Errorf("the known target selected fallback reasons %v", statement.Reasons)
			}
			if row.absent {
				if len(statement.Requests) != 0 {
					t.Errorf("an absent IF EXISTS target requests locks %+v, want none", statement.Requests)
				}
				return
			}
			if len(statement.Requests) != 1 {
				t.Fatalf("concurrent-drop requests = %+v, want its table alone", statement.Requests)
			}
			request := statement.Requests[0]
			if request.Relation != row.table || request.Mode != "ShareUpdateExclusiveLock" || request.Created ||
				!request.Timeout.Known || request.Timeout.Duration != IndexBuildLockTimeout {
				t.Errorf("concurrent-drop request = %+v, want SHARE UPDATE EXCLUSIVE on %s under %s", request, row.table, IndexBuildLockTimeout)
			}
		})
	}
	for _, sql := range []string{
		"drop index if exists missing_idx",
		"drop index concurrently missing_idx",
		"drop index concurrently if exists things",
	} {
		t.Run(sql, func(t *testing.T) {
			statements, err := StatementLocks(ctx, conn, sql, LockTimeout)
			if err != nil {
				t.Fatal(err)
			}
			if len(statements) != 1 || len(statements[0].Reasons) == 0 {
				t.Fatalf("an unresolved or wrong-kind target lost its conservative fallback: %+v", statements)
			}
			for _, table := range []string{"things", "others"} {
				_, request, ok := matchStatementLock(statements, table, "AccessExclusiveLock")
				if !ok || request.Timeout.Known {
					t.Errorf("unresolved target's fallback for %s = %+v, found %t; want an unknown ACCESS EXCLUSIVE request", table, request, ok)
				}
			}
			if statements[0].ConcurrentDrop.Absent {
				t.Errorf("an unresolved or wrong-kind target was marked absent: %+v", statements[0].ConcurrentDrop)
			}
		})
	}
}

// PostgreSQL's own nextval(regclass) takes ROW EXCLUSIVE on the sequence its argument names, and
// the reader reads that sequence from the argument without running the call: a string constant,
// bare or cast to regclass or text, as a column default stores it, which the catalog resolves as a
// regclass input reads it (a bare name folds to lower case, quoted and schema-qualified parts stay
// whole, digits are an OID), under the bound in force at the call. Only pg_catalog's nextval takes
// that lock: another schema's function of the name, called by its qualified name, is read by its
// body alone, and a visible user overload the call may resolve to instead is read beside it. An
// argument that is no constant, and a name the catalog does not hold, each keep every existing
// table under an unknown bound, and no sequence is guessed.
//
// CREATE TABLE stores a column default and runs none of it: a nextval there takes ACCESS SHARE on
// the sequence where the default holds it as a regclass constant, a string bare or cast to
// regclass, as CREATE TABLE does, and no lock and no fallback where the default names it only when
// it runs, a string cast to text first or a computed argument. A write of the new table later in
// the migration runs the default, which the reader then reads as a call that runs.
func TestStatementLocksReadsTheSequenceThatNextvalAdvances(t *testing.T) {
	t.Parallel()
	conn := lockReaderCatalog(t)
	ctx := context.Background()
	if _, err := conn.Exec(ctx, `create sequence loose_seq;
		create schema "Seq.Schema";
		create sequence "Seq.Schema"."Odd Seq";
		create table serial_owner(id bigserial);
		create table seq_audit(id int);
		create schema seqs;
		create function seqs.nextval(regclass) returns bigint language sql as $$ select count(*) from seq_audit $$;
		create function seqs.sequence_default() returns bigint language sql as $$ select nextval('loose_seq') $$`); err != nil {
		t.Fatal(err)
	}
	var looseOID uint32
	if err := conn.QueryRow(ctx, "select 'loose_seq'::regclass::oid").Scan(&looseOID); err != nil {
		t.Fatal(err)
	}
	read := func(t *testing.T, sql string) StatementLock {
		t.Helper()
		statements, err := StatementLocks(ctx, conn, "set local lock_timeout = '500ms'; "+sql, LockTimeout)
		if err != nil {
			t.Fatal(err)
		}
		return statements[len(statements)-1]
	}
	existing := func(t *testing.T, s StatementLock, created string) []string {
		t.Helper()
		var got []string
		for _, request := range s.Requests {
			if request.Created && request.Relation == created {
				continue
			}
			got = append(got, request.Relation+" "+request.Mode)
			if request.Created || !request.Timeout.Known || request.Timeout.Duration != 500*time.Millisecond {
				t.Errorf("request = %+v, want an existing relation under the known 500ms in force", request)
			}
		}
		return got
	}
	check := func(t *testing.T, sql string, want []string) {
		t.Helper()
		s := read(t, sql)
		if got := existing(t, s, ""); !slices.Equal(got, want) || len(s.Reasons) != 0 {
			t.Errorf("requests = %v, reasons = %v, want exactly %v without fallback", got, s.Reasons, want)
		}
	}
	loose := []string{"loose_seq RowExclusiveLock"}
	for _, row := range []struct {
		name, sql string
		want      []string
	}{
		{"bare_name", "select nextval('loose_seq')", loose},
		{"bare_name_folds_case_and_spaces", "select nextval(' LOOSE_SEQ ')", loose},
		{"public_qualified", "select nextval('public.loose_seq')", loose},
		{"qualified_builtin_regclass_cast", "select pg_catalog.nextval('loose_seq'::regclass)", loose},
		{"text_cast", "select nextval('loose_seq'::text)", loose},
		{"oid_argument", fmt.Sprintf("select nextval('%d')", looseOID), loose},
		{"quoted_schema_and_name", `select nextval('"Seq.Schema"."Odd Seq"'::regclass)`, []string{`"Seq.Schema"."Odd Seq" RowExclusiveLock`}},
		{"column_default", "insert into serial_owner default values", []string{"serial_owner RowExclusiveLock", "serial_owner_id_seq RowExclusiveLock"}},
		{"other_schemas_namesake", "select seqs.nextval('loose_seq')", []string{"seq_audit AccessShareLock"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			check(t, row.sql, row.want)
		})
	}
	const create = "create table stored_default (id bigint default nextval("
	for _, row := range []struct {
		name, sql string
		want      []string
	}{
		{"stored_default_bare", create + "'loose_seq'))", []string{"loose_seq AccessShareLock"}},
		{"stored_default_regclass_cast", create + "'loose_seq'::regclass))", []string{"loose_seq AccessShareLock"}},
		{"stored_default_text_cast", create + "'loose_seq'::text))", nil},
		{"stored_default_text_then_regclass_cast", create + "('loose_seq'::text)::regclass))", nil},
		{"stored_default_computed", create + "format('%s', 'loose_seq')::regclass))", nil},
		{"write_runs_the_stored_default", create + "'loose_seq'::text)); insert into stored_default default values", loose},
		{"stored_function_body_is_not_run", "create table stored_default (id bigint default seqs.sequence_default())", nil},
		{"write_runs_a_stored_function_body", "create table stored_default (id bigint default seqs.sequence_default()); insert into stored_default default values", loose},
		{"set_default_bare", "alter table serial_owner alter column id set default nextval('loose_seq')", []string{"loose_seq AccessShareLock", "serial_owner AccessExclusiveLock"}},
		{"set_default_text_cast", "alter table serial_owner alter column id set default nextval('loose_seq'::text)", []string{"serial_owner AccessExclusiveLock"}},
		{"set_default_computed", "alter table serial_owner alter column id set default nextval(format('%s','loose_seq')::regclass)", []string{"serial_owner AccessExclusiveLock"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := read(t, row.sql)
			if got := existing(t, s, "stored_default"); !slices.Equal(got, row.want) || len(s.Reasons) != 0 {
				t.Errorf("requests on existing relations = %v, reasons = %v, want exactly %v without fallback", got, s.Reasons, row.want)
			}
		})
	}
	for _, row := range []struct{ name, sql string }{
		{"computed_argument", "select nextval(format('%s', 'loose_seq'))"},
		{"name_the_catalog_does_not_hold", "select nextval('missing_seq')"},
		{"write_runs_a_computed_stored_default", create + "format('%s', 'loose_seq')::regclass)); insert into stored_default default values"},
		{"write_runs_a_changed_computed_default", "alter table serial_owner alter column id set default nextval(format('%s','loose_seq')::regclass); insert into serial_owner default values"},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := read(t, row.sql)
			if len(s.Reasons) == 0 {
				t.Errorf("no fallback reason for %s; want the fallback recorded", row.sql)
			}
			for _, table := range []string{"serial_owner", "seq_audit"} {
				if _, request, ok := matchStatementLock([]StatementLock{s}, table, "AccessExclusiveLock"); !ok || request.Timeout.Known {
					t.Errorf("fallback for %s = %+v, found %t; want an unknown ACCESS EXCLUSIVE request", table, request, ok)
				}
			}
			if _, request, ok := matchStatementLock([]StatementLock{s}, "loose_seq", "RowExclusiveLock"); ok {
				t.Errorf("an unread argument was read as loose_seq: %+v", request)
			}
		})
	}
	t.Run("visible_user_overload", func(t *testing.T) {
		if _, err := conn.Exec(ctx, `create function public.nextval(text) returns bigint language sql as $$ select count(*) from seq_audit $$`); err != nil {
			t.Fatal(err)
		}
		check(t, "select nextval('loose_seq')", []string{"seq_audit AccessShareLock"})
		check(t, "select pg_catalog.nextval('loose_seq'::regclass)", loose)
		if _, err := conn.Exec(ctx, "insert into seq_audit values(1),(2)"); err != nil {
			t.Fatal(err)
		}
		var value int64
		if err := conn.QueryRow(ctx, "select nextval('loose_seq')").Scan(&value); err != nil {
			t.Fatal(err)
		}
		var advanced bool
		if err := conn.QueryRow(ctx, "select is_called from loose_seq").Scan(&advanced); err != nil {
			t.Fatal(err)
		}
		if value != 2 || advanced {
			t.Errorf("text overload returned %d, sequence advanced=%t; want audit count 2 without advancing the sequence", value, advanced)
		}
	})
}

// Descendant requests keep the operation's mode, bound and effects, ONLY excludes them, and each
// operation reaches the children PostgreSQL gives it: an INSERT or COPY routes into partitions but
// never into an ordinary parent's children; an index, a row trigger or a key's reference recurses
// into partitions alone; ALTER TABLE, reads, row locks, UPDATE and table locks reach every child;
// a renamed index stays on its table; a drop takes partitions, and ordinary children only with
// CASCADE, and a dropped partition locks its parent. An UPDATE through a partitioned table may
// move a row between partitions, firing their DELETE and INSERT triggers, which a directly
// updated partition, ONLY the table, an upsert and an ordinary child's UPDATE never do, directly
// or through a view; a view's own child keeps its INSERT though its parent's read reaches it too.
func TestStatementLocksPreservesInheritanceBoundaries(t *testing.T) {
	t.Parallel()
	conn := lockReaderCatalog(t)
	ctx := context.Background()
	if _, err := conn.Exec(ctx, `create table inh_parent(id int primary key);
		create table inh_child() inherits(inh_parent);
		create table inh_leaf() inherits(inh_child);
		create table part_root(id int) partition by range(id);
		create table part_leaf partition of part_root for values from (0) to (10);
		create unique index part_root_id on part_root(id);
		create table fk_source(id int);
		create table moved(id int);
		create function record_move() returns trigger language plpgsql as $$ begin insert into moved values (1); return null; end $$;
		create trigger record_insert after insert on inh_child for each row execute function record_move();
		create trigger record_delete after delete on part_leaf for each row execute function record_move()`); err != nil {
		t.Fatal(err)
	}
	parent := []string{"inh_parent"}
	inherited := []string{"inh_child", "inh_leaf", "inh_parent"}
	partitioned := []string{"part_leaf", "part_root"}
	for _, tc := range []struct {
		name, sql, mode                    string
		relations, reads, writes, rowLocks []string
	}{
		{"inherited_read", "select * from inh_parent", "AccessShareLock", inherited, inherited, nil, nil},
		{"only_read", "select * from only inh_parent", "AccessShareLock", parent, parent, nil, nil},
		{"only_partition_read", "select * from only part_root", "AccessShareLock", []string{"part_root"}, []string{"part_root"}, nil, nil},
		{"inherited_update", "update inh_parent set id=2", "RowExclusiveLock", inherited, nil, inherited, nil},
		{"only_update", "update only inh_parent set id=2", "RowExclusiveLock", parent, nil, parent, nil},
		{"partition_update_moves_rows", "update part_root set id=2", "RowExclusiveLock", []string{"moved", "part_leaf", "part_root"}, nil, []string{"moved", "part_leaf", "part_root"}, nil},
		{"only_partitioned_update_moves_no_row", "update only part_root set id=2", "RowExclusiveLock", []string{"part_root"}, nil, []string{"part_root"}, nil},
		{"partition_update_moves_no_row", "update part_leaf set id=2", "RowExclusiveLock", []string{"part_leaf"}, nil, []string{"part_leaf"}, nil},
		{"partitioned_upsert_moves_no_row", "insert into part_root values(1) on conflict(id) do update set id=2", "RowExclusiveLock", partitioned, nil, partitioned, nil},
		{"insert_stays_on_parent", "insert into inh_parent values(1)", "RowExclusiveLock", parent, nil, parent, nil},
		{"upsert_stays_on_parent", "insert into inh_parent values(1) on conflict(id) do update set id=2", "RowExclusiveLock", parent, nil, parent, nil},
		{"copy_stays_on_parent", "copy inh_parent from stdin", "RowExclusiveLock", parent, nil, parent, nil},
		{"insert_routes_to_partition", "insert into part_root values(1)", "RowExclusiveLock", partitioned, nil, partitioned, nil},
		{"inherited_row_lock", "select * from inh_parent for update", "RowShareLock", inherited, inherited, nil, inherited},
		{"only_row_lock", "select * from only inh_parent for update", "RowShareLock", parent, parent, nil, parent},
		{"inherited_table_lock", "lock table inh_parent in share mode", "ShareLock", inherited, nil, nil, nil},
		{"only_table_lock", "lock table only inh_parent in share mode", "ShareLock", parent, nil, nil, nil},
		{"inherited_alter", "alter table inh_parent add column note text", "AccessExclusiveLock", inherited, nil, nil, nil},
		{"ordinary_index_stays_on_parent", "create index on inh_parent(id)", "ShareLock", parent, parent, nil, nil},
		{"partitioned_index", "create index on part_root(id)", "ShareLock", partitioned, partitioned, nil, nil},
		{"only_partitioned_index", "create index on only part_root(id)", "ShareLock", []string{"part_root"}, []string{"part_root"}, nil, nil},
		{"index_rename_stays_on_table", "alter index part_root_id rename to part_root_renamed", "ShareUpdateExclusiveLock", []string{"part_root"}, nil, nil, nil},
		{"partitioned_index_drop", "drop index part_root_id", "AccessExclusiveLock", partitioned, nil, nil, nil},
		{"ordinary_row_trigger", "create trigger later after insert on inh_parent for each row execute function record_move()", "ShareRowExclusiveLock", parent, nil, nil, nil},
		{"partitioned_row_trigger", "create trigger later after insert on part_root for each row execute function record_move()", "ShareRowExclusiveLock", partitioned, nil, nil, nil},
		{"partitioned_statement_trigger", "create trigger later after insert on part_root for each statement execute function record_move()", "ShareRowExclusiveLock", []string{"part_root"}, nil, nil, nil},
		{"references_ordinary_parent", "alter table fk_source add foreign key (id) references inh_parent(id)", "ShareRowExclusiveLock", []string{"fk_source", "inh_parent"}, nil, nil, nil},
		{"references_partitioned_table", "alter table fk_source add foreign key (id) references part_root(id)", "ShareRowExclusiveLock", []string{"fk_source", "part_leaf", "part_root"}, nil, nil, nil},
		{"ordinary_drop", "drop table inh_parent", "AccessExclusiveLock", parent, nil, nil, nil},
		{"ordinary_drop_cascade", "drop table inh_parent cascade", "AccessExclusiveLock", inherited, nil, nil, nil},
		{"partitioned_drop", "drop table part_root", "AccessExclusiveLock", partitioned, nil, nil, nil},
		{"partition_drop_locks_parent", "drop table part_leaf", "AccessExclusiveLock", partitioned, nil, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statements, err := StatementLocks(ctx, conn, "set local lock_timeout='500ms'; "+tc.sql, LockTimeout)
			if err != nil {
				t.Fatal(err)
			}
			s := statements[len(statements)-1]
			var relations []string
			for _, request := range s.Requests {
				relations = append(relations, request.Relation)
				if request.Mode != tc.mode || !request.Timeout.Known || request.Timeout.Duration != 500*time.Millisecond {
					t.Errorf("request = %+v, want %s with a known 500ms bound", request, tc.mode)
				}
			}
			if !slices.Equal(relations, tc.relations) || len(s.Reasons) != 0 {
				t.Errorf("relations = %v, reasons = %v, want exactly %v without fallback", relations, s.Reasons, tc.relations)
			}
			if !slices.Equal(s.Reads, tc.reads) || !slices.Equal(s.Writes, tc.writes) || !slices.Equal(s.RowLocks, tc.rowLocks) {
				t.Errorf("reads, writes, row locks = %v, %v, %v; want %v, %v, %v", s.Reads, s.Writes, s.RowLocks, tc.reads, tc.writes, tc.rowLocks)
			}
		})
	}
	t.Run("through_a_view", func(t *testing.T) {
		if _, err := conn.Exec(ctx, `create view inh_view as select * from inh_parent;
			create view part_view as select * from part_root;
			create view child_view as select c.* from inh_child c where exists (select 1 from inh_parent)`); err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			sql    string
			writes []string
		}{
			{"insert into inh_view values(1)", []string{"inh_parent", "inh_view"}},
			{"update part_view set id=2", []string{"moved", "part_leaf", "part_root", "part_view"}},
		} {
			statements, err := StatementLocks(ctx, conn, tc.sql, LockTimeout)
			if err != nil {
				t.Fatal(err)
			}
			if s := statements[0]; !slices.Equal(s.Writes, tc.writes) || len(s.Reasons) != 0 {
				t.Errorf("%s writes %v with reasons %v, want %v without fallback", tc.sql, s.Writes, s.Reasons, tc.writes)
			}
		}
		statements, err := StatementLocks(ctx, conn, "insert into child_view values(1)", LockTimeout)
		if err != nil {
			t.Fatal(err)
		}
		if s := statements[0]; !slices.Contains(s.Writes, "inh_child") || !slices.Contains(s.Writes, "moved") || slices.Contains(s.Writes, "inh_leaf") || len(s.Reasons) != 0 {
			t.Errorf("insert into child_view writes %v with reasons %v, want inh_child and its trigger's moved, no inh_leaf, without fallback", s.Writes, s.Reasons)
		}
	})
}

// A MERGE can update and delete the rows a key references, so each referencing table takes the
// key's own action for each: ON DELETE CASCADE deletes its rows, firing its DELETE trigger, and ON
// UPDATE CASCADE updates them, firing its UPDATE trigger.
func TestStatementLocksFollowsEachForeignKeyActionOfAMerge(t *testing.T) {
	t.Parallel()
	conn := lockReaderCatalog(t)
	ctx := context.Background()
	if _, err := conn.Exec(ctx, `create table merge_parent(id int primary key);
		create table merge_deleted(id int);
		create table merge_updated(id int);
		create table merge_delete_child(id int references merge_parent on delete cascade);
		create table merge_update_child(id int references merge_parent on update cascade);
		create function merge_audit_delete() returns trigger language plpgsql as $$ begin insert into merge_deleted values (old.id); return null; end $$;
		create function merge_audit_update() returns trigger language plpgsql as $$ begin insert into merge_updated values (new.id); return null; end $$;
		create trigger merge_audit_delete after delete on merge_delete_child for each row execute function merge_audit_delete();
		create trigger merge_audit_update after update on merge_update_child for each row execute function merge_audit_update()`); err != nil {
		t.Fatal(err)
	}
	statements, err := StatementLocks(ctx, conn, "merge into merge_parent p using (select 1 as id) s on p.id = s.id when matched and s.id > 0 then update set id = 2 when matched then delete", LockTimeout)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"merge_delete_child", "merge_deleted", "merge_parent", "merge_update_child", "merge_updated"}
	if s := statements[0]; !slices.Equal(s.Writes, want) || len(s.Reasons) != 0 {
		t.Errorf("merge writes %v with reasons %v, want %v without fallback", s.Writes, s.Reasons, want)
	}
}

// An ON UPDATE CASCADE can move a referencing row between partitions, firing DELETE on its old
// partition and INSERT on its new one through the same relation walk as a direct parent UPDATE.
func TestStatementLocksFollowsPartitionMovementOfACascadingUpdate(t *testing.T) {
	t.Parallel()
	conn := lockReaderCatalog(t)
	ctx := context.Background()
	if _, err := conn.Exec(ctx, `create table target(id int primary key);
		create table source(fk int references target(id) on update cascade) partition by range(fk);
		create table source_lo partition of source for values from (0) to (10);
		create table source_hi partition of source for values from (10) to (20);
		create table cascade_deleted(id int);
		create table cascade_inserted(id int);
		create function record_cascade_delete() returns trigger language plpgsql as $$ begin insert into cascade_deleted values (old.fk); return null; end $$;
		create function record_cascade_insert() returns trigger language plpgsql as $$ begin insert into cascade_inserted values (new.fk); return null; end $$;
		create trigger record_cascade_delete after delete on source_lo for each row execute function record_cascade_delete();
		create trigger record_cascade_insert after insert on source_hi for each row execute function record_cascade_insert();
		insert into target values (1);
		insert into source values (1)`); err != nil {
		t.Fatal(err)
	}
	const sql = "update target set id=11"
	statements, err := StatementLocks(ctx, conn, sql, LockTimeout)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"cascade_deleted", "cascade_inserted", "source", "source_hi", "source_lo", "target"}
	if s := statements[0]; !slices.Equal(s.Writes, want) || len(s.Reasons) != 0 {
		t.Errorf("cascading update writes %v with reasons %v, want %v without fallback", s.Writes, s.Reasons, want)
	}
	reading, err := RelationsRead(ctx, conn, sql)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(reading.Relations, want) || len(reading.Reasons) != 0 {
		t.Errorf("cascading update relations = %v, reasons = %v, want exactly %v without fallback", reading.Relations, reading.Reasons, want)
	}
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

func TestStatementLocksFiltersCreateRuleEventTriggerTags(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `
		create table source(id int primary key);
		create table child(id int references source, note text);
		create table audit(id int);
		create function record_ddl() returns event_trigger language plpgsql as $$
			begin insert into audit values(1); end $$;
		create event trigger record_alter_table on ddl_command_end when tag in ('ALTER TABLE') execute function record_ddl();
	`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sql string
		writes    []string
		rows      []string
		fired     int
	}{
		{"no_ddl", `select 1`, nil, []string{"child"}, 0},
		{"create_rule", `create rule source_rule as on update to source do also select 1`, nil, []string{"child", "source"}, 0},
		{"alter_table", `alter table source add column extra int`, []string{"audit"}, []string{"child", "source"}, 1},
		{"create_event_trigger", `create event trigger pending_rule on ddl_command_end when tag in ('CREATE RULE') execute function record_ddl()`,
			nil, []string{"child", "source"}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			sql := tc.sql + `; update child set note='filled'`
			statements, err := StatementLocks(ctx, tx, sql, LockTimeout)
			if err != nil {
				t.Fatal(err)
			}
			if len(statements) != 2 {
				t.Fatalf("read %d statements, want 2", len(statements))
			}
			first, last := statements[0], statements[1]
			if !slices.Equal(first.Writes, tc.writes) || !slices.Equal(first.RowEffects.Writes, tc.writes) || len(first.Reasons) != 0 {
				t.Errorf("definition writes = %v, row effects = %+v, reasons = %v; want writes %v without fallback", first.Writes, first.RowEffects, first.Reasons, tc.writes)
			}
			rows := slices.Concat(last.RowEffects.Writes, last.RowEffects.RowLocks)
			slices.Sort(rows)
			if !slices.Equal(slices.Compact(rows), tc.rows) || len(last.Reasons) != 0 {
				t.Errorf("following UPDATE row effects = %+v, reasons = %v; want %v without fallback", last.RowEffects, last.Reasons, tc.rows)
			}
			if _, err := tx.Exec(ctx, sql); err != nil {
				t.Fatal(err)
			}
			var fired int
			if err := tx.QueryRow(ctx, `select count(*) from audit`).Scan(&fired); err != nil {
				t.Fatal(err)
			}
			if fired != tc.fired {
				t.Errorf("catalog event trigger fired %d times, want %d", fired, tc.fired)
			}
		})
	}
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
		{"pending_overloads", "create function pending(n int) returns int language sql as $$ select count(*)::int from a $$; create function pending(n text) returns int language sql as $$ select count(*)::int from b $$; select pending(1)", []string{"a"}, false},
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

func TestRelationsReadResolvesMultiArrayUnnest(t *testing.T) {
	t.Parallel()
	conn := lockReaderCatalog(t)
	ctx := context.Background()
	_, err := conn.Exec(ctx, `
		create table a(id int);
		create table b(id int);
		create table c(id int);
		create table custom_read(id int);
		create table untouched(id int);
		create table text_trees(sum bytea, mode smallint, version int, tree bytea);
		create function read_b() returns int language sql as $$ select id from b limit 1 $$;
		create function read_c_inner() returns int[] language sql as $$ select array(select id from c) $$;
		create function read_c() returns int[] language sql as $$ select read_c_inner() $$;
		create function public.unnest(int[]) returns setof int language sql as $$ select id from custom_read $$;
		create schema custom_functions;
		create function custom_functions.unnest(int[], int[]) returns setof int language sql as $$ select id from custom_read $$;
	`)
	if err != nil {
		t.Fatal(err)
	}
	allTables := []string{"a", "b", "c", "custom_read", "text_trees", "untouched"}
	check := func(t *testing.T, sql string, want []string, reason string) {
		t.Helper()
		var wantReasons []string
		if reason != "" {
			want = allTables
			wantReasons = []string{reason}
		}
		got, err := RelationsRead(ctx, conn, sql)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got.Relations, want) {
			t.Errorf("RelationsRead relations = %v, want %v", got.Relations, want)
		}
		if !slices.Equal(got.Reasons, wantReasons) {
			t.Errorf("RelationsRead fallback reasons = %v, want %v", got.Reasons, wantReasons)
		}
	}
	for _, tc := range []struct {
		name, sql string
		want      []string
		reason    string
	}{
		{
			name: "two_literal_arrays",
			sql:  `select * from unnest(array[1], array['a'])`,
		},
		{
			name: "quoted_lowercase_name",
			sql:  `select * from "unnest"(array[1], array[2])`,
		},
		{
			name: "three_arrays_in_insert",
			sql: `insert into text_trees (sum, mode, version, tree)
				select stored.sum, stored.mode, $1, stored.tree
				from unnest($2::bytea[], $3::smallint[], $4::bytea[]) as stored (sum, mode, tree)
				order by stored.sum, stored.mode on conflict do nothing`,
			want: []string{"text_trees"},
		},
		{
			name: "relations_and_nested_functions_in_every_argument",
			sql:  `select * from unnest(array(select id from a), array[read_b()], read_c())`,
			want: []string{"a", "b", "c"},
		},
		{
			name: "rows_from_keeps_other_items",
			sql:  `select * from rows from (unnest(array(select id from a), array[read_b()]), read_c())`,
			want: []string{"a", "b", "c"},
		},
		{
			name: "rows_from_rewrites_each_eligible_item",
			sql:  `select * from rows from (unnest(array(select id from a), array[read_b()]), unnest(read_c(), array[1]))`,
			want: []string{"a", "b", "c"},
		},
		{
			name: "nested_from_in_argument",
			sql:  `select * from unnest(array(select x from unnest(array(select id from a), array[read_b()]) as u(x, y)), read_c())`,
			want: []string{"a", "b", "c"},
		},
		{
			name: "ordinality_and_column_aliases",
			sql:  `select * from unnest(array(select id from a), array[read_b()]) with ordinality as u(x, y, n)`,
			want: []string{"a", "b"},
		},
		{
			name: "lateral",
			sql:  `select * from a cross join lateral unnest(array[a.id], array[read_b()]) as u(x, y)`,
			want: []string{"a", "b"},
		},
		{
			name: "all_does_not_set_distinct",
			sql:  `select * from unnest(all array(select id from a), array[read_b()])`,
			want: []string{"a", "b"},
		},
		{
			name: "single_array_resolves_visible_user_overload",
			sql:  `select * from unnest(array(select id from a))`,
			want: []string{"a", "custom_read"},
		},
		{
			name: "qualified_builtin_single_array",
			sql:  `select * from pg_catalog.unnest(array(select id from a))`,
			want: []string{"a"},
		},
		{
			name: "qualified_custom_from_call",
			sql:  `select * from custom_functions.unnest(array(select id from a), array[read_b()])`,
			want: []string{"a", "b", "custom_read"},
		},
		{
			name: "qualified_custom_expression",
			sql:  `select custom_functions.unnest(array(select id from a), array[read_b()])`,
			want: []string{"a", "b", "custom_read"},
		},
		{"ordinary_expression", `select unnest(array[1], array[2])`, nil, "unresolved function unnest"},
		{"expression_beside_eligible_from", `select unnest(array[1], array[2]) from unnest(array[1], array[2])`, nil, "unresolved function unnest"},
		{"nested_expression_in_from", `select * from abs(unnest(array[1], array[2]))`, nil, "unresolved function unnest"},
		{"qualified_builtin_multi_array", `select * from pg_catalog.unnest(array[1], array[2])`, nil, "unresolved function pg_catalog.unnest"},
		{"quoted_uppercase_name", `select * from "UNNEST"(array[1], array[2])`, nil, `unresolved function "UNNEST"`},
		{"ordered_call", `select * from unnest(array[1], array[2] order by read_b())`, nil, "unresolved function unnest"},
		{"distinct_call", `select * from unnest(distinct array[1], array[2])`, nil, "unresolved function unnest"},
		{"variadic_call", `select * from unnest(array[1], variadic array[2])`, nil, "unresolved function unnest"},
		{"star_call", `select * from unnest(*)`, nil, "unresolved function unnest"},
		{"no_arguments", `select * from unnest()`, nil, "unresolved function unnest"},
		{"filtered_expression", `select unnest(array[1], array[2]) filter (where true)`, nil, "unresolved function unnest"},
		{"window_expression", `select unnest(array[1], array[2]) over ()`, nil, "unresolved function unnest"},
		{"item_column_definition", `select * from rows from (unnest(array[1], array[2]) as (x int, y int))`, nil, "unresolved function unnest"},
		{"decorated_item_beside_eligible_item", `select * from rows from (unnest(array[1], array[2]), unnest(array[1], array[2]) as (x int, y int))`, nil, "unresolved function unnest"},
		{"unknown_function", `select * from missing_function(array[1], array[2])`, nil, "unresolved function missing_function"},
		{"unknown_first_argument", `select * from unnest(missing_argument(), array[1], array[2])`, nil, "unresolved function missing_argument"},
		{"unknown_second_argument", `select * from unnest(array[1], missing_argument(), array[2])`, nil, "unresolved function missing_argument"},
		{"unknown_third_argument", `select * from unnest(array[1], array[2], missing_argument())`, nil, "unresolved function missing_argument"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			check(t, tc.sql, tc.want, tc.reason)
		})
	}
	t.Run("visible_multi_argument_user_overload", func(t *testing.T) {
		if _, err := conn.Exec(ctx, `create function public.unnest(int[], int[]) returns setof int language sql as $$ select id from custom_read $$`); err != nil {
			t.Fatal(err)
		}
		check(t, `select * from unnest(array(select id from a), array[read_b()])`, []string{"a", "b"}, "")
		check(t, `select unnest(array(select id from a), array[read_b()])`, []string{"a", "b", "custom_read"}, "")
		check(t, `select * from unnest(array(select id from a), array[read_b()] order by 1)`, []string{"a", "b", "custom_read"}, "")
		check(t, `select * from public.unnest(array(select id from a), array[read_b()])`, []string{"a", "b", "custom_read"}, "")
	})
}

func readLockBodyJSON(data []byte) (lockBody, error) {
	tree, err := lockBodyTree(data)
	if err != nil {
		return lockBody{}, err
	}
	return readLockBodyTree(tree)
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
		{"merge", []string{"INSERT things", "READ source", "UPDATE things"}, false, false},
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
			for _, action := range []struct {
				mask rowOps
				name string
			}{
				{insertsRows, "INSERT"},
				{updatesRows, "UPDATE"},
				{deletesRows, "DELETE"},
			} {
				if request.write&action.mask != 0 {
					operations = append(operations, action.name+" "+request.name)
				}
			}
			if request.write == 0 {
				switch {
				case request.rowLock:
					operations = append(operations, "ROW LOCK "+request.name)
				case request.read:
					operations = append(operations, "READ "+request.name)
				}
			}
		}
		for _, call := range raw.calls {
			operations = append(operations, "CALL "+identifierName(call.name))
		}
	}
	slices.Sort(operations)
	return slices.Compact(operations), nil
}

func TestStatementLocksFoldsQuotedTimeoutSettingNames(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `create table target(id int)`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, before string
		known        bool
		duration     time.Duration
	}{
		{"mixed_case_zero", `set local "Lock_Timeout" = 0;`, true, 0},
		{"quoted_zero", `set "LOCK_TIMEOUT" = '0';`, true, 0},
		{"session_duration", `set session "Lock_Timeout" = '600ms';`, true, 600 * time.Millisecond},
		{"numeric_milliseconds", `set "lOcK_tImEoUt" = 500;`, true, 500 * time.Millisecond},
		{"reset", `reset "Lock_Timeout";`, false, 0},
		{"called_set", `do $$ begin set local "Lock_Timeout" = 0; end $$;`, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statements, err := StatementLocks(ctx, conn, tc.before+`alter table target add column note text`, LockTimeout)
			if err != nil {
				t.Fatal(err)
			}
			s, request, found := matchStatementLock(statements, "target", "AccessExclusiveLock")
			if !found || request.Timeout.Known != tc.known || request.Timeout.Duration != tc.duration {
				t.Fatalf("target lock = %+v, found=%v; want known=%v duration=%v", request, found, tc.known, tc.duration)
			}
			if len(s.Reasons) != 0 || !tc.known && request.Timeout.Reason == "" {
				t.Errorf("timeout reason = %q, fallback reasons = %v", request.Timeout.Reason, s.Reasons)
			}
		})
	}
}

func TestStatementLocksKeepsCTEDMLTargetsPhysical(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `create table a(id int); create table b(id int); create table c(id int); create table untouched(id int)`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sql string
		relations []string
		writes    []string
	}{
		{"insert", `with a as (select * from b) insert into a select * from a`, []string{"a", "b"}, []string{"a"}},
		{"update", `with a as (select * from b) update a set id=id`, []string{"a", "b"}, []string{"a"}},
		{"delete", `with a as (select * from b) delete from a using a as source where a.id=source.id`, []string{"a", "b"}, []string{"a"}},
		{"merge", `with a as (select * from b) merge into a as target using a as source on target.id=source.id when matched then update set id=source.id`, []string{"a", "b"}, []string{"a"}},
		{"nested_write", `with a as (select * from b), changed as (update a set id=id returning *) select * from changed`, []string{"a", "b"}, []string{"a"}},
		{"recursive_read_and_physical_write", `with recursive a as (select * from b union all select * from a where false) update a set id=id`, []string{"a", "b"}, []string{"a"}},
		{"nested_read_scopes", `with a as (select * from b) select * from (with b as (select * from c) select * from a join b using(id)) q`, []string{"b", "c"}, nil},
		{"recursive_reads", `with recursive a as (select * from b union all select * from a where false) select * from a`, []string{"b"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statements, err := StatementLocks(ctx, conn, tc.sql, LockTimeout)
			if err != nil {
				t.Fatal(err)
			}
			s := statements[0]
			if !slices.Equal(s.Writes, tc.writes) || len(s.Reasons) != 0 {
				t.Errorf("writes = %v, reasons = %v; want writes %v without fallback", s.Writes, s.Reasons, tc.writes)
			}
			if len(tc.writes) != 0 {
				_, request, found := matchStatementLock(statements, "a", "RowExclusiveLock")
				if !found || !request.Timeout.Known || request.Timeout.Duration != LockTimeout || request.Created {
					t.Errorf("physical target = %+v, found=%v", request, found)
				}
				if _, request, found := matchStatementLock(statements, "a", "AccessShareLock"); found {
					t.Errorf("CTE reference became a physical read: %+v", request)
				}
			}
			reading, err := RelationsRead(ctx, conn, tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(reading.Relations, tc.relations) || len(reading.Reasons) != 0 {
				t.Errorf("relations = %v, reasons = %v; want %v without fallback", reading.Relations, reading.Reasons, tc.relations)
			}
		})
	}
}

func TestStatementLocksResolvesSetConfigBeforeApplyingBuiltinEffects(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `
		create table audit(id int);
		create table overload_audit(id int);
		create table untouched(id int);
		create schema custom;
		create schema local_functions;
		create function custom.set_config() returns int language sql as $$ insert into audit values(1) returning id $$;
		create function public.set_config(text, text, int) returns text language sql as $$ insert into overload_audit values(1) returning id::text $$;
	`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sql string
		requests  []string
		relations []string
		known     bool
	}{
		{"qualified_namesake", `select custom.set_config()`, []string{"audit RowExclusiveLock"}, []string{"audit"}, true},
		{"local_namesake", `create function local_functions.set_config() returns int language sql as $$ insert into audit values(1) returning id $$; select local_functions.set_config()`, []string{"audit RowExclusiveLock"}, []string{"audit"}, true},
		{"stored_namesake", `create table fresh(id int default custom.set_config())`, []string{"fresh AccessExclusiveLock"}, []string{"fresh"}, true},
		{"write_runs_namesake_default", `create table fresh(id int default custom.set_config()); insert into fresh default values`, []string{"audit RowExclusiveLock", "fresh RowExclusiveLock"}, []string{"audit", "fresh"}, true},
		{"stored_builtin_does_not_change_path", `create table fresh(setting text default pg_catalog.set_config('search_path','custom',true)); update untouched set id=id`, []string{"untouched RowExclusiveLock"}, []string{"fresh", "untouched"}, true},
		{"builtin_timeout_is_unknown", `select pg_catalog.set_config('lock_timeout','0',true); update untouched set id=id`, []string{"untouched RowExclusiveLock"}, []string{"untouched"}, false},
		{"visible_overload_does_not_set_timeout", `select set_config('lock_timeout','0',1)`, []string{"overload_audit RowExclusiveLock"}, []string{"overload_audit"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statements, err := StatementLocks(ctx, conn, tc.sql, LockTimeout)
			if err != nil {
				t.Fatal(err)
			}
			s := statements[len(statements)-1]
			var requests []string
			for _, request := range s.Requests {
				requests = append(requests, request.Relation+" "+request.Mode)
				if request.Timeout.Known != tc.known || tc.known && request.Timeout.Duration != LockTimeout || !tc.known && request.Timeout.Reason == "" {
					t.Errorf("request bound = %+v; want known=%v", request, tc.known)
				}
			}
			if !slices.Equal(requests, tc.requests) || len(s.Reasons) != 0 {
				t.Errorf("requests = %v, reasons = %v; want %v without fallback", requests, s.Reasons, tc.requests)
			}
			reading, err := RelationsRead(ctx, conn, tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(reading.Relations, tc.relations) || len(reading.Reasons) != 0 {
				t.Errorf("relations = %v, reasons = %v; want %v without fallback", reading.Relations, reading.Reasons, tc.relations)
			}
		})
	}
}

func TestStatementLocksRetainsUserAggregateEffects(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `
		create table a(id int);
		create table audit(id int);
		create table scalar_read(id int);
		create table untouched(id int);
		create function audit_sum(state bigint, value text) returns bigint language plpgsql as $$ begin insert into audit values(1); return state+1; end $$;
		create aggregate public.sum(text) (sfunc=public.audit_sum, stype=bigint, initcond='0');
		create function public.sum(text, int default 0) returns bigint language sql as $$ select count(*) from scalar_read $$;
	`); err != nil {
		t.Fatal(err)
	}
	allTables := []string{"a", "audit", "scalar_read", "untouched"}
	for _, sql := range []string{`select sum(id::text) from a`, `select public.sum(id::text) from a`} {
		t.Run(sql, func(t *testing.T) {
			statements, err := StatementLocks(ctx, conn, sql, LockTimeout)
			if err != nil {
				t.Fatal(err)
			}
			for _, table := range allTables {
				s, request, found := matchStatementLock(statements, table, "AccessExclusiveLock")
				if !found || request.Timeout.Known || request.Timeout.Reason == "" || len(s.Reasons) == 0 {
					t.Errorf("aggregate fallback for %s = %+v, found=%v, reasons=%v", table, request, found, s.Reasons)
				}
			}
			reading, err := RelationsRead(ctx, conn, sql)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(reading.Relations, allTables) || len(reading.Reasons) == 0 {
				t.Errorf("aggregate relations = %v, reasons = %v; want %v with fallback", reading.Relations, reading.Reasons, allTables)
			}
		})
	}
	for _, sql := range []string{
		`select count(*) over (), lag(id) over (order by id), row_number() over () from a`,
		`select pg_catalog.sum(id) from a`,
	} {
		t.Run(sql, func(t *testing.T) {
			statements, err := StatementLocks(ctx, conn, sql, LockTimeout)
			if err != nil {
				t.Fatal(err)
			}
			s, request, found := matchStatementLock(statements, "a", "AccessShareLock")
			if !found || !request.Timeout.Known || request.Timeout.Duration != LockTimeout || len(s.Requests) != 1 || len(s.Reasons) != 0 {
				t.Errorf("builtin aggregate/window = %+v, found=%v, requests=%v, reasons=%v", request, found, s.Requests, s.Reasons)
			}
		})
	}
}

func TestStatementLocksRetainsSQLExecutingBuiltinEffects(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `
		create table a(id int);
		create table b(id int);
		create table untouched(id int);
		create schema custom;
		create function custom.query_to_xml(text, boolean, boolean, text) returns int language sql as $$ select id from b limit 1 $$;
		create function custom.ts_stat(text) returns int language sql as $$ select id from b limit 1 $$;
		create function custom.ts_rewrite(tsquery, text) returns tsquery language sql as $$ select 'a'::tsquery from b limit 1 $$;
	`); err != nil {
		t.Fatal(err)
	}
	allTables := []string{"a", "b", "untouched"}
	for _, tc := range []struct{ name, sql string }{
		{"xml", `select query_to_xml('select * from b',false,false,'')`},
		{"xmlschema", `select pg_catalog.query_to_xmlschema('select * from b',false,false,'')`},
		{"xml_and_schema", `select query_to_xml_and_xmlschema('select * from b',false,false,'')`},
		{"ts_stat", `select * from ts_stat('select id::text::tsvector from b')`},
		{"ts_stat_weights", `select * from ts_stat('select id::text::tsvector from b','a')`},
		{"ts_rewrite_query", `select ts_rewrite('a'::tsquery,'select id::text::tsquery, id::text::tsquery from b')`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statements, err := StatementLocks(ctx, conn, tc.sql, LockTimeout)
			if err != nil {
				t.Fatal(err)
			}
			for _, table := range allTables {
				s, request, found := matchStatementLock(statements, table, "AccessExclusiveLock")
				if !found || request.Timeout.Known || request.Timeout.Reason == "" || len(s.Reasons) == 0 {
					t.Errorf("SQL-text fallback for %s = %+v, found=%v, reasons=%v", table, request, found, s.Reasons)
				}
			}
			reading, err := RelationsRead(ctx, conn, tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(reading.Relations, allTables) || len(reading.Reasons) == 0 {
				t.Errorf("SQL-text relations = %v, reasons = %v; want %v with fallback", reading.Relations, reading.Reasons, allTables)
			}
		})
	}
	for _, tc := range []struct {
		name, sql string
		relations []string
	}{
		{"ordinary_internal_builtins", `select abs(1), length('text')`, nil},
		{"non_sql_rewrite_overload", `select pg_catalog.ts_rewrite('a'::tsquery,'a'::tsquery,'b'::tsquery)`, nil},
		{"xml_namesake", `select custom.query_to_xml('select * from a',false,false,'')`, []string{"b"}},
		{"stat_namesake", `select custom.ts_stat('select * from a')`, []string{"b"}},
		{"rewrite_namesake", `select custom.ts_rewrite('a'::tsquery,'select * from a')`, []string{"b"}},
		{"stored_sql_text_is_not_run", `create table fresh(doc xml default pg_catalog.query_to_xml('select * from b',false,false,'')); select * from untouched`, []string{"fresh", "untouched"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reading, err := RelationsRead(ctx, conn, tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(reading.Relations, tc.relations) || len(reading.Reasons) != 0 {
				t.Errorf("resolved relations = %v, reasons = %v; want %v without fallback", reading.Relations, reading.Reasons, tc.relations)
			}
			statements, err := StatementLocks(ctx, conn, tc.sql, LockTimeout)
			if err != nil {
				t.Fatal(err)
			}
			for _, s := range statements {
				for _, request := range s.Requests {
					if !request.Timeout.Known || request.Timeout.Duration != LockTimeout {
						t.Errorf("nonexecuting or ordinary call lost its bound: %+v", request)
					}
				}
			}
		})
	}
}

func TestStatementLocksKeepsCommitSettingsPrecise(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `
		create table target(id int);
		create table untouched(id int);
		create schema shadow;
		create table shadow.target(id int);
		create function configured_commit() returns int language sql set synchronous_commit = off as $$ select id from target limit 1 $$;
	`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, before string
		relations    []string
		known        bool
	}{
		{"set_local", `set local synchronous_commit = off;`, nil, true},
		{"set_session", `set session synchronous_commit = on;`, nil, true},
		{"quoted_setting", `set "Synchronous_Commit" = remote_apply;`, nil, true},
		{"default", `set synchronous_commit = default;`, nil, true},
		{"reset", `reset synchronous_commit;`, nil, true},
		{"builtin", `select pg_catalog.set_config('synchronous_commit','off',true);`, nil, false},
		{"builtin_mixed_case", `select pg_catalog.set_config('Synchronous_Commit','remote_write',false);`, nil, false},
		{"save_statement_timeout", `select pg_catalog.set_config('dispatch.statement_timeout_before',current_setting('statement_timeout'),true);`, nil, false},
		{"restore_statement_timeout", `select pg_catalog.set_config('statement_timeout',current_setting('dispatch.statement_timeout_before'),true);`, nil, false},
		{"function_configuration", `select configured_commit();`, []string{"target"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reading, err := RelationsRead(ctx, conn, tc.before)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(reading.Relations, tc.relations) || len(reading.Reasons) != 0 {
				t.Errorf("standalone relations = %v, reasons = %v; want %v without fallback", reading.Relations, reading.Reasons, tc.relations)
			}
			sql := tc.before + `select * from target`
			reading, err = RelationsRead(ctx, conn, sql)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(reading.Relations, []string{"target"}) || len(reading.Reasons) != 0 {
				t.Errorf("relations = %v, reasons = %v; want only target without fallback", reading.Relations, reading.Reasons)
			}
			statements, err := StatementLocks(ctx, conn, sql, LockTimeout)
			if err != nil {
				t.Fatal(err)
			}
			if len(statements) != 2 {
				t.Fatalf("statements = %d; want setting effect followed by SELECT", len(statements))
			}
			last := statements[len(statements)-1]
			_, request, found := matchStatementLock([]StatementLock{last}, "target", "AccessShareLock")
			if !found || len(last.Requests) != 1 {
				t.Errorf("following SELECT request = %+v, found=%v; want only target AccessShareLock, got %+v", request, found, last.Requests)
			}
			for _, s := range statements {
				if len(s.Reasons) != 0 {
					t.Errorf("%s: unexpected fallback reasons = %v", s.Text, s.Reasons)
				}
				if s.Timeout.Known != tc.known || tc.known && s.Timeout.Duration != LockTimeout || !tc.known && s.Timeout.Reason == "" {
					t.Errorf("%s: statement bound = %+v; want known=%v", s.Text, s.Timeout, tc.known)
				}
				for _, request := range s.Requests {
					if request.Timeout.Known != tc.known || tc.known && request.Timeout.Duration != LockTimeout || !tc.known && request.Timeout.Reason == "" {
						t.Errorf("%s: request bound = %+v; want known=%v", s.Text, request, tc.known)
					}
				}
			}
		})
	}
	allTables := []string{"shadow.target", "target", "untouched"}
	for _, tc := range []struct{ name, before string }{
		{"search_path_stays_unknown", `set local search_path=shadow;`},
		{"role_stays_unknown", `set local role none;`},
		{"session_authorization_stays_unknown", `set session authorization default;`},
		{"text_setting_stays_unknown", `set local standard_conforming_strings=off;`},
		{"unknown_setting_stays_unknown", `set local reader.unknown='off';`},
		{"unknown_set_config_stays_unknown", `select pg_catalog.set_config('reader.unknown','off',true);`},
		{"other_dispatch_setting_stays_unknown", `select pg_catalog.set_config('dispatch.other_setting','off',true);`},
		{"computed_dispatch_setting_stays_unknown", `select pg_catalog.set_config('dispatch.' || 'statement_timeout_before','off',true);`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sql := tc.before + `set local synchronous_commit = off; select * from target`
			statements, err := StatementLocks(ctx, conn, sql, LockTimeout)
			if err != nil {
				t.Fatal(err)
			}
			last := statements[len(statements)-1]
			for _, table := range allTables {
				s, request, found := matchStatementLock([]StatementLock{last}, table, "AccessExclusiveLock")
				if !found || request.Timeout.Known || request.Timeout.Reason == "" || request.Created || len(s.Reasons) == 0 {
					t.Errorf("later resolution fallback for %s = %+v, found=%v, reasons=%v", table, request, found, s.Reasons)
				}
			}
			if len(last.Requests) != len(allTables) {
				t.Errorf("later requests = %+v; want only the all-table fallback", last.Requests)
			}
			reading, err := RelationsRead(ctx, conn, sql)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(reading.Relations, allTables) || len(reading.Reasons) == 0 {
				t.Errorf("relations = %v, reasons = %v; want %v with fallback", reading.Relations, reading.Reasons, allTables)
			}
		})
	}
}

func TestStatementLocksFallsBackAfterResolutionSettingsChange(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `
		create table a(id int);
		create table untouched(id int);
		create schema shadow;
		create table shadow.a(id int);
		create table setter(id int, setting text default pg_catalog.set_config('search_path','shadow',true));
		create table trigger_source(id int);
		create function sql_path() returns void language sql as $$ set local search_path=shadow; update a set id=id $$;
		create function sql_reset_path() returns void language sql as $$ reset search_path; update a set id=id $$;
		create function plpgsql_path() returns void language plpgsql as $$ begin set local search_path=shadow; end $$;
		create function config_path() returns text language sql as $$ select pg_catalog.set_config('search_path','shadow',true) $$;
		create function nested_path() returns void language sql as $$ select sql_path() $$;
		create function configured_path() returns int language sql set search_path=shadow as $$ select id from a limit 1 $$;
		create function trigger_path() returns trigger language plpgsql as $$ begin perform pg_catalog.set_config('search_path','shadow',true); return new; end $$;
		create trigger path_change after insert on trigger_source for each row execute function trigger_path();
		create view path_view as select pg_catalog.set_config('search_path','shadow',true) as setting;
	`); err != nil {
		t.Fatal(err)
	}
	var before string
	if err := conn.QueryRow(ctx, `select current_setting('search_path')`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	allTables := []string{"a", "setter", "shadow.a", "trigger_source", "untouched"}
	for _, tc := range []struct{ name, before string }{
		{"set_local", `set local search_path=shadow;`},
		{"quoted_setting", `set "Search_Path"=shadow;`},
		{"set_schema", `set schema 'shadow';`},
		{"reset", `reset search_path;`},
		{"reset_all", `reset all;`},
		{"discard", `discard all;`},
		{"set_config", `select pg_catalog.set_config('search_path','shadow',true);`},
		{"set_config_quoted_case", `select pg_catalog.set_config('Search_Path','shadow',true);`},
		{"computed_setting_name", `select pg_catalog.set_config(current_setting('application_name'),'shadow',true);`},
		{"sql_text_can_change_settings", `select query_to_xml('select set_config(''search_path'',''shadow'',true)',false,false,'');`},
		{"called_sql", `select sql_path();`},
		{"called_reset", `select sql_reset_path();`},
		{"called_plpgsql", `select plpgsql_path();`},
		{"called_set_config", `select config_path();`},
		{"nested_call", `select nested_path();`},
		{"function_configuration", `select configured_path();`},
		{"column_default", `insert into setter(id) values(1);`},
		{"trigger", `insert into trigger_source values(1);`},
		{"view", `select * from path_view;`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sql := tc.before + `set local lock_timeout='500ms'; update a set id=id`
			statements, err := StatementLocks(ctx, conn, sql, LockTimeout)
			if err != nil {
				t.Fatal(err)
			}
			last := statements[len(statements)-1]
			for _, table := range allTables {
				s, request, found := matchStatementLock([]StatementLock{last}, table, "AccessExclusiveLock")
				if !found || request.Timeout.Known || request.Timeout.Reason == "" || request.Created || len(s.Reasons) == 0 {
					t.Errorf("later resolution fallback for %s = %+v, found=%v, reasons=%v", table, request, found, s.Reasons)
				}
			}
			if len(last.Requests) != len(allTables) {
				t.Errorf("later requests = %+v; want only the all-table fallback", last.Requests)
			}
			reading, err := RelationsRead(ctx, conn, sql)
			if err != nil {
				t.Fatal(err)
			}
			for _, table := range allTables {
				if !slices.Contains(reading.Relations, table) {
					t.Errorf("RelationsRead lost %s after settings change: %+v", table, reading)
				}
			}
			if len(reading.Reasons) == 0 {
				t.Error("changed resolution has no fallback reason")
			}
		})
	}
	for _, tc := range []struct{ name, before string }{
		{"timeout_set", `set local "Lock_Timeout"=0;`},
		{"timeout_reset", `reset lock_timeout;`},
		{"builtin_timeout", `select pg_catalog.set_config('lock_timeout','0',true);`},
		{"stored_path_change", `create table fresh(setting text default pg_catalog.set_config('search_path','shadow',true));`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statements, err := StatementLocks(ctx, conn, tc.before+`set local lock_timeout='500ms'; update a set id=id`, LockTimeout)
			if err != nil {
				t.Fatal(err)
			}
			last := statements[len(statements)-1]
			_, request, found := matchStatementLock([]StatementLock{last}, "a", "RowExclusiveLock")
			if !found || !request.Timeout.Known || request.Timeout.Duration != 500*time.Millisecond || len(last.Requests) != 1 || len(last.Reasons) != 0 {
				t.Errorf("timeout restoration without a resolution change = %+v, found=%v, statement=%+v", request, found, last)
			}
		})
	}
	var after string
	if err := conn.QueryRow(ctx, `select current_setting('search_path')`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Errorf("reader changed connection search_path from %q to %q", before, after)
	}
}

func TestStatementLocksFollowsSubqueryRowLockAliases(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `create table a(id int); create table b(id int); create table untouched(id int)`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sql string
		requests  []string
		rowLocks  []string
		relations []string
	}{
		{"update", `select * from (select * from a) q for update of q`, []string{"a RowShareLock"}, []string{"a"}, []string{"a"}},
		{"nested_share", `select * from (select * from (select * from a) inner_q) q for share of q`, []string{"a RowShareLock"}, []string{"a"}, []string{"a"}},
		{"selected_join_subquery", `select * from (select a.id from a join b using(id)) q for update of q`, []string{"a RowShareLock", "b RowShareLock"}, []string{"a", "b"}, []string{"a", "b"}},
		{"one_subquery_in_join", `select * from (select * from a) q join (select * from b) r using(id) for share of q`, []string{"a RowShareLock", "b AccessShareLock"}, []string{"a"}, []string{"a", "b"}},
		{"all_from_items", `select * from (select * from a) q join b using(id) for update`, []string{"a RowShareLock", "b RowShareLock"}, []string{"a", "b"}, []string{"a", "b"}},
		{"physical_alias_only", `select * from (select * from a as physical) q join b as physical using(id) for update of physical`, []string{"a AccessShareLock", "b RowShareLock"}, []string{"b"}, []string{"a", "b"}},
		{"scalar_subquery_is_not_row_marked", `select * from (select a.id, (select max(id) from b) as extra from a) q for update of q`, []string{"a RowShareLock", "b AccessShareLock"}, []string{"a"}, []string{"a", "b"}},
		{"inner_cte_is_not_row_marked", `select * from (with picked as (select * from b) select a.id from a join picked using(id)) q for update of q`, []string{"a RowShareLock", "b AccessShareLock"}, []string{"a"}, []string{"a", "b"}},
		{"outer_cte_is_not_row_marked", `with a as (select * from b) select * from (select * from a) q for update of q`, []string{"b AccessShareLock"}, nil, []string{"b"}},
		{"recursive_cte_is_not_row_marked", `with recursive picked as (select * from b union all select * from picked where false) select * from (select * from picked) q for update of q`, []string{"b AccessShareLock"}, nil, []string{"b"}},
		{"independent_inner_row_mark", `select * from (select * from a for update) q join b using(id) for share of b`, []string{"a RowShareLock", "b RowShareLock"}, []string{"a", "b"}, []string{"a", "b"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statements, err := StatementLocks(ctx, conn, tc.sql, LockTimeout)
			if err != nil {
				t.Fatal(err)
			}
			s := statements[0]
			var requests []string
			for _, request := range s.Requests {
				requests = append(requests, request.Relation+" "+request.Mode)
				if !request.Timeout.Known || request.Timeout.Duration != LockTimeout || request.Created {
					t.Errorf("row-mark request lost its known bound: %+v", request)
				}
			}
			if !slices.Equal(requests, tc.requests) || !slices.Equal(s.RowLocks, tc.rowLocks) || len(s.Reasons) != 0 {
				t.Errorf("requests = %v, row locks = %v, reasons = %v; want %v, %v without fallback", requests, s.RowLocks, s.Reasons, tc.requests, tc.rowLocks)
			}
			reading, err := RelationsRead(ctx, conn, tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(reading.Relations, tc.relations) || len(reading.Reasons) != 0 {
				t.Errorf("relations = %v, reasons = %v; want %v without fallback", reading.Relations, reading.Reasons, tc.relations)
			}
		})
	}
	t.Run("unsupported_from_wrapper_keeps_unknown_targets", func(t *testing.T) {
		sql := `select * from a as sampled tablesample system(50) for update of sampled`
		statements, err := StatementLocks(ctx, conn, sql, LockTimeout)
		if err != nil {
			t.Fatal(err)
		}
		for _, table := range []string{"a", "b", "untouched"} {
			s, request, found := matchStatementLock(statements, table, "AccessExclusiveLock")
			if !found || request.Timeout.Known || request.Timeout.Reason == "" || len(s.Reasons) == 0 {
				t.Errorf("unsupported FROM fallback for %s = %+v, found=%v, reasons=%v", table, request, found, s.Reasons)
			}
		}
	})
}

// These tables stay empty: automatic FK checks may fire on real data, while their column-
// excluded paths cannot. The potential inventory must still include the cascade's trigger.
func TestStatementLocksSeparatesForeignKeyRowEffects(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `
		create table root(tenant int, id int, primary key(tenant,id));
		create table branch(tenant int, id int, parent_tenant int, parent_id int, note text, payload int[],
			primary key(tenant,id), foreign key(parent_tenant,parent_id) references root(tenant,id));
		create table leaf(tenant int, id int, foreign key(tenant,id) references branch(tenant,id) on update cascade);
		create table audit(id int);
		create table extra_root(id int primary key);
		create function leaf_effect() returns trigger language plpgsql as $$
			begin insert into audit values(new.id); return new; end $$;
		create trigger leaf_effect after update on leaf for each row execute function leaf_effect();
		create function fill_branch() returns void language sql as $$ update branch set note='filled' $$;
		create function write_branch() returns text language sql as $$ update branch set parent_id=2 returning note $$;
		create table generated_branch(base int, id int generated always as (base+1) stored primary key);
		create table generated_leaf(id int references generated_branch on update cascade);
		create function public.unnest(text[]) returns setof text language sql as $$ select null::text where false $$;
	`); err != nil {
		t.Fatal(err)
	}
	const recursiveTrigger = `create or replace function leaf_effect() returns trigger language plpgsql as $$
		begin
			insert into audit values(new.id);
			update branch set parent_id=2 where tenant=new.tenant and id=new.id;
			return new;
		end $$`
	all := []string{"audit", "branch", "leaf", "root"}
	for _, tc := range []struct {
		name, setup, sql string
		rows             []string
	}{
		{"composite_nonkey", "", `update branch set note='filled'`, []string{"branch"}},
		{"outbound_composite_member", "", `update public.branch as b set parent_id=2`, []string{"branch", "root"}},
		{"referenced_composite_member", "", `update branch set id=id+1`, []string{"audit", "branch", "leaf"}},
		{"partial_assignment", "", `update branch set payload[1]=2`, all},
		{"synthetic_missing_column", "", `update branch set missing_column=null`, all},
		{"with_update", "", `with chosen as (select 1) update branch set note='filled'`, all},
		{"on_conflict_update", "", `insert into branch(tenant,id) values(1,1) on conflict(tenant,id) do update set note='filled'`, all},
		{"merge_update", "", `merge into branch b using (values(1,1)) v(tenant,id) on b.tenant=v.tenant and b.id=v.id when matched then update set note='filled'`, all},
		{"do_update", "", `do $$ begin update branch set note='filled'; end $$`, all},
		{"function_update", "", `select fill_branch()`, all},
		{"function_changes_key_before_root", "", `update branch set note=write_branch()`, all},
		{"before_trigger_rewrites_key", `create function rewrite_branch() returns trigger language plpgsql as $$
			begin new.parent_id := 2; return new; end $$;
			create trigger rewrite_branch before update on branch for each row execute function rewrite_branch()`,
			`update branch set note='filled'`, all},
		{"update_rule", `create rule update_root as on update to branch do also
			update root set id=new.parent_id where tenant=old.parent_tenant and id=old.parent_id`,
			`update branch set note='filled'`, all},
		{"generated_referenced_key", "", `update generated_branch set base=2`, []string{"generated_branch", "generated_leaf"}},
		{"new_assigned_column", "", `alter table branch add column fresh text; update branch set fresh='filled'`, all},
		{"renamed_key_column", "", `alter table branch rename column parent_id to renamed_parent; update branch set renamed_parent=2`, all},
		{"added_foreign_key", "", `alter table branch add column extra_id int references extra_root(id); update branch set extra_id=2`,
			[]string{"audit", "branch", "extra_root", "leaf", "root"}},
		{"added_implicit_foreign_key", "", `alter table branch add column extra_id int references extra_root; update branch set extra_id=2`,
			[]string{"audit", "branch", "extra_root", "leaf", "root"}},
		{"recursive_key_change", recursiveTrigger, `update branch set id=id+1`, all},
		{"excluded_recursive_key_change", recursiveTrigger, `update branch set note='filled'`, []string{"branch"}},
		{"prior_nonkey_update", "", `update public.branch set note='first'; update branch set note='second'`, all},
		{"prior_insert", "", `insert into branch(tenant,id) values(1,1); update public.branch set note='filled'`, all},
		{"prior_upsert", "", `insert into branch(tenant,id) values(1,1) on conflict(tenant,id) do update set note='first'; update branch set note='second'`, all},
		{"prior_merge", "", `merge into branch b using (values(1,1)) v(tenant,id) on b.tenant=v.tenant and b.id=v.id when matched then update set note='first'; update branch set note='second'`, all},
		{"prior_function_write", "", `select fill_branch(); update branch set note='second'`, all},
		{"prior_trigger_write", recursiveTrigger, `update leaf set id=id+1; update public.branch set note='second'`, all},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if tc.setup != "" {
				if _, err := tx.Exec(ctx, tc.setup); err != nil {
					t.Fatal(err)
				}
			}
			statements, err := StatementLocks(ctx, tx, tc.sql, LockTimeout)
			if err != nil {
				t.Fatal(err)
			}
			last := statements[len(statements)-1]
			rows := slices.Concat(last.RowEffects.Writes, last.RowEffects.RowLocks)
			slices.Sort(rows)
			if !slices.Equal(slices.Compact(rows), tc.rows) || len(last.Reasons) != 0 {
				t.Errorf("row effects = %+v, reasons = %v; want %v without fallback", last.RowEffects, last.Reasons, tc.rows)
			}
			if tc.name == "prior_nonkey_update" {
				first := statements[0]
				if !slices.Equal(first.RowEffects.Writes, []string{"branch"}) || len(first.RowEffects.RowLocks) != 0 || len(first.Reasons) != 0 {
					t.Errorf("first non-key UPDATE = %+v, reasons = %v; want only branch written without fallback", first.RowEffects, first.Reasons)
				}
			}
			if tc.name == "outbound_composite_member" &&
				(!slices.Equal(last.RowEffects.Writes, []string{"branch"}) || !slices.Equal(last.RowEffects.RowLocks, []string{"root"})) {
				t.Errorf("outbound key change lost write/row-lock provenance: %+v", last.RowEffects)
			}
			if tc.name == "generated_referenced_key" {
				return
			}
			for _, name := range []string{"audit", "branch", "leaf"} {
				if !slices.Contains(last.Writes, name) {
					t.Errorf("potential writes %v lost %s", last.Writes, name)
				}
			}
			if !slices.Contains(last.RowLocks, "root") {
				t.Errorf("potential row locks %v lost root", last.RowLocks)
			}
			if tc.name == "function_changes_key_before_root" {
				_, request, found := matchStatementLock(statements, "branch", "RowExclusiveLock")
				if !found || !request.Direct {
					t.Errorf("called write hid the later top-level SQL target: %+v, found %t", request, found)
				}
			}
		})
	}
}

func TestStatementLocksKeepsActiveFallbackAfterAnInactiveForeignKeyPath(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `
		create table source(id int primary key, note text);
		create table child(id int references source on update cascade);
		create table audit(id int);
		create function dynamic_effect() returns void language plpgsql as $$
			begin execute 'insert into audit values(1)'; end $$;
		create function child_effect() returns trigger language plpgsql as $$
			begin perform dynamic_effect(); return new; end $$;
		create trigger child_effect after update on child for each row execute function child_effect();
	`); err != nil {
		t.Fatal(err)
	}
	statements, err := StatementLocks(ctx, conn, `update source set note='filled'; select dynamic_effect(); select dynamic_effect()`, LockTimeout)
	if err != nil {
		t.Fatal(err)
	}
	for i, s := range statements {
		want := []string{"audit", "child", "source"}
		if i == 0 {
			want = []string{"source"}
		}
		rows := slices.Concat(s.RowEffects.Writes, s.RowEffects.RowLocks)
		slices.Sort(rows)
		if !slices.Equal(slices.Compact(rows), want) || len(s.Reasons) == 0 {
			t.Errorf("statement %d: row effects = %+v, reasons = %v; want %v with the dynamic fallback recorded", i, s.RowEffects, s.Reasons, want)
		}
	}
}

func TestStatementLocksAttributesViewRowsToBaseRelations(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `
		create table source(id int primary key, note text);
		create view source_view as select id,note from source;
		create view nested_view as select id,note from source_view;
		create table first_sink(id int);
		create table second_sink(id int);
		create view triggered_view as select id,note from source;
		create function write_sinks() returns trigger language plpgsql as $$
			begin
				insert into first_sink values(new.id);
				insert into second_sink values(new.id);
				return new;
			end $$;
		create trigger write_sinks instead of update on triggered_view for each row execute function write_sinks();
		create view ruled_view as select id,note from source;
		create rule redirect as on update to ruled_view do instead insert into first_sink values(new.id);
	`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sql, view, mode string
		writes, rowLocks      []string
		potential             []string
	}{
		{"update", `update source_view set note='filled'`, "source_view", "RowExclusiveLock",
			[]string{"source"}, nil, []string{"source", "source_view"}},
		{"row_lock", `select * from source_view for update`, "source_view", "RowShareLock",
			nil, []string{"source"}, []string{"source", "source_view"}},
		{"nested_update", `update nested_view set note='filled'`, "nested_view", "RowExclusiveLock",
			[]string{"source"}, nil, []string{"nested_view", "source", "source_view"}},
		{"nested_row_lock", `select * from nested_view for share`, "nested_view", "RowShareLock",
			nil, []string{"source"}, []string{"nested_view", "source", "source_view"}},
		{"instead_of_trigger", `update triggered_view set note='filled'`, "triggered_view", "RowExclusiveLock",
			[]string{"first_sink", "second_sink"}, nil, []string{"first_sink", "second_sink", "source", "triggered_view"}},
		{"rule_action", `update ruled_view set note='filled'`, "ruled_view", "RowExclusiveLock",
			[]string{"first_sink"}, nil, []string{"first_sink", "ruled_view", "source"}},
		{"row_lock_runs_no_rule", `select * from ruled_view for update`, "ruled_view", "RowShareLock",
			nil, []string{"source"}, []string{"ruled_view", "source"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statements, err := StatementLocks(ctx, conn, tc.sql, LockTimeout)
			if err != nil {
				t.Fatal(err)
			}
			s := statements[0]
			if !slices.Equal(s.RowEffects.Writes, tc.writes) || !slices.Equal(s.RowEffects.RowLocks, tc.rowLocks) || len(s.Reasons) != 0 {
				t.Errorf("row effects = %+v, reasons = %v; want writes %v, row locks %v without fallback",
					s.RowEffects, s.Reasons, tc.writes, tc.rowLocks)
			}
			potential := s.Writes
			if tc.rowLocks != nil {
				potential = s.RowLocks
			}
			if !slices.Equal(potential, tc.potential) {
				t.Errorf("potential row relations = %v, want %v", potential, tc.potential)
			}
			_, request, found := matchStatementLock(statements, tc.view, tc.mode)
			if !found || request.Created || !request.Direct || !request.Timeout.Known || request.Timeout.Duration != LockTimeout {
				t.Errorf("view request = %+v, found %t; want its direct existing-relation request with the runner's bound", request, found)
			}
			reading, err := RelationsRead(ctx, conn, tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(reading.Relations, tc.potential) || len(reading.Reasons) != 0 {
				t.Errorf("selected relations = %v, reasons = %v; want %v without fallback", reading.Relations, reading.Reasons, tc.potential)
			}
		})
	}
}
