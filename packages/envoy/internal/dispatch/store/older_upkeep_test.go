package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const firstOlderUpkeepMigration, lastOlderUpkeepMigration = 20270101203000, 20270101203007

const upkeepStateOfAnEmptyDatabase = `select concat_ws('; ',
	(select 'marking=' || marking || ' active=' || (activated_at is not null) || ' ages filled=' || (ages_filled_at is not null)
		|| ' cursor=' || coalesce(ages_cursor::text, 'none') from search_upkeep_state where id),
	'switched=' || public.search_upkeep_has_switched(),
	(select 'counts=' || string_agg(concat_ws(' ', kind, model, matched, dead, items), ', ' order by kind) from search_upkeep_counts),
	'kept=' || (select count(*) from search_upkeep_issues) || ' ' || (select count(*) from search_upkeep_window_ages)
		|| ' ' || (select count(*) from search_upkeep_marks where source in ('count', 'window')))`

const emptyAndActive = "marking=true active=true ages filled=true cursor=none; switched=true; " +
	"counts=component  f f 0, document_version  f f 0, handoff  f f 0, result  f f 0; kept=0 0 0"

const switchFixture = `
	insert into issues (key, project_key, number, title, created_by, rank)
		values ('SWIT-1', 'SWIT', 1, 'The kept issue', '{"kind":"user","id":"alice"}', 'U1');
	insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('7c1e8a52-3f4b-4d6e-9a0b-1c2d3e4f5a6b', 'SWIT-1', 'SWIT', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}');
	insert into artifact_versions (artifact_id, number, markdown, authors)
		values ('7c1e8a52-3f4b-4d6e-9a0b-1c2d3e4f5a6b', 1, 'The first spec.', '[]');
	insert into architecture_sources (project_key, id, repo, branch, installation_id, created_by)
		values ('SWIT', 1, 'live/arch', 'main', 1, '{"kind":"system","id":"test"}');
	insert into architecture_snapshots (id, project_key, commit, files) values (906, 'SWIT', 'c1', '{}');
	insert into components (project_key, id, title, prose, snapshot_id, source_id) values ('SWIT', 'kept', 'kept', '', 906, 1);
	insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor)
		values ('SWIT-1', 'SWIT-1', '7c1e8a52-3f4b-4d6e-9a0b-1c2d3e4f5a6b', 'k1', 1, 'digest', 'tester', repeat('a', 40), 'pass', '{"kind":"user","id":"alice"}');
	insert into handoffs (issue_key, phase, version, body, author) values ('SWIT-1', 'implement', 1, '{}', '{"kind":"user","id":"alice"}');
	insert into embeddings (kind, id, text_snapshot, content_hash) values ('document_block', 'switch#kept', 'A kept window', 'kept')`

func runOlderUpkeepRemoval(ctx context.Context, store *Store, migrations []pgmigrate.Migration) error {
	files := 0
	for _, migration := range migrations {
		if migration.Version <= firstOlderUpkeepMigration || migration.Version > olderUpkeepGoneMigration {
			continue
		}
		files++
		text, _, _ := strings.Cut(migration.SQL, "-- squawk-ignore ban-drop-table")
		if err := runScript(ctx, store, text); err != nil {
			return fmt.Errorf("%s: %w", migration.Name, err)
		}
	}
	if files != 6 {
		return fmt.Errorf("%d files take the older search upkeep off, want 6", files)
	}
	return nil
}

func retireWhereContentStands(ctx context.Context, store *Store, migrations []pgmigrate.Migration) error {
	var filled string
	if err := pgx.BeginFunc(ctx, store.Pool, func(tx pgx.Tx) (err error) {
		filled, err = firstFilledTable(ctx, tx, searchUpkeepInputs)
		return err
	}); err != nil || filled == "" {
		return err
	}
	if _, err := store.Pool.Exec(ctx, activateUpkeep); err != nil {
		return err
	}
	return runOlderUpkeepRemoval(ctx, store, migrations)
}

func retireAsARunningServer(t *testing.T, store *Store) {
	t.Helper()
	if err := runOlderUpkeepRemoval(t.Context(), store, shippedMigrations(t)); err != nil {
		t.Fatal(err)
	}
	if standing := olderUpkeepStanding(t, store); len(standing) != 0 || !tableExists(t, store, "search_upkeep_enqueues") {
		t.Fatalf("after the removal %q stand, and search_upkeep_enqueues stands: %t", standing, tableExists(t, store, "search_upkeep_enqueues"))
	}
}

func olderUpkeepStanding(t *testing.T, store *Store) []string {
	t.Helper()
	rows, err := store.Pool.Query(context.Background(), olderUpkeepStandingSQL, olderUpkeepTables, olderUpkeepColumns, olderUpkeepFunctions)
	if err != nil {
		t.Fatal(err)
	}
	standing, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return standing
}

func openStoreWithTheOlderUpkeep(t *testing.T) *Store {
	t.Helper()
	store := openMigratedTestStore(t, migrationBefore(t, firstOlderUpkeepMigration))
	if standing, want := len(olderUpkeepStanding(t, store)), len(olderUpkeepTables)+len(olderUpkeepColumns)+len(olderUpkeepFunctions); standing != want {
		t.Fatalf("%d objects of the older search upkeep stand before its files, want %d", standing, want)
	}
	return store
}

func requireMigrationsRefused(t *testing.T, store *Store, table string) {
	t.Helper()
	before, standing := readVersionRows(t, store), olderUpkeepStanding(t, store)
	err := store.Migrate(context.Background())
	if err == nil {
		t.Fatalf("Migrate passed over a database with content in %s and %q", table, standing)
	}
	for _, want := range []string{"none applied", "(table " + table + ")", "the " + standing[0], "select activated_at from search_upkeep_state",
		"step 5, which runs legion-envoy-v91.0.0", "step 6, which runs legion-envoy-v102.0.0 until both of its queries answer true"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not say %q: %v", want, err)
		}
	}
	if after := readVersionRows(t, store); !slices.Equal(versionsOfRows(after), versionsOfRows(before)) {
		t.Errorf("the refused run recorded %v, want %v", versionsOfRows(after), versionsOfRows(before))
	}
	if after := olderUpkeepStanding(t, store); !slices.Equal(after, standing) {
		t.Errorf("the refused run left %q, want %q", after, standing)
	}
}

func TestAnEmptyDatabaseLosesTheOlderUpkeepAndStartsActive(t *testing.T) {
	t.Parallel()
	requireEmptyAndActive := func(t *testing.T, store *Store) {
		t.Helper()
		if standing := olderUpkeepStanding(t, store); len(standing) != 0 || tableExists(t, store, "search_upkeep_enqueues") {
			t.Errorf("%q stand, and search_upkeep_enqueues stands: %t", standing, tableExists(t, store, "search_upkeep_enqueues"))
		}
		requireSwitchText(t, store.Pool, "the state of search upkeep", emptyAndActive, upkeepStateOfAnEmptyDatabase)
		requireSwitchText(t, store.Pool, "the key fills of the tables that are gone", "embedding_issue_sources done, search_coverage_issues done",
			`select coalesce(string_agg(table_name || case when started_at is null or done_at is null then ' owed' else ' done' end, ', ' order by table_name), 'none')
			from key_fills where table_name in ('search_coverage_issues', 'embedding_issue_sources')`)
	}
	t.Run("a new one", func(t *testing.T) {
		t.Parallel()
		requireEmptyAndActive(t, openTestStore(t))
	})
	t.Run("one whose content was deleted", func(t *testing.T) {
		t.Parallel()
		store := openStoreWithTheOlderUpkeep(t)
		seedSwitchProject(t, store)
		switchExec(t, store.Pool, switchFixture)
		enqueueSwitchWindows(t, store.Pool, switchWindow{"w", "A window", []string{"w"}})
		switchExec(t, store.Pool, `delete from check_results; delete from handoffs; delete from components; delete from embedding_queue;
			delete from artifact_versions; delete from artifacts; delete from issues; delete from embeddings`)
		if err := store.Migrate(t.Context()); err != nil {
			t.Fatalf("migrate an emptied database: %v", err)
		}
		requireEmptyAndActive(t, store)
	})
}

func TestAFilledDatabaseThatHoldsAnyOlderObjectIsRefused(t *testing.T) {
	t.Parallel()
	t.Run("before the switch", func(t *testing.T) {
		t.Parallel()
		store := openStoreWithTheOlderUpkeep(t)
		seedSwitchProject(t, store)
		insertSwitchIssue(t, store.Pool, 1, "A waiting text")
		requireMigrationsRefused(t, store, "issues")
		requireSwitchText(t, store.Pool, "the switch record", "false", upkeepSwitched)
	})
	t.Run("with one object left after the switch", func(t *testing.T) {
		t.Parallel()
		store := openStoreWithTheOlderUpkeep(t)
		seedSwitchProject(t, store)
		insertSwitchIssue(t, store.Pool, 1, "A kept text")
		switchExec(t, store.Pool, activateUpkeep)
		retireAsARunningServer(t, store)
		left := func(object, create, drop string) {
			t.Helper()
			switchExec(t, store.Pool, create)
			if standing := olderUpkeepStanding(t, store); !slices.Equal(standing, []string{object}) {
				t.Fatalf("%q stand, want %q alone", standing, object)
			}
			requireMigrationsRefused(t, store, "issues")
			switchExec(t, store.Pool, drop)
		}
		for _, name := range olderUpkeepTables {
			left("table "+name, "create table public."+name+" ()", "drop table public."+name)
		}
		for _, name := range olderUpkeepColumns {
			left("column embeddings."+name, "alter table public.embeddings add column "+name+" int", "alter table public.embeddings drop column "+name)
		}
		for _, name := range olderUpkeepFunctions {
			left("function "+name, "create function public."+name+"() returns int language sql return 1", "drop function public."+name+"()")
		}
		if err := store.Migrate(t.Context()); err != nil {
			t.Fatalf("migrate once no object is left: %v", err)
		}
	})
	t.Run("with content in one table alone", func(t *testing.T) {
		t.Parallel()
		store := openStoreWithTheOlderUpkeep(t)
		seedSwitchProject(t, store)
		switchExec(t, store.Pool, switchFixture)
		enqueueSwitchWindows(t, store.Pool, switchWindow{"w", "A window", []string{"w"}})
		for _, table := range searchUpkeepInputs {
			requireMigrationsRefused(t, store, table)
			switchExec(t, store.Pool, "set session_replication_role = replica; delete from public."+table+"; reset session_replication_role")
		}
		if err := store.Migrate(t.Context()); err != nil {
			t.Fatalf("migrate once each table is empty: %v", err)
		}
	})
}

func TestContentWrittenAfterTheRunnersLookFailsTheFirstFile(t *testing.T) {
	t.Parallel()
	store := openStoreWithTheOlderUpkeep(t)
	seedSwitchProject(t, store)
	first := shippedMigrations(t)[slices.IndexFunc(shippedMigrations(t), func(m pgmigrate.Migration) bool { return m.Version == firstOlderUpkeepMigration })]
	requireFailed := func(when, state string) {
		t.Helper()
		if err := runScript(t.Context(), store, first.SQL); !ReadSQLState(err).Is(state) {
			t.Errorf("the first file %s: %v, want SQLSTATE %s", when, err, state)
		}
		requireSwitchText(t, store.Pool, "the switch record", "false", upkeepSwitched)
	}
	save := beginSwitchTx(t, store)
	insertSwitchIssue(t, save, 1, "Written after the look")
	requireFailed("beside a save that is still open", pgerrcode.LockNotAvailable)
	if err := save.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	requireFailed("over content", pgerrcode.RaiseException)
}

func TestARunThatStoppedBetweenItsFilesIsRefusedOnceContentIsWritten(t *testing.T) {
	t.Parallel()
	for _, migration := range shippedMigrations(t) {
		if migration.Version < firstOlderUpkeepMigration || migration.Version >= olderUpkeepGoneMigration {
			continue
		}
		t.Run(migration.Name, func(t *testing.T) {
			t.Parallel()
			store := openMigratedTestStore(t, migration.Version)
			seedSwitchProject(t, store)
			insertSwitchIssue(t, store.Pool, 1, "Written by the server that runs")
			requireMigrationsRefused(t, store, "issues")
			switchExec(t, store.Pool, `delete from issues; delete from embeddings`)
			if err := store.Migrate(t.Context()); err != nil {
				t.Fatalf("migrate once the content is gone: %v", err)
			}
		})
	}
}

func TestADatabaseWithoutTheOlderUpkeepLosesOnlyTheRecordOfEnqueuedTexts(t *testing.T) {
	t.Parallel()
	store := openStoreWithTheOlderUpkeep(t)
	seedSwitchProject(t, store)
	insertSwitchIssue(t, store.Pool, 1, "A kept text")
	switchExec(t, store.Pool, activateUpkeep)
	retireAsARunningServer(t, store)
	const kept = `select concat_ws('; ', (select to_jsonb(s)::text from search_upkeep_state s), (select to_jsonb(s)::text from search_upkeep_switched s),
		(select jsonb_agg(to_jsonb(f) order by f.table_name)::text from key_fills f), (select jsonb_agg(to_jsonb(m) order by m.id)::text from search_upkeep_marks m))`
	before, catalog := readText(t, store, kept), catalogList(t, t.Context(), store, contractCatalog)
	if err := store.migrate(t.Context(), migrationsThrough(t, olderUpkeepGoneMigration)); err != nil {
		t.Fatalf("migrate a filled database without the older search upkeep: %v", err)
	}
	after := catalogList(t, t.Context(), store, contractCatalog)
	compareCatalogLists(t, catalogDifference(catalog, after), []string{"relation search_upkeep_enqueues"})
	compareCatalogLists(t, catalogDifference(after, catalog), nil)
	requireSwitchText(t, store.Pool, "the state, the switch, the key fills and the marks", before, kept)
}

func TestTheDownFilesOfSearchUpkeepRefuseOnceItWasActivated(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	conn, err := pgx.ConnectConfig(t.Context(), store.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	before := catalogList(t, t.Context(), store, contractCatalog)
	for _, name := range []string{
		"20261230225000_embedding_window_restore.down.sql",
		"20261230225100_search_upkeep_switched.down.sql",
		"20261230232000_search_upkeep_switch_functions.down.sql",
	} {
		text, err := migrationFiles.ReadFile("migrations/" + name)
		if err != nil {
			t.Fatal(err)
		}
		err = runDownFile(t.Context(), conn, name, string(text))
		if !ReadSQLState(err).Is(pgerrcode.ObjectNotInPrerequisiteState) || !strings.Contains(err.Error(), "search upkeep has been activated on this database") {
			t.Errorf("%s: %v, want its refusal", name, err)
		}
		if after := catalogList(t, t.Context(), store, contractCatalog); !slices.Equal(after, before) {
			t.Errorf("%s changed the schema it refused to change", name)
		}
		requireSwitchText(t, store.Pool, "the record of the activation after "+name, "true", `select public.search_upkeep_has_switched()::text`)
	}
}

func TestTheFilesOfTheOlderUpkeepApplyAfterEveryOtherMigration(t *testing.T) {
	t.Parallel()
	migrations := shippedMigrations(t)
	others := slices.DeleteFunc(slices.Clone(migrations), func(m pgmigrate.Migration) bool {
		return m.Version >= firstOlderUpkeepMigration && m.Version <= lastOlderUpkeepMigration
	})
	if own := len(migrations) - len(others); own != 8 {
		t.Fatalf("%d files between %d and %d, want 8", own, firstOlderUpkeepMigration, lastOlderUpkeepMigration)
	}
	const catalog = contractCatalog + `
		union all
		select 'definition of ' || oid::regprocedure || ' ' || md5(pg_get_functiondef(oid)) from pg_proc
		where pronamespace = 'public'::regnamespace and prokind <> 'a'
		union all
		select 'definition of ' || pg_get_triggerdef(t.oid) from pg_trigger t join pg_class c on c.oid = t.tgrelid
		where c.relnamespace = 'public'::regnamespace and not t.tgisinternal`
	want := catalogList(t, t.Context(), openTestStore(t), catalog)
	for _, filled := range []bool{false, true} {
		t.Run(fmt.Sprintf("filled=%t", filled), func(t *testing.T) {
			t.Parallel()
			store := openStoreWithTheOlderUpkeep(t)
			if filled {
				seedSwitchProject(t, store)
				insertSwitchIssue(t, store.Pool, 1, "A kept text")
				switchExec(t, store.Pool, activateUpkeep)
				retireAsARunningServer(t, store)
			}
			applyAbove(t, store, others, firstOlderUpkeepMigration, latestVersion)
			if err := store.Migrate(t.Context()); err != nil {
				t.Fatalf("migrate a database that a release without these files has migrated: %v", err)
			}
			if _, err := store.BuildSearchIndexes(t.Context()); err != nil {
				t.Fatalf("build the search indexes, which a new test database has: %v", err)
			}
			if standing := olderUpkeepStanding(t, store); len(standing) != 0 {
				t.Errorf("%q stand, want none", standing)
			}
			if !filled {
				requireSwitchText(t, store.Pool, "the state of search upkeep", emptyAndActive, upkeepStateOfAnEmptyDatabase)
			}
			got := catalogList(t, t.Context(), store, catalog)
			compareCatalogLists(t, catalogDifference(want, got), nil)
			compareCatalogLists(t, catalogDifference(got, want), nil)
		})
	}
}
