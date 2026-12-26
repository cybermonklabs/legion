package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// An added column's type and a type change's target are judged by the reader's separate fields,
// never by syntax parsed back out of a decoded name: a constrained domain named "int4[]" or
// "int4(20)" is a scalar domain whose check rewrites things, so a column of it is refused above the
// bound before the run, and a type change to s.text, written with a schema the binary-coercible
// exception cannot read, is refused there too. A real nullable integer[] with no default and a
// change to pg_catalog.text of an unindexed varchar apply.
func TestTheGuardKeepsTypeNamesApartFromTypeSyntax(t *testing.T) {
	t.Parallel()
	runGuardRows(t, []guardRow{
		{name: "a scalar constrained domain whose name ends in brackets",
			before: []string{`create domain "int4[]" as integer check (value >= 0)`}, bound: guardBelowThings,
			pending: []string{`alter table things add column z "int4[]"`}, refused: []string{"add column z", "int4[]", "domain whose chain holds a constraint"}},
		{name: "a scalar constrained domain whose name contains a modifier",
			before: []string{`create domain "int4(20)" as integer check (value >= 0)`}, bound: guardBelowThings,
			pending: []string{`alter table things add column z "int4(20)"`}, refused: []string{"add column z", "int4(20)", "domain whose chain holds a constraint"}},
		{name: "a type change to another schema's constrained text domain",
			direct: []string{"create schema s; create domain s.text as text check (value <> '')"}, bound: guardBelowThings,
			pending: []string{"alter table things alter column v type s.text"}, refused: []string{"alter column v type s.text", "s.text", "binary-coercible"}},
		{name: "control: a real nullable integer array with no default", bound: guardBelowThings,
			pending: []string{"alter table things add column z integer[]"}},
		{name: "control: a pg_catalog-qualified binary-coercible type change", bound: guardBelowThings,
			pending: []string{"alter table things alter column v type pg_catalog.text"}},
	})
}

func TestTheGuardRemeasuresOverlappingInheritanceTrees(t *testing.T) {
	t.Parallel()
	const overlap = `create table ib_parent (a integer);
		create table ib_left () inherits (ib_parent);
		create table ib_right () inherits (ib_parent);
		alter table things inherit ib_left;
		alter table things inherit ib_right;
		create table ib_overlap_before as select pg_total_relation_size('things') as bytes,
			(select count(*) from things) as rows`
	rig := newGuardRig(t)
	row := guardRow{
		before: []string{overlap},
		bound:  guardBelowThings,
		pending: []string{
			"truncate ib_left",
			"alter table ib_right add column z integer generated always as (a * 2) stored",
		},
	}
	outcome := rig.run(t, row)
	outcome.requireApplied(t, 2)
	var beforeBytes, afterBytes, beforeRows, afterRows int64
	var storedColumns int
	if err := outcome.store.Pool.QueryRow(context.Background(), `select b.bytes, pg_total_relation_size('things'),
		b.rows, (select count(*) from things),
		(select count(*) from pg_attribute where attrelid in ('ib_right'::regclass, 'things'::regclass)
			and attname = 'z' and attgenerated = 's' and not attisdropped)
		from ib_overlap_before b`).Scan(&beforeBytes, &afterBytes, &beforeRows, &afterRows, &storedColumns); err != nil {
		t.Fatalf("read the shared descendant and its generated column after the run: %v", err)
	}
	if limit := outcome.store.LargeTableBytes(); beforeBytes <= limit || afterBytes > limit {
		t.Errorf("the shared descendant had %d bytes before the run and %d after it at bound %d; want above then at or below",
			beforeBytes, afterBytes, limit)
	}
	if beforeRows != 100 || afterRows != 0 || storedColumns != 2 {
		t.Errorf("the shared descendant had %d rows before the run and %d after it, with %d stored columns z; want 100, 0 and 2",
			beforeRows, afterRows, storedColumns)
	}
	for _, control := range []guardRow{
		{name: "without the truncate the shared descendant stays large", before: []string{overlap}, bound: guardBelowThings,
			pending: []string{"alter table ib_right add column z integer generated always as (a * 2) stored"},
			refused: []string{"add column z", "ib_right"}},
		{name: "a call grows the shared descendant after the preflight read", before: []string{overlap, guardFillT}, bound: guardAtThings,
			pending: []string{"create table marker_overlap (x integer)", "select fill_t();\nalter table ib_right add column z integer generated always as (a * 2) stored"},
			refused: []string{"add column z", "ib_right"}, measured: true, applied: 1,
			stands: []string{"exists (select from things where id > 100000)"}},
	} {
		t.Run(control.name, func(t *testing.T) {
			rig.run(t, control).check(t, control)
		})
	}
}

func TestAStatementOnAnIndexIsJudgedByTheTableItsNameResolvesTo(t *testing.T) {
	t.Parallel()
	const skipped = "create table ib_new (c integer);\ncreate index if not exists things_note on ib_new (c);\n"
	const siblings = `create table ib_parent (a integer);
		create table ib_small () inherits (ib_parent);
		insert into ib_small values (1);
		alter table things inherit ib_parent`
	rig := newGuardRig(t)
	for _, row := range []guardRow{
		{name: "reindex index things_note after a call fills things, with things at the bound before the run", before: []string{guardFillT}, bound: guardAtThings,
			pending: []string{"create table marker_names (x integer)", "select fill_t();\nreindex index things_note"},
			refused: []string{"reindex index", "things_note", "things"}, measured: true, applied: 1, stands: []string{"exists (select from things where id > 100000)"}},
		{name: "reindex index of things' index after a build if not exists of its name on a new table", bound: guardBelowThings,
			pending: []string{"create table marker_names (x integer)", skipped + "reindex index things_note"},
			refused: []string{"reindex index", "things_note", "things"}, measured: true, applied: 1, stands: standing("ib_new")},
		{name: "alter index set tablespace of things' index after a build if not exists of its name on a new table", bound: guardBelowThings,
			pending: []string{"create table marker_names (x integer)", skipped + "alter index things_note set tablespace pg_default"},
			refused: []string{"alter index", "things_note", "things"}, measured: true, applied: 1, stands: standing("ib_new")},
		{name: "reindex index things_note alone", bound: guardBelowThings,
			pending: []string{"create table marker_names (x integer)", "reindex index things_note"}, refused: []string{"reindex index", "things_note"}},
		{name: "reindex index of the run's own build on the new table", bound: guardBelowThings,
			pending: []string{"create table marker_names (x integer)", "create table ib_new (c integer);\ncreate index if not exists ib_new_c on ib_new (c);\nreindex index ib_new_c"}},
		{name: "a plain build on a large sibling after touching a small child", before: []string{siblings}, bound: guardBelowThings,
			pending: []string{"alter table ib_small rename to ib_smaller", "create index things_n on things (n)"},
			refused: []string{"create index", "things"}},
		{name: "a plain build on a small sibling after touching a large child", before: []string{siblings}, bound: guardBelowThings,
			pending: []string{"alter table things rename constraint things_kind_check to things_kind_checked", "create index ib_small_a on ib_small (a)"}},
		{name: "a type change on a large ancestor after indexing its small child", before: []string{siblings}, bound: guardBelowThings,
			pending: []string{"create index ib_small_a on ib_small (a)", "alter table ib_parent alter column a type oid"},
			refused: []string{"alter column a type oid", "ib_parent", "an index of the table, of a partition or of an inheritance child names the column"}, measured: true, applied: 1},
		{name: "a stored column on an ancestor after truncating its large child", before: []string{siblings}, bound: guardBelowThings,
			pending: []string{"truncate things", "alter table ib_parent add column z integer generated always as (a * 2) stored"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig.run(t, row).check(t, row)
		})
	}
	const snapshot = `create table ib_index_before as
		select c.relname::text as index_name, i.indexrelid as index_oid, i.indrelid as table_oid, c.relfilenode as file,
			t.relfilenode as table_file, pg_total_relation_size(i.indrelid) as table_bytes
		from pg_class c join pg_index i on i.indexrelid = c.oid join pg_class t on t.oid = i.indrelid
		where c.relname in ('old_key', 'big_key', 'small_key')`
	const inheritedLarge = `create table ib_parent (c integer);
		create table ib_middle () inherits (ib_parent);
		create table ib_big () inherits (ib_middle);
		insert into ib_big select g from generate_series(1, 20000) g;
		alter table ib_big add constraint old_key unique (c);
		create table ib_small (id integer constraint small_key unique);
		insert into ib_small values (1)`
	const inheritedSmall = `create table ib_parent (c integer);
		create table ib_middle () inherits (ib_parent);
		create table ib_small (id integer) inherits (ib_middle);
		insert into ib_small values (1, 1);
		alter table ib_small add constraint old_key unique (c);
		alter table things add constraint big_key unique (id)`
	for _, statement := range []struct {
		name, sql string
		reindex   bool
	}{
		{name: "alter index", sql: "alter index old_key set tablespace pg_default"},
		{name: "reindex index", sql: "reindex index old_key", reindex: true},
	} {
		for _, rename := range []struct {
			name, before, sql, table, large, droppedParent string
			refused, drops                                 bool
		}{
			{name: "large to small constraint renames",
				before: "alter table things add constraint old_key unique (id);\ncreate table ib_small (id integer constraint small_key unique);\ninsert into ib_small values (1)",
				sql:    "alter table things rename constraint old_key to big_key;\nalter table ib_small rename constraint small_key to old_key",
				table:  "ib_small"},
			{name: "small to large constraint renames",
				before: "alter table things add constraint big_key unique (id);\ncreate table ib_small (id integer constraint old_key unique);\ninsert into ib_small values (1)",
				sql:    "alter table ib_small rename constraint old_key to small_key;\nalter table things rename constraint big_key to old_key",
				table:  "things", refused: true},
			{name: "large to small index adoptions",
				before: "create unique index old_key on things (id);\ncreate table ib_small (id integer);\ninsert into ib_small values (1);\ncreate unique index small_key on ib_small (id)",
				sql:    "alter table things add constraint big_key unique using index old_key;\nalter table ib_small add constraint old_key unique using index small_key",
				table:  "ib_small"},
			{name: "small to large index adoptions",
				before: "create unique index big_key on things (id);\ncreate table ib_small (id integer);\ninsert into ib_small values (1);\ncreate unique index old_key on ib_small (id)",
				sql:    "alter table ib_small add constraint small_key unique using index old_key;\nalter table things add constraint old_key unique using index big_key",
				table:  "things", refused: true},
			{name: "indexed column dropped and index name reused",
				before: "alter table things add constraint old_key unique (note);\ncreate table ib_small (id integer constraint small_key unique);\ninsert into ib_small values (1)",
				sql:    "alter table things drop column note;\nalter table ib_small rename constraint small_key to old_key",
				table:  "ib_small", drops: true},
			{name: "small indexed column dropped and index name reused on large table",
				before: "alter table things add constraint big_key unique (id);\ncreate table ib_small (id integer, c integer constraint old_key unique);\ninsert into ib_small values (1, 1)",
				sql:    "alter table ib_small drop column c;\nalter table things rename constraint big_key to old_key",
				table:  "things", refused: true, drops: true},
			{name: "indexed inherited column dropped through its parent and index name reused",
				before: strings.Replace(inheritedLarge, "ib_big () inherits (ib_middle)", "ib_big () inherits (ib_parent)", 1),
				sql:    "alter table ib_parent drop column c;\nalter table ib_small rename constraint small_key to old_key",
				table:  "ib_small", large: "ib_big", droppedParent: "ib_parent", drops: true},
			{name: "indexed inherited column dropped through its grandparent and index name reused",
				before: inheritedLarge,
				sql:    "alter table ib_parent drop column c;\nalter table ib_small rename constraint small_key to old_key",
				table:  "ib_small", large: "ib_big", droppedParent: "ib_parent", drops: true},
			{name: "small indexed inherited column dropped through its parent and index name reused on large table",
				before: strings.Replace(inheritedSmall, "ib_small (id integer) inherits (ib_middle)", "ib_small (id integer) inherits (ib_parent)", 1),
				sql:    "alter table ib_parent drop column c;\nalter table things rename constraint big_key to old_key",
				table:  "things", droppedParent: "ib_parent", refused: true, drops: true},
			{name: "small indexed inherited column dropped through its grandparent and index name reused on large table",
				before: inheritedSmall,
				sql:    "alter table ib_parent drop column c;\nalter table things rename constraint big_key to old_key",
				table:  "things", droppedParent: "ib_parent", refused: true, drops: true},
		} {
			t.Run(statement.name+" after "+rename.name, func(t *testing.T) {
				large := rename.large
				if large == "" {
					large = "things"
				}
				row := guardRow{before: []string{rename.before + ";\n" + snapshot},
					pending: []string{rename.sql, statement.sql}, bound: guardBelowThings}
				if rename.refused {
					row.refused = []string{statement.name, "old_key", large}
					row.measured, row.applied = true, 1
				}
				outcome := rig.run(t, row)
				outcome.check(t, row)
				if !rename.refused && !rename.drops {
					outcome.requireFilesKept(t)
				}
				var index, targetIndex, previousIndex uint32
				var table, constraint string
				var healthy, rebuilt, tableKept, previousGone bool
				var bigBytes, smallBytes int64
				if err := outcome.store.Pool.QueryRow(context.Background(), `select i.indexrelid, b.index_oid,
					(select index_oid from ib_index_before where index_name = 'old_key'),
					i.indrelid::regclass::text, k.conname,
					i.indisvalid and i.indisready and i.indislive and i.indisunique,
					c.relfilenode <> b.file,
					(select relfilenode from pg_class where oid = i.indrelid) = b.table_file,
					not exists (select from pg_class where oid = (select index_oid from ib_index_before where index_name = 'old_key')),
					(select max(table_bytes) from ib_index_before where table_oid = to_regclass($1)),
					pg_total_relation_size('ib_small')
					from pg_index i join pg_class c on c.oid = i.indexrelid
					join pg_constraint k on k.conindid = i.indexrelid and k.conrelid = i.indrelid
					join ib_index_before b on b.table_oid = i.indrelid
					where i.indexrelid = 'old_key'::regclass`, large).Scan(
					&index, &targetIndex, &previousIndex, &table, &constraint, &healthy, &rebuilt, &tableKept, &previousGone, &bigBytes, &smallBytes); err != nil {
					t.Fatalf("read the constraint-backed index after the run: %v", err)
				}
				if index != targetIndex || index == previousIndex || table != rename.table || constraint != "old_key" || !healthy {
					t.Errorf("old_key is index %d on %s, constraint %q, healthy %t; want the original index %d on %s, not old_key's previous index %d",
						index, table, constraint, healthy, targetIndex, rename.table, previousIndex)
				}
				if !tableKept || previousGone != rename.drops {
					t.Errorf("old_key's table kept its file: %t; previous index gone: %t; want true and %t", tableKept, previousGone, rename.drops)
				}
				if limit := outcome.store.LargeTableBytes(); bigBytes <= limit || smallBytes > limit {
					t.Errorf("%s has %d bytes and ib_small %d at bound %d; want the large table strictly above and ib_small at or below it", large, bigBytes, smallBytes, limit)
				}
				if statement.reindex && rebuilt != !rename.refused {
					t.Errorf("old_key changed its file: %t; want %t", rebuilt, !rename.refused)
				}
				if rename.droppedParent != "" {
					var columns int
					if err := outcome.store.Pool.QueryRow(context.Background(), `with recursive descendants(oid) as (
						select to_regclass($1)::oid
						union
						select h.inhrelid from pg_inherits h join descendants d on d.oid = h.inhparent
					)
					select count(*) from pg_attribute a join descendants d on d.oid = a.attrelid
					where a.attname = 'c' and not a.attisdropped`, rename.droppedParent).Scan(&columns); err != nil {
						t.Fatalf("read the inherited column after the recursive drop: %v", err)
					}
					if columns != 0 {
						t.Errorf("%d inherited columns c remain below %s after the drop; want none", columns, rename.droppedParent)
					}
				}
			})
		}
	}
}

// A build on only a name is judged by the relation PostgreSQL resolves the name to right before
// it: a listed do body renames the partitioned p away and things to p, and a build on only p after
// it builds an index of things, which the runner refuses at the build, the body's migration staying
// applied and no p_n standing; a plain build on p after the same body is refused there too. The
// bound is one byte, so p is above it before the run as well: a read before the run that left the
// body's renames out would admit the build on only p, which builds nothing on a partitioned table,
// and refuse the plain build before the run applied anything. With things at the bound before the
// run, no earlier statement naming it, the read before the run admits a build on only things and
// keeps its measure, and a call whose body fills things before it takes things above the bound, so
// the runner refuses the build at its statement.
func TestABuildOnOnlyIsJudgedByWhatItsNameIsAtTheStatement(t *testing.T) {
	t.Parallel()
	const body = "do $$ begin alter table p rename to p_old; alter table things rename to p; end $$"
	listed := pgmigrate.AdmittedTexts{{Version: 200, Checksum: tokenChecksum(t, body), Reason: "renames whose order the review reads"}}
	runGuardRows(t, []guardRow{
		{name: "a build on only p after a listed body renamed things to p", before: []string{guardPartitions}, pending: []string{body, "create index p_n on only p (n)"},
			admitted: listed, bound: guardEveryTable, refused: []string{"create index on only", "p", "not partitioned at the statement"}, measured: true, applied: 1, stands: standing("p_n")},
		{name: "a plain build on p after the same listed body", before: []string{guardPartitions}, pending: []string{body, "create index p_n on p (n)"},
			admitted: listed, bound: guardEveryTable, refused: []string{"create index", "p"}, measured: true, applied: 1, stands: standing("p_n")},
		{name: "a build on only things after a call fills things, with things at the bound before the run", before: []string{guardFillT}, bound: guardAtThings,
			pending: []string{"create table marker_only (x integer)", "select fill_t();\ncreate index things_n on only things (n)"},
			refused: []string{"create index on only", "things", "not partitioned at the statement"}, measured: true, applied: 1, stands: standing("things_n")},
	})
}

// A new entry of the list lifts a body's DDL only where its format template names each relation
// and object literally, so a placeholder stands only for a value: a template whose %I stands for
// the constrained table, for the index of a unique using index, or for the table a foreign key
// references is refused at any size, with things below the bound.
func TestAListedBodyTemplateThatNamesAnObjectByAPlaceholderIsRefused(t *testing.T) {
	t.Parallel()
	listed := func(text string) pgmigrate.AdmittedTexts {
		return pgmigrate.AdmittedTexts{{Version: 200, Checksum: tokenChecksum(t, text), Reason: "DDL whose run the do body decides from things' rows"}}
	}
	const (
		tableHole      = "do $$ declare b bigint; begin select count(*) into b from things; execute format('alter table %I add constraint k check (n between 0 and %s)', 'things', b); end $$"
		usingIndexHole = "do $$ declare b bigint; begin select count(*) into b from things; if b > 0 then execute format('alter table things add constraint things_id_u unique using index %I', 'things_id_u'); end if; end $$"
		referencesHole = "do $$ declare b bigint; begin select count(*) into b from things; if b > 0 then execute format('alter table things add constraint things_refs foreign key (n) references %I (id) not valid', 'ib_refs'); end if; end $$"
	)
	runGuardRows(t, []guardRow{
		{name: "a listed body whose template's %I stands for the constrained table", pending: []string{tableHole}, admitted: listed(tableHole),
			refused: []string{"which an execute's format template runs", guardBeforeMerge}},
		{name: "a listed body whose template's %I stands for the index of unique using index",
			before: []string{"create unique index things_id_u on things (id)"}, pending: []string{usingIndexHole}, admitted: listed(usingIndexHole), refused: []string{guardBeforeMerge}},
		{name: "a listed body whose template's %I stands for the table a foreign key references",
			before: []string{"create table ib_refs (id integer primary key)"}, pending: []string{referencesHole}, admitted: listed(referencesHole), refused: []string{guardBeforeMerge}},
	})
}

// A relation the catalog does not hold before the run is not refused as unresolved: the runner
// measures it at its statement. A build on a table a listed do body creates applies, and a build on
// a table nothing creates meets PostgreSQL's own error at its statement, no refusal of the guard.
func TestARelationTheCatalogLacksBeforeTheRunIsMeasuredAtItsStatement(t *testing.T) {
	t.Parallel()
	const body = "do $$ begin create table ib_body (c integer); end $$"
	rig := newGuardRig(t)
	t.Run("a build on a table a listed do body creates", func(t *testing.T) {
		row := guardRow{pending: []string{body, "create index ib_body_c on ib_body (c)"}, bound: guardBelowThings,
			admitted: pgmigrate.AdmittedTexts{{Version: 200, Checksum: tokenChecksum(t, body), Reason: "a table whose creation the review reads"}}}
		rig.run(t, row).check(t, row)
	})
	t.Run("a build on a table nothing creates", func(t *testing.T) {
		outcome := rig.run(t, guardRow{pending: []string{"create index ib_x on ib_missing (c)"}, bound: guardBelowThings})
		var refusal *LargeTableRefusal
		var pgErr *pgconn.PgError
		switch {
		case errors.As(outcome.err, &refusal):
			t.Errorf("the guard refused the build: %v; want PostgreSQL's error at the statement", outcome.err)
		case !errors.As(outcome.err, &pgErr) || pgErr.Code != pgerrcode.UndefinedTable:
			t.Errorf("the run returned %v, want PostgreSQL's undefined table (42P01)", outcome.err)
		}
	})
}

type vanishingDefinitions struct {
	pgmigrate.Querier
	vanishing, reads int
}

func (q *vanishingDefinitions) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if sql == catalogDefinitionsQuery {
		q.reads++
		if q.reads <= q.vanishing {
			sql = "select d.* from (" + catalogDefinitionsQuery + ") d(n, o, t) where d.n <> 'gone_fn' union all select 'gone_fn', '0', null::text"
		}
	}
	return q.Querier.Query(ctx, sql, args...)
}

// The guard reads the catalog's definition of each function a recorded migration defines, and a
// boot beside another process's migration can find a function the other process drops, and may
// make again under a new oid, while that read runs: pg_get_functiondef answers no definition for
// the oid it listed. The guard reads the definitions again and follows the function as a later
// read finds it, and fails the boot, naming the function, where every read finds one dropped.
func TestTheGuardReadsTheCatalogAgainWhereAFunctionIsDroppedWhileItReads(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openEmptyTestStore(t)
	for _, f := range []string{"kept_fn", "gone_fn"} {
		if _, err := store.Pool.Exec(ctx, "create function public."+f+"() returns integer language sql as 'select 1'"); err != nil {
			t.Fatal(err)
		}
	}
	for _, row := range []struct {
		name      string
		vanishing int
		refused   []string
	}{
		{name: "gone_fn dropped while the first read ran and made again", vanishing: 1},
		{name: "gone_fn dropped while each read ran", vanishing: catalogDefinitionReads, refused: []string{"gone_fn", fmt.Sprintf("%d reads", catalogDefinitionReads)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			q := &vanishingDefinitions{Querier: store.Pool, vanishing: row.vanishing}
			o, err := catalogOverloads(ctx, q, pgmigrate.Locking{}, "0001_m.up.sql", []string{"kept_fn", "gone_fn"})
			if row.refused != nil {
				for _, want := range row.refused {
					if err == nil || !strings.Contains(err.Error(), want) {
						t.Fatalf("catalogOverloads returned %v, want an error naming %q", err, want)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("catalogOverloads with gone_fn dropped while the first read ran: %v", err)
			}
			for _, f := range []string{"kept_fn", "gone_fn"} {
				if found := o.define(pgmigrate.RelationName{Name: f}); len(found) != 1 || found[0].Language != "sql" {
					t.Errorf("the guard follows %v for %s, want its one sql overload", found, f)
				}
			}
		})
	}
}
