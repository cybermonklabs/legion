package store

import (
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const effectOverlap = `create table ib_parent (a integer);
	create table ib_left () inherits (ib_parent);
	create table ib_right () inherits (ib_parent);
	alter table things inherit ib_left;
	alter table things inherit ib_right`

func TestTruncateNamesKeepOnlyAndCascadeApart(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		text, table   string
		only, cascade bool
	}{
		{text: "truncate public.cascade", table: "cascade"},
		{text: `truncate public."cascade"`, table: "cascade"},
		{text: "truncate public.cascade cascade", table: "cascade", cascade: true},
		{text: "truncate only (public.things)", table: "things", only: true},
		{text: "truncate only public.things", table: "things", only: true},
	} {
		t.Run(row.text, func(t *testing.T) {
			reading, err := pgmigrate.ReadPieces(row.text)
			if err != nil || len(reading.Pieces) != 1 || reading.Pieces[0].Err != nil || len(reading.Pieces[0].Placed) != 1 {
				t.Fatalf("read %q: %+v, %v", row.text, reading, err)
			}
			got, ok := reading.Pieces[0].Placed[0].Statement.(pgmigrate.Truncate)
			if !ok || got.Table.Name != row.table || got.Only != row.only || got.Cascade != row.cascade {
				t.Errorf("read %q as %#v, want table=%s only=%t cascade=%t", row.text, got, row.table, row.only, row.cascade)
			}
		})
	}
}

func TestAnUnrelatedTruncateKeepsThePreflightRefusal(t *testing.T) {
	t.Parallel()
	rig := newGuardRig(t)
	for _, spelling := range []string{"public.cascade", `public."cascade"`} {
		t.Run(spelling, func(t *testing.T) {
			row := guardRow{before: []string{"create table public.cascade (a integer); insert into public.cascade values (1)"},
				bound: guardBelowThings, pending: []string{"create table marker_cascade (x integer); truncate " + spelling, "create index things_n on things (n)"},
				refused: []string{"create index", "things"}}
			outcome := rig.run(t, row)
			var rows, versions int
			var indexed bool
			if err := outcome.store.Pool.QueryRow(t.Context(), `select (select count(*) from public.cascade),
				(select count(*) from schema_migrations where version >= 200), to_regclass('things_n') is not null`).Scan(&rows, &versions, &indexed); err != nil {
				t.Fatal(err)
			}
			if rows != 1 || versions != 0 || indexed {
				t.Errorf("refused run left rows=%d versions=%d index=%t; want 1, 0, false", rows, versions, indexed)
			}
			outcome.check(t, row)
		})
	}
}

func TestParenthesizedOnlyKeepsThePublicSchemaBoundary(t *testing.T) {
	t.Parallel()
	rig := newGuardRig(t)
	for _, text := range []string{"truncate only (ib_other.t)", "truncate only ib_other.t", "lock table only (ib_other.t) in access share mode", "lock table only ib_other.t in access share mode"} {
		t.Run(text, func(t *testing.T) {
			row := guardRow{direct: []string{"create schema ib_other; create table ib_other.t (a integer); insert into ib_other.t values (1)"},
				pending: []string{"create table marker_only (a integer)", text}, refused: []string{"ib_other"}}
			outcome := rig.run(t, row)
			var rows, versions int
			if err := outcome.store.Pool.QueryRow(t.Context(), `select (select count(*) from ib_other.t),
				(select count(*) from schema_migrations where version >= 200)`).Scan(&rows, &versions); err != nil {
				t.Fatal(err)
			}
			if rows != 1 || versions != 0 {
				t.Errorf("schema-confined run left rows=%d versions=%d; want 1 and 0", rows, versions)
			}
			outcome.check(t, row)
		})
	}
}

func TestAnOrdinaryIndexBuildKeepsSharedDescendantFactsFresh(t *testing.T) {
	t.Parallel()
	rig := newGuardRig(t)
	for _, only := range []string{"", "only "} {
		t.Run(only, func(t *testing.T) {
			row := guardRow{before: []string{effectOverlap}, bound: guardBelowThings,
				pending: []string{"create table marker_index (a integer); create index ib_left_a on " + only + "ib_left (a)",
					"alter table ib_right add column z integer generated always as (a * 2) stored"}, refused: []string{"add column z", "ib_right"}}
			outcome := rig.run(t, row)
			var versions, rows int
			var indexed, changed bool
			if err := outcome.store.Pool.QueryRow(t.Context(), `select (select count(*) from schema_migrations where version >= 200),
				(select count(*) from things), to_regclass('ib_left_a') is not null,
				exists (select from pg_attribute where attrelid = 'things'::regclass and attname = 'z' and not attisdropped)`).Scan(&versions, &rows, &indexed, &changed); err != nil {
				t.Fatal(err)
			}
			if versions != 0 || rows != 100 || indexed || changed {
				t.Errorf("preflight refusal left versions=%d rows=%d index=%t column=%t; want 0, 100, false, false", versions, rows, indexed, changed)
			}
			outcome.check(t, row)
		})
	}
}

func TestAListedBodyFollowsTheFunctionItDefinesAndCalls(t *testing.T) {
	t.Parallel()
	const body = `do $do$ begin
		create function ib_nested() returns void language plpgsql as $fn$ begin truncate ib_left; end $fn$;
		perform ib_nested();
	end $do$`
	row := guardRow{before: []string{effectOverlap}, bound: guardBelowThings,
		pending:  []string{body, "alter table ib_right add column z integer generated always as (a * 2) stored"},
		admitted: pgmigrate.AdmittedTexts{{Version: 200, Checksum: tokenChecksum(t, body), Reason: "the body defines and calls the function that empties its shared descendant"}}}
	outcome := newGuardRig(t).run(t, row)
	var rows, columns, versions int
	if err := outcome.store.Pool.QueryRow(t.Context(), `select (select count(*) from things),
		(select count(*) from pg_attribute where attrelid in ('ib_right'::regclass, 'things'::regclass) and attname = 'z' and attgenerated = 's' and not attisdropped),
		(select count(*) from schema_migrations where version >= 200)`).Scan(&rows, &columns, &versions); err != nil {
		t.Fatal(err)
	}
	if rows != 0 || columns != 2 || versions != 2 {
		t.Errorf("executing definition left rows=%d columns=%d versions=%d; want 0, 2, 2", rows, columns, versions)
	}
	outcome.check(t, row)
}

func TestTriggerRegistrationRetainsFutureEffectsWithoutExecutingTheBody(t *testing.T) {
	t.Parallel()
	const before = `create table ib_driver (a integer);
		create function ib_dormant_trigger() returns trigger language plpgsql as $f$ begin truncate things; return new; end $f$`
	const registration = `create trigger ib_driver_trigger before insert on ib_driver for each row execute function ib_dormant_trigger()`
	rig := newGuardRig(t)
	for _, fire := range []bool{false, true} {
		name, write := "registration retains future effects", ""
		if fire {
			name, write = "a later write runs the registered trigger", "; insert into ib_driver values (1)"
		}
		t.Run(name, func(t *testing.T) {
			reading, err := pgmigrate.ReadPieces(registration)
			if err != nil || len(reading.Pieces) != 1 || reading.Pieces[0].Err != nil {
				t.Fatalf("read trigger: %+v, %v", reading, err)
			}
			call := pgmigrate.RelationName{Name: "ib_dormant_trigger"}
			piece := reading.Pieces[0]
			if !slices.Contains(piece.Calls, call) || !slices.Contains(piece.RetainedCalls, call) || slices.Contains(piece.ExecutedCalls, call) {
				t.Errorf("trigger calls all=%v retained=%v executing=%v", piece.Calls, piece.RetainedCalls, piece.ExecutedCalls)
			}
			row := guardRow{before: []string{before}, bound: guardBelowThings,
				pending: []string{"create table marker_trigger (a integer); " + registration + write,
					"alter table things add column z integer generated always as (a * 2) stored"}}
			if !fire {
				row.refused, row.measured, row.applied = []string{"add column z", "things"}, true, 1
			}
			outcome := rig.run(t, row)
			var rows, versions, columns int
			var registered bool
			if err := outcome.store.Pool.QueryRow(t.Context(), `select (select count(*) from things),
				(select count(*) from schema_migrations where version >= 200),
				(select count(*) from pg_attribute where attrelid = 'things'::regclass and attname = 'z' and attgenerated = 's' and not attisdropped),
				exists (select from pg_trigger where tgname = 'ib_driver_trigger' and tgrelid = 'ib_driver'::regclass)`).Scan(&rows, &versions, &columns, &registered); err != nil {
				t.Fatal(err)
			}
			wantRows, wantVersions, wantColumns := 100, 1, 0
			if fire {
				wantRows, wantVersions, wantColumns = 0, 2, 1
			}
			if rows != wantRows || versions != wantVersions || columns != wantColumns || !registered {
				t.Errorf("trigger run left rows=%d versions=%d columns=%d registered=%t; want %d, %d, %d, true", rows, versions, columns, registered, wantRows, wantVersions, wantColumns)
			}
			if !fire && !reflect.DeepEqual(thingsFiles(t, outcome.store, outcome.things), outcome.before) {
				t.Error("registration changed things' storage files")
			}
			outcome.check(t, row)
		})
	}
}

func TestRelationEffectsMatchPostgresTopology(t *testing.T) {
	t.Parallel()
	rig := newGuardRig(t)
	for _, topology := range []string{"ordinary parent", "shared descendant", "partition tree", "indexed table"} {
		t.Run(topology, func(t *testing.T) {
			for _, effect := range []string{"truncate", "truncate only", "index", "index only", "reindex index"} {
				if topology == "partition tree" && (effect == "truncate only" || effect == "reindex index") {
					continue
				}
				t.Run(effect, func(t *testing.T) {
					setup := `create table ib_effect (a integer); create table ib_complement (a integer);
						insert into ib_effect values (1); insert into ib_complement values (2)`
					if topology == "ordinary parent" || topology == "shared descendant" {
						setup += `; create table ib_desc () inherits (ib_effect); insert into ib_desc values (3)`
						if topology == "shared descendant" {
							setup += `; alter table ib_desc inherit ib_complement`
						}
					}
					if topology == "partition tree" {
						setup = `create table ib_effect (a integer) partition by range (a);
							create table ib_desc partition of ib_effect for values from (0) to (10);
							create table ib_complement (a integer);
							insert into ib_effect values (1); insert into ib_complement values (2)`
					}
					if effect == "reindex index" {
						setup += `; create index ib_existing on ib_effect (a);
							create table ib_file_before as select relfilenode from pg_class where oid = 'ib_existing'::regclass`
					}
					statement := "truncate ib_effect"
					switch effect {
					case "truncate only":
						statement = "truncate only ib_effect"
					case "index":
						statement = "create index ib_added on ib_effect (a)"
					case "index only":
						statement = "create index ib_added on only ib_effect (a)"
					case "reindex index":
						statement = "reindex index ib_existing"
					}
					row := guardRow{before: []string{setup}, pending: []string{statement}}
					outcome := rig.run(t, row)
					descendant := "0"
					if topology != "indexed table" {
						descendant = "(select count(*) from ib_desc)"
					}
					var ownRows, complementRows, descendantRows, indexes, versions int
					if err := outcome.store.Pool.QueryRow(t.Context(), `select (select count(*) from only ib_effect),
						(select count(*) from only ib_complement), `+descendant+`,
						(select count(*) from pg_index where indexrelid = to_regclass('ib_added')
							or indexrelid in (select inhrelid from pg_inherits where inhparent = to_regclass('ib_added'))),
						(select count(*) from schema_migrations where version >= 200)`).Scan(&ownRows, &complementRows, &descendantRows, &indexes, &versions); err != nil {
						t.Fatal(err)
					}
					wantOwn, wantDescendant, wantIndexes := 1, 1, 0
					if topology == "partition tree" {
						wantOwn = 0
					}
					if topology == "indexed table" {
						wantDescendant = 0
					}
					if effect == "truncate" {
						wantOwn, wantDescendant = 0, 0
					} else if effect == "truncate only" {
						wantOwn = 0
					}
					if effect == "index" || effect == "index only" {
						wantIndexes = 1
						if topology == "partition tree" && effect == "index" {
							wantIndexes = 2
						}
					}
					if effect == "reindex index" {
						var rebuilt bool
						if err := outcome.store.Pool.QueryRow(t.Context(), `select c.relfilenode <> b.relfilenode
							from pg_class c cross join ib_file_before b where c.oid = 'ib_existing'::regclass`).Scan(&rebuilt); err != nil {
							t.Fatal(err)
						}
						if !rebuilt {
							t.Error("reindex kept the index's old storage file")
						}
					}
					if ownRows != wantOwn || complementRows != 1 || descendantRows != wantDescendant || indexes != wantIndexes || versions != 1 {
						t.Errorf("effect left own=%d complement=%d descendant=%d indexes=%d versions=%d; want %d, 1, %d, %d, 1",
							ownRows, complementRows, descendantRows, indexes, versions, wantOwn, wantDescendant, wantIndexes)
					}
					var facts guardFacts
					if err := outcome.store.Pool.QueryRow(t.Context(), guardFactsQuery,
						`{"relations":["ib_effect","ib_desc","ib_complement","ib_existing"],"types":[]}`).Scan(&facts); err != nil {
						t.Fatal(err)
					}
					statements, err := pgmigrate.ReadStatements(statement)
					if err != nil || len(statements) != 1 {
						t.Fatalf("read effect %q: %v, %v", statement, statements, err)
					}
					guard := newRunGuard(outcome.store.LargeTableBytes(), facts)
					guard.name(&guard.named, statements[0])
					if !guard.named.relationNamed(guard.relations["ib_effect"], false, false) ||
						guard.named.relationNamed(guard.relations["ib_complement"], false, false) {
						t.Error("the effect did not mark its owner alone apart from the complement")
					}
					if effect != "reindex index" && topology != "indexed table" {
						wantDescendantNamed := effect == "truncate" || effect == "index" && topology == "partition tree"
						if got := guard.named.relationNamed(guard.relations["ib_desc"], false, false); got != wantDescendantNamed {
							t.Errorf("descendant marked=%t, want %t for PostgreSQL's observed effect", got, wantDescendantNamed)
						}
					}
					outcome.check(t, row)
				})
			}
		})
	}
}

func TestPendingCallsRegisterOnlyExecutingDefinitions(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, sql string
		changed   bool
	}{
		{name: "a do defines and calls its function",
			sql: `do $d$ begin create function ib_inner() returns void language sql as $i$ truncate ib_changed $i$; perform ib_inner(); end $d$`, changed: true},
		{name: "a later piece calls the function a do defined",
			sql: `do $d$ begin create function ib_inner() returns void language sql as $i$ truncate ib_changed $i$; end $d$; select ib_inner()`, changed: true},
		{name: "a called body defines and calls its function",
			sql: `create function ib_outer() returns void language plpgsql as $o$ begin create function ib_inner() returns void language sql as $i$ truncate ib_changed $i$; perform ib_inner(); end $o$; select ib_outer()`, changed: true},
		{name: "a later piece calls the function an executing body defined",
			sql: `create function ib_outer() returns void language plpgsql as $o$ begin create function ib_inner() returns void language sql as $i$ truncate ib_changed $i$; end $o$; select ib_outer(); select ib_inner()`, changed: true},
		{name: "a dormant body defines nothing",
			sql: `create function ib_outer() returns void language plpgsql as $o$ begin create function ib_inner() returns void language sql as $i$ truncate ib_changed $i$; end $o$; select ib_inner()`},
		{name: "a definition without a call changes no relation",
			sql: `do $d$ begin create function ib_inner() returns void language sql as $i$ truncate ib_changed $i$; end $d$`},
		{name: "an unknown external call has no migration-defined effect",
			sql: `select ib_unknown_external()`},
	} {
		t.Run(row.name, func(t *testing.T) {
			reads := readPending([]pgmigrate.Migration{{Version: 200, SQL: row.sql}}, new(overloads), nil)
			changed := false
			for _, piece := range reads[0].pieces {
				if piece.err != nil || piece.unfollowed != nil {
					t.Fatalf("read pending piece: %v, %v", piece.err, piece.unfollowed)
				}
				for _, f := range piece.executed {
					if st, ok := f.Statement.(pgmigrate.Truncate); ok && st.Table.Name == "ib_changed" && !f.Retained {
						changed = true
					}
				}
			}
			if changed != row.changed {
				t.Errorf("executing calls change relation=%t, want %t", changed, row.changed)
			}
		})
	}
}

func TestIndexEffectReachUsesOnlyUnchangedCatalogKinds(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, kind                string
		changed, only, descendant bool
	}{
		{name: "ordinary unchanged", kind: "r"},
		{name: "partitioned", kind: "p", descendant: true},
		{name: "unresolved kind", descendant: true},
		{name: "ordinary name changed earlier", kind: "r", changed: true, descendant: true},
		{name: "only partitioned", kind: "p", only: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			guard := newRunGuard(1, guardFacts{Relations: []catalogRelation{
				{OID: 1, Name: "ib_parent", Public: true, Kind: row.kind},
				{OID: 2, Name: "ib_descendant", Public: true, Kind: "r", Parents: []int64{1}},
			}})
			if row.changed {
				add(&guard.named.relations, guard.relations["ib_parent"])
			}
			guard.name(&guard.named, pgmigrate.IndexBuildStatement{Table: pgmigrate.RelationName{Name: "ib_parent"}, Only: row.only})
			if got := guard.named.relationNamed(guard.relations["ib_descendant"], false, false); got != row.descendant {
				t.Errorf("descendant marked=%t, want %t", got, row.descendant)
			}
		})
	}
}
