package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func dumpTestDSNFile(t *testing.T, dsn string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dsn")
	if err := os.WriteFile(path, []byte(dsn+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestADumpTheCommandWritesIsOneTheRestoreLoads runs loadgen dump on a seeded database and loadgen
// restore on what it wrote. The dump's snapshot is the time the command ran and its source
// names the database, no part outside the compressed archive holds a seeded credential, as text or
// as the hex a COPY writes of bytes, and the restored database holds every table's rows, the masked
// columns by their rules.
func TestADumpTheCommandWritesIsOneTheRestoreLoads(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, source := openRestoreTestSource(t)
	dir := filepath.Join(t.TempDir(), "made", "dump")
	before := time.Now().UTC().Truncate(time.Second)
	if err := runDump([]string{"-dsn-file", dumpTestDSNFile(t, source), "-out", dir}); err != nil {
		t.Fatalf("loadgen dump: %v", err)
	}
	m, _, err := readDumpManifest(dir, "")
	if err != nil {
		t.Fatalf("read the manifest the command wrote: %v", err)
	}
	if m.snapshot.Before(before) || m.snapshot.After(time.Now()) {
		t.Errorf("the dump's snapshot is at %s, want the time the command ran, from %s", m.snapshot, before)
	}
	if name := source[strings.LastIndex(source, "/")+1:]; m.Source.Database == "" || !strings.HasPrefix(name, m.Source.Database) {
		t.Errorf("the manifest's source names database %q, want the seeded one of %s", m.Source.Database, name)
	}
	if err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := os.ReadFile(path)
		if bytes.Contains(raw, []byte(restoreTestSecret)) || bytes.Contains(raw, []byte(hex.EncodeToString([]byte(restoreTestSecret)))) {
			t.Errorf("%s holds a seeded credential", path)
		}
		if filepath.Ext(path) == ".sql" && regexp.MustCompile(`(?m)OWNER TO|^(GRANT|REVOKE) `).Match(raw) {
			t.Errorf("%s names a role of the source, which the restore's server need not have:\n%s", path, raw)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}

	target := restoreTestTarget(t)
	if err := runRestore([]string{"-dsn-file", dumpTestDSNFile(t, target), "-dump", dir, "-dump-prefix", "dumps/test/"}); err != nil {
		t.Fatalf("loadgen restore of the command's dump: %v", err)
	}
	want, got := restoreTestTableDigests(t, source, true), restoreTestTableDigests(t, target, false)
	if !maps.Equal(got, want) {
		t.Errorf("the restored database holds %v, want the source's (masked) %v", got, want)
	}
	conn, err := pgx.Connect(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	rec, ok, err := readRestoreSource(ctx, conn)
	if err != nil || !ok || !rec.SnapshotTime.Equal(m.snapshot) || rec.DumpPrefix != "dumps/test/" || rec.ManifestSHA256 == "" {
		t.Errorf("the restore recorded %+v (%t, %v), want the dump's snapshot %s, prefix and manifest hash", rec, ok, err, m.snapshot)
	}
}

// TestTheDumpRefusesADirectoryThatHoldsAnything: the refusal names the directory and leaves what it
// holds as it was, with no part beside it.
func TestTheDumpRefusesADirectoryThatHoldsAnything(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "kept"), []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := runDump([]string{"-dsn-file", dumpTestDSNFile(t, restoreTestTarget(t)), "-out", dir})
	if err == nil || !strings.Contains(err.Error(), dir) || !strings.Contains(err.Error(), "not empty") {
		t.Errorf("a dump into a directory that holds a file answered %v, want a refusal naming %s", err, dir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Errorf("the refused dump left %d entries (%v), want the one the directory held", len(entries), err)
	}
}

// TestTheDumpRefusesAValueItWouldNotMask gives the seeded database a push subscription, and then
// the passkey link of a build whose schema has that table: each is refused, naming the columns that
// hold the unmasked values, and writes no part. With both tables empty the dump is taken.
func TestTheDumpRefusesAValueItWouldNotMask(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, source := openRestoreTestSource(t)
	conn, err := pgx.Connect(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	exec := func(sql string) {
		t.Helper()
		if _, err := conn.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	dir := t.TempDir()
	refused := func(columns ...string) {
		t.Helper()
		err := writeDump(ctx, source, dumpOptions{Dir: dir, Snapshot: time.Now(), OutputDir: t.TempDir()}, newLogger("dump"))
		for _, column := range columns {
			if err == nil || !strings.Contains(err.Error(), column) {
				t.Errorf("a database that holds a value in %s answered %v, want a refusal naming it", column, err)
			}
		}
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
			t.Errorf("the refused dump wrote %d entries (%v), want none", len(entries), err)
		}
	}
	exec(`insert into push_subscriptions (endpoint, login, p256dh, auth, origin, session_generation, device_label)
		values ('https://push.invalid/1', 'confirmed@restore.invalid', 'key', 'auth', 'https://dispatch.invalid', 1, 'laptop')`)
	refused("push_subscriptions.endpoint", "push_subscriptions.auth", "push_subscriptions.p256dh")
	exec(`delete from push_subscriptions`)
	exec(`create table if not exists passkey_links (token_sha256 text)`)
	exec(`insert into passkey_links (token_sha256) values ('hash')`)
	refused("passkey_links.token_sha256")
	exec(`delete from passkey_links`)
	if err := writeDump(ctx, source, dumpOptions{Dir: dir, Snapshot: time.Now(), OutputDir: t.TempDir()}, newLogger("dump")); err != nil {
		t.Errorf("with no value left unmasked the dump answered %v, want it taken", err)
	}
}

// TestTheRestoresManifestSaysWhetherItsSourceIsASeed restores one dump as loadgen dump wrote it and
// again with its manifest's source.seed taken out, as production's writer leaves it. The copy's
// source is of kind seed in the first and dump in the second, each with the dump's snapshot, its
// prefix and its manifest's hash.
func TestTheRestoresManifestSaysWhetherItsSourceIsASeed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	start := time.Now().UTC()
	snapshot := start.Add(-time.Hour)
	dir := t.TempDir()
	_, seeded := openRestoreTestSource(t)
	if err := writeDump(ctx, seeded, dumpOptions{Dir: dir, Snapshot: snapshot, OutputDir: t.TempDir()}, newLogger("dump")); err != nil {
		t.Fatalf("writeDump: %v", err)
	}
	restore := func(want string) {
		t.Helper()
		admin, _ := restoreTestServer(t)
		target := testdb.DatabaseOn(t, admin, "", "dispatch_test_restore")
		if _, err := restoreDump(ctx, target, restoreOptions{Dir: dir, DumpPrefix: "dumps/test/", Start: start, Jobs: 2}, newLogger("restore")); err != nil {
			t.Fatalf("restoreDump: %v", err)
		}
		restored, err := store.Open(ctx, target)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(restored.Pool.Close)
		raw, err := os.ReadFile(filepath.Join(dir, restoreManifestFile))
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(raw)
		src, err := readCopySource(ctx, restored, newStoreTestCopyTarget(t, restored), time.Time{}, time.Time{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if src.Kind != want || !src.SnapshotTime.Equal(snapshot) || !src.BuildStartedAt.Equal(start) ||
			src.DumpPrefix != "dumps/test/" || src.ManifestSHA256 != hex.EncodeToString(sum[:]) {
			t.Errorf("the copy's source is %+v, want kind %s with the dump's snapshot %s, prefix and manifest hash", src, want, snapshot)
		}
	}
	restore(copySourceSeed)
	manifest := readRestoreTestManifest(t, dir)
	delete(manifest["source"].(map[string]any), "seed")
	writeRestoreTestManifest(t, dir, manifest)
	restore(copySourceDump)
}

func recordRestoreTestSource(t *testing.T, dsn string, src copySource) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if err := writeRestoreSource(ctx, conn, src); err != nil {
		t.Fatal(err)
	}
}

// restoreTestScrubIdentity is what a scrub of this program with no private project records of itself.
func restoreTestScrubIdentity(t *testing.T) copyScrubIdentity {
	t.Helper()
	identity, err := copyOptions{PrivateProjects: []string{}}.scrubIdentity()
	if err != nil {
		t.Fatal(err)
	}
	return identity
}

func restoreTestCopyObject(t *testing.T) map[string]any {
	t.Helper()
	identity := restoreTestScrubIdentity(t)
	return map[string]any{"copy_id": "copy-test", "rules": identity.Rules, "seed": identity.Seed, "private_projects": identity.PrivateProjects,
		"image_migrated": false, "write_display_trees": false, "file_search": copyFileSearchAll,
		"scrub_finished_at": "2026-01-01T00:00:00.000000Z", "title_checked_at": "2026-01-01T00:00:00.000000Z"}
}

// recordScrubbedCopy writes the records of a finished scrub and its title check, of a copy that a
// restore of a dump of production loaded.
func recordScrubbedCopy(t *testing.T, database *store.Store, dsn string, snapshot time.Time, rec copyRecord, identity copyScrubIdentity) {
	t.Helper()
	ctx := context.Background()
	recordRestoreTestSource(t, dsn, copySource{Kind: copySourceDump, SnapshotTime: snapshot, BuildStartedAt: snapshot})
	progress := copyProgress{pool: database.Pool, copyID: rec.CopyID}
	raw, err := json.Marshal(identity)
	if err != nil {
		t.Fatal(err)
	}
	titles := copyTitleCheck{progress: progress}
	for _, err := range []error{
		progress.ensure(ctx),
		progress.mark(ctx, database.Pool, copyStepCensus, "", 0, &rec),
		progress.markRaw(ctx, database.Pool, copyStepScrubRules, "", 0, raw),
		progress.mark(ctx, database.Pool, copyStepScrub, "", 0, nil),
		progress.mark(ctx, database.Pool, copyStepScrubStatistics, "", 0, nil),
		titles.record(ctx, database.Pool, &copyTitleCheckResult{Held: []copyTitleHeld{}, Accepted: []copyTitleHeld{}}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
}

// copyProgressTimes is when each step of the database's copies ended.
func copyProgressTimes(t *testing.T, database *store.Store) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select concat_ws(' ', step, table_name, replica, 'of', copy_id), done_at::text from public.loadtest_copy_progress`)
	if err != nil {
		t.Fatal(err)
	}
	times := map[string]string{}
	var step, done string
	if _, err := pgx.ForEachRow(rows, []any{&step, &done}, func() error {
		times[step] = done
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return times
}

// copyStepEnd is when a step of the database's one copy ended, as a manifest writes it.
func copyStepEnd(t *testing.T, database *store.Store, step string) string {
	t.Helper()
	var ended time.Time
	if err := database.Pool.QueryRow(context.Background(), `select done_at from public.loadtest_copy_progress where step = $1 and table_name = ''`, step).Scan(&ended); err != nil {
		t.Fatal(err)
	}
	return ended.UTC().Format("2006-01-02T15:04:05.000000Z")
}

// copyProgressBesideSource is every row of the copies' progress without the source in a census, which a
// restore renews.
func copyProgressBesideSource(t *testing.T, database *store.Store) string {
	t.Helper()
	var rows string
	if err := database.Pool.QueryRow(context.Background(), `select string_agg(concat_ws(' ', copy_id, step, table_name, replica, done_at,
		case when step = $1 then record - 'source'::text else record end), E'\n' order by copy_id, step, table_name, replica) from public.loadtest_copy_progress`, copyStepCensus).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

// TestADumpOfAScrubbedCopyIsRestoredAndOnlyMultiplied restores a dump of production, scrubs it with
// -scrub-only, dumps the scrubbed copy and restores that dump 30 hours after production's snapshot.
// The command refuses the copy until its title check is recorded, and the second restore refuses the
// dump until -accept-dump names its snapshot. A restore that is given the hash of the second dump's
// manifest refuses production's dump. The restored database holds the copy's rows and progress. Its
// source record names production's snapshot and dump, the second restore's start and exception, and
// the second dump. A copy of it then keeps each step of the scrub, takes its multiple without naming
// the exception again, writes that source into copy.json, and is complete.
func TestADumpOfAScrubbedCopyIsRestoredAndOnlyMultiplied(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	production := writeRestoreTestDump(t, time.Now())
	snapshot := time.Now().UTC().Truncate(time.Microsecond)
	manifest := readRestoreTestManifest(t, production.dir)
	manifest["snapshot_time"] = snapshot.Format(time.RFC3339Nano)
	writeRestoreTestManifest(t, production.dir, manifest)
	admin, _ := restoreTestServer(t)
	restore := func(opts restoreOptions) (*store.Store, string, copySource) {
		t.Helper()
		target := testdb.DatabaseOn(t, admin, "", "dispatch_test_restore")
		opts.Jobs = 2
		src, err := restoreDump(ctx, target, opts, newLogger("restore"))
		if err != nil {
			t.Fatalf("restore %s: %v", opts.DumpPrefix, err)
		}
		restored, err := store.Open(ctx, target)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(restored.Pool.Close)
		return restored, target, src
	}
	copyOf := func(database *store.Store, opts copyOptions) *copyRecord {
		t.Helper()
		opts.PrivateProjects, opts.PublicProjects = []string{}, publicProjectsFile(t, time.Now(), "RST")
		opts.SkipMigrate = true
		opts.Probe = ownServerProbe{pgCopyProbe{pool: database.Pool}, nil}
		rec, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts)
		if err != nil {
			t.Fatalf("the copy with -scrub-only %t and -multiple %d: %v", opts.ScrubOnly, opts.Multiple, err)
		}
		return rec
	}
	sourceOf := func(database *store.Store) copySource {
		t.Helper()
		src, ok, err := readRestoreSource(ctx, database.Pool)
		if err != nil || !ok {
			t.Fatalf("read the source record: %t, %v", ok, err)
		}
		return src
	}

	scrubbed, scrubbedDSN, _ := restore(restoreOptions{Dir: production.dir, DumpPrefix: "dumps/production/", Start: snapshot.Add(10 * time.Hour)})
	first := copyOf(scrubbed, copyOptions{ScrubOnly: true, OutDir: t.TempDir()})
	if _, err := scrubbed.Pool.Exec(ctx, `delete from public.loadtest_copy_progress where step = $1`, copyStepTitleCheck); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	args := []string{"-of-copy", "-dsn-file", dumpTestDSNFile(t, scrubbedDSN), "-out", dir}
	if err := runDump(args); err == nil || !strings.Contains(err.Error(), "title check of copy "+first.CopyID+" is not recorded") {
		t.Fatalf("the dump of a scrubbed copy with no title check recorded answered %v, want a refusal naming the check", err)
	}
	titles := copyTitleCheck{progress: copyProgress{pool: scrubbed.Pool, copyID: first.CopyID}}
	if err := titles.record(ctx, scrubbed.Pool, &copyTitleCheckResult{Held: []copyTitleHeld{}, Accepted: []copyTitleHeld{}}); err != nil {
		t.Fatal(err)
	}
	if err := runDump(args); err != nil {
		t.Fatalf("loadgen dump -of-copy: %v", err)
	}
	m, raw, err := readDumpManifest(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	identity := restoreTestScrubIdentity(t)
	object := map[string]any{"copy_id": first.CopyID, "rules": identity.Rules, "seed": identity.Seed, "private_projects": identity.PrivateProjects,
		"image_migrated": false, "write_display_trees": false, "file_search": first.FileSearch,
		"scrub_finished_at": copyStepEnd(t, scrubbed, copyStepScrubStatistics), "title_checked_at": copyStepEnd(t, scrubbed, copyStepTitleCheck)}
	if written := readRestoreTestManifest(t, dir)["source"].(map[string]any)["copy"]; !reflect.DeepEqual(written, object) {
		t.Errorf("the manifest's source.copy is %v, want each value of the copy's records written out, %v", written, object)
	}
	if m.Source.Seed || m.SnapshotTime != snapshot.Format(time.RFC3339Nano) || !m.started.After(snapshot) || !strings.Contains(m.Release.Image, "scrubbed copy") {
		t.Errorf("the manifest is %+v, want no seed, production's snapshot at %s and a start of its own", m, snapshot.Format(time.RFC3339Nano))
	}

	sum := sha256.Sum256(raw)
	again := restoreOptions{Dir: dir, DumpPrefix: "dumps/scrubbed/", Start: snapshot.Add(30 * time.Hour), ManifestSHA256: hex.EncodeToString(sum[:])}
	unscrubbed := restoreOptions{Dir: production.dir, DumpPrefix: "dumps/production/", Start: snapshot.Add(10 * time.Hour), ManifestSHA256: again.ManifestSHA256}
	empty := restoreTestTarget(t)
	for _, refused := range []struct {
		what, want string
		opts       restoreOptions
	}{
		{"production's dump with the hash of the scrubbed copy's", "-manifest-sha256 names " + again.ManifestSHA256, unscrubbed},
		{"the scrubbed copy's dump 30 hours after the snapshot, with no exception named", "is 30h0m0s before the copy's build started", again},
	} {
		if _, err := restoreDump(ctx, empty, refused.opts, newLogger("restore")); err == nil || !strings.Contains(err.Error(), refused.want) {
			t.Errorf("the restore of %s answered %v, want a refusal with %q", refused.what, err, refused.want)
		}
		if n := restoreTestPublicTables(t, empty); n != 0 {
			t.Fatalf("the refused restore of %s left %d tables, want none", refused.what, n)
		}
	}

	again.Accept = &acceptedDump{SnapshotTime: snapshot, Reason: "the scrubbed copy serves for a month"}
	restored, restoredDSN, src := restore(again)
	want, got := restoreTestTableDigests(t, scrubbedDSN, false), restoreTestTableDigests(t, restoredDSN, false)
	delete(want, "loadtest_copy_progress")
	delete(got, "loadtest_copy_progress")
	if !maps.Equal(got, want) {
		t.Errorf("the restored database holds %v, want the scrubbed copy's %v", got, want)
	}
	if got, want := copyProgressBesideSource(t, restored), copyProgressBesideSource(t, scrubbed); got != want {
		t.Errorf("the restored copy's progress, its source left out, is\n%s\nwant the scrubbed copy's\n%s", got, want)
	}
	source, kept := sourceOf(scrubbed), sourceOf(restored)
	if kept.RestoredAt == nil || !kept.RestoredAt.After(m.started) {
		t.Errorf("the source record's restored_at is %v, want the second restore's, after its dump began at %s", kept.RestoredAt, m.started)
	}
	source.ScrubbedDump = &scrubbedDump{DumpPrefix: again.DumpPrefix, ManifestSHA256: again.ManifestSHA256, DumpedAt: m.started, FirstBuildStartedAt: source.BuildStartedAt}
	source.BuildStartedAt, source.RestoredAt = again.Start, kept.RestoredAt
	source.AcceptedDump = &acceptedDump{SnapshotTime: snapshot, AgeHours: 30, Reason: again.Accept.Reason}
	if !reflect.DeepEqual(kept, source) {
		t.Errorf("the source record is %+v after the second restore, want %+v", kept, source)
	}

	if line, err := restoredLine(src); err != nil || !strings.Contains(line, "the scrubbed copy "+first.CopyID+", made with image_migrated false") || strings.Contains(line, "-image-migrated") {
		t.Errorf("the restore ends with %q (%v), want the copy named with image_migrated false and without that flag", line, err)
	}

	before := copyProgressTimes(t, restored)
	outDir := t.TempDir()
	rec := copyOf(restored, copyOptions{Multiple: 2, OutDir: outDir})
	if rec.CopyID != first.CopyID || rec.Multiple != 2 || rec.ScrubStartedAt == nil || !rec.ScrubStartedAt.Equal(first.StartedAt) {
		t.Errorf("the multiplied copy is %s at multiple %d with its scrub started at %v, want %s at 2 with the scrub of %s", rec.CopyID, rec.Multiple, rec.ScrubStartedAt, first.CopyID, first.StartedAt)
	}
	if written, err := readCopyRecordFile(outDir); err != nil || !reflect.DeepEqual(written.Source, source) {
		t.Errorf("copy.json (%+v, %v) does not name the second restore's source, %+v", written, err, source)
	}
	after := copyProgressTimes(t, restored)
	for step, done := range before {
		if after[step] != done {
			t.Errorf("the step %s ended at %q after the multiply, want %q as the dump carried it", step, after[step], done)
		}
	}
	for step := range after {
		if _, carried := before[step]; !carried && strings.HasPrefix(step, copyStepScrub) {
			t.Errorf("the multiply ran the scrub's step %s", step)
		}
	}
	if err := checkCopyComplete(ctx, restored, rec.CopyID, nil); err != nil {
		t.Errorf("-check-complete of the multiplied copy: %v", err)
	}
}

// TestADumpOfACopyRefusesADatabaseThatIsNoScrubbedCopy brings one database step by step from a seed to
// a scrubbed copy with its title check recorded. Each state before that is refused by its reason with
// nothing written, as is one that has its multiple or holds a second copy, and the last is dumped into
// a zstd archive with the microseconds of its source's snapshot. Without -of-copy, the restored dump of
// production is refused too.
func TestADumpOfACopyRefusesADatabaseThatIsNoScrubbedCopy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, dsn := openRestoreTestSource(t)
	snapshot := time.Now().Add(-time.Hour).UTC().Truncate(time.Second).Add(123456 * time.Microsecond)
	dir := t.TempDir()
	dump := func(ofCopy bool) error {
		return writeDump(ctx, dsn, dumpOptions{Dir: dir, Snapshot: time.Now(), OfCopy: ofCopy, OutputDir: t.TempDir()}, newLogger("dump"))
	}
	refusedAs := func(ofCopy bool, what, want string) {
		t.Helper()
		if err := dump(ofCopy); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s answered %v, want a refusal with %q", what, err, want)
		}
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
			t.Fatalf("the refused dump of %s wrote %d entries (%v), want none", what, len(entries), err)
		}
	}
	refused := func(what, want string) {
		t.Helper()
		refusedAs(true, what, want)
	}
	progress := copyProgress{pool: database.Pool, copyID: scrubOnlyCopyID(snapshot)}
	mark := func(p copyProgress, step, table string, replica int, rec *copyRecord) {
		t.Helper()
		if err := p.mark(ctx, database.Pool, step, table, replica, rec); err != nil {
			t.Fatal(err)
		}
	}
	forget := func(where string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `delete from public.loadtest_copy_progress where `+where); err != nil {
			t.Fatal(err)
		}
	}
	titles := copyTitleCheck{progress: progress}
	held := []copyTitleHeld{{Column: "comments.body", Rows: 2}}
	checked := func(accepted []copyTitleHeld) {
		t.Helper()
		if err := titles.record(ctx, database.Pool, &copyTitleCheckResult{Held: held, Accepted: accepted}); err != nil {
			t.Fatal(err)
		}
	}

	refused("a database that no restore loaded", "no restore recorded its source")
	recordRestoreTestSource(t, dsn, copySource{Kind: copySourceSeed, SnapshotTime: snapshot, BuildStartedAt: snapshot})
	refused("a restored seed", "of kind seed")
	recordRestoreTestSource(t, dsn, copySource{Kind: copySourceDump, SnapshotTime: snapshot, BuildStartedAt: snapshot})
	refused("a restored dump that no copy began on", "no copy began in this database")
	refusedAs(false, "a restored dump of production, dumped without -of-copy", "without -of-copy the dump would call it a seed")
	if err := progress.ensure(ctx); err != nil {
		t.Fatal(err)
	}
	census := copyRecord{CopyID: progress.copyID}
	mark(progress, copyStepCensus, "", 0, &census)
	mark(progress, copyStepScrub, "", 0, nil)
	refused("a copy whose scrub has not ended", "the scrub of copy "+progress.copyID+" is not finished")
	mark(progress, copyStepScrubStatistics, "", 0, nil)
	refused("a scrubbed copy with no title check recorded", "the title check of copy "+progress.copyID+" is not recorded")
	checked([]copyTitleHeld{})
	refused("a copy whose title check found titles", "found production's titles in comments.body")
	checked(held)
	end := func(step, shift string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `update public.loadtest_copy_progress set done_at = done_at + $2::interval where step = $1`, step, shift); err != nil {
			t.Fatal(err)
		}
	}
	refused("a scrubbed copy that records no rules", "lack rules, seed, private_projects, file_search, so")
	census.FileSearch = copyFileSearchAll
	mark(progress, copyStepCensus, "", 0, &census)
	identity := map[string]any{"rules": "the rules", "seed": "the seed", "private_projects": "the projects"}
	rules := func(record map[string]any) {
		t.Helper()
		raw, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		if err := progress.markRaw(ctx, database.Pool, copyStepScrubRules, "", 0, raw); err != nil {
			t.Fatal(err)
		}
	}
	for field := range identity {
		lacking := maps.Clone(identity)
		lacking[field] = nil
		rules(lacking)
		refused("a scrubbed copy whose "+field+" is null", "lack "+field+", so")
		delete(lacking, field)
		rules(lacking)
		refused("a scrubbed copy whose "+field+" is missing", "lack "+field+", so")
	}
	rules(identity)
	census.CopyID = ""
	mark(progress, copyStepCensus, "", 0, &census)
	refused("a scrubbed copy whose census has no copy id", "lack copy_id, so")
	census.CopyID = progress.copyID
	mark(progress, copyStepCensus, "", 0, &census)

	end(copyStepTitleCheck, "1 hour")
	refused("a copy whose title check ends after the dump begins", "is after the dump's start")
	end(copyStepTitleCheck, "-1 hour")

	for _, step := range []string{copyStepShift, copyStepReplicate} {
		mark(progress, step, "issues", 1, nil)
		refused("a copy with a row of the step "+step, "already has its multiple")
		forget(`table_name = 'issues'`)
	}
	census.Multiple = 2
	mark(progress, copyStepCensus, "", 0, &census)
	refused("a copy that took its multiple and has no row of the multiply yet", "already has its multiple")
	census.Multiple = 0
	mark(progress, copyStepCensus, "", 0, &census)
	mark(copyProgress{pool: database.Pool, copyID: "another"}, copyStepCensus, "", 0, &copyRecord{CopyID: "another"})
	refused("a database with two copies", "the progress of 2 copies (another, "+progress.copyID+")")
	forget(`copy_id = 'another'`)

	if err := dump(true); err != nil {
		t.Fatalf("the scrubbed copy with its title check recorded: %v", err)
	}
	m, _, err := readDumpManifest(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	want := dumpCopy{CopyID: progress.copyID, copyScrubIdentity: copyScrubIdentity{Rules: "the rules", Seed: "the seed", PrivateProjects: "the projects"}, FileSearch: copyFileSearchAll,
		ScrubFinishedAt: copyStepEnd(t, database, copyStepScrubStatistics), TitleCheckedAt: copyStepEnd(t, database, copyStepTitleCheck)}
	if m.Source.Copy == nil || *m.Source.Copy != want || m.Source.Seed || m.SnapshotTime != snapshot.Format(time.RFC3339Nano) {
		t.Errorf("the manifest names the source %+v (%+v) and the snapshot %s, want the copy %+v and %s", m.Source, m.Source.Copy, m.SnapshotTime, want, snapshot.Format(time.RFC3339Nano))
	}
	list, err := exec.CommandContext(ctx, "pg_restore", "--list", filepath.Join(dir, dumpArchivePart)).Output()
	if err != nil || !bytes.Contains(list, []byte("Compression: zstd")) {
		t.Errorf("pg_restore lists the archive as %.400s (%v), want its compression zstd", list, err)
	}
}

// TestTheRestoreRefusesACopysDumpWhoseRecordsAreNotTheManifests restores dumps whose manifest says that
// their source is a scrubbed copy: one that carries no source record, one that carries a seed's, one
// whose record has a snapshot a microsecond from the manifest's, one whose copy differs from the
// manifest's in every value, and one whose census stands under another copy id than it names. Each is
// refused by its reason, and the record that came stays as it was.
func TestTheRestoreRefusesACopysDumpWhoseRecordsAreNotTheManifests(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	snapshot := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
	own := restoreTestScrubIdentity(t)
	for name, tc := range map[string]struct {
		kind, rules, underID string
		change               func(manifest map[string]any)
		want                 []string
	}{
		"no source record": {want: []string{"the dump carried no source record"}},
		"a seed's record":  {kind: copySourceSeed, want: []string{`of kind "seed"`}},
		"another snapshot": {kind: copySourceDump, rules: own.Rules, change: func(manifest map[string]any) {
			manifest["snapshot_time"] = snapshot.Add(time.Microsecond).Format(time.RFC3339Nano)
		}, want: []string{"has the snapshot at " + snapshot.Format(time.RFC3339Nano)}},
		"another copy": {kind: copySourceDump, rules: "the rules of another build", change: func(manifest map[string]any) {
			manifest["source"].(map[string]any)["copy"] = map[string]any{"copy_id": "another", "rules": own.Rules, "seed": "another", "private_projects": "another",
				"image_migrated": true, "write_display_trees": true, "file_search": copyFileSearchOff,
				"scrub_finished_at": "2026-01-01T00:00:00.000000Z", "title_checked_at": "2026-01-01T00:00:00.000000Z"}
		}, want: []string{`copy_id "another"`, `rules "` + own.Rules + `", and the records say "the rules of another build"`, `seed "another"`, `private_projects "another"`,
			`image_migrated "true"`, `write_display_trees "true"`, `file_search "off"`, `scrub_finished_at "2026-01-01`, `title_checked_at "2026-01-01`}},
		"a census under another id": {kind: copySourceDump, rules: own.Rules, underID: "another", want: []string{"holds 0 censuses under the id copy-test, not one"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database, source := openRestoreTestSource(t)
			ofCopy := tc.kind == copySourceDump
			if ofCopy {
				recordScrubbedCopy(t, database, source, snapshot, copyRecord{CopyID: "copy-test", FileSearch: copyFileSearchAll},
					copyScrubIdentity{Rules: tc.rules, Seed: own.Seed, PrivateProjects: own.PrivateProjects})
			} else if tc.kind != "" {
				recordRestoreTestSource(t, source, copySource{Kind: tc.kind, SnapshotTime: snapshot, BuildStartedAt: snapshot})
			}
			if tc.underID != "" {
				if _, err := database.Pool.Exec(ctx, `update public.loadtest_copy_progress set copy_id = $1`, tc.underID); err != nil {
					t.Fatal(err)
				}
			}
			dir := t.TempDir()
			if err := writeDump(ctx, source, dumpOptions{Dir: dir, Snapshot: snapshot, OfCopy: ofCopy, OutputDir: t.TempDir()}, newLogger("dump")); err != nil {
				t.Fatal(err)
			}
			manifest := readRestoreTestManifest(t, dir)
			if !ofCopy {
				from := manifest["source"].(map[string]any)
				delete(from, "seed")
				from["copy"] = restoreTestCopyObject(t)
			}
			if tc.change != nil {
				tc.change(manifest)
			}
			writeRestoreTestManifest(t, dir, manifest)
			target := restoreTestTarget(t)
			_, err := restoreDump(ctx, target, restoreOptions{Dir: dir, DumpPrefix: "dumps/scrubbed/", Start: time.Now().UTC(), Jobs: 2}, newLogger("restore"))
			for _, want := range tc.want {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("the restore answered %v, want a refusal with %q", err, want)
				}
			}
			conn, err := pgx.Connect(ctx, target)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = conn.Close(ctx) }()
			src, recorded, err := readRestoreSource(ctx, conn)
			if err != nil || recorded != (tc.kind != "") || src.ScrubbedDump != nil || recorded && !src.BuildStartedAt.Equal(snapshot) {
				t.Errorf("the refused restore left the source record %+v (%t, %v), want the one the dump carried", src, recorded, err)
			}
		})
	}
}

// TestTheRestoreRefusesACopysManifestBeforeItLoadsAnything: a copy that other rules than this program's
// scrubbed, a source.copy that lacks a value, holds it null or empty, holds a time that is none or a
// title check from after the dump began, one that is no object, and a source that is a seed as well.
func TestTheRestoreRefusesACopysManifestBeforeItLoadsAnything(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change func(from, object map[string]any)
		want   string
	}{
		"other rules": {func(_, object map[string]any) { object["rules"] = "the rules of another build" }, "was scrubbed by the rules the rules of another build, and this program's rules are"},
		"no values": {func(_, object map[string]any) {
			delete(object, "copy_id")
			object["rules"], object["seed"], object["private_projects"] = nil, "", " "
			delete(object, "file_search")
		}, "source.copy lacks copy_id, rules, seed, private_projects, file_search,"},
		"no title check":                {func(_, object map[string]any) { delete(object, "title_checked_at") }, "source.copy lacks title_checked_at,"},
		"no scrub's end":                {func(_, object map[string]any) { delete(object, "scrub_finished_at") }, "source.copy lacks scrub_finished_at,"},
		"a scrub's end that is no time": {func(_, object map[string]any) { object["scrub_finished_at"] = "yesterday" }, `scrub_finished_at "yesterday" is not an RFC 3339 time`},
		"a title check that is no time": {func(_, object map[string]any) { object["title_checked_at"] = "yesterday" }, `title_checked_at "yesterday" is not an RFC 3339 time`},
		"a title check after the dump":  {func(_, object map[string]any) { object["title_checked_at"] = "9999-01-01T00:00:00.000000Z" }, "title_checked_at 9999-01-01T00:00:00.000000Z is after the dump's start"},
		"no object":                     {func(from, _ map[string]any) { from["copy"] = true }, "does not decode as a dump manifest"},
		"and a seed":                    {func(from, _ map[string]any) { from["seed"] = true }, "is a seed (source.seed) and a scrubbed copy (source.copy)"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			restoreRefusal(t, restoreRecentSnapshot(), time.Now().UTC(), func(_ string, manifest map[string]any) {
				from, object := manifest["source"].(map[string]any), restoreTestCopyObject(t)
				from["copy"] = object
				tc.change(from, object)
			}, tc.want)
		})
	}
}

// TestTheRestoreRefusesAnotherManifestThanTheOneNamed: -manifest-sha256 with another hash refuses a dump
// that would load, naming both hashes, and one that is no hash, or empty, is refused as a flag. Each
// leaves the database empty.
func TestTheRestoreRefusesAnotherManifestThanTheOneNamed(t *testing.T) {
	t.Parallel()
	dump := writeRestoreTestDump(t, restoreRecentSnapshot())
	raw, err := os.ReadFile(filepath.Join(dump.dir, restoreManifestFile))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	own, other := hex.EncodeToString(sum[:]), strings.Repeat("0", 64)
	target := restoreTestTarget(t)
	for given, wants := range map[string][]string{
		other:     {"has SHA-256 " + own, "-manifest-sha256 names " + other},
		own + "0": {"want 64 lower-case hex digits"},
		"":        {"want 64 lower-case hex digits"},
	} {
		err := runRestore([]string{"-dsn-file", dumpTestDSNFile(t, target), "-dump", dump.dir, "-dump-prefix", "dumps/test/", "-manifest-sha256", given})
		for _, want := range wants {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("the restore with -manifest-sha256 %q answered %v, want a refusal with %q", given, err, want)
			}
		}
		if n := restoreTestPublicTables(t, target); n != 0 {
			t.Fatalf("the restore with -manifest-sha256 %q left %d tables, want none", given, n)
		}
	}
}

// TestTheRestoreEndsWithTheModesOfAScrubbedCopy: the dump of a copy that an image migrated is restored
// as any other, and the restore's last line names that mode and gives the flags to go on with. The copy
// was itself restored from a scrubbed copy's dump under an exception. This restore needs none, so its
// record holds none, and it still names the start of the first restore of all.
func TestTheRestoreEndsWithTheModesOfAScrubbedCopy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	snapshot := restoreRecentSnapshot()
	database, source := openRestoreTestSource(t)
	recordScrubbedCopy(t, database, source, snapshot, copyRecord{CopyID: "copy-test", ImageMigrated: true, WriteDisplayTrees: true, FileSearch: copyFileSearchOff}, restoreTestScrubIdentity(t))
	first := snapshot.Truncate(time.Microsecond).Add(time.Minute)
	recordRestoreTestSource(t, source, copySource{Kind: copySourceDump, SnapshotTime: snapshot, BuildStartedAt: first.Add(time.Minute),
		AcceptedDump: &acceptedDump{SnapshotTime: snapshot, Reason: "an earlier restore"}, ScrubbedDump: &scrubbedDump{FirstBuildStartedAt: first}})
	dir := t.TempDir()
	if err := writeDump(ctx, source, dumpOptions{Dir: dir, OfCopy: true, OutputDir: t.TempDir()}, newLogger("dump")); err != nil {
		t.Fatal(err)
	}
	src, err := restoreDump(ctx, restoreTestTarget(t), restoreOptions{Dir: dir, DumpPrefix: "dumps/scrubbed/", Start: time.Now().UTC(), Jobs: 2}, newLogger("restore"))
	if err != nil {
		t.Fatal(err)
	}
	if src.AcceptedDump != nil || src.ScrubbedDump == nil || !src.ScrubbedDump.FirstBuildStartedAt.Equal(first) {
		t.Errorf("the restore recorded %+v with the scrubbed dump %+v, want no exception and the first build's start %s", src, src.ScrubbedDump, first)
	}
	line, err := restoredLine(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"made with image_migrated true", "-copy-id copy-test -multiple N -file-search off -image-migrated -write-display-trees;"} {
		if !strings.Contains(line, want) {
			t.Errorf("the restore ends with %q, want it to say %q", line, want)
		}
	}
}
