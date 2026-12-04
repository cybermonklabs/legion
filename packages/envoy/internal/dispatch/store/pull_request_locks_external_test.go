package store_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// bootCommit is the commit the boot that runs the steps names as its own, and announcedCommit the
// build of the fleet before it, whose announcement the steps read (announceBootStepKinds).
const (
	bootCommit      = "1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b"
	announcedCommit = "2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c"
)

// announceBootStepKinds writes the announcement of announcedCommit, listing every kind graph_edges'
// four old arms answer and the capability of a build that writes each typed block's node with its
// type's supertag: what each of the boot's steps requires the fleet before the boot's build to
// have announced before it takes its path that writes (graphcensus.RunViewArmsStep,
// graphcensus.RunTypedBlockSupertagsStep).
func announceBootStepKinds(t *testing.T, database *store.Store) {
	t.Helper()
	kinds := []string{refs.TupleInDocument, graphstore.TupleMentions, graphstore.TupleAnchoredTo, graphstore.TupleOwnedBy,
		processes.CapabilityTypedBlockSupertags}
	if _, err := database.Pool.Exec(context.Background(),
		`insert into server_build_announcements (commit, tuple_kinds) values ($1, $2)`, announcedCommit, kinds); err != nil {
		t.Fatalf("announce %s listing %v: %v", announcedCommit, kinds, err)
	}
}

// armsGone is whether graph_edges holds none of the four old arms (graphcensus.ViewArmsGone).
func armsGone(t *testing.T, database *store.Store) bool {
	t.Helper()
	gone, err := graphcensus.ViewArmsGone(context.Background(), database.Pool)
	if err != nil {
		t.Fatalf("read graph_edges' definition: %v", err)
	}
	return gone
}

// functionsReadRows is whether block_pointer_targets or block_node_listed reads document_blocks,
// the condition under which graphcensus.RunTypedBlockSupertagsStep restates them.
func functionsReadRows(t *testing.T, database *store.Store) bool {
	t.Helper()
	var reading bool
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(bool_or(p.prosrc like '%document_blocks%'), false)
		from pg_proc p where p.proname in ('block_pointer_targets', 'block_node_listed')`).Scan(&reading); err != nil {
		t.Fatalf("read the text of block_pointer_targets and block_node_listed: %v", err)
	}
	return reading
}

// runViewArmsStep runs graphcensus.RunViewArmsStep on locks' database as the boot of bootCommit
// runs it (PullRequestLocks.RunBootStep) and answers the report on its locks. A step that logs no
// deletion of the arms fails, with what it logged.
func runViewArmsStep(t *testing.T, locks *store.PullRequestLocks) store.LockReport {
	t.Helper()
	return locks.RunBootStep(t, "RunViewArmsStep", func(ctx context.Context, database *store.Store) error {
		var logged bytes.Buffer
		_, err := graphcensus.RunViewArmsStep(ctx, database, bootCommit, false, slog.New(slog.NewTextHandler(&logged, nil)))
		if err == nil && !strings.Contains(logged.String(), graphcensus.ViewArmsDeletedLine) {
			err = fmt.Errorf("it deleted none of graph_edges' four old arms, logging:\n%s", logged.String())
		}
		return err
	})
}

// runTypedBlockSupertagsStep runs graphcensus.RunTypedBlockSupertagsStep on locks' database as the
// boot of bootCommit runs it (PullRequestLocks.RunBootStep) and answers the report on its locks.
func runTypedBlockSupertagsStep(t *testing.T, locks *store.PullRequestLocks) store.LockReport {
	t.Helper()
	return locks.RunBootStep(t, "RunTypedBlockSupertagsStep", func(ctx context.Context, database *store.Store) error {
		return graphcensus.RunTypedBlockSupertagsStep(ctx, database, bootCommit, false, slog.Default())
	})
}

// A release applies its migrations while the pods of the release before still serve, and their
// long reads hold the relations they read. A migration that takes ACCESS EXCLUSIVE on one of them
// waits for each such read to end, and every read that starts after it waits behind it; so does a
// step the release's boot runs once its backfill is done (cmd/dispatch's startBootBackfill):
// graphcensus.RunViewArmsStep, which states graph_edges again, and
// graphcensus.RunTypedBlockSupertagsStep, which states two functions graph_edges calls.
//
// The test applies the issue tree release's migrations (issueTreeReleaseMigration) alone, in
// version order, each as the runner applies it with its schema_migrations record, the schema of
// the release before standing when its first one runs: every other migration that sorts at or
// before the set's last (store.NewPullRequestLocks). It then runs the two steps, each as the boot
// runs it, in the order it runs them, after an announcement of the fleet before that each step's
// path that writes requires (announceBootStepKinds). Each step takes that path: before it the
// catalog holds what it changes, graph_edges' four old arms or a function that reads
// document_blocks, and after it neither, and the view step logs its deletion. It reads in pg_locks
// the locks each of the set's migrations' and each step's session holds or waits for
// (store.PullRequestLocks): a transactional migration's and a step's just before its transaction
// commits, a concurrent index build's while it waits at its last phase, and any one's at a wait
// for a lock another session holds. It logs one LOCK line, the migration or the step, the mode and
// the relation, for each lock on a relation that stood before the set, and fails on each ACCESS
// EXCLUSIVE lock among them on a relation notHeldRelations does not name, and on each lock one of
// them waits for.
func TestThisPullRequestsMigrationsTakeNoAccessExclusiveLockOnAHeldRelation(t *testing.T) {
	t.Parallel()
	locks := store.NewPullRequestLocks(t)
	locks.ApplyEach(t)
	database := locks.Store()
	announceBootStepKinds(t, database)

	if armsGone(t, database) {
		t.Fatalf("graph_edges holds none of the four old arms before RunViewArmsStep, so the step would take no path that writes")
	}
	runViewArmsStep(t, locks).Require(t)
	if !armsGone(t, database) {
		t.Errorf("graph_edges holds the four old arms after RunViewArmsStep committed")
	}

	if !functionsReadRows(t, database) {
		t.Fatalf("neither block_pointer_targets nor block_node_listed reads document_blocks before RunTypedBlockSupertagsStep, so the step would take no path that writes")
	}
	runTypedBlockSupertagsStep(t, locks).Require(t)
	if functionsReadRows(t, database) {
		t.Errorf("block_pointer_targets or block_node_listed reads document_blocks after RunTypedBlockSupertagsStep committed")
	}
}

// requireWaitNamed holds open a transaction that has run hold while work runs, and fails t unless
// work's report says the work waited, names want at the start of one of its findings, and came
// within pgmigrate.LockTimeout, which bounds a migration's wait for a lock and the view step's: the
// read saw the wait, and did not wait for its end.
func requireWaitNamed(t *testing.T, database *store.Store, hold, want string, work func() store.LockReport) {
	t.Helper()
	ctx := context.Background()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that runs %q: %v", hold, err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, hold); err != nil {
		t.Fatalf("run %q: %v", hold, err)
	}
	started := time.Now()
	report := work()
	took := time.Since(started)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("end the transaction that ran %q: %v", hold, err)
	}
	named := slices.IndexFunc(report.Findings, func(finding string) bool { return strings.HasPrefix(finding, want) })
	if !report.Waited || named < 0 {
		t.Fatalf("with a transaction that ran %q open, the lock read answers waited %t and findings %q, want it waited and a finding that begins %q",
			hold, report.Waited, report.Findings, want)
	}
	t.Logf("with a transaction that ran %q open, after %v: %s", hold, took.Round(time.Millisecond), report.Findings[named])
	if took >= pgmigrate.LockTimeout {
		t.Errorf("with a transaction that ran %q open, the lock read answered %v after the work began, want less than the lock timeout %v",
			hold, took, pgmigrate.LockTimeout)
	}
}

// controlMigration is a migration of version that the set holds no file of, whose text is sql,
// a concurrent index build where nonTransactional.
func controlMigration(version int, sql string, nonTransactional bool) pgmigrate.Migration {
	sum := sha256.Sum256([]byte(sql))
	return pgmigrate.Migration{
		Version: version, Name: fmt.Sprintf("%d_lock_read_control.up.sql", version), SQL: sql,
		Checksum: hex.EncodeToString(sum[:]), NonTransactional: nonTransactional,
	}
}

// The lock read sees a lock the work waits for behind another session, names it, and ends the
// work there, on each path the lock test reads: a transactional migration that asks ACCESS
// EXCLUSIVE on issues while a transaction that read issues stays open; a concurrent index build on
// issues, which asks SHARE UPDATE EXCLUSIVE, while a transaction that holds SHARE on issues stays
// open; RunViewArmsStep, whose restatement of graph_edges asks ACCESS EXCLUSIVE on the view while
// a transaction that read it stays open; and RunTypedBlockSupertagsStep, whose read of the
// announcements asks ACCESS SHARE on server_build_announcements while a transaction that holds
// ACCESS EXCLUSIVE on it stays open. Each path is a subtest of its own, so one that fails leaves
// the others to run.
func TestTheLockReadNamesALockTheWorkWaitsForBehindAnotherSession(t *testing.T) {
	t.Parallel()
	locks := store.NewPullRequestLocks(t)
	database := locks.Store()

	t.Run("a transactional migration", func(t *testing.T) {
		altered := controlMigration(29991231235958, "alter table issues add column lock_read_control integer;\n", false)
		requireWaitNamed(t, database, `select 1 from issues limit 1`, altered.Name+" waits for AccessExclusiveLock on issues (table)",
			func() store.LockReport { return locks.Apply(t, altered) })
	})
	t.Run("a concurrent index build", func(t *testing.T) {
		built := controlMigration(29991231235959, "create index concurrently if not exists lock_read_control on issues (title);\n", true)
		requireWaitNamed(t, database, `lock table issues in share mode`, built.Name+" waits for ShareUpdateExclusiveLock on issues (table)",
			func() store.LockReport { return locks.Apply(t, built) })
	})

	locks.ApplyEach(t)
	announceBootStepKinds(t, database)
	t.Run("RunViewArmsStep", func(t *testing.T) {
		requireWaitNamed(t, database, `select 1 from graph_edges limit 1`,
			"RunViewArmsStep waits for AccessExclusiveLock on graph_edges (view)",
			func() store.LockReport { return runViewArmsStep(t, locks) })
	})
	t.Run("RunTypedBlockSupertagsStep", func(t *testing.T) {
		requireWaitNamed(t, database, `lock table server_build_announcements in access exclusive mode`,
			"RunTypedBlockSupertagsStep waits for AccessShareLock on server_build_announcements (table)",
			func() store.LockReport { return runTypedBlockSupertagsStep(t, locks) })
	})
}
