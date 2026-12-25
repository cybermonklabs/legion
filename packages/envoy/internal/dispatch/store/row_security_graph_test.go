package store

import (
	"flag"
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
