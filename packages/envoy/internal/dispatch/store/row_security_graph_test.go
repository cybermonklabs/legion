package store

import (
	"cmp"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/keylesstest"
)

var graphRowSecurityDevelopmentCases = []string{"visible-project", "hidden-source", "hidden-target", "unset-viewer", "unfilled-limited"}

func TestGraphRowSecurityRenderingIgnoresLaterActivation(t *testing.T) {
	original := maps.Clone(RowSecurityClasses)
	t.Cleanup(func() {
		for name, table := range original {
			RowSecurityClasses[name] = table
		}
	})
	graphBefore, err := RowSecurityGraphSQL()
	if err != nil {
		t.Fatal(err)
	}
	contentBefore, err := RowSecurityContentSQL()
	if err != nil {
		t.Fatal(err)
	}
	RegisterRowSecuritySurface(RowSecurityClasses, "relationships")
	graphAfter, err := RowSecurityGraphSQL()
	if err != nil {
		t.Fatal(err)
	}
	contentAfter, err := RowSecurityContentSQL()
	if err != nil {
		t.Fatal(err)
	}
	if graphAfter != graphBefore {
		t.Error("later relationship activation changed the fixed graph migration")
	}
	if contentAfter != contentBefore {
		t.Error("relationship activation changed the fixed content migration")
	}
}

func TestGraphRowSecurityMigrationMatchesRegistry(t *testing.T) {
	t.Parallel()
	migrations, err := RowSecurityGraphMigrations()
	if err != nil {
		t.Fatal(err)
	}
	for _, migration := range migrations {
		matchContentMigration(t, "migrations/"+migration.Name+".up.sql", migration.Up)
	}
}

func TestGraphRowSecurityInstalledStageMatchesCanonicalPolicies(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, 20261225204641)
	classes := contentSQLRegistry()
	activateGraphRowSecurity(classes)
	for _, name := range graphRowSecurityRelations {
		if classes[name].View {
			continue
		}
		t.Run(name, func(t *testing.T) {
			metadata, err := RowSecurityMetadataFor(classes, name)
			if err != nil {
				t.Fatal(err)
			}
			tx := relationshipProbeTransaction(t, database)
			differences, err := contentPolicyDifferences(t.Context(), tx, name, metadata.Policies)
			if err != nil {
				t.Fatal(err)
			}
			for _, difference := range differences {
				t.Errorf("%s at its installed stage: %s", name, difference)
			}
		})
	}
}

func TestGraphForwardReaderGrantsMatchCanonicalHelper(t *testing.T) {
	t.Parallel()
	tables := []string{"issue_resolved", "priority_nodes", "priority_tuples", "workflow_nodes"}
	rendered, err := RowSecurityReaderGrantsSQL(RowSecurityClasses, tables)
	if err != nil {
		t.Fatal(err)
	}
	const header = "-- Existing read-role logins retain named access to graph, priority and workflow protection columns.\n"
	matchContentMigration(t, "migrations/20261226074005_graph_reader_grants.up.sql", header+rendered)
	for _, name := range []string{"search_records", "search_opened_hits"} {
		for _, variant := range []string{"table", "view", "partition"} {
			t.Run(name+"/"+variant, func(t *testing.T) {
				classes := cloneRowSecurityClasses(RowSecurityClasses)
				table := classes[name]
				table.View = variant == "view"
				if variant == "partition" {
					table.PartitionOf = "specialized_parent"
				}
				classes[name] = table
				_, want := RowSecuritySQL(classes, []string{name})
				gotSQL, got := RowSecurityReaderGrantsSQL(classes, []string{name})
				if want == nil || got == nil || got.Error() != want.Error() || gotSQL != "" {
					t.Fatalf("specialized %s: grant SQL=%q error=%v, want no SQL and %v", variant, gotSQL, got, want)
				}
			})
		}
	}
}

func TestRelationshipMigrationPrefixesPreserveInstalledGoingSources(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, 20261225194000)
	graphRelationshipExec(t, database.Pool, `
		insert into people (email) values ('going-prefix@example.com') on conflict do nothing;
		insert into projects (key, name, default_assignee, owner, visibility) values
			('GOINGA', 'Going A', 'going-prefix@example.com', 'going-prefix@example.com', 'private'),
			('GOINGB', 'Going B', 'going-prefix@example.com', 'going-prefix@example.com', 'public'),
			('GOINGC', 'Going C', 'going-prefix@example.com', 'going-prefix@example.com', 'public');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('GOINGA-1', 'GOINGA', 1, 'Recorded source', '{"kind":"user","id":"going-prefix@example.com"}', 'a')
	`)
	previous := 20261225194000
	type goingRows struct {
		requestID, runID string
	}
	var retained []goingRows
	for index, version := range []int{
		20261225194000,
		20261225204641,
		20261225210000,
		20261225225141,
		20261226065701,
		20261226065702,
		20261226074005,
	} {
		files, err := fs.Glob(migrationFiles, fmt.Sprintf("migrations/%d_*.up.sql", version))
		if err != nil {
			t.Fatal(err)
		}
		if len(files) == 0 {
			continue
		}
		migrateSubset(t, ctx, database, migrationFiles, func(candidate int) bool {
			return candidate > previous && candidate <= version
		})
		previous = version
		if !t.Run(fmt.Sprint(version), func(t *testing.T) {
			requestID := fmt.Sprintf("91000000-0000-4000-8000-%012d", index*2+1)
			runID := fmt.Sprintf("91000000-0000-4000-8000-%012d", index*2+2)
			retained = append(retained, goingRows{requestID: requestID, runID: runID})
			for _, seed := range []struct {
				sql string
				id  string
			}{
				{`insert into going_requests (id, author, project, words, ends_at)
					values ($1::uuid, '{"kind":"user","id":"going-prefix@example.com"}', 'GOINGA', 'prefix propagation', now() + interval '1 hour')`, requestID},
				{`insert into going_request_sources (request_id, kind, item_id)
					values ($1::uuid, 'issue', 'GOINGA-1')`, requestID},
				{`insert into going_runs (id, author_login, words, context)
					values ($1::uuid, 'going-prefix@example.com', 'prefix plan', '{"project":"GOINGA"}'::jsonb)`, runID},
				{`insert into going_plans (run_id, plan, step, state, summary, version, proposal)
					values ($1::uuid, 1, 1, 'waiting', 'summary', 'v1', '{}'::jsonb)`, runID},
				{`insert into going_plan_rows (run_id, plan, row, change, needs, state, shown)
					values ($1::uuid, 1, 0, '{}'::json, '{}', 'waiting', '{}'::json)`, runID},
				{`insert into going_plan_landings (run_id, plan, row, step, call, answer)
					values ($1::uuid, 1, 0, 1, 1, '{"ok":true}'::jsonb)`, runID},
			} {
				graphRelationshipExec(t, database.Pool, seed.sql, seed.id)
			}
			destination := "GOINGB"
			previousProject := "GOINGC"
			if len(retained)%2 == 0 {
				destination, previousProject = previousProject, destination
			}
			checkRows := func(rows goingRows, wantProject string) {
				t.Helper()
				var sourceProject, landingProject string
				var landingTargets, landingCopies []string
				if err := database.Pool.QueryRow(ctx, `
					select
						(select project_key from going_request_sources where request_id = $1::uuid and kind = 'issue' and item_id = 'GOINGA-1'),
						(select project_key from going_plan_landings where run_id = $2::uuid and plan = 1 and row = 0),
						(select target_project_keys from going_plan_landings where run_id = $2::uuid and plan = 1 and row = 0),
						(select copied_project_keys from going_plan_landings where run_id = $2::uuid and plan = 1 and row = 0)
				`, rows.requestID, rows.runID).Scan(&sourceProject, &landingProject, &landingTargets, &landingCopies); err != nil {
					t.Fatal(err)
				}
				if sourceProject != wantProject {
					t.Errorf("request %s source project=%q, want %s", rows.requestID, sourceProject, wantProject)
				}
				if landingProject != wantProject || !slices.Contains(landingTargets, "GOINGA") || !slices.Equal(landingCopies, []string{"GOINGA"}) {
					t.Errorf("run %s landing project=%q targets=%v copies=%v, want %s retaining copied GOINGA", rows.runID, landingProject, landingTargets, landingCopies, wantProject)
				}
				for _, check := range []struct {
					sees         string
					wantSources  int
					wantLandings int
				}{
					{"GOINGA", 0, 0},
					{wantProject, 0, 0},
					{"GOINGA," + wantProject, 1, 1},
				} {
					tx := graphRelationshipViewerOpen(t, database, check.sees, true)
					var sources, landings int
					if err := tx.QueryRow(ctx, `
						select
							(select count(*) from going_request_sources where request_id = $1::uuid),
							(select count(*) from going_plan_landings where run_id = $2::uuid)
					`, rows.requestID, rows.runID).Scan(&sources, &landings); err != nil {
						t.Fatal(err)
					}
					if sources != check.wantSources || landings != check.wantLandings {
						t.Errorf("viewer %q read %d sources/%d landings, want %d/%d", check.sees, sources, landings, check.wantSources, check.wantLandings)
					}
					if err := tx.Rollback(ctx); err != nil {
						t.Fatal(err)
					}
				}
			}
			for _, rows := range retained[:len(retained)-1] {
				checkRows(rows, previousProject)
			}
			for _, rows := range retained {
				graphRelationshipExec(t, database.Pool, `update going_requests set project = $2 where id = $1::uuid`, rows.requestID, destination)
				graphRelationshipExec(t, database.Pool, `update going_runs set context = jsonb_build_object('project', $2::text) where id = $1::uuid`, rows.runID, destination)
				checkRows(rows, destination)
			}
		}) {
			return
		}
	}
}

func TestGraphRowSecurityRendererActivatesOnlyItsOwnRelations(t *testing.T) {
	t.Parallel()
	classes := contentSQLRegistry()
	activateGraphRowSecurity(classes)
	for name, table := range classes {
		switch table.Surface {
		case "", "content":
		case "relationships":
			if table.Activated != slices.Contains(graphRowSecurityRelations, name) {
				t.Errorf("%s is activated=%t in the fixed graph registry", name, table.Activated)
			}
		default:
			if table.Activated {
				t.Errorf("%s of the surface %s is activated in the fixed graph registry", name, table.Surface)
			}
		}
	}
	for _, name := range graphRowSecurityRelations {
		if classes[name].Unkeyed || !classes[name].Activated {
			t.Errorf("%s holds no stored protection in the fixed graph registry", name)
		}
	}
}

func TestGraphRowSecurityRelationsCarryCanonicalPolicies(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	relationshipCatalog(t, database, graphRowSecurityRelations)
	for _, name := range graphRowSecurityRelations {
		table := RowSecurityClasses[name]
		if table.View {
			continue
		}
		t.Run(name, func(t *testing.T) {
			metadata, err := RowSecurityMetadataFor(RowSecurityClasses, name)
			if err != nil {
				t.Fatal(err)
			}
			tx := relationshipProbeTransaction(t, database)
			differences, err := contentPolicyDifferences(t.Context(), tx, name, metadata.Policies)
			if err != nil {
				t.Fatal(err)
			}
			for _, difference := range differences {
				t.Error(difference)
			}
		})
	}
}

func TestGraphRowSecurityHidesRowsOfEitherHiddenEndpoint(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	keyed := slices.DeleteFunc(slices.Clone(graphRowSecurityRelations), func(name string) bool {
		table := RowSecurityClasses[name]
		return table.View || table.Class == RowSecurityServer
	})
	relationshipSeed(t, database, keyed)
	keylesstest.DropConstraints(t, database.Pool)
	for _, name := range keyed {
		table := RowSecurityClasses[name]
		t.Run(name, func(t *testing.T) {
			relation := pgx.Identifier{"public", name}.Sanitize()
			for _, test := range relationshipPolicyCases(table, RowSecurityClasses.HoldsOwner(name)) {
				if !slices.Contains(graphRowSecurityDevelopmentCases, test.name) {
					continue
				}
				t.Run(test.name, func(t *testing.T) {
					tx := relationshipProbeTransaction(t, database)
					place := relationshipStageKeys(t, tx, name, test)
					relationshipSetViewer(t, tx, test)
					var role string
					var count int
					if err := tx.QueryRow(t.Context(), `select current_user::text, count(*) from `+relation+` where ctid = $1::tid`, place).Scan(&role, &count); err != nil {
						t.Fatal(err)
					}
					if role != RequestRole || count != test.want {
						t.Fatalf("raw %s as %s read %d rows, want %d", name, role, count, test.want)
					}
				})
			}
		})
	}
}

func TestGraphRowSecurityServerTablesRefuseTheRequestRole(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	names := []string{"backlink_count_epochs", "backlink_counts", "backlink_marks", "backlink_pending"}
	relationshipSeed(t, database, names)
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			tx := relationshipProbeTransaction(t, database)
			reader := relationshipPolicyCase{person: "reader", open: true}
			// The guard of the kept counts refuses every other writer than their worker, before a policy is asked.
			graphRelationshipExec(t, tx, `select set_config('dispatch.backlink_counts_worker', 'on', true)`)
			for _, fault := range serverTableFaults(t, tx, name, reader) {
				t.Error(fault)
			}
			graphRelationshipExec(t, tx, `select set_config('dispatch.backlink_counts_worker', 'off', true);
				grant insert, delete on public.`+name+` to dispatch_app`)
			relationshipSetViewer(t, tx, reader)
			writes := []string{`delete from public.` + name}
			if name == "backlink_count_epochs" {
				writes = append(writes, `insert into public.`+name+` default values`)
			}
			for _, write := range writes {
				if err := pgx.BeginFunc(t.Context(), tx, func(tx pgx.Tx) error {
					_, err := tx.Exec(t.Context(), write)
					return err
				}); !ReadSQLState(err).Is(pgerrcode.RaiseException) {
					t.Errorf("the guard of the kept counts answered %q with %v, want SQLSTATE P0001", write, err)
				}
			}
		})
	}
}

// TestATupleTakesTheProjectOfTheAgentThatItNames: an agent whose session every reader sees can still have worked under the
// credential of a hidden project. The key fill gives a stored tuple the same keys as the stamp.
func TestATupleTakesTheProjectOfTheAgentThatItNames(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	const (
		person = `{"kind":"user","id":"carol"}`
		hidden = `{"kind":"session","id":"worker","project":"HIDE"}`
	)
	changeRow(t, database, `insert into projects (key, name, default_assignee, visibility) values
		('VISA', 'Visible', 'carol', 'public'), ('HIDE', 'Hidden', 'dave', 'private')`)
	changeRow(t, database, `insert into issues (key, project_key, number, title, rank, created_by) values ('VISA-1', 'VISA', 1, 'Visible', 'U', $1)`, person)
	changeRow(t, database, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ('issue', 'VISA-1', 'issue', 'project', 'live', now(), $1, 0)`, person)
	changeRow(t, database, `insert into agent_sessions (id, project_key, placed_by_broker, target_project_keys) values ('worker', 'VISA', true, '{}')`)
	var all, outside []string
	for _, tuple := range []struct {
		name, kind, toKind, toID, who string
		retracted, hides              bool
	}{
		{name: "answered by the agent", kind: "answered_by", who: hidden, hides: true},
		{name: "authored by the agent", kind: "authored_by", who: hidden, hides: true},
		{name: "decided by the agent", kind: "decided_by", who: hidden, hides: true},
		{name: "kept by the agent", kind: "kept_by", who: hidden, hides: true},
		{name: "removed by the agent", kind: "removed_by", who: hidden, hides: true},
		{name: "followed by the agent", kind: "followed_by", who: hidden},
		{name: "a retraction", kind: "authored_by", who: hidden, retracted: true},
		{name: "a statement of another agent", kind: "kept_by", who: `{"kind":"session","id":"helper","project":"HIDE"}`},
		{name: "the agent under a visible project", kind: "authored_by", who: `{"kind":"session","id":"worker","project":"VISA"}`},
		{name: "the agent under no project", kind: "authored_by", who: `{"kind":"session","id":"worker"}`},
		{name: "the agent under a project that Dispatch does not have", kind: "authored_by", who: `{"kind":"session","id":"worker","project":"NONE"}`},
		{name: "a person", kind: "authored_by", toKind: "person", toID: "dave", who: `{"kind":"user","id":"dave","project":"HIDE"}`},
	} {
		all = append(all, tuple.name)
		if !tuple.hides {
			outside = append(outside, tuple.name)
		}
		changeRow(t, database, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ('issue', 'VISA-1', $1, $2, $3, now(), $4::jsonb || jsonb_build_object('case', $5::text), $6, $7)`,
			tuple.kind, cmp.Or(tuple.toKind, "session"), cmp.Or(tuple.toID, "worker"), tuple.who, tuple.name, len(all), !tuple.retracted)
	}
	slices.Sort(all)
	slices.Sort(outside)
	const stored = `select who ->> 'case' || ' ' || jsonb_build_array(project_key, owner, parties, target_project_keys, target_owner_required, target_parties)
		from graph_tuples where from_kind = 'issue' order by source_event`
	stamped := readNames(t, database.Pool, stored)
	check := func(when string) {
		t.Helper()
		for projects, want := range map[string][]string{"VISA": outside, "HIDE,VISA": all} {
			tx := graphRelationshipViewerOpen(t, database, projects, true)
			if got := readNames(t, tx, `select who ->> 'case' from graph_tuples where from_kind = 'issue' order by source_event`); !slices.Equal(got, want) {
				t.Errorf("%s, a reader of %s reads %q, want %q", when, projects, got, want)
			}
		}
		if got := readNames(t, database.Pool, stored); !slices.Equal(got, stamped) {
			t.Errorf("%s, the tuples hold %q, want %q", when, got, stamped)
		}
	}
	check("as stamped")
	changeRow(t, database, `set session_replication_role = replica;
		update graph_tuples set project_key = null, owner = null, parties = null, target_project_keys = null, target_owner_required = null,
			target_parties = null, copied_project_keys = null, copied_owner_required = null, copied_parties = null;
		reset session_replication_role`)
	fillTuples(t, database)
	check("as filled")
}

func fillTuples(t *testing.T, database *Store) {
	t.Helper()
	statement, err := RowSecurityClasses.fillStatement("graph_tuples")
	if err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, statement, "(0,0)", "(4294967295,0)")
}

// TestAFillGivesAMarkedValueTheKeysOfItsSource: a value keeps the home that it copied, so a stamp that took a marked value
// for a filled one would leave it with the owner that it got while its source was missing.
func TestAFillGivesAMarkedValueTheKeysOfItsSource(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	const writer = `{"kind":"user","id":"carol"}`
	changeRow(t, database, `insert into projects (key, name, default_assignee, visibility) values ('HIDE', 'Hidden', 'dave', 'private')`)
	node := func(id string) {
		changeRow(t, database, `insert into graph_nodes (kind, id, supertag, project_key, visibility, state, made_at, made_by, source_event)
			values ('risk', $1, 'risk', 'HIDE', 'project', 'live', now(), $2, 0)`, id, writer)
	}
	value := func(id string) {
		changeRow(t, database, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('risk', $1, 'status', 'value', 'open', now(), $2, 0)`, id, writer)
	}
	const (
		held   = `select jsonb_agg(distinct to_jsonb(t) - 'seq' - 'from_id' - 'at')::text from graph_tuples t where from_kind = 'risk'`
		marked = `select from_id from graph_tuples where target_project_keys && '{!,*}'`
	)
	node("early")
	value("early")
	want := readNames(t, database.Pool, held)
	value("late")
	if got := readNames(t, database.Pool, marked); !slices.Equal(got, []string{"late"}) {
		t.Fatalf("the values %q hold a marker, want the one whose source is missing", got)
	}
	node("late")
	fillTuples(t, database)
	if got := readNames(t, database.Pool, held); !slices.Equal(got, want) {
		t.Errorf("after the fill the values hold %q, want both as the one whose source came first: %q", got, want)
	}
	if got := readNames(t, database.Pool, marked); len(got) != 0 {
		t.Errorf("the values %q still hold a marker", got)
	}
}
