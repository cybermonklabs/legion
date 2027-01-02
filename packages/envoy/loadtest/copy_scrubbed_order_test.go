package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// TestAPaidCopyAndItsCloneGoOnFromOneScrubbedDump makes a copy in prepare's order for a scrubbed copy's
// dump: a restore of production's dump is scrubbed and dumped, that dump is restored ten days after
// production's snapshot under a named exception, the restored database is cloned, and the copy takes the
// multiple 2 and its clone the multiple 1, at one time and under the one copy_id that the dump holds, each
// with its search fill. Both are complete, the copy has as many rows in each table as one that is scrubbed
// and multiplied from production's dump in one run, and the judge reads from its copy.json the age of ten
// days with the exception, and an id that names this restore.
func TestAPaidCopyAndItsCloneGoOnFromOneScrubbedDump(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const reason = "the month's one dump"
	production := writeRestoreTestDump(t, time.Now())
	snapshot := time.Now().UTC().Truncate(time.Microsecond)
	manifest := readRestoreTestManifest(t, production.dir)
	manifest["snapshot_time"] = snapshot.Format(time.RFC3339Nano)
	writeRestoreTestManifest(t, production.dir, manifest)
	admin, _ := restoreTestServer(t)
	public := publicProjectsFile(t, time.Now(), "RST")
	restore := func(opts restoreOptions) (*store.Store, string) {
		t.Helper()
		dsn := testdb.DatabaseOn(t, admin, "", "dispatch_test_restore")
		opts.Jobs = 2
		if _, err := restoreDump(ctx, dsn, opts, newLogger("restore")); err != nil {
			t.Fatalf("restore %s: %v", opts.DumpPrefix, err)
		}
		restored, err := store.Open(ctx, dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(restored.Pool.Close)
		return restored, dsn
	}
	imageMigrated := func() (*store.Store, string) {
		t.Helper()
		database, dsn := restore(restoreOptions{Dir: production.dir, DumpPrefix: "dumps/production/", Start: snapshot.Add(2 * time.Hour)})
		ledgers, err := supportedCopyLedgers()
		if err != nil {
			t.Fatal(err)
		}
		batch := &pgx.Batch{}
		batch.Queue(`truncate public.schema_migrations`)
		for _, m := range ledgers[0].Migrations {
			batch.Queue(`insert into public.schema_migrations (version, name, checksum) values ($1, $2, $3)`, m.Version, m.Name, m.Checksum)
		}
		if err := database.Pool.SendBatch(ctx, batch).Close(); err != nil {
			t.Fatal(err)
		}
		return database, dsn
	}
	copyOf := func(database *store.Store, opts copyOptions) (*copyRecord, error) {
		opts.PrivateProjects, opts.PublicProjects = []string{}, public
		opts.SkipMigrate, opts.ImageMigrated, opts.AfterCopyFills = true, true, []string{"search_items"}
		opts.Probe = ownServerProbe{pgCopyProbe{pool: database.Pool}, nil}
		return copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts)
	}
	multiplied := func(database *store.Store, multiple int, out string) (string, error) {
		rec, err := copyOf(database, copyOptions{Multiple: multiple, OutDir: out})
		if err != nil {
			return "", err
		}
		if err := runCopySearchFill(ctx, database, copyOptions{CopyID: rec.CopyID}, out); err != nil {
			return "", err
		}
		return rec.CopyID, checkCopyComplete(ctx, database, rec.CopyID, nil)
	}

	scrubbed, scrubbedDSN := imageMigrated()
	first, err := copyOf(scrubbed, copyOptions{ScrubOnly: true, OutDir: t.TempDir()})
	if err != nil {
		t.Fatalf("the scrub: %v", err)
	}
	dir := t.TempDir()
	if err := runDump([]string{"-of-copy", "-dsn-file", credentialFileAt(t, "dsn", scrubbedDSN), "-out", dir}); err != nil {
		t.Fatalf("the dump of the scrubbed copy: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, restoreManifestFile))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)

	own := snapshot.Add(240 * time.Hour)
	paid, _ := restore(restoreOptions{Dir: dir, DumpPrefix: "scrubbed-1", Start: own, ManifestSHA256: hex.EncodeToString(sum[:]), Accept: &acceptedDump{SnapshotTime: snapshot, Reason: reason}})
	clone := storetest.Twin(t, paid)
	today, _ := imageMigrated()
	paidOut, cloneOut, todayOut := t.TempDir(), t.TempDir(), t.TempDir()
	runs, _ := errgroup.WithContext(ctx)
	for _, run := range []struct {
		database *store.Store
		multiple int
		out      string
	}{{paid, 2, paidOut}, {clone, 1, cloneOut}} {
		runs.Go(func() error {
			id, err := multiplied(run.database, run.multiple, run.out)
			if err != nil {
				return fmt.Errorf("the second run at multiple %d: %w", run.multiple, err)
			}
			if id != first.CopyID {
				t.Errorf("the second run at multiple %d went on with the copy %q, want %s", run.multiple, id, first.CopyID)
			}
			return nil
		})
	}
	runs.Go(func() error {
		if _, err := multiplied(today, 2, todayOut); err != nil {
			return fmt.Errorf("the copy made from production's dump in one run: %w", err)
		}
		return nil
	})
	if err := runs.Wait(); err != nil {
		t.Fatalf("the second runs on the copy and on its clone, and the copy they are compared with: %v", err)
	}

	meta, err := loadCopyTableMeta(ctx, today.Pool)
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range slices.Sorted(maps.Keys(meta)) {
		if slices.Contains(copyOwnTables, table) {
			continue
		}
		if got, want := countTable(t, ctx, paid.Pool, table), countTable(t, ctx, today.Pool, table); got != want {
			t.Errorf("the copy from the scrubbed dump holds %d rows of %s, want the %d of the copy from production's dump", got, table, want)
		}
	}

	for out, multiple := range map[string]int{paidOut: 2, cloneOut: 1} {
		facts, err := readStepCopyFacts(out)
		if err != nil {
			t.Fatal(err)
		}
		if want := first.CopyID + "@" + own.Format(time.RFC3339Nano); facts.CopyID != want || facts.Multiple != multiple {
			t.Errorf("the judge calls the copy %s at multiple %d, want %s at %d", facts.CopyID, facts.Multiple, want, multiple)
		}
		if hours, times := snapshotToBuildHours(facts); hours == nil || *hours != 240 {
			t.Errorf("the judge does not read the copy as 240 h old at the start of its own restore, but %s", times)
		}
		if m := acceptDumpAge(measure{State: measureFail}, facts); m.State != measureAcceptedException || !strings.Contains(m.Reason, reason) {
			t.Errorf("the judge takes that age as %+v, want an accepted exception for %q", m, reason)
		}
	}
}

// TestASecondRunTakesOnlyTheMigrationsThatAListNames applies a made-up migration to a copy after its scrub.
// The second run names it and refuses before it writes anything, and it goes through to a complete copy once
// a list of loadgen's holds the migration. The test sets those lists, so it runs beside no other.
func TestASecondRunTakesOnlyTheMigrationsThatAListNames(t *testing.T) {
	database, _ := openRestoreTestSource(t)
	ledgers, err := supportedCopyLedgers()
	if err != nil {
		t.Fatal(err)
	}
	c := copyCase{t, database, copyOptions{CopyID: "made-up-migration", RecoveryPoint: time.Now().UTC().Truncate(time.Microsecond), PrivateProjects: []string{},
		SkipMigrate: true, ImageMigrated: true, AfterCopyFills: []string{"search_items"}, OutDir: t.TempDir()}}
	insert := func(m copySchemaMigration) {
		c.exec(`insert into public.schema_migrations (version, name, checksum) values ($1, $2, $3)`, m.Version, m.Name, m.Checksum)
	}
	c.exec(`truncate public.schema_migrations`)
	for _, m := range ledgers[0].Migrations {
		insert(m)
	}
	c.mustRun(0)

	added := copySchemaMigration{Version: 20991231000000, Name: "made_up", Checksum: "made-up"}
	c.exec(`create index issues_made_up on public.issues (created_at)`)
	insert(added)
	const progress = `select string_agg(p::text, e'\n' order by step, table_name, replica) from public.loadtest_copy_progress p`
	always := time.Now().Add(1000 * time.Hour)
	rows, steps := rowsBeforeStart(t, database, always), c.read(progress)
	if _, err := c.run(2); err == nil || !strings.Contains(err.Error(), "unexpected migration 20991231000000 made_up") {
		t.Fatalf("the second run over a migration that no list names ended with %v, want a refusal that names it", err)
	}
	if got := c.read(progress); got != steps {
		t.Errorf("the refused run changed the copy's records to\n%s\nfrom\n%s", got, steps)
	}
	for table, got := range rowsBeforeStart(t, database, always) {
		if got != rows[table] {
			t.Errorf("the refused run changed the rows of %s", table)
		}
	}

	embedded := supportedCopyLedgers
	t.Cleanup(func() { supportedCopyLedgers = embedded })
	supportedCopyLedgers = func() ([]copyMigrationLedger, error) {
		return append(slices.Clone(ledgers), copyMigrationLedger{ServerCommit: "made-up", Migrations: append(slices.Clone(ledgers[0].Migrations), added)}), nil
	}
	rec := c.mustRun(2)
	if err := runCopySearchFill(t.Context(), database, copyOptions{CopyID: rec.CopyID}, c.opts.OutDir); err != nil {
		t.Fatal(err)
	}
	if err := checkCopyComplete(t.Context(), database, rec.CopyID, nil); err != nil {
		t.Errorf("the copy over a migration that a list names is not complete: %v", err)
	}
	if rec.CopyID != c.opts.CopyID || rec.Multiple != 2 {
		t.Errorf("the second run made the copy %s at multiple %d, want %s at 2", rec.CopyID, rec.Multiple, c.opts.CopyID)
	}
}
