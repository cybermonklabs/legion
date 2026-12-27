package store

import (
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

const catalogTargetUpsert = `create function ib_up() returns void language plpgsql as $f$ begin
	insert into ib_tv (a, b) values (1, 2) on conflict (a, b) do nothing;
end $f$`

const catalogTargetNoop = `create or replace function ib_up() returns void language plpgsql as $f$ begin null; end $f$`

const catalogTargetInsert = `insert into ib_tv (a, b) values (1, 2) on conflict (a, b) do nothing`

const catalogTargetSafeView = `create or replace view ib_tv as select a, b from ib_safe`

const catalogTargetMarkedView = `create or replace view ib_tv as select a, b from ib_t`

const catalogTargetPrimaryKey = `create table ib_t (a integer, b integer, primary key (a, b));
create table ib_u (x integer, y integer);
create unique index ib_t_ab_plain on ib_t (a, b);`

const catalogTargetUniqueKey = `create table ib_t (a integer, b integer, unique (a, b));
create table ib_u (x integer, y integer);
create unique index ib_t_ab_plain on ib_t (a, b);`

func catalogTargetBase(tables, target, definition string) string {
	return tables + `
create table ib_safe (a integer, b integer, primary key (a, b));
create view ib_tv as select a, b from ` + target + ";\n" + definition
}

type catalogTargetRows struct {
	targetRows, targetSum, safeRows, safeSum, sourceRows int
}

func checkCatalogTargetRows(t *testing.T, database *Store, want catalogTargetRows) {
	t.Helper()
	var got catalogTargetRows
	if err := database.Pool.QueryRow(t.Context(), `select
		(select count(*) from public.ib_t), (select coalesce(sum(a + b), 0) from public.ib_t),
		(select count(*) from public.ib_safe), (select coalesce(sum(a + b), 0) from public.ib_safe),
		(select count(*) from public.ib_u)`).Scan(
		&got.targetRows, &got.targetSum, &got.safeRows, &got.safeSum, &got.sourceRows); err != nil {
		t.Fatalf("read the catalog target witness's rows: %v", err)
	}
	if got != want {
		t.Errorf("catalog target witness left rows %+v, want %+v", got, want)
	}
}

func checkCatalogTargetBindings(t *testing.T, database *Store, target string, wantHeld int) {
	t.Helper()
	var plain, safe bool
	var held int
	var targets []string
	if err := database.Pool.QueryRow(t.Context(), `select
		exists (select from pg_index where indexrelid = 'public.ib_t_ab_plain'::regclass
			and indrelid = 'public.ib_t'::regclass and indisunique and indisvalid
			and indnkeyatts = 2 and indkey[0] = 1 and indkey[1] = 2),
		(select count(*) from pg_constraint where conrelid = 'public.ib_t'::regclass
			and contype in ('p', 'u') and not condeferrable and conkey = array[1, 2]::int2[]),
		exists (select from pg_constraint where conrelid = 'public.ib_safe'::regclass
			and contype = 'p' and not condeferrable and conkey = array[1, 2]::int2[]),
		array(select distinct format('%I.%I', n.nspname, c.relname)
			from pg_rewrite r join pg_depend d on d.classid = 'pg_rewrite'::regclass and d.objid = r.oid
			join pg_class c on d.refclassid = 'pg_class'::regclass and c.oid = d.refobjid
			join pg_namespace n on n.oid = c.relnamespace
			where r.ev_class = 'public.ib_tv'::regclass and r.rulename = '_RETURN'
				and c.oid <> r.ev_class order by 1)`).Scan(&plain, &held, &safe, &targets); err != nil {
		t.Fatalf("read the catalog target witness's bindings: %v", err)
	}
	if !plain || held != wantHeld || !safe || len(targets) != 1 || targets[0] != "public."+target {
		t.Errorf("catalog target witness has plain=%t held=%d safe=%t view targets=%q; want true, %d, true, [public.%s]",
			plain, held, safe, targets, wantHeld, target)
	}
}

func TestAddedMigrationsConflictTargetsKeepCatalogTimeIdentity(t *testing.T) {
	t.Parallel()
	const callBeforeReplacement = `do $d$ begin
		perform ib_up();
		if exists (select from ib_t) then ` + catalogTargetSafeView + `; end if;
	end $d$`
	const rebindAndRestore = `do $d$ begin
		` + catalogTargetMarkedView + `;
		perform ib_up();
		if exists (select from ib_t) then ` + catalogTargetSafeView + `; end if;
	end $d$`
	const directBeforeReplacement = `do $d$ begin
		` + catalogTargetInsert + `;
		if exists (select from ib_t) then ` + catalogTargetSafeView + `; end if;
	end $d$`
	const directRebindAndRestore = `do $d$ begin
		` + catalogTargetMarkedView + `;
		` + catalogTargetInsert + `;
		if exists (select from ib_t) then ` + catalogTargetSafeView + `; end if;
	end $d$`
	const call = `do $d$ begin perform ib_up(); end $d$`
	for _, row := range []struct {
		name, tables, entryTarget, later, finalTarget string
		held                                          int
		listed, reliance, entryArbiter                bool
		before, after                                 catalogTargetRows
	}{
		{
			name: "call_before_conditional_view_replacement", tables: ibPlainKey, entryTarget: "ib_t",
			later: callBeforeReplacement, finalTarget: "ib_safe", listed: true, reliance: true, entryArbiter: true,
			before: catalogTargetRows{targetRows: 1, targetSum: 3},
			after:  catalogTargetRows{targetRows: 1, targetSum: 3, safeRows: 1, safeSum: 3},
		},
		{
			name: "safe_endpoints_hide_a_called_intermediate_target", tables: ibPlainKey, entryTarget: "ib_safe",
			later: rebindAndRestore, finalTarget: "ib_safe", listed: true, reliance: true,
			before: catalogTargetRows{targetRows: 1, targetSum: 3},
			after:  catalogTargetRows{targetRows: 1, targetSum: 3, safeRows: 1, safeSum: 3},
		},
		{
			name: "direct_insert_before_conditional_view_replacement", tables: ibPlainKey, entryTarget: "ib_t",
			later: directBeforeReplacement, finalTarget: "ib_safe", listed: true, reliance: true, entryArbiter: true,
			before: catalogTargetRows{targetRows: 1, targetSum: 3},
			after:  catalogTargetRows{targetRows: 1, targetSum: 3, safeRows: 1, safeSum: 3},
		},
		{
			name: "safe_endpoints_hide_a_direct_intermediate_target", tables: ibPlainKey, entryTarget: "ib_safe",
			later: directRebindAndRestore, finalTarget: "ib_safe", listed: true, reliance: true,
			before: catalogTargetRows{targetRows: 1, targetSum: 3},
			after:  catalogTargetRows{targetRows: 1, targetSum: 3, safeRows: 1, safeSum: 3},
		},
		{
			name: "unchanged_marked_view_keeps_reliance_visible", tables: ibPlainKey, entryTarget: "ib_t",
			later: call, finalTarget: "ib_t", reliance: true,
			before: catalogTargetRows{targetRows: 1, targetSum: 3},
			after:  catalogTargetRows{targetRows: 1, targetSum: 3},
		},
		{
			name: "unchanged_safe_view_has_no_reliance", tables: ibPlainKey, entryTarget: "ib_safe",
			later: call, finalTarget: "ib_safe",
			before: catalogTargetRows{safeRows: 1, safeSum: 3},
			after:  catalogTargetRows{safeRows: 1, safeSum: 3},
		},
		{
			name: "an_earlier_deterministic_piece_rebinds_the_view_safely", tables: ibPlainKey, entryTarget: "ib_t",
			later: catalogTargetSafeView + ";\n" + call, finalTarget: "ib_safe",
			before: catalogTargetRows{safeRows: 1, safeSum: 3},
			after:  catalogTargetRows{safeRows: 1, safeSum: 3},
		},
		{
			name: "a_later_deterministic_harmless_function_replacement_has_no_reliance", tables: ibPlainKey, entryTarget: "ib_t",
			later: catalogTargetNoop + ";\n" + callBeforeReplacement, finalTarget: "ib_t", listed: true,
		},
		{
			name: "an_independently_held_primary_key_allows_call_before_replacement", tables: catalogTargetPrimaryKey, entryTarget: "ib_t",
			later: callBeforeReplacement, finalTarget: "ib_safe", held: 1, listed: true,
			before: catalogTargetRows{targetRows: 1, targetSum: 3},
			after:  catalogTargetRows{targetRows: 1, targetSum: 3, safeRows: 1, safeSum: 3},
		},
		{
			name: "an_independently_held_unique_constraint_allows_rebind_and_restore", tables: catalogTargetUniqueKey, entryTarget: "ib_safe",
			later: rebindAndRestore, finalTarget: "ib_safe", held: 1, listed: true,
			before: catalogTargetRows{targetRows: 1, targetSum: 3},
			after:  catalogTargetRows{targetRows: 1, targetSum: 3, safeRows: 1, safeSum: 3},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			files := []string{catalogTargetBase(row.tables, row.entryTarget, catalogTargetUpsert), ibBuild, row.later}
			var listed map[int]string
			if row.listed {
				listed = map[int]string{3: "the block changes the view target depending on rows its earlier statement wrote"}
			}
			database, refusals := catalogCallWitness(t, files, listed)
			var want []wantRefusal
			if row.reliance {
				want = []wantRefusal{atLine(3, 1, ibIndex)}
			}
			if row.entryArbiter {
				checkRefusals(t, refusals, len(files), want, saysArbiter)
			}
			checkRefusals(t, refusals, len(files), want, "on conflict")
			checkCatalogTargetBindings(t, database, row.finalTarget, row.held)
			checkCatalogTargetRows(t, database, row.before)
			if _, err := database.Pool.Exec(t.Context(), `select public.ib_up()`); err != nil {
				t.Fatalf("call the function against the applied view target: %v", err)
			}
			checkCatalogTargetRows(t, database, row.after)
		})
	}
}

func TestAddedMigrationsConflictTargetStatementAndRegistrationReach(t *testing.T) {
	t.Parallel()
	const triggerFunction = `create function ib_up() returns trigger language plpgsql as $f$ begin
		insert into ib_tv (a, b) values (new.x, new.y) on conflict (a, b) do nothing;
		return new;
	end $f$`
	const trigger = `create trigger ib_u_up after insert on ib_u for each row execute function ib_up()`
	for _, site := range []struct {
		name, definition, later, action string
		beforeRows, sourceRows          int
		trigger                         bool
	}{
		{name: "direct_statement", later: catalogTargetInsert, action: catalogTargetInsert, beforeRows: 1},
		{name: "function_definition", later: catalogTargetUpsert, action: "select public.ib_up()"},
		{name: "trigger_registration", definition: triggerFunction, later: trigger, action: "insert into public.ib_u values (1, 2)", sourceRows: 1, trigger: true},
	} {
		for _, key := range []struct {
			name, tables, target string
			held                 int
			reliance             bool
		}{
			{name: "marked_key", tables: ibPlainKey, target: "ib_t", reliance: true},
			{name: "safe_view", tables: ibPlainKey, target: "ib_safe"},
			{name: "independently_held_key", tables: catalogTargetPrimaryKey, target: "ib_t", held: 1},
		} {
			t.Run(site.name+"/"+key.name, func(t *testing.T) {
				files := []string{catalogTargetBase(key.tables, key.target, site.definition), ibBuild, site.later}
				database, refusals := catalogCallWitness(t, files, nil)
				var want []wantRefusal
				if key.reliance {
					want = []wantRefusal{atLine(3, 1, ibIndex)}
				}
				checkRefusals(t, refusals, len(files), want, "on conflict")
				checkCatalogTargetBindings(t, database, key.target, key.held)
				before := catalogTargetRows{targetRows: site.beforeRows, targetSum: 3 * site.beforeRows}
				after := catalogTargetRows{targetRows: 1, targetSum: 3, sourceRows: site.sourceRows}
				if key.target == "ib_safe" {
					before = catalogTargetRows{safeRows: site.beforeRows, safeSum: 3 * site.beforeRows}
					after = catalogTargetRows{safeRows: 1, safeSum: 3, sourceRows: site.sourceRows}
				}
				checkCatalogTargetRows(t, database, before)
				if site.trigger {
					var registrations int
					if err := database.Pool.QueryRow(t.Context(), `select count(*) from pg_trigger
						where tgrelid = 'public.ib_u'::regclass and tgname = 'ib_u_up'
							and tgfoid = 'public.ib_up()'::regprocedure and not tgisinternal`).Scan(&registrations); err != nil {
						t.Fatal(err)
					}
					if registrations != 1 {
						t.Errorf("catalog has %d named trigger registrations, want 1", registrations)
					}
				}
				if _, err := database.Pool.Exec(t.Context(), site.action); err != nil {
					t.Fatalf("execute the applied conflict site: %v", err)
				}
				checkCatalogTargetRows(t, database, after)
			})
		}
	}
}

func catalogTargetSeededBase(tables string) string {
	return catalogTargetBase(tables, "ib_t", catalogTargetUpsert) + `;
alter table ib_t add constraint ib_t_positive check (a > 0);
insert into ib_t (a, b) values (7, 11);
create table ib_key_entry (relation_oid oid, constraint_oid oid, index_oid oid, key_attributes int2[]);
insert into ib_key_entry
	select t.oid, c.oid, c.conindid, c.conkey
	from pg_class t left join pg_constraint c on c.conrelid = t.oid
		and c.contype in ('p', 'u') and not c.condeferrable
	where t.oid = 'public.ib_t'::regclass;`
}

func checkCatalogTargetGuarantee(t *testing.T, database *Store, held int, original, check bool) {
	t.Helper()
	checkCatalogTargetBindings(t, database, "ib_t", held)
	var entryKey, sameTable, sameConstraint, sameIndex, hasCheck bool
	if err := database.Pool.QueryRow(t.Context(), `select
		e.constraint_oid is not null,
		e.relation_oid = 'public.ib_t'::regclass,
		exists (select from pg_constraint c where c.oid = e.constraint_oid
			and c.conrelid = e.relation_oid and c.conindid = e.index_oid
			and c.contype in ('p', 'u') and not c.condeferrable
			and c.conkey = e.key_attributes and c.conkey = array[1, 2]::int2[]),
		exists (select from pg_index i where i.indexrelid = e.index_oid
			and i.indrelid = e.relation_oid and i.indisunique and i.indisvalid
			and i.indnkeyatts = 2 and i.indkey[0] = 1 and i.indkey[1] = 2),
		exists (select from pg_constraint c where c.conrelid = 'public.ib_t'::regclass
			and c.conname = 'ib_t_positive' and c.contype = 'c')
		from public.ib_key_entry e`).Scan(&entryKey, &sameTable, &sameConstraint, &sameIndex, &hasCheck); err != nil {
		t.Fatalf("read the original conflict key and unrelated check: %v", err)
	}
	if entryKey != (held != 0) || !sameTable || sameConstraint != original || sameIndex != original || hasCheck != check {
		t.Errorf("conflict key has entry=%t same table=%t same constraint=%t same index=%t check=%t; want %t, true, %t, %t, %t",
			entryKey, sameTable, sameConstraint, sameIndex, hasCheck, held != 0, original, original, check)
	}
}

func TestAddedMigrationsUnrelatedCheckDropKeepsAnIndependentConflictKey(t *testing.T) {
	t.Parallel()
	const unrelatedBuild = "-- pgmigrate:non-transactional\ncreate unique index concurrently if not exists ib_u_xy on ib_u (x, y)"
	for _, row := range []struct {
		name, tables, drop, action, mutation string
		held                                 int
		unrelated, invalidates               bool
	}{
		{name: "primary_key", tables: catalogTargetPrimaryKey, drop: "drop constraint ib_t_positive", action: catalogTargetInsert, held: 1},
		{name: "unique_constraint", tables: catalogTargetUniqueKey, drop: "drop constraint if exists ib_t_positive", action: "perform ib_up()", held: 1},
		{name: "ordinary_unique_index_is_not_a_guarantee", tables: ibPlainKey, drop: "drop constraint ib_t_positive", action: catalogTargetInsert},
		{name: "primary_key_with_unrelated_owed_build", tables: catalogTargetPrimaryKey, drop: "drop constraint ib_t_positive", action: catalogTargetInsert, held: 1, unrelated: true},
		{name: "unique_constraint_with_unrelated_owed_build", tables: catalogTargetUniqueKey, drop: "drop constraint if exists ib_t_positive", action: "perform ib_up()", held: 1, unrelated: true},
		{name: "plain_index_with_unrelated_owed_build", tables: ibPlainKey, drop: "drop constraint ib_t_positive", action: catalogTargetInsert, unrelated: true},
		{name: "harmless_drop_does_not_excuse_another_possible_key_drop", tables: catalogTargetPrimaryKey, drop: "drop constraint ib_t_positive", action: catalogTargetInsert, held: 1, unrelated: true, invalidates: true,
			mutation: "if exists (select from ib_u) then alter table ib_t drop constraint ib_t_pkey; end if;"},
	} {
		t.Run(row.name, func(t *testing.T) {
			later := `do $d$ begin
				if exists (select from ib_t where a = 7 and b = 11) then
					alter table ib_t ` + row.drop + `;
					` + row.mutation + `
					` + row.action + `;
				end if;
			end $d$`
			files := []string{catalogTargetSeededBase(row.tables), ibBuild}
			if row.unrelated {
				files = append(files, unrelatedBuild)
			}
			files = append(files, later)
			database, refusals := catalogCallWitness(t, files, map[int]string{len(files): "the seeded branch drops an unrelated named check before the upsert"})
			var want []wantRefusal
			if row.held == 0 || row.invalidates {
				want = []wantRefusal{atLine(len(files), 1, ibIndex)}
			}
			words := saysArbiter
			if row.invalidates {
				words = "may use an intermediate catalog binding"
			}
			checkRefusals(t, refusals, len(files), want, words)
			if row.unrelated {
				var indexes, declarations, constraints, rows int
				if err := database.Pool.QueryRow(t.Context(), `select
					(select count(*) from pg_class where relnamespace = 'public'::regnamespace and relname = 'ib_u_xy'),
					(select count(*) from index_build_declarations where schema = 'public' and table_name = 'ib_u' and index_name = 'ib_u_xy' and unique_build),
					(select count(*) from pg_constraint where conrelid = 'public.ib_u'::regclass and contype in ('p', 'u')),
					(select count(*) from public.ib_u)`).Scan(&indexes, &declarations, &constraints, &rows); err != nil {
					t.Fatal(err)
				}
				if indexes != 0 || declarations != 1 || constraints != 0 || rows != 0 {
					t.Errorf("unrelated owed build has indexes=%d declarations=%d guaranteed constraints=%d rows=%d; want 0, 1, 0, 0", indexes, declarations, constraints, rows)
				}
				if !row.invalidates {
					for _, refusal := range refusals {
						if strings.Contains(refusal, "index public.ib_u_xy (") {
							t.Errorf("the unrelated CHECK drop made the upsert depend on ib_u's owed key: %s", refusal)
						}
					}
				}
			}
			checkCatalogTargetGuarantee(t, database, row.held, row.held != 0, false)
			checkCatalogTargetRows(t, database, catalogTargetRows{targetRows: 2, targetSum: 21})
			tag, err := database.Pool.Exec(t.Context(), catalogTargetInsert)
			if err != nil || tag.RowsAffected() != 0 {
				t.Fatalf("repeat the applied upsert: rows=%d err=%v, want 0 and nil", tag.RowsAffected(), err)
			}
			tag, err = database.Pool.Exec(t.Context(), `insert into public.ib_tv (a, b) values (3, 4) on conflict (a, b) do nothing`)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("insert a new conflict key: rows=%d err=%v, want 1 and nil", tag.RowsAffected(), err)
			}
			checkCatalogTargetRows(t, database, catalogTargetRows{targetRows: 3, targetSum: 28})
		})
	}
}

func TestAddedMigrationsOnlyParentCheckDropKeepsChildConflictKey(t *testing.T) {
	t.Parallel()
	const tables = `create table ib_parent (a integer, b integer, constraint local_k check (a > 0) no inherit);
		create table ib_t (constraint local_k primary key (a, b)) inherits (ib_parent);
		create table ib_u (x integer, y integer);
		create unique index ib_t_ab_plain on ib_t (a, b);`
	for _, destructive := range []bool{false, true} {
		name := "only_parent_no_inherit_check"
		if destructive {
			name = "recursive_parent_column_drop_destroys_child_key"
		}
		t.Run(name, func(t *testing.T) {
			base := catalogTargetSeededBase(tables)
			database, refusals := catalogCallWitness(t, []string{base, ibBuild}, nil)
			checkRefusals(t, refusals, 2, nil, "")
			checkCatalogTargetGuarantee(t, database, 1, true, true)
			checkCatalogTargetRows(t, database, catalogTargetRows{targetRows: 1, targetSum: 18})
			var parentChecks, childKeys, inheritedChecks, links int
			if err := database.Pool.QueryRow(t.Context(), `select
				(select count(*) from pg_constraint where conrelid = 'public.ib_parent'::regclass
					and conname = 'local_k' and contype = 'c' and connoinherit and conislocal),
				(select count(*) from pg_constraint c join public.ib_key_entry e on c.oid = e.constraint_oid
					where c.conrelid = 'public.ib_t'::regclass and c.conname = 'local_k'
						and c.contype = 'p' and c.conislocal and c.coninhcount = 0 and c.conindid = e.index_oid),
				(select count(*) from pg_constraint where conrelid = 'public.ib_t'::regclass and conname = 'local_k' and contype = 'c'),
				(select count(*) from pg_inherits where inhrelid = 'public.ib_t'::regclass and inhparent = 'public.ib_parent'::regclass)`).Scan(
				&parentChecks, &childKeys, &inheritedChecks, &links); err != nil {
				t.Fatal(err)
			}
			if parentChecks != 1 || childKeys != 1 || inheritedChecks != 0 || links != 1 {
				t.Fatalf("inheritance fixture has parent NO INHERIT checks=%d child original primary keys=%d inherited checks=%d links=%d; want 1, 1, 0, 1",
					parentChecks, childKeys, inheritedChecks, links)
			}
			mutation := ""
			if destructive {
				mutation = "alter table ib_parent drop column a cascade;"
			}
			later := `do $d$ begin
				if exists (select from ib_t where a = 7 and b = 11) then
					alter table only ib_parent drop constraint local_k;
					` + catalogTargetInsert + `;
					` + mutation + `
				end if;
			end $d$`
			migration := loadFiles(t, base, ibBuild, later)[2]
			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(t.Context()) }()
			check := database.statementCheck.(*laterCheck)
			if err := check.before(t.Context(), tx, migration, 0); err != nil {
				t.Fatalf("judge the parent's constraint drop against the child's applied key: %v", err)
			}
			if err := tx.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			var want []wantRefusal
			if destructive {
				want = []wantRefusal{atLine(3, 1, ibIndex)}
			}
			checkRefusals(t, check.refusals, 3, want, "on conflict")
			checkCatalogTargetGuarantee(t, database, 1, true, true)
			checkCatalogTargetRows(t, database, catalogTargetRows{targetRows: 1, targetSum: 18})
			if _, err := database.Pool.Exec(t.Context(), later); err != nil {
				t.Fatalf("execute the parent's constraint drop and the child's upsert: %v", err)
			}
			var survivingConstraints, survivingIndexes, childColumns, targetRows, targetSum int
			var view, sameTable bool
			if err := database.Pool.QueryRow(t.Context(), `select
				(select count(*) from pg_constraint where conrelid = 'public.ib_parent'::regclass and conname = 'local_k'),
				(select count(*) from pg_constraint c join public.ib_key_entry e on c.oid = e.constraint_oid
					where c.conrelid = e.relation_oid and c.conindid = e.index_oid and c.contype = 'p'),
				(select count(*) from pg_index i join public.ib_key_entry e on i.indexrelid = e.index_oid
					where i.indrelid = e.relation_oid and i.indisunique and i.indisvalid),
				(select count(*) from pg_attribute where attrelid = 'public.ib_t'::regclass and attname = 'a' and not attisdropped),
				(select count(*) from pg_inherits where inhrelid = 'public.ib_t'::regclass and inhparent = 'public.ib_parent'::regclass),
				(select count(*) from only public.ib_t), (select sum(b) from only public.ib_t),
				to_regclass('public.ib_tv') is not null,
				(select relation_oid = 'public.ib_t'::regclass from public.ib_key_entry)`).Scan(
				&parentChecks, &survivingConstraints, &survivingIndexes, &childColumns, &links, &targetRows, &targetSum, &view, &sameTable); err != nil {
				t.Fatal(err)
			}
			wantSurvival := 1
			if destructive {
				wantSurvival = 0
			}
			if parentChecks != 0 || survivingConstraints != wantSurvival || survivingIndexes != wantSurvival || childColumns != wantSurvival ||
				links != 1 || targetRows != 2 || targetSum != 13 || view != !destructive || !sameTable {
				t.Errorf("parent drop left parent checks=%d original child constraints=%d original indexes=%d child columns=%d links=%d child rows=%d/%d view=%t original table=%t; want 0, %d, %d, %d, 1, 2/13, %t, true",
					parentChecks, survivingConstraints, survivingIndexes, childColumns, links, targetRows, targetSum, view, sameTable, wantSurvival, wantSurvival, wantSurvival, !destructive)
			}
			if !destructive {
				checkCatalogTargetGuarantee(t, database, 1, true, true)
				checkCatalogTargetRows(t, database, catalogTargetRows{targetRows: 2, targetSum: 21})
				tag, err := database.Pool.Exec(t.Context(), catalogTargetInsert)
				if err != nil || tag.RowsAffected() != 0 {
					t.Fatalf("repeat the child upsert after dropping only the parent's check: rows=%d err=%v, want 0 and nil", tag.RowsAffected(), err)
				}
			}
		})
	}
}

func TestAddedMigrationsConflictKeyReplacementKeepsOriginalProvenance(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, tables, constraint, definition string
	}{
		{name: "primary_key", tables: catalogTargetPrimaryKey, constraint: "ib_t_pkey", definition: "primary key (a, b)"},
		{name: "unique_constraint", tables: catalogTargetUniqueKey, constraint: "ib_t_a_b_key", definition: "unique (a, b)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			later := `do $d$ begin
				if exists (select from ib_t where a = 7 and b = 11) then
					alter table ib_t drop constraint ` + row.constraint + `;
					alter table ib_t add constraint ` + row.constraint + ` ` + row.definition + `;
				end if;
				` + catalogTargetInsert + `;
			end $d$`
			files := []string{catalogTargetSeededBase(row.tables), ibBuild, later}
			database, refusals := catalogCallWitness(t, files, map[int]string{3: "the seeded branch replaces the original key constraint before the upsert"})
			checkRefusals(t, refusals, len(files), []wantRefusal{atLine(3, 1, ibIndex)}, saysArbiter)
			checkCatalogTargetGuarantee(t, database, 1, false, true)
			checkCatalogTargetRows(t, database, catalogTargetRows{targetRows: 2, targetSum: 21})
			if _, err := database.Pool.Exec(t.Context(), `select public.ib_up()`); err != nil {
				t.Fatalf("upsert through the replacement constraint: %v", err)
			}
			checkCatalogTargetRows(t, database, catalogTargetRows{targetRows: 2, targetSum: 21})
		})
	}
}

func catalogTargetRolledBackChange(t *testing.T, tables, later string, fails bool) {
	t.Helper()
	base := catalogTargetSeededBase(tables)
	database, refusals := catalogCallWitness(t, []string{base, ibBuild}, nil)
	checkRefusals(t, refusals, 2, nil, "")
	checkCatalogTargetGuarantee(t, database, 1, true, true)
	checkCatalogTargetRows(t, database, catalogTargetRows{targetRows: 1, targetSum: 18})
	migration := loadFiles(t, base, ibBuild, later)[2]
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	check := database.statementCheck.(*laterCheck)
	if err := check.before(t.Context(), tx, migration, 0); err != nil {
		t.Fatalf("judge the conflict key against its applied catalog: %v", err)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	checkRefusals(t, check.refusals, 3, []wantRefusal{atLine(3, 1, ibIndex)}, "may use an intermediate catalog binding")
	checkCatalogTargetGuarantee(t, database, 1, true, true)
	checkCatalogTargetRows(t, database, catalogTargetRows{targetRows: 1, targetSum: 18})
	_, err = database.Pool.Exec(t.Context(), later)
	sourceRows := 1
	if fails {
		var pgerr *pgconn.PgError
		if !errors.As(err, &pgerr) || pgerr.Code != "P0001" {
			t.Fatalf("execute the failing conflict-key change: got %v, want SQLSTATE P0001", err)
		}
		sourceRows = 0
	} else if err != nil {
		t.Fatalf("execute the handled conflict-key change: %v", err)
	}
	checkCatalogTargetGuarantee(t, database, 1, true, true)
	checkCatalogTargetRows(t, database, catalogTargetRows{targetRows: 1, targetSum: 18, sourceRows: sourceRows})
	tag, err := database.Pool.Exec(t.Context(), catalogTargetInsert)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("upsert after catalog rollback: rows=%d err=%v, want 1 and nil", tag.RowsAffected(), err)
	}
	checkCatalogTargetRows(t, database, catalogTargetRows{targetRows: 2, targetSum: 21, sourceRows: sourceRows})
}

func TestAddedMigrationsRolledBackConflictKeyChangesStillRefuse(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, later string
		fails       bool
	}{
		{
			name: "exception_restores_the_original_constraint_oid",
			later: `do $d$ begin
				begin
					alter table ib_t drop constraint ib_t_pkey;
					` + catalogTargetInsert + `;
					raise exception 'restore the key';
				exception when raise_exception then
					insert into ib_u values (1, 2);
				end;
			end $d$`,
		},
		{
			name: "failed_trial_restores_the_original_constraint_oid", fails: true,
			later: `do $d$ begin
				alter table ib_t drop constraint ib_t_pkey;
				` + catalogTargetInsert + `;
				raise exception 'roll back the trial';
			end $d$`,
		},
		{
			name: "dynamic_key_drop_has_no_continuous_survival_proof",
			later: `do $d$ begin
				begin
					execute 'alter table ib_t drop constraint ' || quote_ident('ib_t_pkey');
					` + catalogTargetInsert + `;
					raise exception 'restore the dynamic change';
				exception when raise_exception then
					insert into ib_u values (1, 2);
				end;
			end $d$`,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			catalogTargetRolledBackChange(t, catalogTargetPrimaryKey, row.later, row.fails)
		})
	}
}

func TestAddedMigrationsIndirectConflictKeyChangesStillRefuse(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, tables, mutation string
	}{
		{
			name: "rename_rebinds_the_view_to_a_different_table", tables: catalogTargetPrimaryKey,
			mutation: `alter table ib_t rename to ib_original;
				create table ib_t (a integer, b integer, unique (a, b));
				` + catalogTargetMarkedView + `;
				` + catalogTargetInsert,
		},
		{
			name: "type_cascade_destroys_the_guaranteed_key",
			tables: `create domain ib_key_type as integer;
				create table ib_t (a ib_key_type, b integer, primary key (a, b));
				create table ib_u (x integer, y integer);
				create unique index ib_t_ab_plain on ib_t (a, b);`,
			mutation: catalogTargetInsert + `; drop domain ib_key_type cascade`,
		},
		{
			name: "inheritance_parent_drop_destroys_the_guaranteed_key",
			tables: `create table ib_parent (a integer, b integer);
				create table ib_t (primary key (a, b)) inherits (ib_parent);
				create table ib_u (x integer, y integer);
				create unique index ib_t_ab_plain on ib_t (a, b);`,
			mutation: catalogTargetInsert + `; alter table ib_parent drop column a cascade`,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			later := `do $d$ begin
				begin
					` + row.mutation + `;
					raise exception 'restore the indirect change';
				exception when raise_exception then
					insert into ib_u values (1, 2);
				end;
			end $d$`
			catalogTargetRolledBackChange(t, row.tables, later, false)
		})
	}
}

func TestAddedMigrationsConflictAdjacencyAndJoinBoundaries(t *testing.T) {
	t.Parallel()
	const plInsert = "do $$ declare v integer; begin insert into ib_t (a, b) values (1, 2) "
	const dormant = "create function ib_up() returns trigger language plpgsql as $$ declare v integer; begin insert into ib_t (a, b) values (new.x, new.y) on into v conflict (a, b) do nothing returning a; return new; end $$"
	const flag = `create table ib_flag (x int, "conflict" boolean)`
	const join = "insert into ib_t (a, b) select u.x, u.y from ib_u u join ib_flag f on conflict"
	const heldKey = "create table ib_t (a int, b int, primary key (a, b));\ncreate table ib_u (x int, y int);\n"
	const doColumn = `create table ib_t (a int, b int, "do" int`
	const doHeld = doColumn + ", primary key (a, b));\ncreate table ib_u (x int, y int)"
	const predicate = "insert into ib_t (a, b) values (1, 2) on conflict (a, b) where ib_t.do > 0 do nothing"
	const safe = ibTables + ";\ncreate table ib_safe (a int, b int, \"do\" int, primary key (a, b))"
	const safePredicate = "insert into ib_safe (a, b) values (1, 2) on conflict (a, b) where ib_safe.do > 0 do nothing"
	const unrelatedBuild = "-- pgmigrate:non-transactional\ncreate unique index concurrently if not exists ib_u_xy on ib_u (x, y)"
	runLaterRows(t, []laterRow{
		{name: "plpgsql_into_between_on_and_conflict", laterCase: filesCase(ibPlainKey, ibBuild, plInsert+"on into v conflict (a, b) do nothing returning a; end $$"),
			want: []wantRefusal{atLine(3, 1, ibIndex)}, words: saysArbiter},
		{name: "plpgsql_into_inside_the_conflict_target", laterCase: filesCase(ibPlainKey, ibBuild, plInsert+"on conflict (a, b) into v do nothing returning a; end $$"),
			want: []wantRefusal{atLine(3, 1, ibIndex)}, words: saysArbiter},
		{name: "plpgsql_into_between_on_and_a_targetless_conflict", laterCase: filesCase(ibTables, ibBuild, plInsert+"on into v conflict do nothing returning a; end $$"),
			want: []wantRefusal{atLine(3, 1, ibIndex)}, words: saysNoTarget},
		{name: "dormant_trigger_function_into_between_on_and_conflict", laterCase: filesCase(ibTables, ibBuild, dormant),
			want: []wantRefusal{atLine(3, 1, ibIndex)}, words: saysArbiter},
		{name: "control_plpgsql_into_between_on_and_conflict_where_only_a_plain_unique_build_holds_the_key",
			laterCase: filesCase(ibPlainKey, plInsert+"on into v conflict (a, b) do nothing returning a; end $$")},
		{name: "control_plpgsql_into_inside_the_conflict_target_where_only_a_plain_unique_build_holds_the_key",
			laterCase: filesCase(ibPlainKey, plInsert+"on conflict (a, b) into v do nothing returning a; end $$")},
		{name: "template_on_placeholder_with_a_literal_table",
			laterCase: filesCase(ibTables, ibBuild, "do $$ begin execute format('insert into ib_t (a, b) values (1, 2) on %I do nothing', 'conflict'); end $$"),
			want:      []wantRefusal{inFile(3, "")}, words: saysGuard},
		{name: "template_on_placeholder_with_a_placeholder_table",
			laterCase: filesCase(ibTables, ibBuild, "do $$ begin execute format('insert into %I (a, b) values (1, 2) on %I do nothing', 'ib_t', 'conflict'); end $$"),
			want:      []wantRefusal{inFile(3, "")}, words: saysGuard},
		{name: "join_on_a_boolean_column_named_conflict", laterCase: filesCase(ibTables+";\n"+flag, ibBuild, join)},
		{name: "template_join_on_placeholder_for_a_column_named_conflict",
			laterCase: filesCase(ibTables+";\n"+flag, ibBuild, "do $$ begin execute format('insert into ib_t (a, b) select u.x, u.y from ib_u u join ib_flag f on %I', 'conflict'); end $$")},
		{name: "join_on_conflict_then_on_conflict_on_an_independent_primary_key", laterCase: filesCase(heldKey+flag, ibBuild, join+" on conflict (a, b) do nothing")},
		{name: "join_on_conflict_then_on_conflict_on_a_plain_unique_build", laterCase: filesCase(ibPlainKey+flag, ibBuild, join+" on conflict (a, b) do nothing"),
			want: []wantRefusal{atLine(3, 1, ibIndex)}, words: saysArbiter},
		{name: "qualified_do_in_the_conflict_predicate_on_a_plain_unique_build",
			laterCase: filesCase(doColumn+");\ncreate table ib_u (x int, y int);\ncreate unique index ib_t_ab_plain on ib_t (a, b)", ibBuild, predicate),
			want:      []wantRefusal{atLine(3, 1, ibIndex)}, words: saysArbiter},
		{name: "qualified_do_in_the_conflict_predicate_on_an_independent_primary_key", laterCase: filesCase(doHeld, ibBuild, predicate)},
		{name: "qualified_do_in_the_conflict_predicate_on_an_independent_primary_key_beside_an_unrelated_owed_build",
			laterCase: filesCase(doHeld, unrelatedBuild, predicate)},
		{name: "qualified_do_in_another_tables_conflict_predicate_while_the_build_is_owed", laterCase: filesCase(safe, ibBuild, safePredicate)},
	})
}

func TestAddedMigrationsPLIntoKeepsTheWrittenConflictTable(t *testing.T) {
	t.Parallel()
	const decoys = `create table public."into" (a integer, b integer, primary key (a, b));
		create table public.public (a integer, b integer, primary key (a, b));
		create type public.ib_pair as (a integer, b integer)`
	for _, statement := range []struct{ name, sql string }{
		{name: "reserved_into_after_a_dot",
			sql: "do $$ declare as integer; begin insert into public. into as ib_t (a, b) values (1, 2) on conflict (a, b) do nothing returning a; end $$"},
		{name: "three_name_datum_ends_before_the_relation_suffix",
			sql: "do $$ <<blk>> declare r public.ib_pair; begin insert into public into blk.r.a .ib_t (a, b) values (1, 2) on conflict (a, b) do nothing returning a; end $$"},
	} {
		for _, key := range []struct {
			name, tables string
			held         int
			reliance     bool
		}{
			{name: "plain_unique_index_is_not_an_independent_key", tables: ibPlainKey, reliance: true},
			{name: "independent_primary_key_survives", tables: catalogTargetPrimaryKey, held: 1},
		} {
			t.Run(statement.name+"/"+key.name, func(t *testing.T) {
				files := []string{key.tables + "\n" + decoys, ibBuild, statement.sql}
				database, refusals := catalogCallWitness(t, files, nil)
				var want []wantRefusal
				if key.reliance {
					want = []wantRefusal{atLine(3, 1, ibIndex)}
				}
				checkRefusals(t, refusals, len(files), want, saysArbiter)
				var rows, sum, intoRows, publicRows, sourceRows, plain, held int
				readRows := func() {
					t.Helper()
					if err := database.Pool.QueryRow(t.Context(), `select
						(select count(*) from public.ib_t), (select coalesce(sum(a + b), 0) from public.ib_t),
						(select count(*) from public."into"), (select count(*) from public.public),
						(select count(*) from public.ib_u)`).Scan(&rows, &sum, &intoRows, &publicRows, &sourceRows); err != nil {
						t.Fatal(err)
					}
				}
				readRows()
				if err := database.Pool.QueryRow(t.Context(), `select
					(select count(*) from pg_index where indexrelid = 'public.ib_t_ab_plain'::regclass
						and indrelid = 'public.ib_t'::regclass and indisunique and indisvalid
						and indnkeyatts = 2 and indkey[0] = 1 and indkey[1] = 2),
					(select count(*) from pg_constraint where conrelid = 'public.ib_t'::regclass
						and contype in ('p', 'u') and not condeferrable and conkey = array[1, 2]::int2[])`).Scan(&plain, &held); err != nil {
					t.Fatal(err)
				}
				if rows != 1 || sum != 3 || intoRows != 0 || publicRows != 0 || sourceRows != 0 || plain != 1 || held != key.held {
					t.Errorf("PL INTO run left target=%d/%d into decoy=%d public decoy=%d source=%d plain keys=%d independent keys=%d; want 1/3, 0, 0, 0, 1, %d",
						rows, sum, intoRows, publicRows, sourceRows, plain, held, key.held)
				}
				if _, err := database.Pool.Exec(t.Context(), "drop index public.ib_t_ab_plain"); err != nil {
					t.Fatal(err)
				}
				_, err := database.Pool.Exec(t.Context(), statement.sql)
				if key.reliance {
					var failure *pgconn.PgError
					if !errors.As(err, &failure) || failure.Code != "42P10" {
						t.Errorf("the actual PL conflict table without its ordinary index returned %v, want PostgreSQL SQLSTATE 42P10", err)
					}
				} else if err != nil {
					t.Errorf("the independent primary key did not preserve the actual PL upsert: %v", err)
				}
				readRows()
				if rows != 1 || sum != 3 || intoRows != 0 || publicRows != 0 || sourceRows != 0 {
					t.Errorf("the no-ordinary-index probe left target=%d/%d into decoy=%d public decoy=%d source=%d; want 1/3, 0, 0, 0",
						rows, sum, intoRows, publicRows, sourceRows)
				}
			})
		}
	}
}

func TestAddedMigrationsTemplateOriginsCannotHideMarkedKeyReliance(t *testing.T) {
	t.Parallel()
	const cte = "do $$ begin execute format('with c as (%I into ib_t (a, b) values (1, 2) on conflict (a, b) do nothing returning a) select * from c', 'insert'); end $$"
	const nullBoundary = "do $$ declare pad integer; begin execute format('insert into ib_t (a, b) values (1, 2) on %s conflict (a, b) do nothing', pad); end $$"
	const expressionKeys = `create unique index ib_t_zero on ib_t ((a + 0), b);
		create unique index ib_t_one on ib_t ((a + 1), b)`
	const arbiter = "do $$ declare n integer := 1; begin execute format('insert into ib_t (a, b) values (1, 2) on conflict ((a + %s), b) do nothing', n); end $$"
	const cteValue = "do $$ declare n integer := 1; begin execute format('with c as (insert into public.ib_t (a, b) values (%s, 2) on conflict (a, b) do nothing returning a) select * from c', n); end $$"
	const updateValue = "do $$ begin execute format('insert into public.ib_t (a, b) values (1, 2) on conflict (a, b) do update set b = %L', 2); end $$"
	const callee = `
create function public.ib_hidden(n integer, m integer) returns integer language plpgsql as $f$ begin
	insert into public.ib_t (a, b) values (n, m) on conflict (a, b) do nothing;
	return n;
end $f$`
	const hiddenCall = "do $$ declare pad integer; begin execute format('select (public.ib_hidden %s (1, 2))', pad); end $$"
	const visibleCall = "do $$ declare n integer := 1; begin execute format('select (public.ib_hidden(%s, 2))', n); end $$"
	runLaterRows(t, []laterRow{
		{name: "cte_keyword_placeholder_refuses_before_the_trial",
			laterCase: filesCase(ibPlainKey, ibBuild, cte), want: []wantRefusal{inFile(3, "")}, words: saysGuard},
		{name: "null_integer_between_on_and_conflict_refuses_before_the_trial",
			laterCase: filesCase(ibPlainKey, ibBuild, nullBoundary), want: []wantRefusal{inFile(3, "")}, words: saysGuard},
		{name: "integer_in_an_arbiter_expression_refuses_before_the_trial",
			laterCase: filesCase(ibPlainKey+expressionKeys, ibBuild, arbiter), want: []wantRefusal{inFile(3, "")}, words: saysGuard},
		{name: "literal_cte_head_keeps_the_marked_key_reliance",
			laterCase: filesCase(ibPlainKey, ibBuild, cteValue), want: []wantRefusal{atLine(3, 1, ibIndex)}, words: saysArbiter},
		{name: "literal_cte_head_with_an_independent_primary_key",
			laterCase: filesCase(catalogTargetPrimaryKey, ibBuild, cteValue)},
		{name: "literal_update_value_keeps_the_marked_key_reliance",
			laterCase: filesCase(ibPlainKey, ibBuild, updateValue), want: []wantRefusal{atLine(3, 1, ibIndex)}, words: saysArbiter},
		{name: "literal_update_value_with_an_independent_primary_key",
			laterCase: filesCase(catalogTargetPrimaryKey, ibBuild, updateValue)},
		{name: "null_integer_between_a_callee_and_its_arguments_refuses_before_the_trial",
			laterCase: filesCase(ibPlainKey+callee, ibBuild, hiddenCall), want: []wantRefusal{inFile(3, "")}, words: saysGuard},
		{name: "null_integer_callee_gap_refuses_beside_an_independent_primary_key",
			laterCase: filesCase(catalogTargetPrimaryKey+callee, ibBuild, hiddenCall), want: []wantRefusal{inFile(3, "")}, words: saysGuard},
		{name: "template_call_with_an_integer_argument_keeps_the_marked_key_reliance",
			laterCase: filesCase(ibPlainKey+callee, ibBuild, visibleCall), want: []wantRefusal{atLine(3, 1, ibIndex)}, words: saysArbiter},
		{name: "template_call_with_an_integer_argument_and_an_independent_primary_key",
			laterCase: filesCase(catalogTargetPrimaryKey+callee, ibBuild, visibleCall)},
	})
}

func TestAddedMigrationsPLUnicodeSurvivorsKeepTheCatalogTarget(t *testing.T) {
	t.Parallel()
	const callee = `create function public.ib_hidden(n integer, m integer) returns integer language plpgsql as $$ begin
		insert into public.ib_t (a, b) values (n, m) on conflict (a, b) do nothing;
		return n;
	end $$`
	const decoys = `create table public.public (a integer, b integer, primary key (a, b));
		create table public."into" (a integer, b integer, primary key (a, b))`
	for _, statement := range []struct{ name, sql string }{
		{name: "unicode_relation_survives_the_record_target",
			sql: `do $$ declare r record; begin insert into public into r.U&"ib_t" (a, b) values (1, 2) on conflict (a, b) do nothing returning a; end $$`},
		{name: "uescape_relation_survives_the_record_target",
			sql: `do $$ declare r record; begin insert into public into r.U&"ib!005ft" uescape '!' (a, b) values (1, 2) on conflict (a, b) do nothing returning a; end $$`},
		{name: "unicode_callable_survives_the_record_target",
			sql: `do $$ declare r record; begin select public into r.U&"ib_hidden"(1, 2); end $$`},
		{name: "unicode_qualified_relation_without_into",
			sql: `do $$ begin insert into public.U&"ib_t" (a, b) values (1, 2) on conflict (a, b) do nothing; end $$`},
		{name: "uescape_callable_survives_into_excision",
			sql: `do $$ declare v integer; begin select (U&"ib!005fhidden" into v uescape '!' (1, 2)); end $$`},
	} {
		for _, key := range []struct {
			name, tables string
			held         int
			reliance     bool
		}{
			{name: "plain_unique_index_is_not_an_independent_key", tables: ibPlainKey, reliance: true},
			{name: "independent_primary_key_survives", tables: catalogTargetPrimaryKey, held: 1},
		} {
			t.Run(statement.name+"/"+key.name, func(t *testing.T) {
				files := []string{catalogTargetBase(key.tables, "ib_t", callee) + ";\n" + decoys, ibBuild, statement.sql}
				database, refusals := catalogCallWitness(t, files, nil)
				var want []wantRefusal
				if key.reliance {
					want = []wantRefusal{atLine(3, 1, ibIndex)}
				}
				checkRefusals(t, refusals, len(files), want, saysArbiter)
				checkCatalogTargetBindings(t, database, "ib_t", key.held)
				checkRows := func() {
					t.Helper()
					checkCatalogTargetRows(t, database, catalogTargetRows{targetRows: 1, targetSum: 3})
					var decoyRows int
					if err := database.Pool.QueryRow(t.Context(), `select
						(select count(*) from public.public) + (select count(*) from public."into")`).Scan(&decoyRows); err != nil {
						t.Fatal(err)
					}
					if decoyRows != 0 {
						t.Errorf("the Unicode survivor wrote %d decoy rows, want none", decoyRows)
					}
				}
				checkRows()
				if _, err := database.Pool.Exec(t.Context(), "drop index public.ib_t_ab_plain"); err != nil {
					t.Fatal(err)
				}
				_, err := database.Pool.Exec(t.Context(), statement.sql)
				if key.reliance {
					var failure *pgconn.PgError
					if !errors.As(err, &failure) || failure.Code != "42P10" {
						t.Errorf("the Unicode survivor without its ordinary index returned %v, want PostgreSQL SQLSTATE 42P10", err)
					}
				} else if err != nil {
					t.Errorf("the independent primary key did not preserve the Unicode survivor: %v", err)
				}
				checkRows()
			})
		}
	}
}
