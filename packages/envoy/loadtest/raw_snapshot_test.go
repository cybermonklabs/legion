package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

const rawBuildFixture = `"build":{"rig":{"commit":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","tree":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","image":"example.io/rig@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},"loadgen":{"sha256":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","fixturebuckets_sha256":"cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc","migrations_tree":"dddddddddddddddddddddddddddddddddddddddd"},"server":{"commit":"eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee","tree":"ffffffffffffffffffffffffffffffffffffffff","image":"example.io/server@sha256:dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd","migrations_tree":"1111111111111111111111111111111111111111"},"listener":{"commit":"2222222222222222222222222222222222222222","tree":"3333333333333333333333333333333333333333","image":"example.io/listener@sha256:eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"},"migrate_image":null,"evidence":"dispatch://TEST-1/artifact/example-build@v1"}`

const rawRecordFixture = `{"version":1,"snapshot":{"name":"example-raw","uid":"11111111-2222-3333-4444-555555555555"},"restore":{"kind":"dump","snapshot_time":"2026-12-19T03:00:00.123456789Z","build_started_at":"2026-12-19T10:00:00Z","restored_at":"2026-12-19T12:00:00Z","dump_prefix":"dumps/example/","manifest_sha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","release_last_migration":"release-example","dump_server_version":"18.7 source","copy_server_version":"18.7 copy"},"initial_ledger":{"count":2,"last_version":"20261217112819"},` + rawBuildFixture + `}`

func TestRawSourceRecordStrictInput(t *testing.T) {
	for name, input := range map[string]string{
		"unknown":              strings.Replace(rawRecordFixture, `"version":1`, `"unknown":1,"version":1`, 1),
		"duplicate":            strings.Replace(rawRecordFixture, `"version":1`, `"version":1,"version":1`, 1),
		"escaped duplicate":    strings.Replace(rawRecordFixture, `"version":1`, `"version":1,"\u0076ersion":1`, 1),
		"nested duplicate":     strings.Replace(rawRecordFixture, `"count":2`, `"count":2,"count":2`, 1),
		"trailing":             rawRecordFixture + `{}`,
		"invalid utf8":         strings.Replace(rawRecordFixture, "example-raw", "example-\xffraw", 1),
		"null":                 `null`,
		"fractional count":     strings.Replace(rawRecordFixture, `"count":2`, `"count":2.5`, 1),
		"zero count":           strings.Replace(rawRecordFixture, `"count":2`, `"count":0`, 1),
		"bad timestamp":        strings.Replace(rawRecordFixture, "2026-12-19T12:00:00Z", "2026-02-30T12:00:00Z", 1),
		"missing timestamp":    strings.Replace(rawRecordFixture, `"restored_at":"2026-12-19T12:00:00Z",`, "", 1),
		"bad hash":             strings.Replace(rawRecordFixture, strings.Repeat("a", 64), strings.Repeat("A", 64), 1),
		"loaded source":        strings.Replace(rawRecordFixture, `"kind":"dump"`, `"kind":"seed"`, 1),
		"missing build":        strings.Replace(rawRecordFixture, `,`+rawBuildFixture, "", 1),
		"null build":           strings.Replace(rawRecordFixture, rawBuildFixture, `"build":null`, 1),
		"unknown build":        strings.Replace(rawRecordFixture, `"fixturebuckets_sha256":`, `"other":"no","fixturebuckets_sha256":`, 1),
		"missing fallback":     strings.Replace(rawRecordFixture, `"migrate_image":null,`, "", 1),
		"unversioned evidence": strings.Replace(rawRecordFixture, "example-build@v1", "example-build", 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := decodeRawSourceRecord([]byte(input)); err == nil {
				t.Fatal("accepted invalid source record")
			} else if strings.Contains(err.Error(), "example") || strings.Contains(err.Error(), "unknown") {
				t.Fatalf("error contains external input: %v", err)
			}
		})
	}
	if _, err := decodeRawSourceRecord([]byte(rawRecordFixture)); err != nil {
		t.Fatal(err)
	}
}

func TestRawSourceRecordSemanticIdentity(t *testing.T) {
	r, err := decodeRawSourceRecord([]byte(rawRecordFixture))
	if err != nil {
		t.Fatal(err)
	}
	actual := r.Restore
	actual.SnapshotTime = actual.SnapshotTime.In(time.FixedZone("offset", 3600))
	if err := r.matchSource(actual); err != nil {
		t.Fatalf("same instant refused: %v", err)
	}
	actual.SnapshotTime = actual.SnapshotTime.Add(time.Nanosecond)
	if err := r.matchSource(actual); err == nil {
		t.Fatal("different fractional instant accepted")
	}
	actual = r.Restore
	actual.ManifestSHA256 = strings.Repeat("b", 64)
	if err := r.matchSource(actual); err == nil {
		t.Fatal("different valid manifest accepted")
	}
	actual = r.Restore
	actual.ReleaseLastMigration = "different-release"
	if err := r.matchSource(actual); err == nil {
		t.Fatal("different release accepted")
	}
}

func TestRawSourceRecordOriginalFreshness(t *testing.T) {
	old := strings.Replace(rawRecordFixture, "2026-12-19T10:00:00Z", "2026-12-21T10:00:00Z", 1)
	if _, err := decodeRawSourceRecord([]byte(old)); err == nil {
		t.Fatal("old source accepted without recorded exception")
	}
	accept := `,"accepted_dump":{"snapshot_time":"2026-12-19T04:00:00.123456789+01:00","age_hours":55,"reason":"synthetic qualification"}`
	old = strings.Replace(old, `"copy_server_version":"18.7 copy"`, `"copy_server_version":"18.7 copy"`+accept, 1)
	r, err := decodeRawSourceRecord([]byte(old))
	if err != nil {
		t.Fatal(err)
	}
	if r.Restore.AcceptedDump.Reason != "synthetic qualification" || r.Restore.AcceptedDump.AgeHours != 55 {
		t.Fatal("recorded acceptance changed")
	}
	bad := strings.Replace(old, "2026-12-19T04:00:00.123456789+01:00", "2026-12-19T04:00:00.123456788+01:00", 1)
	if _, err := decodeRawSourceRecord([]byte(bad)); err == nil {
		t.Fatal("acceptance of different instant accepted")
	}
	actual := r.Restore
	actual.AcceptedDump = nil
	if err := r.matchSource(actual); err == nil {
		t.Fatal("recorded acceptance omitted from the disk was accepted")
	}
}

func TestRawLedgerEquality(t *testing.T) {
	a := []byte(`[{"version":"20261217112819","checksum":"aa","applied_checksum":"bb"},{"version":"20261218112819","checksum":"cc","applied_checksum":null}]`)
	b := []byte(`[{"applied_checksum":null,"checksum":"cc","version":"20261218112819"},{"checksum":"aa","applied_checksum":"bb","version":"20261217112819"}]`)
	if err := compareRawLedgers(a, b); err != nil {
		t.Fatal(err)
	}
	for _, wrong := range [][]byte{bytes.Replace(b, []byte(`"aa"`), []byte(`"ab"`), 1), []byte(`[]`), []byte(`null`), []byte(`[{"version":"20261217112819","checksum":"aa","applied_checksum":"bc"}]`)} {
		if err := compareRawLedgers(a, wrong); err == nil {
			t.Fatal("different or missing ledger accepted")
		}
	}
}

func TestRawSourceRecordCommandRefusesWrongUID(t *testing.T) {
	file := filepath.Join(t.TempDir(), "source.json")
	if err := os.WriteFile(file, []byte(rawRecordFixture), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"-mode", "validate", "-record", file, "-snapshot", "example-raw", "-uid", "11111111-2222-3333-4444-555555555555"}
	if err := runRawSourceRecord(args); err != nil {
		t.Fatal(err)
	}
	args[len(args)-1] = "11111111-2222-3333-4444-555555555556"
	if err := runRawSourceRecord(args); err == nil || err.Error() != "raw-snapshot-identity" {
		t.Fatalf("wrong valid UID: %v", err)
	}
}

func TestRawSourceRecordReadsFinishedDiskAndInitialLedger(t *testing.T) {
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, restoreTestTarget(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	expected, err := decodeRawSourceRecord([]byte(rawRecordFixture))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `create table public.schema_migrations (version bigint primary key, applied_at timestamptz default now(), checksum text, applied_checksum text);
		insert into public.schema_migrations (version, checksum, applied_checksum) values (20261216112819, 'aa', 'bb'), (20261217112819, 'cc', null)`); err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		return writeRestoreRecord(ctx, tx, restoreRecordSource, expected.Restore)
	}); err != nil {
		t.Fatal(err)
	}
	if err := verifyRawSource(ctx, conn, expected); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, change, undo, class string }{
		{"empty singleton", `delete from loadtest_restore.source`, "", "raw-source-unfinished"},
		{"unfinished", `create table loadtest_restore.loaded (record jsonb)`, `drop table loadtest_restore.loaded`, "raw-source-progress"},
		{"progress", `create table public.loadtest_copy_progress (step text)`, `drop table public.loadtest_copy_progress`, "raw-source-progress"},
		{"scrub", `create schema loadtest_copy`, `drop schema loadtest_copy`, "raw-source-progress"},
		{"owed", `create schema loadtest_copy_owed`, `drop schema loadtest_copy_owed`, "raw-source-progress"},
		{"rank database", `create database ` + copyRankDatabase, `drop database ` + copyRankDatabase, "raw-source-progress"},
		{"changed ledger", `insert into public.schema_migrations (version) values (20261218112819)`, `delete from public.schema_migrations where version = 20261218112819`, "raw-initial-ledger-mismatch"},
		{"valid wrong source", `update loadtest_restore.source set record = jsonb_set(record, '{manifest_sha256}', '"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"')`, "", "raw-source-mismatch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := conn.Exec(ctx, tc.change); err != nil {
				t.Fatal(err)
			}
			if tc.undo != "" {
				t.Cleanup(func() {
					if _, err := conn.Exec(ctx, tc.undo); err != nil {
						t.Error(err)
					}
				})
			}
			if err := verifyRawSource(ctx, conn, expected); err == nil || err.Error() != tc.class {
				t.Fatalf("want %s, got %v", tc.class, err)
			}
			if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
				return writeRestoreRecord(ctx, tx, restoreRecordSource, expected.Restore)
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
	before, err := queryRawLedger(ctx, conn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `update schema_migrations set applied_at = applied_at + interval '1 day'`); err != nil {
		t.Fatal(err)
	}
	after, err := queryRawLedger(ctx, conn)
	if err != nil || compareRawLedgers(before, after) != nil {
		t.Fatalf("volatile apply times changed ledger identity: %v", err)
	}
	if _, err := conn.Exec(ctx, `update schema_migrations set applied_checksum = 'wrong' where version = 20261216112819`); err != nil {
		t.Fatal(err)
	}
	after, err = queryRawLedger(ctx, conn)
	if err != nil || compareRawLedgers(before, after) == nil {
		t.Fatalf("changed applied checksum not refused: %v", err)
	}
	var final restoreRecord
	b, err := json.Marshal(expected.Restore)
	if err != nil || json.Unmarshal(b, &final) != nil || expected.matchSource(final) != nil {
		t.Fatal("verification rewrote original provenance")
	}
}
