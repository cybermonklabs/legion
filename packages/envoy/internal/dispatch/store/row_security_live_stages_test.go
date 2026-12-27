package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestLiveAndGraphMigrationsMatchTheirRenderers(t *testing.T) {
	for _, render := range []func() ([]RowSecurityMigration, error){
		RowSecurityLiveMigrations, RowSecurityGraphMigrations, RowSecurityGraphKeyMigrations,
	} {
		migrations, err := render()
		if err != nil {
			t.Fatal(err)
		}
		for _, migration := range migrations {
			matchContentMigration(t, "migrations/"+migration.Name+".up.sql", migration.Up)
		}
	}
}

func TestLiveMigrationColumnsPrecedeStampers(t *testing.T) {
	migrations, err := RowSecurityLiveMigrations()
	if err != nil {
		t.Fatal(err)
	}
	var columns, stampers bool
	for _, migration := range migrations {
		adds := strings.Contains(migration.Up, " add column ")
		stamps := strings.Contains(migration.Up, "_row_security_stamp() returns trigger")
		if adds && stampers {
			t.Fatalf("%s adds a live-source column after a stamper can read it", migration.Name)
		}
		columns = columns || adds
		if stamps && !columns {
			t.Fatalf("%s installs a stamper before any live-source columns", migration.Name)
		}
		stampers = stampers || stamps
	}
	if !columns || !stampers {
		t.Fatalf("rendered live columns=%t stampers=%t, want both stages", columns, stampers)
	}
}

func TestGraphMigrationColumnsPrecedeStampers(t *testing.T) {
	migrations, err := RowSecurityGraphMigrations()
	if err != nil {
		t.Fatal(err)
	}
	var columns, stampers bool
	for _, migration := range migrations {
		adds := strings.Contains(migration.Up, " add column ")
		stamps := strings.Contains(migration.Up, "_row_security_stamp() returns trigger")
		if adds && stampers {
			t.Fatalf("%s adds a graph column after a stamper can read it", migration.Name)
		}
		columns = columns || adds
		if stamps && !columns {
			t.Fatalf("%s installs a stamper before any graph columns", migration.Name)
		}
		stampers = stampers || stamps
	}
	if !columns || !stampers {
		t.Fatalf("rendered graph columns=%t stampers=%t, want both stages", columns, stampers)
	}
}

func TestGraphKeyMigrationPrefixesPreserveEarlierWriters(t *testing.T) {
	database := openMigratedTestStore(t, 20261225192310)
	for _, migration := range shippedMigrations(t) {
		if migration.Version <= 20261225192310 || migration.Version > 20261225192327 {
			continue
		}
		t.Run(migration.Name, func(t *testing.T) {
			if err := database.applyMigration(t.Context(), shippedMigrations(t), migration); err != nil {
				t.Fatal(err)
			}
			changeRow(t, database, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
				values ('note', gen_random_uuid()::text, 'note', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0)`)
		})
	}
}

func TestGraphKeyMigrationMatchesRegistry(t *testing.T) {
	migrations, err := RowSecurityGraphKeyMigrations()
	if err != nil {
		t.Fatal(err)
	}
	for _, migration := range migrations {
		held, err := migrationFiles.ReadFile("migrations/" + migration.Name + ".up.sql")
		if err != nil {
			t.Fatal(err)
		}
		if string(held) != migration.Up {
			t.Errorf("%s differs from its graph key renderer", migration.Name)
		}
	}
}

func TestGraphAndLiveStageLocksKeepHeldTablesAlone(t *testing.T) {
	database := openMigratedTestStore(t, 20261225192310)
	held := map[string]bool{}
	for _, name := range []string{
		"graph_nodes", "artifacts", "comments", "messages", "message_blocks", "asks", "document_blocks",
		"issues", "artifact_versions", "graph_tuples", "document_block_texts", "ask_block_texts",
		"comment_block_texts", "projects", "document_search", "embeddings", "refs", "block_refs",
		"ask_block_refs", "comment_block_refs", "message_block_refs", "comment_blocks", "ask_blocks",
		"events", "issue_components", "issue_links", "components", "issue_component_members",
	} {
		held[name] = true
	}
	existingControl := map[string]bool{"graph_nodes": true, "graph_tuples": true}
	control, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer control.Rollback(context.WithoutCancel(t.Context()))
	if _, err := control.Exec(t.Context(), "alter table public.graph_nodes add column held_lock_control text; select from public.graph_tuples limit 0", pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatal(err)
	}
	if got := heldRelationLockErrors(readRowSecurityStageLocks(t, control), existingControl, held); !slices.Equal(got, []string{"graph_nodes"}) {
		t.Fatalf("real multi-table DDL control violations = %v, want [graph_nodes]", got)
	}
	if err := control.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, migration := range shippedMigrations(t) {
		if migration.Version <= 20261225192310 || migration.Version > 20261225225141 {
			continue
		}
		t.Run(migration.Name, func(t *testing.T) {
			existing := map[string]bool{}
			for name := range readCatalogRelations(t, database) {
				if name != "schema_migrations" {
					existing[name] = true
				}
			}
			if migration.NonTransactional {
				if err := database.applyMigration(t.Context(), shippedMigrations(t), migration); err != nil {
					t.Fatal(err)
				}
				return
			}
			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.WithoutCancel(t.Context()))
			if _, err := tx.Exec(t.Context(), migration.SQL); err != nil {
				t.Fatal(err)
			}
			locks := readRowSecurityStageLocks(t, tx)
			for _, name := range heldRelationLockErrors(locks, existing, held) {
				t.Errorf("%s locks held table %s exclusively beside another existing relation: %v", migration.Name, name, locks)
			}
			if err := tx.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func readRowSecurityStageLocks(t *testing.T, tx pgx.Tx) map[string][]string {
	t.Helper()
	rows, err := tx.Query(t.Context(), `select distinct c.relname, l.mode
		from pg_locks l join pg_class c on c.oid = l.relation
		where l.pid = pg_backend_pid() and c.relnamespace = 'public'::regnamespace
		and c.relkind in ('r', 'p', 'v')`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	locks := map[string][]string{}
	for rows.Next() {
		var name, mode string
		if err := rows.Scan(&name, &mode); err != nil {
			t.Fatal(err)
		}
		locks[name] = append(locks[name], mode)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return locks
}
