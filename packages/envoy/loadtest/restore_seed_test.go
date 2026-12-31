package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func writeRestoreTestSeed(t *testing.T) restoreTestSeed {
	t.Helper()
	ctx := context.Background()
	source := storetest.Open(t)
	writeSmallCopySource(t, source, "LINUX", 3)
	var name string
	if err := source.Pool.QueryRow(ctx, `select current_database()`).Scan(&name); err != nil {
		t.Fatal(err)
	}
	_, server := restoreTestServer(t)
	srcDSN := testdb.DatabaseURL(server, name)
	src, err := newRestoreTarget(srcDSN)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "seed.dump")
	if err := src.run(ctx, newLogger("restore-test"), "pg_dump", "--format=custom", "--file="+file); err != nil {
		t.Fatal(err)
	}
	dump, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	seed := writeRestoreTestSeedParts(t, dump)
	seed.srcDSN = srcDSN
	return seed
}

func carryRestoreTestSeed(t *testing.T, seed restoreTestSeed, dir string, parts [][]byte) {
	t.Helper()
	for i, p := range parts {
		if err := os.WriteFile(filepath.Join(dir, seed.names[i]), p, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func restoreTestSeedOptions(seed restoreTestSeed, dir string, start time.Time) restoreSeedOptions {
	return restoreSeedOptions{Manifest: seed.manifest, Issue: restoreTestSeedIssue, Dir: dir, Start: start, Jobs: 2}
}

// The seed restore loads the parts of its directory: every table holds the source's rows, the database
// records the seed as the copy's source (its dump's SHA-256, its manifest's name and its issue, the
// restore's start as the copy's build's start and the end of the replay window as its snapshot),
// and neither the parts nor the joined dump are left.
func TestTheSeedRestoreLoadsItsPartsAndRecordsTheSeed(t *testing.T) {
	t.Parallel()
	seed := writeRestoreTestSeed(t)
	target := restoreTestTarget(t)
	dir := t.TempDir()
	carryRestoreTestSeed(t, seed, dir, seed.parts)
	start := time.Now().UTC().Truncate(time.Microsecond)
	src, err := restoreSeed(t.Context(), target, restoreTestSeedOptions(seed, dir, start), newLogger("restore"))
	if err != nil {
		t.Fatalf("restoreSeed: %v", err)
	}
	wantTables := restoreTestTableDigests(t, seed.srcDSN, false)
	gotTables := restoreTestTableDigests(t, target, false)
	if len(gotTables) != len(wantTables) {
		t.Errorf("the restored database holds %d tables, the source %d", len(gotTables), len(wantTables))
	}
	for table, w := range wantTables {
		if gotTables[table] != w {
			t.Errorf("table %s: restored %q, want the source's %q", table, gotTables[table], w)
		}
	}
	ctx := context.Background()
	restored, err := store.Open(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Pool.Close()
	recorded, ok, err := readRestoreSource(ctx, restored.Pool)
	if err != nil || !ok {
		t.Fatalf("read the restore's source record: ok %t, %v", ok, err)
	}
	raw, err := os.ReadFile(seed.manifest)
	if err != nil {
		t.Fatal(err)
	}
	if recorded.Kind != copySourceSeed || recorded.SeedDumpSHA256 != sha256Hex(seed.dump) || recorded.SeedManifest != "replay-2026-10-26.json" ||
		recorded.SeedIssue != restoreTestSeedIssue || recorded.ManifestSHA256 != sha256Hex(raw) || !recorded.SnapshotTime.Equal(restoreTestSeedWindowTo) ||
		!recorded.BuildStartedAt.Equal(start) || recorded.RestoredAt == nil || recorded.DumpPrefix != "" {
		t.Errorf("the source record is %+v; want kind seed, the dump's SHA-256 %s, the manifest's name and SHA-256, the issue %s, the snapshot %s and the build's start %s",
			recorded, sha256Hex(seed.dump), restoreTestSeedIssue, restoreTestSeedWindowTo, start)
	}
	if recorded.SeedDumpSHA256 != src.SeedDumpSHA256 || !recorded.BuildStartedAt.Equal(src.BuildStartedAt) {
		t.Errorf("the recorded source %+v is not the one restoreSeed returned %+v", recorded, src)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("the restore left %v in its directory; want every part and the joined dump removed", entries)
	}
}

func restoreSeedRefusal(t *testing.T, seed restoreTestSeed, parts [][]byte, want ...string) {
	t.Helper()
	target := restoreTestTarget(t)
	dir := t.TempDir()
	carryRestoreTestSeed(t, seed, dir, parts)
	_, err := restoreSeed(context.Background(), target, restoreTestSeedOptions(seed, dir, time.Now().UTC()), newLogger("restore"))
	if err == nil {
		t.Fatal("restoreSeed loaded the seed; want a refusal")
	}
	for _, w := range want {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("the refusal %q does not say %q", err, w)
		}
	}
	if n := restoreTestPublicTables(t, target); n != 0 {
		t.Errorf("the refused restore left %d tables in the target; it must load nothing", n)
	}
}

// A carried part whose bytes differ from the manifest's SHA-256 (its last part, whose dump's table
// of contents and structure would load before its data failed) is refused, naming the part and
// both SHA-256s, before anything is loaded.
func TestTheSeedRestoreRefusesAChangedPartBeforeItLoadsAnything(t *testing.T) {
	t.Parallel()
	seed := writeRestoreTestSeed(t)
	changed := bytes.Clone(seed.parts[2])
	changed[len(changed)-1] ^= 0xff
	restoreSeedRefusal(t, seed, [][]byte{seed.parts[0], seed.parts[1], changed}, "linux-replay-seed-0114.dump.part02", sha256Hex(changed), sha256Hex(seed.parts[2]))
}

// A manifest whose seed names another dump's SHA-256 than its parts join to is refused, naming
// both, before anything is loaded.
func TestTheSeedRestoreRefusesADumpThatIsNotTheManifestsSeed(t *testing.T) {
	t.Parallel()
	seed := writeRestoreTestSeed(t)
	raw, err := os.ReadFile(seed.manifest)
	if err != nil {
		t.Fatal(err)
	}
	other := strings.Repeat("e", 64)
	if err := os.WriteFile(seed.manifest, bytes.ReplaceAll(raw, []byte(sha256Hex(seed.dump)), []byte(other)), 0o644); err != nil {
		t.Fatal(err)
	}
	restoreSeedRefusal(t, seed, seed.parts, sha256Hex(seed.dump), other, "seed.dump_sha256")
}
