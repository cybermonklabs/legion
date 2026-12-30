#!/usr/bin/env bash
# people-old-backup.sh: what end-restored-rights and reconcile-service-ends do on a database that has only the migrations of main before the ends; it writes its probe into the run's own copy
set -uo pipefail
export GOMAXPROCS=8
D=packages/envoy/cmd/cipherd
cat > "$D/old_backup_probe_test.go" <<'GO'
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func migratedUpTo(t *testing.T, databaseURL, from string, last int, table string) {
	t.Helper()
	files := t.TempDir()
	if err := os.Mkdir(filepath.Join(files, "migrations"), 0o755); err != nil {
		t.Fatal(err)
	}
	all, err := filepath.Glob(filepath.Join(from, "migrations", "*.sql"))
	if err != nil || len(all) == 0 {
		t.Fatal(err, len(all))
	}
	for _, path := range all {
		var version int
		if _, err := fmt.Sscanf(filepath.Base(path), "%04d_", &version); err != nil {
			t.Fatal(err)
		}
		if version > last {
			continue
		}
		text, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(files, "migrations", filepath.Base(path)), text, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	st, err := store.Open(testwait.Context(t), databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.MigrateSet(testwait.Context(t), store.MigrationSet{Files: os.DirFS(files), Table: table}); err != nil {
		t.Fatal(err)
	}
}

func TestOldBackupProbe(t *testing.T) {
	for _, layout := range []string{"one-database", "two-databases"} {
		t.Run(layout, func(t *testing.T) {
			s := newEndsStand(t)
			brokerURL := storetest.DatabaseURL(t)
			loginURL, databases := brokerURL, []string{"BROKER_DATABASE_URL=" + brokerURL}
			if layout == "two-databases" {
				loginURL = storetest.DatabaseURL(t)
				databases = append(databases, config.NATSLoginDatabaseVariable+"="+loginURL)
			}
			migratedUpTo(t, brokerURL, "../../internal/cipher/store", 76, "broker_schema_migrations")
			migratedUpTo(t, loginURL, "../../internal/cipher/logindb", 2, logindb.Migrations().Table)
			show := func(when string, args ...string) {
				t.Helper()
				env := slices.Concat(os.Environ(), productionEnv(t, nil), []string{"BROKER_LISTEN_ADDR=127.0.0.1:0", "BROKER_PUBLIC_URL=http://127.0.0.1:9"}, databases)
				ran := runAtStart(t, "broker", s.binary, env, args...)
				t.Logf("PROBE %s | %s | %v | exit %d\nPROBE stdout %q\nPROBE stderr %q", layout, when, args, ran.exit, ran.stdout, ran.stderr)
			}
			show("old tables", endRestoredRightsCommand, "--no-revoked-signins")
			show("old tables", reconcileServiceEndsCommand)
			show("old tables", "versions")
			alone := startBroker(t, brokerOptions{Binary: s.binary, Env: slices.Concat(s.env, databases, s.cuts(t), []string{"BROKER_NATS_URLS=nats://127.0.0.1:1"})})
			stopBroker(t, alone)
			show("after one start of a copy without its hub", "versions")
			show("after one start of a copy without its hub", reconcileServiceEndsCommand)
		})
	}
}
GO
python3 - <<'PY'
p='packages/envoy/cmd/cipherd/end_restored_rights_test.go'
s=open(p).read()
def after(a,b):
    global s
    assert s.count(a)==1,(s.count(a),a)
    s=s.replace(a,a+b)
line='	backupURL := testdb.DatabaseOn(t, os.Getenv(storetest.DatabaseURLEnv), strings.TrimPrefix(live.Path, "/"), "broker_test", "search_path="+live.Query().Get("search_path"))\n'
after(line, line.replace('backupURL','oldURL')+'''	oldDB := connectToBroker(t, oldURL)
	for _, statement := range []string{`drop table service_ends`, `drop index launcher_credentials_pod`, `drop index enrollments_pod_runtime`, `delete from broker_schema_migrations where version > 76`} {
		if _, err := oldDB.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
''')
after('	printed := runWithDatabase(t, binary, backupURL, 0, endRestoredRightsCommand, file)\n','''	atOld := liveRights(t, oldDB)
	var serving string
	if err := oldDB.QueryRow(ctx, `select coalesce(string_agg(process || ' last ' || last_serving_at || ' for ' || not_serving_after || ' now ' || clock_timestamp(), '; '), 'none') from broker_serving`).Scan(&serving); err != nil {
		t.Fatal(err)
	}
	ranOld := runAtStart(t, "the old backup", binary, []string{"BROKER_DATABASE_URL=" + oldURL, "PATH=" + os.Getenv("PATH")}, endRestoredRightsCommand, file)
	t.Logf("PROBE serving %s\nPROBE exit %d\nPROBE stdout %q\nPROBE stderr %q", serving, ranOld.exit, ranOld.stdout, ranOld.stderr)
	printedOld := ranOld.output()
	t.Logf("PROBE rights before %v\\nPROBE rights after %v\\nPROBE same output %t\\nPROBE old %q\\nPROBE new %q", atOld, liveRights(t, oldDB), printedOld == printed, printedOld, printed)
''')
open(p,'w').write(s)
PY
o=$(mktemp)
go -C packages/envoy test -tags testhooks -count=1 -v -timeout 6m -run "${1:-^(TestOldBackupProbe|TestARestoredBackupGivesNoRight)\$}" ./cmd/cipherd/ > "$o" 2>&1; rc=$?
grep -E 'PROBE|^\s*--- |^(ok|FAIL|panic|#)|_test\.go:[0-9]+: |^[a-z_/]+\.go:' "$o" | grep -vE '> (CONNECT|GET|POST|PUT)|< ' | cut -c1-1800
printf 'OLD_BACKUP_EXIT %d\n' "$rc"; exit "$rc"
