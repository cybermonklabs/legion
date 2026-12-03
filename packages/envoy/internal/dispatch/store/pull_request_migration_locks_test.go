package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// pullRequestMigrations names the migrations this pull request adds over main, in version order:
// the .up.sql files that `git diff --name-only --diff-filter=A <merge base> <head> --
// packages/envoy/internal/dispatch/store/migrations/` lists. A migration this pull request adds,
// renames or drops is added, renamed or dropped here.
var pullRequestMigrations = []string{
	"20261116081010_block_pointer_targets_present.up.sql",
	"20261116092210_issue_tree_markers.up.sql",
	"20261116092211_issue_tree_issue_nodes.up.sql",
	"20261116092212_issue_tree_artifact_nodes.up.sql",
	"20261116172615_graph_nodes_proposed_index.up.sql",
	"20261117042519_block_moved_to_lens.up.sql",
	"20261117045607_issue_tree_rooms.up.sql",
	"20261118165901_issue_tree_block_moved_to_room.up.sql",
	"20261118230000_issue_tree_room_blocks_key.up.sql",
	"20261120130000_issue_tree_block_stated.up.sql",
	"20261120220000_issue_tree_version_renders.up.sql",
	"20261120220100_issue_tree_version_render_digest.up.sql",
	"20261121060000_issue_tree_views.up.sql",
	"20261122230406_interaction_source.up.sql",
	"20261122230407_graph_nodes_interaction_live_index.up.sql",
	"20261123174710_lens_catalogue.up.sql",
	"20261123174720_lens_catalogue_further_kinds.up.sql",
	"20261123174750_issue_tree_query_supertags.up.sql",
	"20261124060000_issue_tree_issue_changes.up.sql",
	"20261124060100_issue_tree_unvoiced_comments.up.sql",
	"20261125090000_issue_tree_query_marks.up.sql",
	"20261125120000_issue_tree_review_carries.up.sql",
	"20261125120100_issue_tree_asks_block_artifact_id_index.up.sql",
	"20261125120101_issue_tree_related_checks_source_artifact_id_index.up.sql",
	"20261125120102_issue_tree_user_document_reads_artifact_id_index.up.sql",
	"20261125120103_issue_tree_write_suggestions_source_artifact_id_index.up.sql",
	"20261125120104_issue_tree_issue_room_blocks_document_id_index.up.sql",
	"20261125140000_issue_tree_comment_node_anchors.up.sql",
	"20261125150000_issue_tree_block_node_listed.up.sql",
	"20261125160000_issue_tree_node_search.up.sql",
	"20261126050001_issue_tree_graph_edges_both_arms.up.sql",
	"20261126050002_graph_edges_asks_and_store_class.up.sql",
	"20261126050003_issue_tree_relations.up.sql",
	"20261126050004_issue_tree_components.up.sql",
	"20261126050005_issue_tree_artifact_refs.up.sql",
	"20261126050006_issue_tree_graph_edges_after_tuple_arm_filter.up.sql",
	"20261126050007_graph_edges_store_class_last.up.sql",
	"20261126050008_issue_tree_graph_edges_after_store_class_last.up.sql",
	"20261126050009_issue_tree_graph_edges_block_node_listed.up.sql",
	"20261126050010_issue_tree_block_schema.up.sql",
	"20261127120803_issue_tree_head.up.sql",
	"20261127120804_issue_tree_reply_parent.up.sql",
	"20261128054905_issue_tree_head_view_indexes.up.sql",
	"20261129150000_issue_tree_version_render_chain.up.sql",
	"20261203134807_issue_tree_marker_rules.up.sql",
}

// notHeldRelations are the relations that stood before pullRequestMigrations on which one of them
// may take ACCESS EXCLUSIVE, each with its reason: no long read of the release before holds it, so
// the lock waits only for that release's short statements on it, or a sample of the deployment's
// locks found it free often enough that the runner's retries with a short lock wait take it. An
// index or a TOAST table of a table named here goes with its table.
var notHeldRelations = map[string]string{
	"issue_links": "it takes a nullable node column pair with no default, a catalog change, " +
		"and is not one of the tables the release before's long reads hold",
	"components": "it takes a nullable node column pair with no default, a catalog change, " +
		"and is not one of the tables the release before's long reads hold",
	"component_depends": "it takes a nullable node column pair with no default, a catalog change, " +
		"and is not one of the tables the release before's long reads hold",
	"issue_component_members": "it takes a nullable node column pair with no default, a catalog change, " +
		"and is not one of the tables the release before's long reads hold",
	"server_processes": "it takes a nullable capabilities column with no default, a catalog change, " +
		"and is not one of the tables the release before's long reads hold",
	"document_block_versions": "it takes nullable stated_version and stated_rule columns with no default, a catalog " +
		"change, and is not one of the tables the release before's long reads hold",
	"graph_edges": "a sample of the deployment's locks from 14:58Z to 15:10Z on 2026-12-03 found the view free in " +
		"66.5% of samples, with gaps of up to 9.2 s, so the runner's retries with a short lock wait take it",
}

// firstNormalObjectID is Postgres's FirstNormalObjectId: every relation a migration creates has an
// OID at or above it, and no system catalog does.
const firstNormalObjectID = 16384

// storedRelation is a relation the database holds.
type storedRelation struct {
	// name is the relation's name, schema-qualified outside public.
	name string
	// described is name with the relation's kind, and for an index or a TOAST table the table it
	// belongs to.
	described string
	// table is the table the relation belongs to: its own name for a table or a view, its table's
	// for an index, a TOAST table or a TOAST table's index.
	table string
}

// relationKinds names each pg_class.relkind.
var relationKinds = map[string]string{
	"r": "table", "p": "partitioned table", "v": "view", "m": "materialized view", "i": "index",
	"I": "partitioned index", "t": "TOAST table", "S": "sequence", "f": "foreign table", "c": "composite type",
}

// storedRelations are the relations the database holds, by OID, other than the system catalogs.
// Each is keyed by its OID: a migration that drops a relation locks the OID of the one it drops,
// which no catalog row names once the drop has run, so the test reads them before the migration
// applies.
func storedRelations(ctx context.Context, t *testing.T, store *Store) map[uint32]storedRelation {
	t.Helper()
	rows, err := store.Pool.Query(ctx, `
		select c.oid, n.nspname, c.relname, c.relkind::text, coalesce(toasted.relname, base.relname)
		from pg_class c
		join pg_namespace n on n.oid = c.relnamespace
		left join pg_index i on i.indexrelid = c.oid
		join pg_class base on base.oid = coalesce(i.indrelid, c.oid)
		left join pg_class toasted on toasted.reltoastrelid = base.oid
		where c.oid::bigint >= $1`, firstNormalObjectID)
	if err != nil {
		t.Fatalf("read the relations the database holds: %v", err)
	}
	defer rows.Close()
	relations := map[uint32]storedRelation{}
	for rows.Next() {
		var oid uint32
		var schema, name, kind, table string
		if err := rows.Scan(&oid, &schema, &name, &kind, &table); err != nil {
			t.Fatalf("read the relations the database holds: %v", err)
		}
		if schema != "public" {
			name = schema + "." + name
		}
		described := relationKinds[kind]
		if described == "" {
			described = "relkind " + kind
		}
		if table != name {
			described += " of " + table
		}
		relations[oid] = storedRelation{name: name, described: name + " (" + described + ")", table: table}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the relations the database holds: %v", err)
	}
	return relations
}

// relationLock is one lock a backend holds on a relation, as pg_locks shows it.
type relationLock struct {
	relation uint32
	mode     string
}

// heldRelationLocks are the relation locks backend pid holds, read on q.
func heldRelationLocks(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, pid uint32) ([]relationLock, error) {
	rows, err := q.Query(ctx, `
		select relation, mode from pg_locks
		where pid = $1 and locktype = 'relation' and granted`, int64(pid))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (relationLock, error) {
		var lock relationLock
		err := row.Scan(&lock.relation, &lock.mode)
		return lock, err
	})
}

// transactionLocks applies migration, a transactional one, as applyMigrationOnce applies it: in a
// transaction of its own under the runner's advisory key, pinned, with its version recorded in
// schema_migrations, and tried again on a lock timeout. Just before the transaction commits it
// reads the relation locks the transaction's backend holds; a transaction holds every lock it
// takes until it ends, so that read finds each one.
func transactionLocks(ctx context.Context, t *testing.T, store *Store, migrations []pgmigrate.Migration, migration pgmigrate.Migration) []relationLock {
	t.Helper()
	var locks []relationLock
	var fixes []pgmigrate.Fix
	err := pgmigrate.RetryLockTimeouts(ctx, migration.Name, func(ctx context.Context) error {
		return store.inMigrationLockTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			if err := pgmigrate.Pin(ctx, tx); err != nil {
				return fmt.Errorf("pin the runner's settings: %w", err)
			}
			applied, recorded, err := pgmigrate.RecheckRecorded(ctx, tx, versionTable, migrations, migration)
			if err != nil {
				return fmt.Errorf("check migration: %w", err)
			}
			fixes = recorded
			if applied {
				return errors.New("schema_migrations records it before it applied")
			}
			if err := pgmigrate.Exec(ctx, tx, migration, store.Pool.Config().BeforeConnect); err != nil {
				return fmt.Errorf("execute migration: %w", err)
			}
			if err := pgmigrate.Record(ctx, tx, versionTable, migration); err != nil {
				return err
			}
			locks, err = heldRelationLocks(ctx, tx, tx.Conn().PgConn().PID())
			if err != nil {
				return fmt.Errorf("read pg_locks before the commit: %w", err)
			}
			return nil
		})
	})
	if err != nil {
		t.Fatalf("apply %s: %v", migration.Name, err)
	}
	pgmigrate.LogFixes(versionTable, fixes)
	return locks
}

// concurrentBuildLocks applies migration, a marked concurrent index build, as the runner applies
// it (applyMigration), and reads the relation locks its backend holds while the build waits out
// the transactions whose snapshots are older than its own, its last wait: the test holds one such
// transaction, which took its snapshot before the build started and ends once the read is done. A
// concurrent build commits each of its phases, so what it holds through all of them is the session
// lock on its table, the lock this read finds; each phase's own transaction locks that table in
// the same mode, and the index being built, which did not stand before.
func concurrentBuildLocks(ctx context.Context, t *testing.T, store *Store, migrations []pgmigrate.Migration, migration pgmigrate.Migration) []relationLock {
	t.Helper()
	older, err := store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatalf("begin the transaction %s's build waits out: %v", migration.Name, err)
	}
	defer older.Rollback(ctx)
	// Under repeatable read the first statement takes the transaction's snapshot, which it keeps.
	var olderXID string
	if err := older.QueryRow(ctx, `
		select virtualxid from pg_locks where pid = pg_backend_pid() and locktype = 'virtualxid'`).Scan(&olderXID); err != nil {
		t.Fatalf("read the virtual transaction %s's build waits out: %v", migration.Name, err)
	}
	applied := make(chan error, 1)
	go func() { applied <- store.applyMigration(ctx, migrations, migration) }()
	var builder uint32
	deadline := time.Now().Add(30 * time.Second)
	for {
		var pid int32
		err := store.Pool.QueryRow(ctx, `
			select pid from pg_locks where locktype = 'virtualxid' and virtualxid = $1 and not granted`, olderXID).Scan(&pid)
		if err == nil {
			builder = uint32(pid)
			break
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("read pg_locks for %s's build: %v", migration.Name, err)
		}
		select {
		case err := <-applied:
			t.Fatalf("%s ended before its build waited for the older transaction (err %v)", migration.Name, err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s's build was not seen waiting for the older transaction within 30 s", migration.Name)
		}
		time.Sleep(5 * time.Millisecond)
	}
	locks, err := heldRelationLocks(ctx, store.Pool, builder)
	if err != nil {
		t.Fatalf("read pg_locks for %s's build: %v", migration.Name, err)
	}
	if err := older.Rollback(ctx); err != nil {
		t.Fatalf("end the transaction %s's build waits out: %v", migration.Name, err)
	}
	if err := <-applied; err != nil {
		t.Fatalf("apply %s: %v", migration.Name, err)
	}
	return locks
}

// A release applies its migrations while the pods of the release before still serve, and their
// long reads hold the relations they read. A migration that takes ACCESS EXCLUSIVE on one of them
// waits for each such read to end, and every read that starts after it waits behind it.
//
// The test applies every migration but pullRequestMigrations in version order, as a deployment of
// main holds them, and then applies pullRequestMigrations in version order, each as the runner
// applies it with its schema_migrations record, reading in pg_locks the locks each one's backend
// holds: a transactional migration's just before its transaction commits, a concurrent index
// build's while it waits at its last phase. A relation stood before pullRequestMigrations (a
// table, a view, an index or a TOAST table of one) where it did or where it carries the name of
// one that did, since the release before reads its relations by name. The test logs one LOCK
// line, the migration, the mode and the relation, for each lock on such a relation, and fails on
// each ACCESS EXCLUSIVE lock among them on a relation notHeldRelations does not name.
func TestThisPullRequestsMigrationsTakeNoAccessExclusiveLockOnAHeldRelation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	migrations, err := pgmigrate.LoadBuilt(migrationFiles, "migrations")
	if err != nil {
		t.Fatalf("load migrations: %v", err)
	}
	if !slices.IsSorted(pullRequestMigrations) {
		t.Fatalf("pullRequestMigrations is not in version order: %v", pullRequestMigrations)
	}
	var ours []pgmigrate.Migration
	for _, name := range pullRequestMigrations {
		at := slices.IndexFunc(migrations, func(m pgmigrate.Migration) bool { return m.Name == name })
		if at < 0 {
			t.Fatalf("pullRequestMigrations names %s, which no embedded migration is", name)
		}
		ours = append(ours, migrations[at])
	}

	store := openEmptyTestStore(t)
	if err := store.migrate(ctx, withoutMigrations(t, migrationFiles, ours)); err != nil {
		t.Fatalf("migrate every migration but this pull request's: %v", err)
	}
	prior := storedRelations(ctx, t, store)
	priorNames := map[string]bool{}
	for _, relation := range prior {
		priorNames[relation.name] = true
	}
	if err := store.prepareVersionTable(ctx, migrations); err != nil {
		t.Fatalf("prepare schema migrations table for the whole set: %v", err)
	}

	for _, migration := range ours {
		standing := storedRelations(ctx, t, store)
		var locks []relationLock
		if migration.NonTransactional {
			locks = concurrentBuildLocks(ctx, t, store, migrations, migration)
		} else {
			locks = transactionLocks(ctx, t, store, migrations, migration)
		}
		var lines []string
		for _, lock := range locks {
			// standing was read before the migration applied, so a relation it creates is not in it.
			relation, stands := standing[lock.relation]
			if _, stood := prior[lock.relation]; !stands || !stood && !priorNames[relation.name] {
				continue
			}
			lines = append(lines, fmt.Sprintf("LOCK %s %s %s", migration.Name, lock.mode, relation.described))
			if lock.mode != "AccessExclusiveLock" {
				continue
			}
			if _, notHeld := notHeldRelations[relation.table]; notHeld {
				continue
			}
			t.Errorf("%s takes %s on %s, which stood before this pull request's migrations and which "+
				"notHeldRelations does not name: the release before's long reads hold it, so the migration "+
				"waits for each of them to end and every read after it waits behind the migration",
				migration.Name, lock.mode, relation.described)
		}
		if len(lines) == 0 {
			lines = append(lines, fmt.Sprintf("LOCK %s none", migration.Name))
		}
		slices.Sort(lines)
		for _, line := range lines {
			t.Log(line)
		}
	}
}
