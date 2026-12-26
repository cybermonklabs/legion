package store

import (
	"flag"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

var updateGraphRowSecurity = flag.Bool("update-graph-row-security", false, "Write fixed graph row-security migration SQL")

const graphRowSecurityMigration = "migrations/20261225204500_graph_row_security.up.sql"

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
	rendered, err := RowSecurityGraphSQL()
	if err != nil {
		t.Fatal(err)
	}
	var held []byte
	if *updateGraphRowSecurity {
		if err := os.WriteFile(graphRowSecurityMigration, []byte(rendered), 0o644); err != nil {
			t.Fatal(err)
		}
		held, err = os.ReadFile(graphRowSecurityMigration)
	} else {
		held, err = fs.ReadFile(Migrations(), graphRowSecurityMigration)
	}
	if err != nil {
		t.Fatal(err)
	}
	if string(held) != rendered {
		t.Fatal("the fixed graph row-security migration differs from the canonical renderer; render it with -update-graph-row-security")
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
			relation := pgx.Identifier{"public", name}.Sanitize()
			var row []byte
			var granted bool
			if err := database.Pool.QueryRow(t.Context(),
				`select to_jsonb(t), has_table_privilege('dispatch_app', $1, 'INSERT') from `+relation+` t limit 1`, "public."+name).Scan(&row, &granted); err != nil {
				t.Fatal(err)
			}
			if !granted {
				t.Fatalf("%s grants the request role no INSERT, so a refusal would not prove its policy", name)
			}
			tx := relationshipProbeTransaction(t, database)
			graphRelationshipExec(t, tx, `select set_config('dispatch.backlink_counts_worker', 'off', true)`)
			relationshipSetViewer(t, tx, relationshipPolicyCase{person: "reader", open: true})
			var count int
			if err := tx.QueryRow(t.Context(), `select count(*) from `+relation).Scan(&count); err != nil || count != 0 {
				t.Fatalf("the request role read %d rows of %s: %v", count, name, err)
			}
			_, err := tx.Exec(t.Context(), `insert into `+relation+` overriding system value select * from jsonb_populate_record(null::`+relation+`, $1::jsonb)`, row)
			if name == "backlink_count_epochs" {
				if !ReadSQLState(err).Is(pgerrcode.RaiseException) {
					t.Fatalf("the kept-count worker guard answered %v, want SQLSTATE P0001", err)
				}
				return
			}
			if !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
				t.Fatalf("a request insert into %s answered %v, want SQLSTATE 42501", name, err)
			}
		})
	}
}

func TestGraphRowSecurityInstalledStageMatchesCanonicalPolicies(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, 20261225204500)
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
	held, err := fs.ReadFile(Migrations(), "migrations/20261226074005_graph_reader_grants.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	if string(held) != header+rendered {
		t.Fatal("the forward graph reader-grant migration differs from RowSecurityReaderGrantsSQL")
	}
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
	database := openMigratedTestStore(t, 20261225193612)
	graphRelationshipExec(t, database.Pool, `
		insert into people (email) values ('going-prefix@example.com') on conflict do nothing;
		insert into projects (key, name, default_assignee) values
			('GOINGA', 'Going A', 'going-prefix@example.com'),
			('GOINGB', 'Going B', 'going-prefix@example.com'),
			('GOINGC', 'Going C', 'going-prefix@example.com');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('GOINGA-1', 'GOINGA', 1, 'Recorded source', '{"kind":"user","id":"going-prefix@example.com"}', 'a')
	`)
	previous := 20261225193612
	type goingRows struct {
		requestID, runID string
	}
	var retained []goingRows
	for index, version := range []int{
		20261225193612,
		20261225204500,
		20261225204501,
		20261225210000,
		20261225225000,
		20261226062633,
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
					{wantProject, 1, 0},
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
