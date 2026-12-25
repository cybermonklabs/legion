package store

// A revert of INFRA-9244 and this build's boot after one: the revert's one forward migration, whose
// text is the three partitioning migrations' down files in a rollback's order, beside the three up
// files a revert keeps; the boot's refusal over a plain text_trees whose partitioning versions are
// recorded; the command that refusal prints; and a later redeploy of the revert.
// text_trees_partitioned_migration_test.go holds the helpers both files use.

import (
	"context"
	"io/fs"
	"math"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/pgmigrate/pgmigratetest"
)

// revertVersion is the version these tests give a revert's one forward migration: one above the
// newest migration of this build's set, as a real revert's must be, since a migration that sorts at
// or below the newest one on main is refused before it lands.
func revertVersion(t *testing.T) int {
	t.Helper()
	entries, err := fs.ReadDir(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	newest := 0
	for _, entry := range entries {
		digits, _, _ := strings.Cut(entry.Name(), "_")
		version, err := strconv.Atoi(digits)
		if err != nil {
			t.Fatalf("%s: %v", entry.Name(), err)
		}
		newest = max(newest, version)
	}
	return newest + 1
}

// revertFile is the path, in a migration set, of a revert's one forward migration.
func revertFile(t *testing.T) string {
	t.Helper()
	return "migrations/" + strconv.Itoa(revertVersion(t)) + "_text_trees_unpartitioned.up.sql"
}

// revertMigration is the text of a revert's one forward migration: the three partitioning
// migrations' down files in a rollback's order, M3's, M2's and M1's, with nothing between them.
func revertMigration(t *testing.T) string {
	t.Helper()
	return strings.Join(textTreesRollback(t), "")
}

// revertSet is the migration set of a build that reverts INFRA-9244: every migration of this
// build, the three partitioning migrations' up files among them, since pgmigrate's edit check
// refuses a head that lacks a version its base holds, and the revert's one forward migration
// (revertMigration) at revertFile, above every one of them.
func revertSet(t *testing.T) fstest.MapFS {
	t.Helper()
	revert := migrationsThrough(t, math.MaxInt)
	revert[revertFile(t)] = &fstest.MapFile{Data: []byte(revertMigration(t))}
	return revert
}

// revertRecorded reports whether schema_migrations records the revert's forward migration.
func revertRecorded(t *testing.T, store *Store) bool {
	t.Helper()
	var recorded bool
	if err := store.Pool.QueryRow(context.Background(), `select exists(select from schema_migrations where version = $1)`, revertVersion(t)).Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	return recorded
}

// The rollback shipped as a revert's one forward migration: the revert build's set keeps the three
// partitioning files and adds one migration, above every other, whose text is their down files in a
// rollback's order. The runner finds the three partitioning versions recorded, runs the rollback -
// its first lock among it - and records it; text_trees is the plain table again with no CHECK and
// the three versions stay recorded, so a later boot of a build that holds them does not partition
// the table behind the revert's back.
func TestTheRollbackRunsAsOneForwardMigrationOfARevert(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	insertTextTrees(t, store, 0, 2, "seed")
	if err := EnsureTextTreePartition(ctx, store.Pool, 12); err != nil {
		t.Fatalf("make the partition of version 12: %v", err)
	}
	if err := store.migrate(ctx, revertSet(t)); err != nil {
		t.Fatalf("migrate the revert build's set: %v", err)
	}
	if kind, recorded := textTreesKind(t, store), revertRecorded(t, store); kind != "r" || !recorded {
		t.Errorf("after the revert build's migrations text_trees is of kind %q and its rollback is recorded %t, want the plain table r and recorded", kind, recorded)
	}
	if definition, _, held := textTreesLegacyCheck(t, store); held {
		t.Errorf("after the revert text_trees still holds M1's CHECK %q", definition)
	}
	if recorded := partitioningVersionsRecorded(t, store); len(recorded) != 3 {
		t.Errorf("after the revert build's migrations schema_migrations records %v of the partitioning migrations' versions, want all three", recorded)
	}
	if got := countAtVersion(t, store, 0); got != 2 {
		t.Errorf("a read at version 0 after the revert answers %d rows, want the 2 the legacy table kept", got)
	}
	if others := textTreeTablesBesides(t, store); len(others) != 0 {
		t.Errorf("after the revert the tables %v are left, want none", others)
	}
}

// pgmigrate applies a transactional migration's text and records its version in one transaction
// (Store.applyMigrationOnce), so a revert's one forward migration takes back all of the rollback or
// none of it. Here its text fails after the three down files' (a division by zero appended to it):
// text_trees stays partitioned, with its legacy partition attached, M1's CHECK on it and its rows,
// and the revert's version is not recorded. The control is the same rollback shipped as three
// forward migrations, one a file, with the failure appended to the last: the runner commits the
// first two, and text_trees is left plain with M1's CHECK, a rollback taken back in part.
func TestARevertsOneForwardMigrationThatFailsTakesBackNoneOfTheRollback(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const failure = "select 1 / 0;\n"
	store := openTestStore(t)
	insertTextTrees(t, store, 0, 2, "seed")
	revert := revertSet(t)
	revert[revertFile(t)] = &fstest.MapFile{Data: []byte(revertMigration(t) + failure)}
	if err := store.migrate(ctx, revert); !ReadSQLState(err).Is(pgerrcode.DivisionByZero) {
		t.Fatalf("the revert's one forward migration, failing after its three parts, answered %v, want the division by zero (22012)", err)
	}
	if kind := textTreesKind(t, store); kind != "p" {
		t.Errorf("after the failed revert text_trees is of kind %q, want the partitioned parent p", kind)
	}
	if legacy := partitionNamed(t, store, "text_trees_legacy"); legacy.DetachPending {
		t.Errorf("after the failed revert the legacy partition is %+v, want it attached", legacy)
	}
	if got := countAtVersion(t, store, 0); got != 2 {
		t.Errorf("a read at version 0 after the failed revert answers %d rows, want 2", got)
	}
	if revertRecorded(t, store) {
		t.Error("schema_migrations records the failed revert's version")
	}

	control := openTestStore(t)
	insertTextTrees(t, control, 0, 2, "seed")
	three := migrationsThrough(t, math.MaxInt)
	for i, name := range []string{"text_trees_unpartitioned", "text_trees_legacy_unvalidated", "text_trees_legacy_unchecked"} {
		text := textTreesDownFile(t, textTreesDownFiles[i])
		if i == len(textTreesDownFiles)-1 {
			text += failure
		}
		three["migrations/"+strconv.Itoa(revertVersion(t)+i)+"_"+name+".up.sql"] = &fstest.MapFile{Data: []byte(text)}
	}
	if err := control.migrate(ctx, three); !ReadSQLState(err).Is(pgerrcode.DivisionByZero) {
		t.Fatalf("control: the rollback as three forward migrations, the last failing, answered %v, want the division by zero (22012)", err)
	}
	definition, _, held := textTreesLegacyCheck(t, control)
	if kind := textTreesKind(t, control); kind != "r" || !held {
		t.Errorf("control: after three forward migrations whose last failed text_trees is of kind %q and holds M1's CHECK %t (%q), want the plain table r with the CHECK, a rollback taken back in part", kind, held, definition)
	}
}

// pgmigrate's first lock covers a revert's one forward migration as it covers every migration of
// the set. Applied after the whole set on an empty database through
// pgmigratetest.CheckFirstLocksAgainstLocks, every table it locks in a mode an autovacuum blocks -
// text_trees and text_trees_legacy, which it detaches, drops and renames - is one the first lock
// takes SHARE UPDATE EXCLUSIVE on before its statements run, its DO blocks read too, so none of its
// statements waits behind a routine autovacuum. The control is a migration whose lock the patterns
// cannot read, a table name passed to format: the same check refuses it.
func TestTheFirstLockOfARevertsForwardMigrationTakesEachTableItLocks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	set := revertSet(t)
	conn := connectForTest(t, ctx, openEmptyTestStore(t))
	if err := pgmigratetest.CheckFirstLocksAgainstLocks(ctx, conn, set, "migrations"); err != nil {
		t.Fatalf("the first-lock check over the whole set and the revert's forward migration: %v", err)
	}
	var kind string
	if err := conn.QueryRow(ctx, `select relkind::text from pg_class where oid = 'public.text_trees'::regclass`).Scan(&kind); err != nil || kind != "r" {
		t.Fatalf("control: after the check applied the revert's forward migration text_trees is of kind %q (%v), want the plain table r", kind, err)
	}
	hidden := auditTwoMigrations(t, `create table text_trees (version integer not null)`,
		`do $$ begin execute format('lock table %I in access exclusive mode', 'text_trees'); end $$;`)
	if hidden == nil || !strings.Contains(hidden.Error(), "text_trees") {
		t.Errorf("control: the first-lock check over a lock of text_trees the patterns cannot read answered %v, want a refusal naming text_trees", hidden)
	}
}

// A revert's forward migration ran, and then a process of this build boots - a pod recreated during
// the revert's roll, or a rollback of the revert. Its migrations run nothing, the three versions
// being recorded, so text_trees stays the plain table the revert serves, and its boot's check
// refuses that state, naming it and printing the command after which this build's next migrations
// partition the table again.
// The revert build, booting again, still stores at a version no partition would cover.
func TestABootOfThisBuildAfterARevertRefusesAndLeavesTheRevertServing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	if err := CheckTextTreesPartitioned(ctx, store.Pool, ""); err != nil {
		t.Fatalf("control: the boot's check refuses a database this build migrated: %v", err)
	}
	revert := revertSet(t)
	if err := store.migrate(ctx, revert); err != nil {
		t.Fatalf("migrate the revert build's set: %v", err)
	}

	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate this build's set after the revert: %v", err)
	}
	if kind := textTreesKind(t, store); kind != "r" {
		t.Errorf("text_trees is of kind %q after this build's migrations, want the plain table r the revert left", kind)
	}
	err := CheckTextTreesPartitioned(ctx, store.Pool, "")
	if err == nil || !strings.Contains(err.Error(), TextTreesRecoveryCommand) {
		t.Errorf("the boot's check after a revert answered %v, want a refusal naming the state and printing %q", err, TextTreesRecoveryCommand)
	} else {
		// The state the refusal names, outside the command, which names the versions too.
		stated := strings.Replace(err.Error(), TextTreesRecoveryCommand, "", 1)
		for _, version := range []int{textTreesLegacyCheckVersion, textTreesLegacyValidateVersion, textTreesPartitionedVersion} {
			if !strings.Contains(stated, strconv.Itoa(version)) {
				t.Errorf("the boot's refusal names the state without version %d: %v", version, err)
			}
		}
	}

	if err := store.migrate(ctx, revert); err != nil {
		t.Fatalf("migrate the revert build's set again: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, `insert into text_trees (sum, mode, version, tree) values (sha256('revert again'), 0, 11, '\x7b7d')`); err != nil {
		t.Errorf("the revert build's store at version 11 failed: %v", err)
	}
}

// A rollback that took back only part of the partitioning - M3's down file alone, as a revert
// shipped as several forward migrations leaves where its boot commits the first and stops, or as an
// operator who ran one file leaves; or M3's and then M2's - leaves text_trees plain with M1's
// CHECK. This build's boot refuses that state, and the command its refusal prints, read from the
// refusal as an operator reads it and run as psql -1 runs it, takes back the rest and deletes the
// three versions: the next boot's migrations partition text_trees again, its check passes, and its
// ensure and a store at its version land in a partition. The control ran all three down files, the
// state a whole revert leaves. The refusal names where the files are and the database's URL, and
// says the command is only to start this build, never while a revert build is deployed.
func TestTheRefusalAfterAPartRollbackPrintsACommandAfterWhichTheNextBootPartitions(t *testing.T) {
	t.Parallel()
	const commit = "0123456789abcdef0123456789abcdef01234567"
	for _, row := range []struct {
		name  string
		ran   []string
		check bool
	}{
		{"M3's down file alone", textTreesDownFiles[:1], true},
		{"M3's then M2's down files", textTreesDownFiles[:2], true},
		{"control: all three down files", textTreesDownFiles, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			store := openTestStore(t)
			insertTextTrees(t, store, 0, 2, "seed")
			for _, name := range row.ran {
				if err := runInOneTransaction(t, store, textTreesDownFile(t, name)); err != nil {
					t.Fatalf("run %s: %v", name, err)
				}
			}
			if definition, _, held := textTreesLegacyCheck(t, store); held != row.check {
				t.Fatalf("control: after %v text_trees holds M1's CHECK %t (%q), want %t", row.ran, held, definition, row.check)
			}

			refusal := CheckTextTreesPartitioned(ctx, store.Pool, commit)
			if refusal == nil {
				t.Fatal("the boot's check passed a plain text_trees whose partitioning versions are recorded, want a refusal")
			}
			message := refusal.Error()
			for _, part := range []string{"github.com/cybermonklabs/legion", commit, "packages/envoy/internal/dispatch/store/migrations", "DATABASE_URL",
				"only to start this build", "never while a revert build is deployed"} {
				if !strings.Contains(message, part) {
					t.Errorf("the refusal does not name %q: %s", part, message)
				}
			}
			_, command, found := strings.Cut(message, "psql ")
			if !found {
				t.Fatalf("the refusal prints no psql command to run: %s", message)
			}
			statements, _ := psqlStatements(t, command)
			if err := runInOneTransaction(t, store, statements...); err != nil {
				t.Fatalf("run the command the refusal prints: %v", err)
			}

			if err := store.Migrate(ctx); err != nil {
				t.Fatalf("the next boot's migrations after the refusal's command answered %v", err)
			}
			if err := CheckTextTreesPartitioned(ctx, store.Pool, commit); err != nil {
				t.Fatalf("the next boot's check refuses again: %v", err)
			}
			if kind := textTreesKind(t, store); kind != "p" {
				t.Fatalf("text_trees is of kind %q after the next boot's migrations, want the partitioned parent p", kind)
			}
			if err := EnsureTextTreePartition(ctx, store.Pool, 12); err != nil {
				t.Fatalf("the next boot's ensure of version 12: %v", err)
			}
			if err := InsertTextTrees(ctx, store.Pool, 12, func(ctx context.Context) error {
				_, err := store.Pool.Exec(ctx, `insert into text_trees (sum, mode, version, tree) values (sha256('after the recovery'), 0, 12, '\x7b7d')`)
				return err
			}); err != nil {
				t.Fatalf("store at version 12 after the recovery: %v", err)
			}
			var table string
			if err := store.Pool.QueryRow(ctx, `select tableoid::regclass::text from text_trees where version = 12`).Scan(&table); err != nil || table != "text_trees_v12" {
				t.Errorf("the row of version 12 landed in %q (%v), want text_trees_v12", table, err)
			}
			if got := countAtVersion(t, store, 0); got != 2 {
				t.Errorf("a read at version 0 answers %d rows after the recovery, want the 2 the legacy table kept", got)
			}
		})
	}
}

// A real revert keeps the three partitioning migrations' up files beside its forward migration:
// pgmigrate.CheckEdits, which CI's edit check runs over Dispatch's store under StatementRule with
// both sets read by pgmigrate.Load, refuses a head that lacks a version its base holds ("keep the
// file"). With this build's set as the base and revertSet as the head it refuses nothing. The
// control is a head that leaves out M1's files, up and down, which it refuses. A baseline covers
// M1, and Load refuses a set without a file a baseline covers, so the control compares both sets
// without their baselines (pgmigrate.WithoutBaselines).
func TestTheEditCheckAcceptsTheRevertsSet(t *testing.T) {
	t.Parallel()
	base, err := pgmigrate.Load(migrationsThrough(t, math.MaxInt), "migrations")
	if err != nil {
		t.Fatalf("load this build's set: %v", err)
	}
	head, err := pgmigrate.Load(revertSet(t), "migrations")
	if err != nil {
		t.Fatalf("load the revert's set: %v", err)
	}
	check := pgmigrate.CheckEdits("dispatch", pgmigrate.StatementRule, base, head)
	for _, refusal := range check.Refusals {
		t.Errorf("the edit check refuses the revert's set: %v", refusal)
	}
	if check.Compared == 0 || check.Unchanged != check.Compared {
		t.Errorf("control: the edit check compared %d of this build's files and found %d unchanged, want every one compared and unchanged", check.Compared, check.Unchanged)
	}

	controlBase, err := pgmigrate.Load(pgmigrate.WithoutBaselines(migrationsThrough(t, math.MaxInt), "migrations"), "migrations")
	if err != nil {
		t.Fatalf("control: load this build's set without its baselines: %v", err)
	}
	dropped := revertSet(t)
	delete(dropped, "migrations/20261221081300_text_trees_legacy_check.up.sql")
	delete(dropped, "migrations/20261221081300_text_trees_legacy_check.down.sql")
	short, err := pgmigrate.Load(pgmigrate.WithoutBaselines(dropped, "migrations"), "migrations")
	if err != nil {
		t.Fatalf("control: load the set without M1's files: %v", err)
	}
	refused := pgmigrate.CheckEdits("dispatch", pgmigrate.StatementRule, controlBase, short).Refusals
	if len(refused) != 1 || !strings.Contains(refused[0].Error(), "keep the file") {
		t.Errorf("control: the edit check over a head without M1's up file answered %v, want one refusal saying to keep the file", refused)
	}
}

// After this build rolls forward from a revert, a later redeploy of the revert runs the three down
// files without the recovery's delete. This build partitions text_trees; the revert's set runs its
// forward migration, so the table is plain; rolling forward, the recovery command (the down files
// and the delete) and this build's migrations partition it again. To deploy the revert again, its
// three down files run by hand without the delete: the table is plain, and the revert's migrations
// run nothing, the three partitioning versions and the revert's own all recorded. The control runs
// the three down files with the delete, the whole recovery command: the revert's migrations then
// run its three up files again and partition text_trees under the revert, which is why the delete
// is only for starting a build that holds those migrations.
func TestARedeployOfTheRevertRunsTheDownFilesWithoutTheDelete(t *testing.T) {
	t.Parallel()
	recovery, _ := psqlStatements(t, strings.TrimPrefix(TextTreesRecoveryCommand, "psql "))
	rolledForward := func(t *testing.T) *Store {
		t.Helper()
		ctx := context.Background()
		store := openTestStore(t)
		insertTextTrees(t, store, 0, 2, "seed")
		if err := store.migrate(ctx, revertSet(t)); err != nil {
			t.Fatalf("migrate the revert's set: %v", err)
		}
		if kind, recorded := textTreesKind(t, store), revertRecorded(t, store); kind != "r" || !recorded {
			t.Fatalf("after the revert text_trees is of kind %q and the revert is recorded %t, want the plain table r and recorded", kind, recorded)
		}
		if err := runInOneTransaction(t, store, recovery...); err != nil {
			t.Fatalf("run the recovery command to roll forward: %v", err)
		}
		if err := store.Migrate(ctx); err != nil {
			t.Fatalf("this build's migrations after the recovery: %v", err)
		}
		if kind := textTreesKind(t, store); kind != "p" {
			t.Fatalf("after rolling forward text_trees is of kind %q, want the partitioned parent p", kind)
		}
		return store
	}
	t.Run("without the delete", func(t *testing.T) {
		t.Parallel()
		store := rolledForward(t)
		if err := runTextTreesRollback(t, store); err != nil {
			t.Fatalf("run the three down files without the delete: %v", err)
		}
		if err := store.migrate(context.Background(), revertSet(t)); err != nil {
			t.Fatalf("migrate the revert's set again: %v", err)
		}
		if kind := textTreesKind(t, store); kind != "r" {
			t.Errorf("after the redeploy text_trees is of kind %q, want the plain table r", kind)
		}
		if recorded, revert := partitioningVersionsRecorded(t, store), revertRecorded(t, store); len(recorded) != 3 || !revert {
			t.Errorf("after the redeploy schema_migrations records %v of the partitioning versions and the revert %t, want all three and the revert", recorded, revert)
		}
		if definition, _, held := textTreesLegacyCheck(t, store); held {
			t.Errorf("after the redeploy text_trees still holds M1's CHECK %q", definition)
		}
	})
	t.Run("control: with the delete", func(t *testing.T) {
		t.Parallel()
		store := rolledForward(t)
		if err := runInOneTransaction(t, store, recovery...); err != nil {
			t.Fatalf("run the recovery command, with its delete: %v", err)
		}
		if err := store.migrate(context.Background(), revertSet(t)); err != nil {
			t.Fatalf("migrate the revert's set after the delete: %v", err)
		}
		if kind := textTreesKind(t, store); kind != "p" {
			t.Errorf("control: after the delete the revert's migrations leave text_trees of kind %q, want the partitioned parent p: its up files run again", kind)
		}
	})
}
