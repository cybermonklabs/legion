package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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
// restore on what it wrote, staged. The dump's snapshot is the time the command ran and its source
// names the database, no part outside the compressed archive holds a seeded credential, as text or
// as the hex a COPY writes of bytes, and the restored database holds every table's rows, the masked
// columns by their rules.
func TestADumpTheCommandWritesIsOneTheRestoreLoads(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	source := seedRestoreTestSource(t)
	dir := filepath.Join(t.TempDir(), "made", "dump")
	before := time.Now().UTC().Truncate(time.Second)
	if err := runDump([]string{"-dsn-file", dumpTestDSNFile(t, source), "-out", dir}); err != nil {
		t.Fatalf("loadgen dump: %v", err)
	}
	m, _, err := readDumpManifest(dir)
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
	if err := runRestore([]string{"-dsn-file", dumpTestDSNFile(t, target), "-dump", dir, "-dump-prefix", "dumps/test/", "-stage", t.TempDir()}); err != nil {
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
	source := seedRestoreTestSource(t)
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
		err := writeDump(ctx, source, dir, time.Now(), newLogger("dump"))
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
	if err := writeDump(ctx, source, dir, time.Now(), newLogger("dump")); err != nil {
		t.Errorf("with no value left unmasked the dump answered %v, want it taken", err)
	}
}

// TestTheRestoresManifestSaysWhetherItsSourceIsASeed restores one dump as loadgen dump wrote it and
// again with its manifest's source.seed taken out, as production's writer leaves it. The copy's
// source is of kind seed in the first and dump in the second, each with the dump's snapshot, its
// prefix and its manifest's hash, and a record a restore wrote before the field, which names its
// kind alone, reads as a dump.
func TestTheRestoresManifestSaysWhetherItsSourceIsASeed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	start := time.Now().UTC()
	snapshot := start.Add(-time.Hour)
	dir := t.TempDir()
	if err := writeDump(ctx, seedRestoreTestSource(t), dir, snapshot, newLogger("dump")); err != nil {
		t.Fatalf("writeDump: %v", err)
	}
	sourceOf := func(restored *store.Store) copySource {
		t.Helper()
		src, err := readCopySource(ctx, restored, newStoreTestCopyTarget(t, restored), time.Time{}, time.Time{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return src
	}
	restore := func(want string) *store.Store {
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
		if src := sourceOf(restored); src.Kind != want || !src.SnapshotTime.Equal(snapshot) || !src.BuildStartedAt.Equal(start) ||
			src.DumpPrefix != "dumps/test/" || src.ManifestSHA256 != hex.EncodeToString(sum[:]) {
			t.Errorf("the copy's source is %+v, want kind %s with the dump's snapshot %s, prefix and manifest hash", src, want, snapshot)
		}
		return restored
	}
	restored := restore(copySourceSeed)
	if _, err := restored.Pool.Exec(ctx, `update loadtest_restore.source set record = '{"kind": "dump", "snapshot_time": "2026-12-19T03:00:00Z",
		"build_started_at": "2026-12-19T10:00:00Z", "dump_prefix": "dumps/before/", "manifest_sha256": "abcd", "stages": []}'`); err != nil {
		t.Fatal(err)
	}
	if src := sourceOf(restored); src.Kind != copySourceDump || src.DumpPrefix != "dumps/before/" {
		t.Errorf("a record from before the field reads as %+v, want a dump", src)
	}
	manifest := readRestoreTestManifest(t, dir)
	delete(manifest["source"].(map[string]any), "seed")
	writeRestoreTestManifest(t, dir, manifest)
	restore(copySourceDump)
}

// TestAnOldDumpIsTakenByItsNamedSnapshotAloneThroughToTheReport restores and copies a dump whose
// snapshot is 61.5 hours before the restore's start. The restore and the copy each refuse it with
// no exception and with one that names another snapshot, and take it with one that names its own;
// the restore's record and copy.json then hold its true age, its snapshot and the reason, and the
// judge reads that copy.json's age as an accepted exception, where the same copy with no exception
// fails.
func TestAnOldDumpIsTakenByItsNamedSnapshotAloneThroughToTheReport(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const age = 61*time.Hour + 30*time.Minute
	const reason = "the small copy proves the steps | not the numbers"
	start := time.Now().UTC().Truncate(time.Second)
	snapshot := start.Add(-age)
	dump := writeRestoreTestDump(t, snapshot)
	admin, _ := restoreTestServer(t)
	target := testdb.DatabaseOn(t, admin, "", "dispatch_test_restore")
	named := &acceptedDump{SnapshotTime: snapshot, Reason: reason}
	other := &acceptedDump{SnapshotTime: snapshot.Add(time.Second), Reason: reason}
	restore := func(accept *acceptedDump) (restoreRecord, error) {
		return restoreDump(ctx, target, restoreOptions{Dir: dump.dir, DumpPrefix: "dumps/test/", Start: start, Jobs: 2, Accept: accept}, newLogger("restore"))
	}
	for name, accept := range map[string]*acceptedDump{"no exception": nil, "an exception for another snapshot": other} {
		if _, err := restore(accept); err == nil || !strings.Contains(err.Error(), "-accept-dump") || !strings.Contains(err.Error(), snapshot.Format(time.RFC3339)) {
			t.Fatalf("the restore of a dump 61.5 hours old with %s answered %v, want a refusal naming -accept-dump and the dump's snapshot", name, err)
		}
	}
	if n := restoreTestPublicTables(t, target); n != 0 {
		t.Fatalf("the refused restores left %d tables, want none", n)
	}
	holds := func(what string, got *acceptedDump) {
		t.Helper()
		if got == nil || got.AgeHours != 61.5 || !got.SnapshotTime.Equal(snapshot) || got.Reason != reason {
			t.Errorf("%s records the exception %+v, want 61.5 hours, the snapshot at %s and the reason", what, got, snapshot)
		}
	}
	if _, err := restore(named); err != nil {
		t.Fatalf("the restore with the dump's own snapshot named: %v", err)
	}
	restored, err := store.Open(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Pool.Close()
	rec, _, err := readRestoreSource(ctx, restored.Pool)
	if err != nil {
		t.Fatal(err)
	}
	holds("the restore", rec.AcceptedDump)

	out := t.TempDir()
	copyWith := func(accept *acceptedDump) error {
		_, err := copyDatabase(ctx, newStoreTestCopyTarget(t, restored), copyOptions{CopyID: "aged", Multiple: 1, PrivateProjects: []string{}, PublicProjects: publicProjectsFile(t, time.Now(), "RST"), SkipMigrate: true, OutDir: out, Accept: accept})
		return err
	}
	for name, accept := range map[string]*acceptedDump{"no exception": nil, "an exception for another snapshot": other} {
		if err := copyWith(accept); err == nil || !strings.Contains(err.Error(), "-accept-dump") {
			t.Fatalf("the copy of a dump 61.5 hours old with %s answered %v, want a refusal naming -accept-dump", name, err)
		}
	}
	if err := copyWith(named); err != nil {
		t.Fatalf("the copy with the dump's own snapshot named: %v", err)
	}

	facts, err := readStepCopyFacts(out)
	if err != nil {
		t.Fatal(err)
	}
	holds("copy.json", facts.AcceptedDump)
	line := func() measure {
		lines := loadMeasures(judgeInput{Copy: facts, Load: &loadFacts{RunStart: start}, Floors: floorsTenfold})
		return lines[slices.IndexFunc(lines, func(m measure) bool { return m.ID == measureCopySnapshotToBuild })]
	}
	if m := line(); m.State != measureAcceptedException || m.Value == nil || *m.Value != 61.5 || !strings.Contains(m.Reason, reason) {
		t.Errorf("the judge reads the copy's dump as %+v, want an accepted exception of 61.5 h with its reason", m)
	}
	facts.AcceptedDump = nil
	if m := line(); m.State != measureFail || m.Value == nil || *m.Value != 61.5 {
		t.Errorf("with no exception the judge reads the copy's dump as %+v, want a fail at 61.5 h", m)
	}
}
