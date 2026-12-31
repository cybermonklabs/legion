package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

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
	if err := runDump([]string{"-dsn-file", credentialFileAt(t, "dsn", source), "-out", dir}); err != nil {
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
	if err := runRestore([]string{"-dsn-file", credentialFileAt(t, "dsn", target), "-dump", dir, "-dump-prefix", "dumps/test/"}); err != nil {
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
	err := runDump([]string{"-dsn-file", credentialFileAt(t, "dsn", restoreTestTarget(t)), "-out", dir})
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
// prefix and its manifest's hash. The first takes no accepted projects, and is refused with them before
// it loads anything.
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
		src, err := readCopySource(ctx, restored, newStoreTestCopyTarget(t, restored), time.Time{}, time.Time{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if src.Kind != want || !src.SnapshotTime.Equal(snapshot) || !src.BuildStartedAt.Equal(start) ||
			src.DumpPrefix != "dumps/test/" || src.ManifestSHA256 != sha256Hex(raw) {
			t.Errorf("the copy's source is %+v, want kind %s with the dump's snapshot %s, prefix and manifest hash", src, want, snapshot)
		}
	}
	empty := restoreTestTarget(t)
	if _, err := restoreDump(ctx, empty, restoreOptions{Dir: dir, DumpPrefix: "dumps/test/", Start: start, Jobs: 2,
		AcceptPrivate: &acceptedPrivateProjects{Listed: 1, Reason: "a test", keys: []string{"RST"}}}, newLogger("restore")); err == nil || !strings.Contains(err.Error(), "whose projects are made up") {
		t.Errorf("the restore of a seed's dump with -accept-private-projects answered %v, want it refused", err)
	}
	if n := restoreTestPublicTables(t, empty); n != 0 {
		t.Errorf("the refused restore left %d tables, want none", n)
	}
	restore(copySourceSeed)
	manifest := readRestoreTestManifest(t, dir)
	delete(manifest["source"].(map[string]any), "seed")
	writeRestoreTestManifest(t, dir, manifest)
	restore(copySourceDump)
}

// TestTheRestoreTakesOnlyTheManifestThatItsFlagNames: with -dump, -dump-manifest-sha256 with another hash
// refuses a dump that would load, naming both hashes, and one that is no hash, or empty, is refused as a
// flag. Each leaves the database empty, and the dump's own hash then loads it. A seed's restore refuses
// the flag.
func TestTheRestoreTakesOnlyTheManifestThatItsFlagNames(t *testing.T) {
	t.Parallel()
	dump := writeRestoreTestDump(t, restoreRecentSnapshot())
	raw, err := os.ReadFile(filepath.Join(dump.dir, restoreManifestFile))
	if err != nil {
		t.Fatal(err)
	}
	own, other := sha256Hex(raw), strings.Repeat("0", 64)
	target := restoreTestTarget(t)
	restore := func(hash string) error {
		return runRestore([]string{"-dsn-file", credentialFileAt(t, "dsn", target), "-dump", dump.dir, "-dump-prefix", "dumps/test/", "-dump-manifest-sha256", hash})
	}
	for given, wants := range map[string][]string{
		other:     {"has SHA-256 " + own, "-dump-manifest-sha256 names " + other},
		own + "0": {"64 lower-case hex digits"},
		"":        {"64 lower-case hex digits"},
	} {
		err := restore(given)
		for _, want := range wants {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("the restore with -dump-manifest-sha256 %q answered %v, want a refusal with %q", given, err, want)
			}
		}
		if n := restoreTestPublicTables(t, target); n != 0 {
			t.Fatalf("the restore with -dump-manifest-sha256 %q left %d tables, want none", given, n)
		}
	}
	if err := restore(own); err != nil {
		t.Errorf("the restore with the hash of the dump's own manifest: %v", err)
	}
	if err := runRestore([]string{"-seed-manifest", "seed.json", "-dump-manifest-sha256", own}); err == nil || !strings.Contains(err.Error(), "-dump-manifest-sha256 goes with -dump or -dump-bucket") {
		t.Errorf("a seed's restore with -dump-manifest-sha256 answered %v, want it refused", err)
	}
}
