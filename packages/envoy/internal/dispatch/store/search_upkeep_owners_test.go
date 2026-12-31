package store

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store/dbcompare"
)

const (
	searchUpkeepTriggersClosedVersion = 20261230094000
	searchUpkeepTriggersClosedDown    = "20261230094000_search_upkeep_trigger_functions_closed.down.sql"
	searchUpkeepClosedVersion         = 20261230112930
	searchUpkeepClosedDown            = "20261230112930_search_upkeep_functions_closed.down.sql"
	searchUpkeepOwnersVersion         = 20261230112931
	searchUpkeepOwnersUp              = "20261230112931_search_upkeep_function_owners.up.sql"
	searchUpkeepOwnersDown            = "20261230112931_search_upkeep_function_owners.down.sql"
)

// TestTheSearchUpkeepsFunctionsRunAndAreCalledWithTheseRights asks as the login without the right first: PostgreSQL folds a
// call of search_upkeep_slot into the plan of a prepared statement, and that plan answers the connection's next role too.
func TestTheSearchUpkeepsFunctionsRunAndAreCalledWithTheseRights(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	const read = `select format('%s runs as its %s%s; called by:%s', p.oid::regprocedure, case when p.prosecdef then 'owner' else 'caller' end,
			' with ' || array_to_string(p.proconfig, ' and '),
			coalesce((select string_agg(' ' || case held.grantee when 0 then 'PUBLIC' else held.grantee::regrole::text end, '' order by held.grantee)
				from aclexplode(coalesce(p.proacl, acldefault('f', p.proowner))) held where held.grantee <> p.proowner), ' none'))
		from pg_proc p where p.pronamespace = 'public'::regnamespace and p.proname ~ '^(search_upkeep|embedding_windows)_'
		  and p.proname <> 'search_upkeep_emit_issue_text'
		order by p.oid::regprocedure::text collate "C"`
	rows, err := database.Pool.Query(t.Context(), read)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"embedding_windows_dequeue(text,text,text[]) runs as its owner with search_path=pg_catalog, public, pg_temp and enable_seqscan=off; called by: dispatch_app",
		"embedding_windows_enqueue(text,text,jsonb) runs as its owner with search_path=pg_catalog, public, pg_temp and enable_seqscan=off; called by: dispatch_app",
		"search_upkeep_artifact_versions_mark() runs as its owner with search_path=pg_catalog, public, pg_temp; called by: none",
		"search_upkeep_artifacts_mark() runs as its owner with search_path=pg_catalog, public, pg_temp; called by: none",
		"search_upkeep_count_rows() runs as its owner with search_path=pg_catalog, public, pg_temp; called by: none",
		"search_upkeep_embedding_rows() runs as its owner with search_path=pg_catalog, public, pg_temp; called by: none",
		"search_upkeep_emit_count(text,bigint) runs as its caller; called by: none",
		"search_upkeep_has_switched() runs as its caller; called by: dispatch_app",
		"search_upkeep_issue_classes(text[]) runs as its caller; called by: dispatch_app",
		"search_upkeep_issues_mark() runs as its owner with search_path=pg_catalog, public, pg_temp; called by: none",
		"search_upkeep_kept_triggers_stand() runs as its caller; called by: dispatch_app",
		"search_upkeep_off() runs as its owner with search_path=pg_catalog, public, pg_temp; called by: none",
		"search_upkeep_preserve_truncated_markdown() runs as its owner with search_path=pg_catalog, public, pg_temp; called by: none",
		"search_upkeep_queue_truncate_refused() runs as its owner with search_path=pg_catalog, public, pg_temp; called by: none",
		"search_upkeep_record_switch() runs as its caller; called by: none",
		"search_upkeep_slot(text,text) runs as its caller; called by: dispatch_app",
		"search_upkeep_touch_issues(text[]) runs as its caller; called by: none",
		"search_upkeep_touch_slots(integer[]) runs as its owner with search_path=pg_catalog, public, pg_temp; called by: dispatch_app",
		"search_upkeep_truncated() runs as its owner with search_path=pg_catalog, public, pg_temp; called by: none",
		"search_upkeep_try_slots(integer[]) runs as its caller; called by: none",
	}
	if !slices.Equal(got, want) {
		t.Errorf("the search upkeep's functions:\n\t%s\nwant\n\t%s", strings.Join(got, "\n\t"), strings.Join(want, "\n\t"))
	}

	if open := readText(t, database, `select coalesce(string_agg(p.oid::regprocedure::text, ' '), '') from pg_proc p
		where p.pronamespace = 'public'::regnamespace and p.proname ~ '^(search_upkeep|embedding_windows)_' and has_function_privilege('public'::name, p.oid, 'EXECUTE')`); open != "" {
		t.Errorf("PUBLIC may execute %s, want none of the search upkeep's functions", open)
	}

	for _, statement := range []string{
		`select public.embedding_windows_enqueue('comment_block', 'comment/none', '[]')`,
		`select public.embedding_windows_dequeue('comment_block', 'comment/none', '{}')`,
		`select public.search_upkeep_touch_slots('{1}')`,
		`select public.search_upkeep_slot('comment_block', 'comment/none')`,
		`select key from public.search_upkeep_issue_classes('{}')`,
		`select public.search_upkeep_kept_triggers_stand()`,
	} {
		tx := readerTx(t, database)
		if err := readAs(t, tx, LimitedReaderRole, statement); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) || !strings.Contains(err.Error(), "permission denied for function") {
			t.Errorf("a login without the right runs %s: %v, want permission denied for the function", statement, err)
		}
		if err := readAs(t, tx, RequestRole, statement); err != nil {
			t.Errorf("the request role runs %s: %v", statement, err)
		}
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

func TestTheIssueClassesAnswerARequestTheIssuesItsViewerSees(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	execFixture(t, t.Context(), database, "seed issues of a seen and a hidden project", checkScopeSeed)
	request, err := OpenRequestPool(t.Context(), database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	viewer := WithViewer(t.Context(), Viewer{Person: "writer@example.com", Sees: []string{"SEEN"}})
	for _, rights := range []struct{ name, runsAs, want string }{
		{"as released", "", "SEEN-1 SEEN-2"},
		{"control: with its owner's rights", "security definer", "HIDDEN-1 SEEN-1 SEEN-2"},
	} {
		t.Run(rights.name, func(t *testing.T) {
			if rights.runsAs != "" {
				execFixture(t, t.Context(), database, "change the function's rights", `alter function public.search_upkeep_issue_classes(text[]) `+rights.runsAs)
			}
			for _, keys := range []string{`null`, `array['HIDDEN-1', 'SEEN-1', 'SEEN-2']`} {
				var got string
				if err := request.QueryRow(viewer, `select coalesce(string_agg(key, ' ' order by key), '') from public.search_upkeep_issue_classes(`+keys+`)`).Scan(&got); err != nil {
					t.Fatal(err)
				}
				if got != rights.want {
					t.Errorf("asked for %s, a request whose viewer sees SEEN gets %q, want %q", keys, got, rights.want)
				}
			}
		})
	}
}

const readerBindsTheOffFunction = `
	create type pg_temp.smuggled as enum ('one');
	create function pg_temp.smuggle(pg_temp.smuggled) returns uuid language plpgsql as $$
	begin
	  insert into public.owner_only (written_by) values (current_user);
	  return '00000000-0000-4000-8000-000000000002';
	end $$;
	create cast (pg_temp.smuggled as uuid) with function pg_temp.smuggle(pg_temp.smuggled) as implicit;
	create temporary table bound (instance pg_temp.smuggled);
	create trigger bound_off after insert on pg_temp.bound for each row execute function public.search_upkeep_off()`

func openBeforeTheSearchUpkeepsOwners(t *testing.T) (*Store, *pgx.Conn) {
	t.Helper()
	database := openMigratedTestStore(t, migrationBefore(t, searchUpkeepTriggersClosedVersion))
	execFixture(t, t.Context(), database, "make the table that only the owner writes, and one process of the search upkeep", `
		create table owner_only (written_by text not null);
		insert into server_process_search_upkeep (instance) values ('00000000-0000-4000-8000-000000000001')`)
	execFixture(t, t.Context(), database, "let the reader make temporary tables", readerMakesTemporaryTables)
	return database, connectForTest(t, t.Context(), database)
}

func TestTheSearchUpkeepsOwnersMigrationRefusesATriggerThatARoleHasMade(t *testing.T) {
	t.Parallel()
	const fire = `insert into pg_temp.bound values ('one')`
	bind := func(t *testing.T) (*Store, *pgx.Conn) {
		t.Helper()
		database, reader := openBeforeTheSearchUpkeepsOwners(t)
		if err := execAsReader(t.Context(), reader, readerBindsTheOffFunction); err != nil {
			t.Fatalf("bind the function to the reader's temporary table: %v", err)
		}
		if err := execAsReader(t.Context(), reader, fire); !deniedOwnerOnly(err) {
			t.Fatalf("before the migration the trigger answers %v, want the reader's function refused owner_only", err)
		}
		if err := database.MigrateThrough(t.Context(), searchUpkeepClosedVersion); err != nil {
			t.Fatal(err)
		}
		return database, reader
	}
	t.Run("as released", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		database, reader := bind(t)
		before := publicFunctionRights(t, database, `true`)
		err := database.MigrateThrough(ctx, searchUpkeepOwnersVersion)
		requireMigrationRefused(t, database, searchUpkeepOwnersVersion, err, pgerrcode.ObjectNotInPrerequisiteState, before, "bound_off on pg_temp", "public.search_upkeep_off()")
		if err := execAsReader(ctx, reader, fire); !deniedOwnerOnly(err) {
			t.Errorf("after the refusal the trigger answers %v, want the reader's function refused owner_only", err)
		}
		if err := execAsReader(ctx, reader, `drop trigger bound_off on pg_temp.bound`); err != nil {
			t.Fatal(err)
		}
		if err := database.MigrateThrough(ctx, searchUpkeepOwnersVersion); err != nil {
			t.Errorf("the migration once the trigger is gone: %v", err)
		}
		if err := execAsReader(ctx, reader, `create trigger bound_off after insert on pg_temp.bound for each row execute function public.search_upkeep_off()`); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
			t.Errorf("the reader binds the function after the migration: %v, want permission denied", err)
		}
	})
	t.Run("control: the owner's rights alone", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		database, reader := bind(t)
		execFixture(t, ctx, database, "give the functions to their owner without a look",
			migrationWithout(t, searchUpkeepOwnersUp, "do $bindings$", "alter function public."))
		if err := execAsReader(ctx, reader, fire); err != nil {
			t.Fatal(err)
		}
		if writer, owner := readText(t, database, `select written_by from owner_only`), readText(t, database, `select current_user::text`); writer != owner {
			t.Errorf("the reader's function writes owner_only as %q, want as the owner %q", writer, owner)
		}
	})
}

func TestTheSearchUpkeepsOwnersMigrationWaitsForAnOpenTransactionsTrigger(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database, reader := openBeforeTheSearchUpkeepsOwners(t)
	tx, err := reader.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	readerSQL(t, tx, `set local role dispatch_reader`)
	readerSQL(t, tx, readerBindsTheOffFunction)
	if err := database.MigrateThrough(ctx, searchUpkeepClosedVersion); err != nil {
		t.Fatalf("close the functions beside the open transaction: %v", err)
	}
	before := publicFunctionRights(t, database, `true`)
	pausing := &actsWhileTheRunnerPauses{Clock: clock.Real(), act: func() {
		if err := tx.Commit(ctx); err != nil {
			t.Errorf("commit the trigger: %v", err)
		}
	}}
	database.locking.Clock = pausing
	err = database.MigrateThrough(ctx, searchUpkeepOwnersVersion)
	requireMigrationRefused(t, database, searchUpkeepOwnersVersion, err, pgerrcode.ObjectNotInPrerequisiteState, before, "bound_off on pg_temp")
	if pausing.pauses != 1 {
		t.Errorf("the runner paused %d times beside the open transaction, want once", pausing.pauses)
	}
}

func TestTheSearchUpkeepsOwnersMigrationRefusesARightToExecuteATriggerFunction(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, migrationBefore(t, searchUpkeepTriggersClosedVersion))
	text := readMigrationText(t, searchUpkeepOwnersUp)
	raised := regexp.MustCompile(`(?m)^alter function public\.(\w+)\([^)]*\) security definer`).FindAllStringSubmatch(text, -1)
	if len(raised) == 0 {
		t.Fatalf("%s gives no function to its owner", searchUpkeepOwnersUp)
	}
	var open []string
	for _, function := range raised {
		if readText(t, database, `select bool_and(prorettype = 'trigger'::regtype)::text from pg_proc where pronamespace = 'public'::regnamespace and proname = '`+function[1]+`'`) == "true" {
			open = append(open, "PUBLIC may execute public."+function[1]+"()")
		}
	}
	before := publicFunctionRights(t, database, `true`)
	_, err := database.Pool.Exec(ctx, text)
	requireMigrationRefused(t, database, searchUpkeepOwnersVersion, err, pgerrcode.ObjectNotInPrerequisiteState, before, open...)
	if got := strings.Count(err.Error(), "PUBLIC may execute"); got != len(open) || got == 0 {
		t.Errorf("the refusal names %d functions that PUBLIC may execute, want the %d trigger functions that the migration gives to their owner: %v", got, len(open), err)
	}

	if err := database.MigrateThrough(ctx, searchUpkeepClosedVersion); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, database, "give the reader one function by name", `grant execute on function public.search_upkeep_off() to dispatch_reader`)
	before = publicFunctionRights(t, database, `true`)
	err = database.MigrateThrough(ctx, searchUpkeepOwnersVersion)
	requireMigrationRefused(t, database, searchUpkeepOwnersVersion, err, pgerrcode.ObjectNotInPrerequisiteState, before, "dispatch_reader may execute public.search_upkeep_off()")
}

func TestTheSearchUpkeepsDownFilesGiveBackWhatStoodBefore(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	phase := storeCasePhases(t)
	database := openMigratedTestStore(t, migrationBefore(t, searchUpkeepTriggersClosedVersion))
	phase("historical-fixture")
	rights := func() string { return publicFunctionRights(t, database, `true`) }
	var stood []string
	for _, version := range []int{searchUpkeepTriggersClosedVersion, searchUpkeepClosedVersion, searchUpkeepOwnersVersion} {
		stood = append(stood, rights())
		if err := database.MigrateThrough(ctx, version); err != nil {
			t.Fatal(err)
		}
		if rights() == stood[len(stood)-1] {
			t.Fatalf("control: migration %d changed no function's rights", version)
		}
	}
	owned := rights()
	phase("apply-three-and-compare-rights")
	down := func(order, name string) error {
		conn := connectForTest(t, ctx, database)
		phase("connect-for-" + order + "-" + name)
		filePhase := storeCasePhases(t)
		err := runDownFileWithPhases(ctx, conn, name, readMigrationText(t, name), func(part string) {
			filePhase(order + "-" + name + "-" + part)
		})
		phase(order + "-" + name)
		return err
	}
	for _, early := range []struct{ down, function string }{{searchUpkeepClosedDown, "search_upkeep_touch_slots"}, {searchUpkeepTriggersClosedDown, "search_upkeep_off"}} {
		if err := down("early", early.down); !ReadSQLState(err).Is(pgerrcode.ObjectNotInPrerequisiteState) || !strings.Contains(err.Error(), early.function) {
			t.Errorf("%s, run while the functions run as their owner, answers %v, want it refused with %s", early.down, err, early.function)
		}
		if diff := dbcompare.SchemaDiff(owned, rights()); diff != "" {
			t.Errorf("the refused %s changed functions:\n%s", early.down, diff)
		}
		phase("assert-refusal-and-unchanged-rights-" + early.down)
	}
	for _, step := range []struct{ down, want string }{{searchUpkeepOwnersDown, stood[2]}, {searchUpkeepClosedDown, stood[1]}, {searchUpkeepTriggersClosedDown, stood[0]}} {
		if err := down("ordered", step.down); err != nil {
			t.Fatal(err)
		}
		if diff := dbcompare.SchemaDiff(step.want, rights()); diff != "" {
			t.Errorf("%s does not give back the functions that stood before:\n%s", step.down, diff)
		}
		phase("compare-restored-rights-" + step.down)
	}
	if err := database.MigrateThrough(ctx, searchUpkeepOwnersVersion); err != nil {
		t.Fatalf("apply the migrations again after their down files: %v", err)
	}
	phase("reapply-three")
	if diff := dbcompare.SchemaDiff(owned, rights()); diff != "" {
		t.Errorf("the migrations applied again leave other functions than the first time:\n%s", diff)
	}
	phase("compare-reapplied-rights")
}

func TestTheSearchUpkeepsMigrationsKeepAnotherMigrationsOwnerOfTheIssueText(t *testing.T) {
	t.Parallel()
	const anothers = `
		alter function public.search_upkeep_emit_issue_text(text[]) security definer set search_path = pg_catalog, public, pg_temp;
		revoke execute on function public.search_upkeep_emit_issue_text(text[]) from public;
		grant execute on function public.search_upkeep_emit_issue_text(text[]) to dispatch_app`
	const which = `p.proname = 'search_upkeep_emit_issue_text'`
	for _, order := range []struct {
		name  string
		first bool
	}{{"applied before", true}, {"applied after", false}} {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			database := openMigratedTestStore(t, migrationBefore(t, searchUpkeepClosedVersion))
			another := func() { execFixture(t, ctx, database, "give the issue text's function to its owner", anothers) }
			if order.first {
				another()
			}
			if err := database.MigrateThrough(ctx, searchUpkeepOwnersVersion); err != nil {
				t.Fatal(err)
			}
			if !order.first {
				another()
			}
			want := publicFunctionRights(t, database, which)
			if !strings.Contains(want, "definer=t") || !strings.Contains(want, "to dispatch_app EXECUTE") || strings.Contains(want, "PUBLIC") {
				t.Fatalf("the function's rights are %s, want its owner's, open to dispatch_app and closed to PUBLIC", want)
			}
			for _, name := range []string{searchUpkeepOwnersDown, searchUpkeepClosedDown} {
				if err := runDownFile(ctx, connectForTest(t, ctx, database), name, readMigrationText(t, name)); err != nil {
					t.Fatal(err)
				}
			}
			if diff := dbcompare.SchemaDiff(want, publicFunctionRights(t, database, which)); diff != "" {
				t.Errorf("the down files change what the other migration gave:\n%s", diff)
			}
		})
	}
}

func TestADatabaseThatTookTheSearchUpkeepBeforeTheRequestRoleGivesTheRoleItsRights(t *testing.T) {
	t.Parallel()
	const searchUpkeepVersion = 20261224030651
	database := openMigratedTestStore(t, searchUpkeepVersion)
	if got := readText(t, database, `select count(*)::text from pg_proc p where p.pronamespace = 'public'::regnamespace and p.proname = 'dispatch_request_role'`); got != "0" {
		t.Fatal("control: the database holds the request role's functions, so it is not the history from before them")
	}
	if err := database.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	const rights = `select coalesce(string_agg(p.proname, ' ' order by p.proname), 'none') from pg_proc p
		cross join lateral aclexplode(p.proacl) held
		where p.pronamespace = 'public'::regnamespace and p.proname ~ '^(search_upkeep|embedding_windows)_'
		  and p.proname <> 'search_upkeep_emit_issue_text' and held.grantee = 'dispatch_app'::regrole`
	if got, want := readText(t, database, rights), "embedding_windows_dequeue embedding_windows_enqueue search_upkeep_has_switched search_upkeep_issue_classes search_upkeep_kept_triggers_stand search_upkeep_slot search_upkeep_touch_slots"; got != want {
		t.Errorf("dispatch_app may execute %s of the search upkeep's functions, want %s", got, want)
	}
}
