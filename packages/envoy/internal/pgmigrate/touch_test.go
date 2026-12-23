package pgmigrate

import (
	"reflect"
	"testing"
)

// Touches gives each object a statement may change, a column or a constraint alone as TouchPart and
// every other change of a relation, a drop constraint's among them, as TouchRelation, and a row reads
// each statement kind the reader gives.
func TestTouchesNamesWhatEachKindChanges(t *testing.T) {
	t.Parallel()
	touch := func(kind TouchKind) func(string) Touch {
		return func(name string) Touch { return Touch{Kind: kind, Relation: RelationName{Name: name}} }
	}
	rel, part, typ, function := touch(TouchRelation), touch(TouchPart), touch(TouchType), touch(TouchFunction)
	placeholder := Touch{Kind: TouchRelation, Relation: RelationName{Placeholder: "%I"}, Any: true}
	rows := []struct {
		sql  string
		want []Touch
	}{
		{"update t set c = 1", nil},
		{"create trigger g before insert on t for each row execute function f()", []Touch{part("t")}},
		{"comment on table t is 'x'", []Touch{part("t")}},
		{"lock table t in share mode", []Touch{part("t")}},
		{"grant select on t to public", []Touch{part("t")}},
		{"alter table t drop column c", []Touch{part("t")}},
		{"alter table t add constraint k check (c > 0)", []Touch{part("t")}},
		{"alter table t rename constraint k to k2", []Touch{part("t")}},
		{"alter table t rename column a to b", []Touch{part("t")}},
		{"alter table t add column c int", []Touch{part("t")}},
		{"alter table p detach partition q", []Touch{rel("p"), rel("q")}},
		{"alter table t drop constraint k", []Touch{rel("t")}},
		{"drop table t", []Touch{rel("t")}},
		{"drop view v", []Touch{rel("v")}},
		{"drop sequence s", []Touch{rel("s")}},
		{"truncate t", []Touch{rel("t")}},
		{"create table t (c int)", []Touch{rel("t")}},
		{"create table if not exists t (c int)", []Touch{rel("t")}},
		{"create table q partition of p for values in (1)", []Touch{rel("q"), rel("p")}},
		{"create table c () inherits (t)", []Touch{rel("c"), rel("t")}},
		{"alter table t rename to u", []Touch{rel("t"), rel("u")}},
		{"alter index x rename to y", []Touch{rel("x"), rel("y")}},
		{"create index i on t (c)", []Touch{rel("t"), rel("i")}},
		{"drop index x", []Touch{rel("x")}},
		{"reindex table t", []Touch{rel("t")}},
		{"reindex index x", []Touch{rel("x")}},
		{"alter index x set tablespace pg_default", []Touch{rel("x")}},
		{"cluster t using x", []Touch{rel("t")}},
		{"alter table t add constraint k unique (c)", []Touch{rel("t")}},
		{"alter table t alter column c type bigint", []Touch{rel("t")}},
		{"alter table t set logged", []Touch{rel("t")}},
		{"alter table p attach partition q for values in (1)", []Touch{rel("p"), rel("q")}},
		{"alter table t set tablespace pg_default", []Touch{rel("t")}},
		{"drop type d", []Touch{typ("d")}},
		{"alter type e rename to e2", []Touch{typ("e"), typ("e2")}},
		{"alter type c add attribute b int", []Touch{typ("c")}},
		{"alter domain d set default 1", []Touch{typ("d")}},
		{"drop function ib_f(int)", []Touch{function("ib_f")}},
		{"create function ib_f() returns int language sql as 'select 1'", []Touch{function("ib_f")}},
		{"alter function ib_f() stable", []Touch{function("ib_f")}},
		{"alter function ib_f() rename to ib_g", []Touch{function("ib_f"), function("ib_g")}},
		{"create view v as select 1", nil},
		{"create type e as enum ('a')", nil},
		{"refresh materialized view m", nil},
		{"alter schema s rename to s2", nil},
		{"create role r", nil},
		{"do $$ begin execute 'create index ' || 'x on t (c)'; end $$", nil},
		{"do $$ begin execute format('create index x on %I (c)', 't'); end $$", []Touch{placeholder, rel("x")}},
		{"do $$ begin execute format('drop index %I', 'x'); end $$", []Touch{placeholder}},
		{"do $$ begin execute format('alter table t add constraint k %s', 'unique (c)'); end $$", []Touch{rel("t")}},
	}
	covered := map[reflect.Type]bool{}
	for _, row := range rows {
		statements, err := ReadStatements(row.sql)
		if err != nil {
			t.Fatalf("ReadStatements(%q): %v", row.sql, err)
		}
		covered[reflect.TypeOf(statements[0])] = true
		if got := Touches(statements[0]); !reflect.DeepEqual(got, row.want) {
			t.Errorf("Touches of %q (%#v) = %#v, want %#v", row.sql, statements[0], got, row.want)
		}
	}
	for _, kind := range StatementKinds() {
		if !covered[reflect.TypeOf(kind)] {
			t.Errorf("no row reads a %T", kind)
		}
	}
}
