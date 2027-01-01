package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

func writeRestoreTestSeed(t *testing.T, statements ...string) restoreTestSeed {
	t.Helper()
	ctx := context.Background()
	source := storetest.Open(t)
	writeSmallCopySource(t, source, "LINUX", 3)
	for _, s := range statements {
		if _, err := source.Pool.Exec(ctx, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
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
	if err := os.WriteFile(filepath.Join(dir, seedReadyFile), nil, 0o644); err != nil {
		t.Fatal(err)
	}
}

func restoreTestSeedOptions(seed restoreTestSeed, dir string, wait time.Duration, start time.Time) restoreSeedOptions {
	return restoreSeedOptions{Manifest: seed.manifest, Issue: restoreTestSeedIssue, Dir: dir, Wait: wait, Poll: 20 * time.Millisecond, Start: start, Jobs: 2}
}

// The seed restore says it waits, waits for the parts the carrier brings into its directory until
// the carrier's marker is there, then loads them: every table holds the source's rows but
// search_items_unwritten, which a restore leaves empty, the database records the seed as the copy's
// source (its dump's SHA-256, its manifest's name and its issue, the restore's start as the copy's
// build's start and the end of the replay window as its snapshot), and neither the parts nor the
// joined dump are left.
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
	testwait.Until(t, "the restore to say it waits for its parts", func() (bool, bool) {
		select {
		case r := <-done:
			t.Fatalf("the restore ended before it said it waits, with %+v", r)
		default:
		}
		_, err := os.Stat(filepath.Join(dir, seedWaitingFile))
		return true, err == nil
	})
	carryRestoreTestSeed(t, seed, dir, seed.parts)
	r := <-done
	if r.err != nil {
		t.Fatalf("restoreSeed: %v", r.err)
	}
	wantTables := restoreTestTableDigests(t, seed.srcDSN, false)
	if _, made := wantTables[searchUnwrittenTable]; made {
		wantTables[searchUnwrittenTable] = restoreTestNoRows
	}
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

func TestTheRestoresEmptyTheirSourcesUnwrittenRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const table = `create sequence if not exists public.search_items_moved;
		select nextval('public.search_items_moved');
		create table if not exists public.search_items_unwritten (kind text not null, id text not null, written xid8 not null, primary key (kind, id));
		insert into public.search_items_unwritten (kind, id, written) select 'issue', 'OLD-' || n, '18000000000000000000' from generate_series(1, 3) n`
	holdsNone := func(t *testing.T, target string) {
		t.Helper()
		conn, err := pgx.Connect(ctx, target)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close(ctx) }()
		var rows int
		if err := conn.QueryRow(ctx, `select count(*) from public.search_items_unwritten`).Scan(&rows); err != nil || rows != 0 {
			t.Errorf("the restored search_items_unwritten holds %d rows (%v), want none of its source's", rows, err)
		}
		var moved bool
		if err := conn.QueryRow(ctx, `select is_called from public.search_items_moved`).Scan(&moved); err != nil || !moved {
			t.Errorf("the restored search_items_moved stands where it was made (%v), want it moved on as its source's is", err)
		}
	}
	t.Run("a dump", func(t *testing.T) {
		t.Parallel()
		source := storetest.Open(t)
		seedRestoreTestSource(t, source)
		if _, err := source.Pool.Exec(ctx, table); err != nil {
			t.Fatal(err)
		}
		dump := dumpRestoreTestSource(t, source, restoreRecentSnapshot())
		target := restoreTestTarget(t)
		if _, err := restoreDump(ctx, target, restoreOptions{Dir: dump.dir, DumpPrefix: "dumps/test/", Start: time.Now(), Jobs: 2}, newLogger("restore")); err != nil {
			t.Fatal(err)
		}
		holdsNone(t, target)
	})
	t.Run("a seed", func(t *testing.T) {
		t.Parallel()
		seed := writeRestoreTestSeed(t, table)
		target, dir := restoreTestTarget(t), t.TempDir()
		carryRestoreTestSeed(t, seed, dir, seed.parts)
		if _, err := restoreSeed(ctx, target, restoreTestSeedOptions(seed, dir, time.Minute, time.Now().UTC()), newLogger("restore")); err != nil {
			t.Fatal(err)
		}
		holdsNone(t, target)
	})
}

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
