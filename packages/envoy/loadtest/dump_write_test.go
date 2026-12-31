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
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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

func seededDumpDSN(t *testing.T) string {
	t.Helper()
	source := storetest.Open(t)
	seedRestoreTestSource(t, source)
	_, server := restoreTestServer(t)
	return testdb.DatabaseURL(server, source.Pool.Config().ConnConfig.Database)
}

// TestADumpTheCommandWritesIsOneTheRestoreLoads runs loadgen dump on a seeded database and loadgen
// restore on what it wrote. The dump's snapshot is the time the command ran and its source
// names the database, no part outside the compressed archive holds a seeded credential, as text or
// as the hex a COPY writes of bytes, and the restored database holds every table's rows, the masked
// columns by their rules.
func TestADumpTheCommandWritesIsOneTheRestoreLoads(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	source := seededDumpDSN(t)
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
	source := seededDumpDSN(t)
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
