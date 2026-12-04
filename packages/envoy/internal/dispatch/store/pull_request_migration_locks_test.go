package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// issueTreeReleaseMigrations names, in version order, the migrations of the release that ships the
// issue tree: every <timestamp>_issue_tree_<what> migration (issueTreeMigrations) and the ones that
// ship beside them, the block pointers' (20261116081010_block_pointer_targets_present,
// 20261117042519_block_moved_to_lens), the lens catalogue's and the interaction source's type
// nodes, two graph_nodes index builds and the lens change's two restatements of graph_edges
// (20261126050002, 20261126050007). A migration of that release added, renamed or dropped is added,
// renamed or dropped here.
var issueTreeReleaseMigrations = []string{
	"20261116081010_block_pointer_targets_present.up.sql",
	"20261116092210_issue_tree_markers.up.sql",
	"20261116092211_issue_tree_issue_nodes.up.sql",
	"20261116092212_issue_tree_artifact_nodes.up.sql",
	"20261116092213_issue_tree_issue_link_nodes.up.sql",
	"20261116092214_issue_tree_component_nodes.up.sql",
	"20261116092215_issue_tree_issue_component_member_nodes.up.sql",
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

// notHeldRelations are the relations that stood before issueTreeReleaseMigrations on which one of
// them, or one of the boot's steps the lock test runs (PullRequestLocks.RunBootStep), may take
// ACCESS EXCLUSIVE, each with its reason: no long read of the release before holds it, so the lock
// waits only for that release's short statements on it, or a sample of the deployment's locks
// found it free often enough that the runner's retries with a short lock wait take it. An index or
// a TOAST table of a table named here goes with its table.
var notHeldRelations = map[string]string{
	"component_depends": "it takes a nullable node column pair with no default, a catalog change, " +
		"and is not one of the tables the release before's long reads hold",
	"server_processes": "it takes a nullable capabilities column with no default, a catalog change, " +
		"and is not one of the tables the release before's long reads hold",
	"document_block_versions": "it takes nullable stated_version and stated_rule columns with no default, a catalog " +
		"change, and is not one of the tables the release before's long reads hold",
	"graph_edges": "a sample of the deployment's locks found the view free in 66.5% of samples, with gaps of " +
		"up to 9.2 s, so the runner's retries with a short lock wait take it",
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

// relationLock is one lock a session holds, or waits for, on a relation, as pg_locks shows it.
type relationLock struct {
	relation uint32
	mode     string
	granted  bool
}

// ownLocksStatement is every relation lock the session that runs it holds or waits for.
const ownLocksStatement = `
	select relation, mode, granted from pg_locks
	where pid = pg_backend_pid() and locktype = 'relation'`

// workLocksStatement is every relation lock, granted or not, of each session of this database
// whose application_name is $1: the sessions of the store the work under read runs on (workStore).
const workLocksStatement = `
	select l.relation, l.mode, l.granted from pg_locks l
	join pg_stat_activity a on a.pid = l.pid
	where a.datname = current_database() and a.application_name = $1 and l.locktype = 'relation'`

// workApplication is the application_name of every session of the store the work under read runs
// on (workStore).
const workApplication = "pull-request-lock-read"

// readLocks runs statement, one of the two above, on q with args.
func readLocks(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, statement string, args ...any) ([]relationLock, error) {
	rows, err := q.Query(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (relationLock, error) {
		var lock relationLock
		err := row.Scan(&lock.relation, &lock.mode, &lock.granted)
		return lock, err
	})
}

// waiting is whether one of locks is not granted: its session waits for it behind another.
func waiting(locks []relationLock) bool {
	return slices.ContainsFunc(locks, func(lock relationLock) bool { return !lock.granted })
}

// workStore is a store on database's own database, closed after t ends, each of whose sessions
// pg_stat_activity names workApplication, so a session of database's own pool reads the locks
// of the work run on it (workLocksStatement).
func workStore(t *testing.T, database *Store) *Store {
	t.Helper()
	config := database.Pool.Config()
	config.ConnConfig.RuntimeParams["application_name"] = workApplication
	opened, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open the pool the work under read runs on: %v", err)
	}
	work := &Store{Pool: NewPool(opened)}
	t.Cleanup(work.Pool.Close)
	return work
}

// lockRead is what the read of one migration's or one boot step's session found: the relation
// locks it held just before its commit, or, where it waited for a lock another session holds,
// every relation lock it held or waited for at that wait (waited), where the read ended it.
type lockRead struct {
	locks  []relationLock
	waited bool
}

// endWaitingWork ends the work under read where one of its sessions waits for a lock: it cancels
// the statement of each of its sessions that runs one (pg_cancel_backend), which ends the wait at
// once, then cancel, the work's context, and waits for the work to end.
func (p *PullRequestLocks) endWaitingWork(ctx context.Context, t *testing.T, cancel context.CancelFunc, ended <-chan struct{}) {
	t.Helper()
	if _, err := p.store.Pool.Exec(ctx, `
		select pg_cancel_backend(a.pid) from pg_stat_activity a
		where a.datname = current_database() and a.application_name = $1 and a.state = 'active'`, workApplication); err != nil {
		t.Fatalf("cancel the statement that waits for a lock: %v", err)
	}
	cancel()
	<-ended
}

// watchLocks runs work, one migration or one boot step on p.work, on a goroutine of its own, and
// answers what the read of its session found: the locks work read of its own session just before
// its commit, or, the moment one of its sessions waits for a lock another session holds, every
// relation lock its sessions hold or wait for, read on a session of p.store's every 5 ms, after
// which it ends work (endWaitingWork). A read of the session's own locks alone, made once its
// statements have returned, never sees such a wait: the statement that waits returns only once
// the other session lets the relation go, or its lock timeout ends it.
func (p *PullRequestLocks) watchLocks(ctx context.Context, t *testing.T, work func(context.Context) ([]relationLock, error)) (lockRead, error) {
	t.Helper()
	workCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var held []relationLock
	var workErr error
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		held, workErr = work(workCtx)
	}()
	for {
		select {
		case <-ended:
			return lockRead{locks: held}, workErr
		default:
		}
		locks, err := readLocks(ctx, p.store.Pool, workLocksStatement, workApplication)
		if err != nil {
			t.Fatalf("read the locks of the work's sessions: %v", err)
		}
		if waiting(locks) {
			p.endWaitingWork(ctx, t, cancel, ended)
			return lockRead{locks: locks, waited: true}, nil
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// transactionLocks applies migration, a transactional one, as applyMigrationOnce applies it: in a
// transaction of its own under the runner's advisory key, through applyMigrationTx, and tried again
// on a lock timeout. Once applyMigrationTx returns, just before the transaction commits, it reads
// the relation locks the transaction's session holds; a transaction holds every lock it takes until
// it ends, so that read finds each one. Where the session waits for a lock another holds, the read
// is the one watchLocks makes at that wait.
func (p *PullRequestLocks) transactionLocks(ctx context.Context, t *testing.T, migration pgmigrate.Migration) lockRead {
	t.Helper()
	var fixes []pgmigrate.Fix
	read, err := p.watchLocks(ctx, t, func(ctx context.Context) ([]relationLock, error) {
		var locks []relationLock
		err := pgmigrate.RetryLockTimeouts(ctx, migration.Name, func(ctx context.Context) error {
			return p.work.inMigrationLockTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
				applied, recorded, err := p.work.applyMigrationTx(ctx, tx, p.migrations, migration)
				fixes = recorded
				if err != nil {
					return err
				}
				if applied {
					return errors.New("schema_migrations records it before it applied")
				}
				locks, err = readLocks(ctx, tx, ownLocksStatement)
				if err != nil {
					return fmt.Errorf("read pg_locks before the commit: %w", err)
				}
				return nil
			})
		})
		return locks, err
	})
	if err != nil {
		t.Fatalf("apply %s: %v", migration.Name, err)
	}
	if !read.waited {
		pgmigrate.LogFixes(versionTable, fixes)
	}
	return read
}

// concurrentBuildLocks applies migration, a marked concurrent index build, as the runner applies
// it (applyMigration), and reads the relation locks its session holds while the build waits out
// the transactions whose snapshots are older than its own, its last wait: the test holds one such
// transaction, which took its snapshot before the build started and ends once the read is done. A
// concurrent build commits each of its phases, so what it holds through all of them is the session
// lock on its table, the lock this read finds; each phase's own transaction locks that table in
// the same mode, and the index being built, which did not stand before. Where the session waits
// for a relation lock another holds before that, the read is made at that wait, and the build
// ended there (endWaitingWork).
func (p *PullRequestLocks) concurrentBuildLocks(ctx context.Context, t *testing.T, migration pgmigrate.Migration) lockRead {
	t.Helper()
	older, err := p.store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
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
	workCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var applyErr error
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		applyErr = p.work.applyMigration(workCtx, p.migrations, migration)
	}()
	deadline := time.Now().Add(30 * time.Second)
	for {
		var lastWait bool
		if err := p.store.Pool.QueryRow(ctx, `
			select exists (
				select 1 from pg_locks l join pg_stat_activity a on a.pid = l.pid
				where a.datname = current_database() and a.application_name = $1
				  and l.locktype = 'virtualxid' and l.virtualxid = $2 and not l.granted)`,
			workApplication, olderXID).Scan(&lastWait); err != nil {
			t.Fatalf("read pg_locks for %s's build: %v", migration.Name, err)
		}
		locks, err := readLocks(ctx, p.store.Pool, workLocksStatement, workApplication)
		if err != nil {
			t.Fatalf("read pg_locks for %s's build: %v", migration.Name, err)
		}
		if waiting(locks) {
			p.endWaitingWork(ctx, t, cancel, ended)
			return lockRead{locks: locks, waited: true}
		}
		if lastWait {
			if err := older.Rollback(ctx); err != nil {
				t.Fatalf("end the transaction %s's build waits out: %v", migration.Name, err)
			}
			<-ended
			if applyErr != nil {
				t.Fatalf("apply %s: %v", migration.Name, applyErr)
			}
			return lockRead{locks: locks}
		}
		select {
		case <-ended:
			t.Fatalf("%s ended before its build waited for the older transaction (err %v)", migration.Name, applyErr)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s's build was not seen waiting for the older transaction within 30 s", migration.Name)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// PullRequestLocks is a database every migration before the first of issueTreeReleaseMigrations is
// applied to, in version order, the schema of the release before, with the relations that stood
// then, and the store the work under read runs on (workStore). The lock test (package store_test,
// which runs the boot's steps of graphcensus, a package that imports this one) applies the
// migrations from there to the set's last to it (ApplyEach) and runs each boot step that takes a
// lock (RunBootStep), and reads the locks of each of the set's migrations and of each step.
type PullRequestLocks struct {
	store, work *Store
	migrations  []pgmigrate.Migration
	// pending is every migration from the first of issueTreeReleaseMigrations to its last, in
	// version order.
	pending    []pgmigrate.Migration
	prior      map[uint32]storedRelation
	priorNames map[string]bool
}

// NewPullRequestLocks opens an empty database and applies to it every migration before the first
// of issueTreeReleaseMigrations, in version order, as the runner applies them.
func NewPullRequestLocks(t *testing.T) *PullRequestLocks {
	t.Helper()
	ctx := context.Background()
	migrations, err := pgmigrate.LoadBuilt(migrationFiles, "migrations")
	if err != nil {
		t.Fatalf("load migrations: %v", err)
	}
	at := make([]int, len(issueTreeReleaseMigrations))
	for index, name := range issueTreeReleaseMigrations {
		at[index] = slices.IndexFunc(migrations, func(m pgmigrate.Migration) bool { return m.Name == name })
		if at[index] < 0 {
			t.Fatalf("issueTreeReleaseMigrations names %s, which no embedded migration is", name)
		}
	}
	if !slices.IsSorted(at) {
		t.Fatalf("issueTreeReleaseMigrations is not in version order: %v", issueTreeReleaseMigrations)
	}
	first, last := at[0], at[len(at)-1]

	store := openEmptyTestStore(t)
	if err := store.migrate(ctx, withoutMigrations(t, migrationFiles, migrations[first:])); err != nil {
		t.Fatalf("migrate every migration before %s: %v", migrations[first].Name, err)
	}
	prior := storedRelations(ctx, t, store)
	priorNames := map[string]bool{}
	for _, relation := range prior {
		priorNames[relation.name] = true
	}
	if err := store.prepareVersionTable(ctx, migrations); err != nil {
		t.Fatalf("prepare schema migrations table for the whole set: %v", err)
	}
	return &PullRequestLocks{
		store: store, work: workStore(t, store), migrations: migrations, pending: migrations[first : last+1],
		prior: prior, priorNames: priorNames,
	}
}

// Store is the database.
func (p *PullRequestLocks) Store() *Store { return p.store }

// ApplyEach applies, in version order, every migration from the first of
// issueTreeReleaseMigrations to its last: each of the set as Apply applies it, requiring each
// report of t, and each other one, which another branch sorted among them, as the runner applies it
// (applyMigration), reading no lock; a relation such a migration creates counts as one that stood
// before the set, as every relation of a migration before the set's first does. No migration after
// the set's last is applied.
func (p *PullRequestLocks) ApplyEach(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	for _, migration := range p.pending {
		if slices.Contains(issueTreeReleaseMigrations, migration.Name) {
			p.Apply(t, migration).Require(t)
			continue
		}
		standing := storedRelations(ctx, t, p.store)
		if err := p.store.applyMigration(ctx, p.migrations, migration); err != nil {
			t.Fatalf("apply %s: %v", migration.Name, err)
		}
		for id, relation := range storedRelations(ctx, t, p.store) {
			if _, stood := standing[id]; !stood {
				p.prior[id], p.priorNames[relation.name] = relation, true
			}
		}
	}
}

// Apply applies migration as the runner applies it, with its schema_migrations record, and
// answers the report on the locks its session holds: a transactional migration's just before its
// transaction commits, a concurrent index build's while it waits at its last phase, and either's
// at a wait for a lock another session holds, where the read ends it unapplied.
func (p *PullRequestLocks) Apply(t *testing.T, migration pgmigrate.Migration) LockReport {
	t.Helper()
	ctx := context.Background()
	standing := storedRelations(ctx, t, p.store)
	var read lockRead
	if migration.NonTransactional {
		read = p.concurrentBuildLocks(ctx, t, migration)
	} else {
		read = p.transactionLocks(ctx, t, migration)
	}
	return p.report(migration.Name, standing, read)
}

// RunBootStep runs step, a step the boot runs once its backfill is done (cmd/dispatch's
// startBootBackfill), as the boot runs it: on a store of its own, the database's, on which the
// step opens its own transaction and waits for its own locks. The read takes the relation locks
// of the session of each transaction the step commits just before its COMMIT, through the store's
// BeforeCommit (WithBeforeCommit), or, where the session waits for a lock another holds, at that
// wait, where the read ends the step (watchLocks), and answers the report on them under name. A
// step that ends with no commit and no wait took no path that writes, and fails t: so does one
// that fails.
func (p *PullRequestLocks) RunBootStep(t *testing.T, name string, step func(ctx context.Context, database *Store) error) LockReport {
	t.Helper()
	ctx := context.Background()
	standing := storedRelations(ctx, t, p.store)
	committed := false
	read, err := p.watchLocks(ctx, t, func(ctx context.Context) ([]relationLock, error) {
		var locks []relationLock
		ctx = WithBeforeCommit(ctx, func(ctx context.Context, tx pgx.Tx) error {
			held, err := readLocks(ctx, tx, ownLocksStatement)
			if err != nil {
				return fmt.Errorf("read pg_locks before the commit: %w", err)
			}
			locks, committed = append(locks, held...), true
			return nil
		})
		err := step(ctx, p.work)
		return locks, err
	})
	switch {
	case err != nil:
		t.Fatalf("run %s: %v", name, err)
	case !read.waited && !committed:
		t.Fatalf("%s ended without committing a transaction, so it took no path that writes", name)
	}
	return p.report(name, standing, read)
}

// LockReport is what the read of one migration's or one boot step's locks comes to: a LOCK line,
// the work, the mode and the relation, for each lock its session held or waited for on a relation
// that stood before issueTreeReleaseMigrations - where it did, or where it carries the name of one
// that did, since the release before reads its relations by name - sorted, or `LOCK <work> none`;
// and a finding for each such ACCESS EXCLUSIVE lock it held on a relation notHeldRelations does
// not name, and for each lock it waited for.
type LockReport struct {
	Lines    []string
	Findings []string
	// Waited is whether the session waited for a lock another session holds, where the read ended
	// the work, which did not apply.
	Waited bool
}

// report is the LockReport on read, the locks of the work name; standing is the relations the
// database held before the work ran, so a relation the work creates is not in it.
func (p *PullRequestLocks) report(name string, standing map[uint32]storedRelation, read lockRead) LockReport {
	report := LockReport{Waited: read.waited}
	for _, lock := range read.locks {
		relation, stands := standing[lock.relation]
		if !lock.granted {
			described := fmt.Sprintf("the relation of OID %d", lock.relation)
			if stands {
				described = relation.described
			}
			report.Findings = append(report.Findings, fmt.Sprintf("%s waits for %s on %s, which another session "+
				"holds: every request for the relation after it waits behind it, and the read ended it there, unapplied",
				name, lock.mode, described))
		}
		if _, stood := p.prior[lock.relation]; !stands || !stood && !p.priorNames[relation.name] {
			continue
		}
		line := fmt.Sprintf("LOCK %s %s %s", name, lock.mode, relation.described)
		if !lock.granted {
			line += " not granted"
		}
		report.Lines = append(report.Lines, line)
		if !lock.granted || lock.mode != "AccessExclusiveLock" {
			continue
		}
		if _, notHeld := notHeldRelations[relation.table]; notHeld {
			continue
		}
		report.Findings = append(report.Findings, fmt.Sprintf("%s takes %s on %s, which stood before the issue "+
			"tree release's migrations and which notHeldRelations does not name: the release before's long reads hold "+
			"it, so the work waits for each of them to end and every read after it waits behind the work",
			name, lock.mode, relation.described))
	}
	if len(report.Lines) == 0 {
		report.Lines = append(report.Lines, fmt.Sprintf("LOCK %s none", name))
	}
	slices.Sort(report.Lines)
	return report
}

// Require logs report's lines on t and fails t on each of its findings, and stops t where the work
// waited, since it did not apply.
func (r LockReport) Require(t *testing.T) {
	t.Helper()
	for _, line := range r.Lines {
		t.Log(line)
	}
	for _, finding := range r.Findings {
		t.Error(finding)
	}
	if r.Waited {
		t.FailNow()
	}
}
