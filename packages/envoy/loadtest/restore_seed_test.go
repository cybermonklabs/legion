package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// restoreTestSeedIssue is the issue whose file artifacts a test seed's parts are.
const restoreTestSeedIssue = "EXAMPLE-639"

// restoreTestSeedWindowTo is the end of a test manifest's replay window, the seed's snapshot.
var restoreTestSeedWindowTo = time.Date(2026, 10, 26, 23, 34, 0, 0, time.UTC)

// restoreTestSeed is a seed the seed restore reads: the replay manifest at manifest naming the
// dump's parts in order, and the source database the dump was taken from.
type restoreTestSeed struct {
	manifest string
	names    []string
	parts    [][]byte
	dump     []byte
	srcDSN   string
}

// writeRestoreTestSeedParts cuts dump's bytes into three parts of unequal size and writes a schema 1
// replay manifest whose seed names them in order, each a file artifact of restoreTestSeedIssue,
// with the dump's SHA-256.
func writeRestoreTestSeedParts(t *testing.T, dump []byte) restoreTestSeed {
	t.Helper()
	cuts := []int{len(dump) / 5, len(dump) / 2}
	seed := restoreTestSeed{parts: [][]byte{dump[:cuts[0]], dump[cuts[0]:cuts[1]], dump[cuts[1]:]}, dump: dump}
	var listed []map[string]any
	for i, p := range seed.parts {
		name := "linux-replay-seed-0114.dump.part0" + string(rune('0'+i))
		seed.names = append(seed.names, name)
		listed = append(listed, map[string]any{"file": name, "slug": strings.ReplaceAll(name, ".", "-"), "version": 1, "bytes": len(p), "sha256": sha256Hex(p)})
	}
	manifest := map[string]any{
		"schema":  1,
		"project": "LINUX",
		"window":  map[string]any{"from": restoreTestSeedWindowTo.Add(-39 * time.Minute).Format(time.RFC3339), "to": restoreTestSeedWindowTo.Format(time.RFC3339)},
		"seed":    map[string]any{"dump_sha256": sha256Hex(dump), "bytes": len(dump), "migration": 114, "parts": listed},
		"bundle":  map[string]any{"tar_zst_sha256": strings.Repeat("b", 64), "parts": []any{}},
	}
	seed.manifest = filepath.Join(t.TempDir(), "replay-2026-10-26.json")
	b, err := json.Marshal(manifest)
	if err == nil {
		err = os.WriteFile(seed.manifest, b, 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}
	return seed
}

// writeRestoreTestSeed seeds a migrated source database, dumps it whole with pg_dump -Fc, as
// replay-seed's dump is taken, and cuts the dump into parts (writeRestoreTestSeedParts).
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

// carryRestoreTestSeed writes parts into dir under the seed's part names, as the carrier leaves
// them, then the marker the carrier writes last.
func carryRestoreTestSeed(t *testing.T, seed restoreTestSeed, dir string, parts [][]byte) {
	t.Helper()
	for i, p := range parts {
		if err := os.WriteFile(filepath.Join(dir, seed.names[i]), p, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, seedReadyFile), nil, 0o644); err != nil {
		t.Fatal(err)
	}
}

// restoreTestSeedOptions are the seed restore's options for seed, its parts carried into dir, waiting
// at most wait and looking every 20 ms.
func restoreTestSeedOptions(seed restoreTestSeed, dir string, wait time.Duration, start time.Time) restoreSeedOptions {
	return restoreSeedOptions{Manifest: seed.manifest, Issue: restoreTestSeedIssue, Dir: dir, Wait: wait, Poll: 20 * time.Millisecond, Start: start, Jobs: 2}
}

// The seed restore says it waits, waits for the parts the carrier brings into its directory until
// the carrier's marker is there, then loads them: every table holds the source's rows, the database
// records the seed as the copy's source (its dump's SHA-256, its manifest's name and its issue, the
// restore's start as the copy's build's start and the end of the replay window as its snapshot),
// and neither the parts nor the joined dump are left.
func TestTheSeedRestoreWaitsForTheCarriedPartsThenLoadsThemAndRecordsTheSeed(t *testing.T) {
	t.Parallel()
	seed := writeRestoreTestSeed(t)
	target := restoreTestTarget(t)
	dir := filepath.Join(t.TempDir(), "seed")
	start := time.Now().UTC().Truncate(time.Microsecond)
	type result struct {
		src copySource
		err error
	}
	done := make(chan result, 1)
	go func() {
		src, err := restoreSeed(context.Background(), target, restoreTestSeedOptions(seed, dir, time.Minute, start), newLogger("restore"))
		done <- result{src, err}
	}()
	deadline := time.Now().Add(30 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(dir, seedWaitingFile)); err == nil {
			break
		}
		select {
		case r := <-done:
			t.Fatalf("the restore ended before it said it waits, with %+v", r)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("the restore never said it waits for its parts")
		}
		time.Sleep(10 * time.Millisecond)
	}
	carryRestoreTestSeed(t, seed, dir, seed.parts)
	r := <-done
	if r.err != nil {
		t.Fatalf("restoreSeed: %v", r.err)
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
	if recorded.SeedDumpSHA256 != r.src.SeedDumpSHA256 || !recorded.BuildStartedAt.Equal(r.src.BuildStartedAt) {
		t.Errorf("the recorded source %+v is not the one restoreSeed returned %+v", recorded, r.src)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var left []string
	for _, e := range entries {
		left = append(left, e.Name())
	}
	if !slices.Equal(left, []string{seedReadyFile, seedWaitingFile}) {
		t.Errorf("the restore left %v in its directory; want only the two markers, every part and the joined dump removed", left)
	}
}

// restoreSeedRefusal restores seed, its parts carried into its directory before the restore starts,
// into an empty database, and wants a refusal holding each of want, with the target left empty:
// nothing reached pg_restore.
func restoreSeedRefusal(t *testing.T, seed restoreTestSeed, parts [][]byte, want ...string) {
	t.Helper()
	target := restoreTestTarget(t)
	dir := t.TempDir()
	carryRestoreTestSeed(t, seed, dir, parts)
	_, err := restoreSeed(context.Background(), target, restoreTestSeedOptions(seed, dir, time.Minute, time.Now().UTC()), newLogger("restore"))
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

// A restore to whose directory no carrier brings the marker within its -seed-wait ends with an error
// naming the marker and the wait, having said it waits; its parts, all there but the marker, are
// not read.
func TestTheSeedRestoreEndsAtItsWaitWhenTheCarrierNeverFinishes(t *testing.T) {
	t.Parallel()
	seed := writeRestoreTestSeedParts(t, []byte("PGDMP a dump the restore never reaches"))
	dir := t.TempDir()
	for i, p := range seed.parts {
		if err := os.WriteFile(filepath.Join(dir, seed.names[i]), p, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	started := time.Now()
	_, err := restoreSeed(context.Background(), "postgres://unused.invalid/dispatch", restoreTestSeedOptions(seed, dir, 300*time.Millisecond, time.Now().UTC()), newLogger("restore"))
	if err == nil || !strings.Contains(err.Error(), filepath.Join(dir, seedReadyFile)) || !strings.Contains(err.Error(), "-seed-wait 300ms") {
		t.Errorf("a restore whose carrier never finished answered %v; want an error naming %s and -seed-wait 300ms", err, filepath.Join(dir, seedReadyFile))
	}
	if took := time.Since(started); took < 300*time.Millisecond {
		t.Errorf("the restore gave up after %s, before its -seed-wait of 300ms", took)
	}
	if _, err := os.Stat(filepath.Join(dir, seedWaitingFile)); err != nil {
		t.Errorf("the restore did not say it waits (%s): %v", seedWaitingFile, err)
	}
	for _, name := range seed.names {
		if _, err := os.Stat(filepath.Join(dir, name)); errors.Is(err, os.ErrNotExist) {
			t.Errorf("the restore that never saw the marker removed the part %s", name)
		}
	}
}
