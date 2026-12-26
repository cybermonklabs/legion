package pgmigrate

import (
	"reflect"
	"testing"
)

func TestTouchesNamesWhatEachKindChanges(t *testing.T) {
	t.Parallel()
	touch := func(kind TouchKind, reach TouchReach) func(string) Touch {
		return func(name string) Touch { return Touch{Kind: kind, Relation: RelationName{Name: name}, Reach: reach} }
	}
	rel, part := touch(TouchRelation, TouchInheritance), touch(TouchPart, TouchInheritance)
	typ, function := touch(TouchType, TouchOwn), touch(TouchFunction, TouchOwn)
	own, partitions := touch(TouchRelation, TouchOwn), touch(TouchRelation, TouchPartitions)
	identity := touch(TouchIdentity, TouchInheritance)
	placeholder := Touch{Kind: TouchRelation, Relation: RelationName{Placeholder: "%I"}, Reach: TouchAny}
	rows := []struct {
		sql  string
		want []Touch
	}{
		{"update t set c = 1", nil},
		{"create trigger g before insert on t for each row execute function f()", []Touch{part("t")}},
		{"comment on table t is 'x'", []Touch{part("t")}},
		{"lock table t in share mode", []Touch{part("t")}},
		{"grant select on t to public", []Touch{part("t")}},
		{"alter table t drop column c", []Touch{rel("t")}},
		{"alter table t add constraint k check (c > 0)", []Touch{part("t")}},
		{"alter table t rename constraint k to k2", []Touch{rel("t")}},
		{"alter table t add constraint k unique using index i", []Touch{rel("t")}},
		{"alter table t add primary key using index i", []Touch{rel("t")}},
		{"alter trigger g on t rename to g2", []Touch{rel("t")}},
		{"alter table t rename column a to b", []Touch{part("t")}},
		{"alter table t add column c int", []Touch{part("t")}},
		{"alter table p detach partition q", []Touch{identity("p"), identity("q")}},
		{"alter table t drop constraint k", []Touch{rel("t")}},
		{"drop table t", []Touch{identity("t")}},
		{"drop view v", []Touch{identity("v")}},
		{"drop sequence s", []Touch{identity("s")}},
		{"truncate t", []Touch{rel("t")}},
		{"truncate only t", []Touch{own("t")}},
		{"truncate t cascade", []Touch{{Kind: TouchRelation, Relation: RelationName{Name: "t"}, Reach: TouchAny}}},
		{"create table t (c int)", []Touch{identity("t")}},
		{"create table if not exists t (c int)", []Touch{identity("t")}},
		{"create table q partition of p for values in (1)", []Touch{identity("q"), identity("p")}},
		{"create table c () inherits (t)", []Touch{identity("c"), identity("t")}},
		{"alter table t rename to u", []Touch{identity("t"), identity("u")}},
		{"alter index x rename to y", []Touch{identity("x"), identity("y")}},
		{"create index i on t (c)", []Touch{partitions("t"), own("i")}},
		{"create index i on only t (c)", []Touch{own("t"), own("i")}},
		{"drop index x", []Touch{partitions("x")}},
		{"reindex table t", []Touch{rel("t")}},
		{"reindex index x", []Touch{partitions("x")}},
		{"alter index x set tablespace pg_default", []Touch{partitions("x")}},
		{"cluster t using x", []Touch{rel("t")}},
		{"alter table t add constraint k unique (c)", []Touch{rel("t")}},
		{"alter table t alter column c type bigint", []Touch{rel("t")}},
		{"alter table t set logged", []Touch{rel("t")}},
		{"alter table p attach partition q for values in (1)", []Touch{identity("p"), identity("q")}},
		{"alter table t set tablespace pg_default", []Touch{identity("t")}},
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
		{"do $$ begin execute format('create index x on %I (c)', 't'); end $$", []Touch{placeholder, own("x")}},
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
