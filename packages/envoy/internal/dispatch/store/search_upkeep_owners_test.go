//go:build testhooks

package store

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/dbcompare"
)

const (
	searchUpkeepClosedVersion = 20261230112930
	searchUpkeepClosedDown    = "20261230112930_search_upkeep_functions_closed.down.sql"
	searchUpkeepOwnersVersion = 20261230112931
	searchUpkeepOwnersDown    = "20261230112931_search_upkeep_function_owners.down.sql"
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
		"embedding_windows_dequeue(text,text,text[]) runs as its owner with search_path=pg_catalog, public, pg_temp and enable_seqscan=off; called by: dispatch_app dispatch_open",
		"embedding_windows_enqueue(text,text,jsonb) runs as its owner with search_path=pg_catalog, public, pg_temp and enable_seqscan=off; called by: dispatch_app dispatch_open",
		"search_upkeep_artifact_versions_mark() runs as its owner with search_path=pg_catalog, public, pg_temp; called by: none",
		"search_upkeep_artifacts_mark() runs as its owner with search_path=pg_catalog, public, pg_temp; called by: none",
		"search_upkeep_count_rows() runs as its owner with search_path=pg_catalog, public, pg_temp; called by: none",
		"search_upkeep_embedding_rows() runs as its owner with search_path=pg_catalog, public, pg_temp; called by: none",
		"search_upkeep_emit_count(text,bigint) runs as its caller; called by: none",
		"search_upkeep_has_switched() runs as its caller; called by: dispatch_app dispatch_open",
		"search_upkeep_issue_classes(text[]) runs as its caller; called by: dispatch_app dispatch_open",
		"search_upkeep_issues_mark() runs as its owner with search_path=pg_catalog, public, pg_temp; called by: none",
		"search_upkeep_kept_triggers_stand() runs as its caller; called by: dispatch_app dispatch_open",
		"search_upkeep_off() runs as its owner with search_path=pg_catalog, public, pg_temp; called by: none",
		"search_upkeep_preserve_truncated_markdown() runs as its owner with search_path=pg_catalog, public, pg_temp; called by: none",
		"search_upkeep_queue_truncate_refused() runs as its owner with search_path=pg_catalog, public, pg_temp; called by: none",
		"search_upkeep_record_switch() runs as its caller; called by: none",
		"search_upkeep_slot(text,text) runs as its caller; called by: dispatch_app dispatch_open",
		"search_upkeep_touch_issues(text[]) runs as its caller; called by: none",
		"search_upkeep_touch_slots(integer[]) runs as its owner with search_path=pg_catalog, public, pg_temp; called by: dispatch_app dispatch_open",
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
	turnRowSecurityOnForTest(t, database)
	request, err := openRequestPoolAtItsShare(t.Context(), database.Pool)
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

func TestTheSearchUpkeepsDownFilesGiveBackWhatStoodBefore(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, migrationBefore(t, searchUpkeepClosedVersion))
	rights := func() string { return publicFunctionRights(t, database, `true`) }
	var stood []string
	for _, version := range []int{searchUpkeepClosedVersion, searchUpkeepOwnersVersion} {
		stood = append(stood, rights())
		if err := database.MigrateThrough(ctx, version); err != nil {
			t.Fatal(err)
		}
		if rights() == stood[len(stood)-1] {
			t.Fatalf("control: migration %d changed no function's rights", version)
		}
	}
	owned := rights()
	down := func(name string) error {
		return runDownFile(ctx, connectForTest(t, ctx, database), name, readMigrationText(t, name))
	}
	if err := down(searchUpkeepClosedDown); !ReadSQLState(err).Is(pgerrcode.ObjectNotInPrerequisiteState) || !strings.Contains(err.Error(), "search_upkeep_touch_slots") {
		t.Errorf("%s, run while the functions run as their owner, answers %v, want it refused with search_upkeep_touch_slots", searchUpkeepClosedDown, err)
	}
	if diff := dbcompare.SchemaDiff(owned, rights()); diff != "" {
		t.Errorf("the refused %s changed functions:\n%s", searchUpkeepClosedDown, diff)
	}
	for _, step := range []struct{ down, want string }{{searchUpkeepOwnersDown, stood[1]}, {searchUpkeepClosedDown, stood[0]}} {
		if err := down(step.down); err != nil {
			t.Fatal(err)
		}
		if diff := dbcompare.SchemaDiff(step.want, rights()); diff != "" {
			t.Errorf("%s does not give back the functions that stood before:\n%s", step.down, diff)
		}
	}
	if err := database.MigrateThrough(ctx, searchUpkeepOwnersVersion); err != nil {
		t.Fatalf("apply the migrations again after their down files: %v", err)
	}
	if diff := dbcompare.SchemaDiff(owned, rights()); diff != "" {
		t.Errorf("the migrations applied again leave other functions than the first time:\n%s", diff)
	}
}

func TestTheSearchUpkeepsMigrationsKeepAnotherMigrationsOwnerOfTheIssueText(t *testing.T) {
	t.Parallel()
	const anothers = `
		alter function public.search_upkeep_emit_issue_text(text[]) security definer set search_path = pg_catalog, public, pg_temp;
		revoke execute on function public.search_upkeep_emit_issue_text(text[]) from public;
		grant execute on function public.search_upkeep_emit_issue_text(text[]) to dispatch_app;
		` + equalRequestRolesSQL
	const which = `p.proname = 'search_upkeep_emit_issue_text'`
	for _, order := range []struct {
		name  string
		first bool
	}{{"applied before", true}, {"applied after", false}} {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			database := openMigratedTestStore(t, migrationBefore(t, searchUpkeepClosedVersion))
			another := func() { execScript(t, ctx, database, "give the issue text's function to its owner", anothers) }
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
