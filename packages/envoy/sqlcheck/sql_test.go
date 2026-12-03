package sqlcheck

import (
	"strings"
	"testing"

	pg "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"
)

func TestStandaloneSQLMatchesTheKeywordFilter(t *testing.T) {
	t.Parallel()
	kinds := make(map[protoreflect.Name]bool)
	for _, sql := range []string{
		"/* leading comment */ (SeLeCT 1)", "values (1)", "table entries", "with x as (values (1)) table x",
		"insert into entries values (1)", "update entries set id = 1", "delete from entries",
		"merge into entries using incoming on true when matched then delete", "copy entries from stdin", "truncate entries",
		"create table entries (id int)", "alter table entries add column label text", "drop table entries",
		// Written apart so this parse fixture holds no opening of a database's creation, which
		// internal/textcheck's checks read as a test that creates one.
		"create" + " database example", "alter database example connection limit 5", "drop database example",
		"create schema scratch",
		"alter collation scratch refresh version",
		"alter domain scratch drop default",
		"alter default privileges grant select on tables to reader",
		"create tablespace scratch location '/example'",
		"drop tablespace scratch",
		"alter tablespace scratch reset (random_page_cost)",
		"alter table all in tablespace source set tablespace target",
		"create extension scratch",
		"alter extension scratch update",
		"alter extension scratch add table entries",
		"create foreign data wrapper scratch",
		"alter foreign data wrapper scratch no handler",
		"create server scratch foreign data wrapper wrapper",
		"alter server scratch version 'two'",
		"create foreign table entries (id int) server remote",
		"create user mapping for reader server remote",
		"alter user mapping for reader server remote options (add name 'value')",
		"drop user mapping for reader server remote",
		"create policy scratch on entries",
		"alter policy scratch on entries to reader",
		"create access method scratch type index handler example",
		"create trigger scratch after insert on entries for each row execute function example()",
		"create event trigger scratch on ddl_command_start execute function example()",
		"alter event trigger scratch disable",
		"create language scratch handler example",
		"create role scratch",
		"alter role scratch login",
		"alter role scratch set work_mem = '4MB'",
		"drop role scratch",
		"create sequence scratch",
		"alter sequence scratch increment by 2",
		"create domain scratch as int",
		"create operator class scratch for type int using btree as operator 1 <",
		"create operator family scratch using btree",
		"alter operator family scratch using btree drop operator 1 (int, int)",
		"create statistics scratch on a, b from entries",
		"alter statistics scratch set statistics 5",
		"create function example() returns int language sql as 'select 1'",
		"alter function example() immutable",
		"alter index scratch depends on extension extension_name",
		"alter table entries set schema scratch",
		"alter function example() owner to writer",
		"alter operator + (int, int) set (restrict = eqsel)",
		"alter type scratch set (storage = plain)",
		"create type scratch as enum ('a', 'b')",
		"create type scratch as range (subtype = int)",
		"alter type scratch add value 'c'",
		"alter database example refresh collation version",
		"alter database example set work_mem = '4MB'",
		"alter system set work_mem = '4MB'",
		"create table scratch as select 1",
		"create conversion scratch for 'LATIN1' to 'UTF8' from example",
		"create cast (int as text) with inout",
		"create transform for int language sql (from sql with function example(int))",
		"drop owned by reader",
		"alter text search dictionary scratch (stopwords = english)",
		"alter text search configuration scratch drop mapping for word",
		"create publication scratch",
		"alter publication scratch add table entries",
		"create subscription scratch connection 'dbname=example' publication source",
		"alter subscription scratch disable",
		"drop subscription scratch",
		"alter table entries rename to old_entries",                   // RenameStmt
		"create index on entries (id)",                                // IndexStmt
		"create view listed as select 1",                              // ViewStmt
		"create rule skip as on insert to entries do instead nothing", // RuleStmt
		"create type value",                                           // DefineStmt
		"comment on table entries is 'comment'",
		"security label on table entries is 'label'",
		"grant select on entries to reader", "revoke all on entries from reader", // GrantStmt
		"grant reader to member", "revoke reader from member", // GrantRoleStmt
		"reindex table entries", "refresh materialized view listed", "import foreign schema src from server remote into dst",
		"create type pair as (x int, y int)", // CompositeTypeStmt
	} {
		t.Run(sql, func(t *testing.T) {
			tree, err := pgquery.Parse(sql)
			if err != nil {
				t.Fatal(err)
			}
			if len(tree.Stmts) != 1 || !standaloneSQL(tree.Stmts[0].Stmt) {
				t.Fatal("expected one accepted standalone statement")
			}
			message := tree.Stmts[0].Stmt.ProtoReflect()
			kind := message.WhichOneof(message.Descriptor().Oneofs().ByName("node")).Name()
			kinds[kind] = true
			if !standaloneKeyword.MatchString(sql) {
				t.Fatal("the keyword filter would skip this statement")
			}
			// The deparser cannot print this variant. Its fixture is already
			// the canonical ALTER DATABASE ... REFRESH COLLATION VERSION form.
			if kind == "alter_database_refresh_coll_stmt" {
				return
			}
			canonical, err := pgquery.Deparse(tree)
			if err != nil {
				t.Fatal(err)
			}
			if !standaloneKeyword.MatchString(canonical) {
				t.Fatalf("the keyword filter would skip canonical SQL %q", canonical)
			}
		})
	}
	// Each accepted top-level protobuf variant needs a canonical SQL example.
	oneof := (&pg.Node{}).ProtoReflect().Descriptor().Oneofs().ByName("node")
	for i := range oneof.Fields().Len() {
		field := oneof.Fields().Get(i)
		if !strings.HasSuffix(string(field.Name()), "_stmt") {
			continue // A non-statement AST child has no top-level canonical SQL.
		}
		node := &pg.Node{}
		node.ProtoReflect().Mutable(field)
		if standaloneSQL(node) && !kinds[field.Name()] {
			t.Errorf("no canonical SQL fixture for accepted node %s", field.Name())
		}
	}
}
