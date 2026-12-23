package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// restoreTestSeedBucket is the loopback bucket a test seed's parts are stored in, as the file store
// keeps a file: under files/sha256/<its SHA-256>.
const restoreTestSeedBucket = "example-file-store"

// restoreTestSeedWindowTo is the end of a test manifest's replay window, the seed's snapshot.
var restoreTestSeedWindowTo = time.Date(2026, 10, 26, 23, 34, 0, 0, time.UTC)

// restoreTestSeed is a seed the seed restore reads: the replay manifest at manifest naming the
// dump's parts in order, each stored in gcs, and the source database the dump was taken from.
type restoreTestSeed struct {
	manifest string
	parts    [][]byte
	dump     []byte
	gcs      *filestest.GCS
	srcDSN   string
}

// writeRestoreTestSeedParts stores dump's bytes as three parts of unequal size in a loopback
// bucket and writes a schema 1 replay manifest whose seed names them in order with the dump's
// SHA-256.
func writeRestoreTestSeedParts(t *testing.T, dump []byte) restoreTestSeed {
	t.Helper()
	cuts := []int{len(dump) / 5, len(dump) / 2}
	parts := [][]byte{dump[:cuts[0]], dump[cuts[0]:cuts[1]], dump[cuts[1]:]}
	gcs := filestest.ServeGCS(t, restoreTestSeedBucket)
	var listed []map[string]any
	for i, p := range parts {
		gcs.SetObject("files/sha256/"+sha256Hex(p), "application/octet-stream", p)
		name := "linux-replay-seed-0114.dump.part0" + string(rune('0'+i))
		listed = append(listed, map[string]any{"file": name, "slug": strings.ReplaceAll(name, ".", "-"), "version": 1, "bytes": len(p), "sha256": sha256Hex(p)})
	}
	manifest := map[string]any{
		"schema":  1,
		"project": "LINUX",
		"window":  map[string]any{"from": restoreTestSeedWindowTo.Add(-39 * time.Minute).Format(time.RFC3339), "to": restoreTestSeedWindowTo.Format(time.RFC3339)},
		"seed":    map[string]any{"dump_sha256": sha256Hex(dump), "bytes": len(dump), "migration": 114, "parts": listed},
		"bundle":  map[string]any{"tar_zst_sha256": strings.Repeat("b", 64), "parts": []any{}},
	}
	path := filepath.Join(t.TempDir(), "replay-2026-10-26.json")
	b, err := json.Marshal(manifest)
	if err == nil {
		err = os.WriteFile(path, b, 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}
	return restoreTestSeed{manifest: path, parts: parts, dump: dump, gcs: gcs}
}

// writeRestoreTestSeed seeds a migrated source database, dumps it whole with pg_dump -Fc, as
// replay-seed's dump is taken, and stores the dump's parts (writeRestoreTestSeedParts).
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

// restoreTestSeedOptions are the seed restore's options for seed, reading its loopback bucket with
// no credential.
func restoreTestSeedOptions(t *testing.T, seed restoreTestSeed, start time.Time) restoreSeedOptions {
	return restoreSeedOptions{Manifest: seed.manifest, Bucket: restoreTestSeedBucket, Dir: t.TempDir(), Start: start, Jobs: 2, Endpoint: seed.gcs.Endpoint()}
}

// TestTheSeedRestoreLoadsTheManifestsPartsInOrderAndRecordsTheSeed restores a seed's dump from its
// parts in the file store's bucket: each part is read in the manifest's order, every table holds the
// source's rows, and the database records the seed as the copy's source, by its dump's SHA-256 and
// the manifest's name, with the restore's start as the start of the copy's build and the end of the
// manifest's replay window as its snapshot.
func TestTheSeedRestoreLoadsTheManifestsPartsInOrderAndRecordsTheSeed(t *testing.T) {
	t.Parallel()
	seed := writeRestoreTestSeed(t)
	target := restoreTestTarget(t)
	start := time.Now().UTC().Truncate(time.Microsecond)
	opts := restoreTestSeedOptions(t, seed, start)
	src, err := restoreSeed(context.Background(), target, opts, newLogger("restore"))
	if err != nil {
		t.Fatalf("restoreSeed: %v", err)
	}
	var want []string
	for _, p := range seed.parts {
		want = append(want, "GET /storage/v1/b/"+restoreTestSeedBucket+"/o/files/sha256/"+sha256Hex(p))
	}
	if got := seed.gcs.Requests(); !slices.Equal(got, want) {
		t.Errorf("the restore read %v; want each part once, in the manifest's order: %v", got, want)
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
		recorded.ManifestSHA256 != sha256Hex(raw) || !recorded.SnapshotTime.Equal(restoreTestSeedWindowTo) || !recorded.BuildStartedAt.Equal(start) ||
		recorded.RestoredAt == nil || recorded.DumpPrefix != "" {
		t.Errorf("the source record is %+v; want kind seed, the dump's SHA-256 %s, the manifest's name and SHA-256, the snapshot %s and the build's start %s",
			recorded, sha256Hex(seed.dump), restoreTestSeedWindowTo, start)
	}
	if recorded.SeedDumpSHA256 != src.SeedDumpSHA256 || !recorded.BuildStartedAt.Equal(src.BuildStartedAt) {
		t.Errorf("the recorded source %+v is not the one restoreSeed returned %+v", recorded, src)
	}
	if left, err := os.ReadDir(opts.Dir); err != nil || len(left) != 0 {
		t.Errorf("the restore left %v (%v) in its directory; want the dump removed", left, err)
	}
}

// restoreSeedRefusal restores seed into an empty database and wants a refusal holding each of want,
// with the target left empty: nothing reached pg_restore.
func restoreSeedRefusal(t *testing.T, seed restoreTestSeed, want ...string) {
	t.Helper()
	target := restoreTestTarget(t)
	_, err := restoreSeed(context.Background(), target, restoreTestSeedOptions(t, seed, time.Now().UTC()), newLogger("restore"))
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

// A part whose bytes in the bucket differ from the manifest's SHA-256 (its last part, whose dump's
// table of contents and structure would load before its data failed) is refused, naming the part
// and both SHA-256s, before anything is loaded.
func TestTheSeedRestoreRefusesAChangedPartBeforeItLoadsAnything(t *testing.T) {
	t.Parallel()
	seed := writeRestoreTestSeed(t)
	last := seed.parts[2]
	changed := bytes.Clone(last)
	changed[len(changed)-1] ^= 0xff
	seed.gcs.SetObject("files/sha256/"+sha256Hex(last), "application/octet-stream", changed)
	restoreSeedRefusal(t, seed, "linux-replay-seed-0114.dump.part02", sha256Hex(changed), sha256Hex(last))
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
	restoreSeedRefusal(t, seed, sha256Hex(seed.dump), other, "seed.dump_sha256")
}

// A bucket that refuses the restore's identity, or holds no object for a part, stops the restore
// at that part with the exact call it made and the bucket's answer, the status and its body, so a
// missing grant is reported as the call that showed it.
func TestTheSeedRestoreNamesTheCallAndTheBucketsAnswerWhereItCannotReadAPart(t *testing.T) {
	t.Parallel()
	dump := []byte("PGDMP not a dump the refusal reaches")
	forbidden := writeRestoreTestSeedParts(t, dump)
	forbidden.gcs.Grant("storage.objects.create")
	opts := restoreSeedOptions{Manifest: forbidden.manifest, Bucket: restoreTestSeedBucket, Dir: t.TempDir(), Start: time.Now().UTC(), Jobs: 1, Endpoint: forbidden.gcs.Endpoint()}
	_, err := restoreSeed(context.Background(), "postgres://unused.invalid/dispatch", opts, newLogger("restore"))
	call := "GET " + forbidden.gcs.Endpoint() + "b/" + restoreTestSeedBucket + "/o/files%2Fsha256%2F" + sha256Hex(forbidden.parts[0]) + "?alt=media"
	for _, w := range []string{"linux-replay-seed-0114.dump.part00", call, "403 Forbidden", "caller does not have storage.objects.get access"} {
		if err == nil || !strings.Contains(err.Error(), w) {
			t.Errorf("a bucket that refuses the identity: the restore answered %v; want it to say %q", err, w)
		}
	}

	missing := writeRestoreTestSeedParts(t, dump)
	absent := filestest.ServeGCS(t, restoreTestSeedBucket)
	absent.SetObject("files/sha256/"+sha256Hex(missing.parts[0]), "application/octet-stream", missing.parts[0])
	opts.Manifest, opts.Endpoint = missing.manifest, absent.Endpoint()
	_, err = restoreSeed(context.Background(), "postgres://unused.invalid/dispatch", opts, newLogger("restore"))
	call = "GET " + absent.Endpoint() + "b/" + restoreTestSeedBucket + "/o/files%2Fsha256%2F" + sha256Hex(missing.parts[1]) + "?alt=media"
	for _, w := range []string{"linux-replay-seed-0114.dump.part01", call, "404 Not Found", "No such object"} {
		if err == nil || !strings.Contains(err.Error(), w) {
			t.Errorf("a bucket that holds no object for a part: the restore answered %v; want it to say %q", err, w)
		}
	}
}
