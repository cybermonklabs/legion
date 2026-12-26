package store

import "testing"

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
		listed, reliance                              bool
		before, after                                 catalogTargetRows
	}{
		{
			name: "call_before_conditional_view_replacement", tables: ibPlainKey, entryTarget: "ib_t",
			later: callBeforeReplacement, finalTarget: "ib_safe", listed: true, reliance: true,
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
			later: directBeforeReplacement, finalTarget: "ib_safe", listed: true, reliance: true,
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
