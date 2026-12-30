package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type rawSourceRecord struct {
	Version  int `json:"version"`
	Snapshot struct {
		Name string `json:"name"`
		UID  string `json:"uid"`
	} `json:"snapshot"`
	Restore       restoreRecord `json:"restore"`
	InitialLedger struct {
		Count       int64  `json:"count"`
		LastVersion string `json:"last_version"`
	} `json:"initial_ledger"`
	Build rawBuild `json:"build"`
}

type rawBuildImage struct {
	Commit string `json:"commit"`
	Tree   string `json:"tree"`
	Image  string `json:"image"`
}

type rawBuildServer struct {
	rawBuildImage
	MigrationsTree string `json:"migrations_tree"`
}

type rawBuild struct {
	Rig     rawBuildImage `json:"rig"`
	Loadgen struct {
		SHA256               string `json:"sha256"`
		FixturebucketsSHA256 string `json:"fixturebuckets_sha256"`
		MigrationsTree       string `json:"migrations_tree"`
	} `json:"loadgen"`
	Server       rawBuildServer  `json:"server"`
	Listener     rawBuildImage   `json:"listener"`
	MigrateImage *rawBuildServer `json:"migrate_image"`
	Evidence     string          `json:"evidence"`
}

var rawHashPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
var rawCommitPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
var rawVersionPattern = regexp.MustCompile(`^[1-9][0-9]{0,18}$`)
var rawNamePattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?$`)
var rawUIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
var rawPrefixPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]+(/[A-Za-z0-9._:-]+)*/?$`)
var rawImagePattern = regexp.MustCompile(`^[a-z0-9.-]+\.[a-z]+(:[0-9]+)?/[a-z0-9._/-]+@sha256:[0-9a-f]{64}$`)
var rawEvidencePattern = regexp.MustCompile(`^dispatch://[A-Z][A-Z0-9]*-[0-9]+/artifact/[a-z0-9][a-z0-9-]*@v[1-9][0-9]*$`)

func rawError(class string) error { return errors.New(class) }

func rawJSONValue(dec *json.Decoder) error {
	t, err := dec.Token()
	if err != nil {
		return err
	}
	d, ok := t.(json.Delim)
	if !ok {
		return nil
	}
	switch d {
	case '{':
		seen := make(map[string]bool)
		for dec.More() {
			key, err := dec.Token()
			if err != nil {
				return err
			}
			s, ok := key.(string)
			if !ok || seen[s] {
				return rawError("raw-source-input")
			}
			seen[s] = true
			if err := rawJSONValue(dec); err != nil {
				return err
			}
		}
	case '[':
		for dec.More() {
			if err := rawJSONValue(dec); err != nil {
				return err
			}
		}
	default:
		return rawError("raw-source-input")
	}
	_, err = dec.Token()
	return err
}

func rawStrictJSON(b []byte, out any) error {
	if !utf8.Valid(b) || !json.Valid(b) {
		return rawError("raw-source-input")
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	if err := rawJSONValue(d); err != nil {
		return rawError("raw-source-input")
	}
	if _, err := d.Token(); err != io.EOF {
		return rawError("raw-source-input")
	}
	d = json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	d.DisallowUnknownFields()
	if err := d.Decode(out); err != nil {
		return rawError("raw-source-input")
	}
	return nil
}

func rawExactKeys(b []byte, required, optional []string) bool {
	var m map[string]json.RawMessage
	if json.Unmarshal(b, &m) != nil || m == nil {
		return false
	}
	for _, k := range required {
		if _, ok := m[k]; !ok {
			return false
		}
	}
	for k := range m {
		found := false
		for _, allowed := range required {
			found = found || k == allowed
		}
		for _, allowed := range optional {
			found = found || k == allowed
		}
		if !found {
			return false
		}
	}
	return true
}

func rawImageValid(i rawBuildImage) bool {
	return rawCommitPattern.MatchString(i.Commit) && rawCommitPattern.MatchString(i.Tree) && rawImagePattern.MatchString(i.Image)
}

func (b rawBuild) valid(raw []byte) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || !rawExactKeys(raw, []string{"rig", "loadgen", "server", "listener", "migrate_image", "evidence"}, nil) {
		return false
	}
	imageKeys := []string{"commit", "tree", "image"}
	serverKeys := []string{"commit", "tree", "image", "migrations_tree"}
	if !rawExactKeys(fields["rig"], imageKeys, nil) || !rawExactKeys(fields["listener"], imageKeys, nil) ||
		!rawExactKeys(fields["server"], serverKeys, nil) ||
		!rawExactKeys(fields["loadgen"], []string{"sha256", "fixturebuckets_sha256", "migrations_tree"}, nil) {
		return false
	}
	if b.MigrateImage != nil && (!rawExactKeys(fields["migrate_image"], serverKeys, nil) || !rawImageValid(b.MigrateImage.rawBuildImage) || !rawCommitPattern.MatchString(b.MigrateImage.MigrationsTree)) {
		return false
	}
	return rawImageValid(b.Rig) && rawImageValid(b.Server.rawBuildImage) && rawImageValid(b.Listener) &&
		rawHashPattern.MatchString(b.Loadgen.SHA256) && rawHashPattern.MatchString(b.Loadgen.FixturebucketsSHA256) &&
		rawCommitPattern.MatchString(b.Loadgen.MigrationsTree) && rawCommitPattern.MatchString(b.Server.MigrationsTree) && rawEvidencePattern.MatchString(b.Evidence)
}

func decodeRawSourceRecord(b []byte) (rawSourceRecord, error) {
	var rec rawSourceRecord
	if err := rawStrictJSON(b, &rec); err != nil {
		return rec, err
	}
	var root map[string]json.RawMessage
	if json.Unmarshal(b, &root) != nil || !rawExactKeys(b, []string{"version", "snapshot", "restore", "initial_ledger", "build"}, nil) ||
		!rawExactKeys(root["snapshot"], []string{"name", "uid"}, nil) ||
		!rawExactKeys(root["initial_ledger"], []string{"count", "last_version"}, nil) ||
		!rawExactKeys(root["restore"], []string{"kind", "snapshot_time", "build_started_at", "restored_at", "dump_prefix", "manifest_sha256", "release_last_migration", "dump_server_version", "copy_server_version"}, []string{"accepted_dump"}) || !rec.Build.valid(root["build"]) {
		return rec, rawError("raw-source-input")
	}
	var restore map[string]json.RawMessage
	_ = json.Unmarshal(root["restore"], &restore)
	if accepted, ok := restore["accepted_dump"]; ok && !rawExactKeys(accepted, []string{"snapshot_time", "age_hours", "reason"}, nil) {
		return rec, rawError("raw-source-input")
	}
	r := &rec.Restore
	if rec.Version != 1 || !rawNamePattern.MatchString(rec.Snapshot.Name) || !rawUIDPattern.MatchString(rec.Snapshot.UID) ||
		r.Kind != copySourceDump || r.SnapshotTime.IsZero() || r.BuildStartedAt.IsZero() || r.RestoredAt == nil || r.RestoredAt.IsZero() ||
		!rawPrefixPattern.MatchString(r.DumpPrefix) || !rawHashPattern.MatchString(r.ManifestSHA256) ||
		strings.TrimSpace(r.ReleaseLastMigration) == "" || strings.TrimSpace(r.DumpServerVersion) == "" || strings.TrimSpace(r.CopyServerVersion) == "" ||
		rec.InitialLedger.Count <= 0 || !rawVersionPattern.MatchString(rec.InitialLedger.LastVersion) {
		return rec, rawError("raw-source-input")
	}
	a := r.AcceptedDump
	if a != nil && (!a.SnapshotTime.Equal(r.SnapshotTime) || math.IsNaN(a.AgeHours) || math.IsInf(a.AgeHours, 0) || a.AgeHours < 0 || strings.TrimSpace(a.Reason) == "" || strings.ContainsAny(a.Reason, "\r\n")) {
		return rec, rawError("raw-source-acceptance")
	}
	source := r.copySource
	if err := source.checkFresh(a); err != nil {
		return rec, rawError("raw-source-freshness")
	}
	return rec, nil
}

func (r rawSourceRecord) matchSource(actual restoreRecord) error {
	want := r.Restore
	if actual.Kind != want.Kind || !actual.SnapshotTime.Equal(want.SnapshotTime) || !actual.BuildStartedAt.Equal(want.BuildStartedAt) ||
		actual.RestoredAt == nil || !actual.RestoredAt.Equal(*want.RestoredAt) || actual.DumpPrefix != want.DumpPrefix ||
		actual.ManifestSHA256 != want.ManifestSHA256 || actual.ReleaseLastMigration != want.ReleaseLastMigration ||
		actual.DumpServerVersion != want.DumpServerVersion || actual.CopyServerVersion != want.CopyServerVersion {
		return rawError("raw-source-mismatch")
	}
	a, b := actual.AcceptedDump, want.AcceptedDump
	if (a == nil) != (b == nil) || a != nil && (!a.SnapshotTime.Equal(b.SnapshotTime) || a.AgeHours != b.AgeHours || a.Reason != b.Reason) {
		return rawError("raw-source-acceptance")
	}
	return nil
}

func rawLedger(b []byte) ([]map[string]any, error) {
	var rows []map[string]any
	if err := rawStrictJSON(b, &rows); err != nil || len(rows) == 0 {
		return nil, rawError("raw-ledger-input")
	}
	seen := make(map[string]bool, len(rows))
	for _, row := range rows {
		version, ok := row["version"].(string)
		if !ok || !rawVersionPattern.MatchString(version) || seen[version] {
			return nil, rawError("raw-ledger-input")
		}
		seen[version] = true
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i]["version"].(string) < rows[j]["version"].(string) })
	return rows, nil
}

func compareRawLedgers(a, b []byte) error {
	x, err := rawLedger(a)
	if err != nil {
		return err
	}
	y, err := rawLedger(b)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(x, y) {
		return rawError("raw-ledger-mismatch")
	}
	return nil
}

func queryRawLedger(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) ([]byte, error) {
	var b []byte
	err := q.QueryRow(ctx, `select coalesce(jsonb_agg((to_jsonb(m) - 'applied_at') || jsonb_build_object('version', m.version::text) order by version), '[]'::jsonb) from public.schema_migrations m`).Scan(&b)
	if err != nil {
		return nil, rawError("raw-ledger-read")
	}
	if _, err := rawLedger(b); err != nil {
		return nil, err
	}
	return b, nil
}

func verifyRawSource(ctx context.Context, conn interface {
	BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
}, expected rawSourceRecord) error {
	return pgx.BeginTxFunc(ctx, conn, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var blocked bool
		if err := tx.QueryRow(ctx, `select to_regclass('loadtest_restore.loaded') is not null or to_regclass('public.loadtest_copy_progress') is not null or to_regnamespace('loadtest_copy') is not null or to_regnamespace('loadtest_copy_owed') is not null or exists (select from pg_database where datname = $1)`, copyRankDatabase).Scan(&blocked); err != nil {
			return rawError("raw-source-read")
		}
		if blocked {
			return rawError("raw-source-progress")
		}
		actual, ok, err := readRestoreRecord(ctx, tx, restoreRecordSource)
		if err != nil || !ok {
			return rawError("raw-source-unfinished")
		}
		if err := expected.matchSource(actual); err != nil {
			return err
		}
		var count int64
		var last string
		if err := tx.QueryRow(ctx, `select count(*), coalesce(max(version)::text, '') from public.schema_migrations`).Scan(&count, &last); err != nil {
			return rawError("raw-ledger-read")
		}
		if count != expected.InitialLedger.Count || last != expected.InitialLedger.LastVersion {
			return rawError("raw-initial-ledger-mismatch")
		}
		return nil
	})
}

func runRawSourceRecord(args []string) error {
	var cfg copyCLIConfig
	var mode, record, snapshot, uid, output, ledger string
	fs := newCommandFlagSet("raw-source-record", "-mode validate|verify|ledger-save|ledger-compare|rank-absent [flags]", "Validate raw snapshot metadata or compare a guarded copy's migration ledger. Output files are private inputs, not portable diagnostics.")
	copyTargetFlags(fs, &cfg, "")
	fs.StringVar(&cfg.dsnFile, "dsn-file", "", "file holding the guarded database DSN")
	fs.StringVar(&mode, "mode", "", "validation or ledger operation")
	fs.StringVar(&record, "record", "", "carried expected source record")
	fs.StringVar(&snapshot, "snapshot", "", "expected snapshot name")
	fs.StringVar(&uid, "uid", "", "expected snapshot UID")
	fs.StringVar(&output, "out", "", "private saved ledger file")
	fs.StringVar(&ledger, "ledger", "", "private saved rank ledger")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return rawError("raw-source-flags")
	}
	var expected rawSourceRecord
	if mode == "validate" || mode == "verify" {
		b, err := os.ReadFile(record)
		if err != nil {
			return rawError("raw-source-input")
		}
		expected, err = decodeRawSourceRecord(b)
		if err != nil {
			return err
		}
		if expected.Snapshot.Name != snapshot || expected.Snapshot.UID != uid {
			return rawError("raw-snapshot-identity")
		}
		if mode == "validate" {
			return nil
		}
	}
	switch mode {
	case "verify", "ledger-save", "ledger-compare", "rank-absent":
	default:
		return rawError("raw-source-flags")
	}
	dsn, err := readDSNFile(cfg.dsnFile)
	if err != nil {
		return rawError("raw-target-input")
	}
	target, err := buildCopyTargetFromConfig(cfg, dsn)
	if err != nil {
		return rawError("raw-target-input")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	database, err := store.Open(ctx, dsn)
	if err != nil {
		return rawError("raw-target-connect")
	}
	defer database.Pool.Close()
	if _, err := target.guard(ctx, pgCopyProbe{pool: database.Pool}); err != nil {
		return rawError("raw-target-refused")
	}
	if mode == "rank-absent" {
		var exists bool
		if err := database.Pool.QueryRow(ctx, `select exists (select from pg_database where datname = $1)`, copyRankDatabase).Scan(&exists); err != nil || exists {
			return rawError("raw-rank-present")
		}
		return nil
	}
	if mode == "verify" {
		return verifyRawSource(ctx, database.Pool, expected)
	}
	current, err := queryRawLedger(ctx, database.Pool)
	if err != nil {
		return err
	}
	if mode == "ledger-save" {
		if err := os.WriteFile(output, current, 0o600); err != nil {
			return rawError("raw-ledger-write")
		}
		return nil
	}
	saved, err := os.ReadFile(ledger)
	if err != nil {
		return rawError("raw-ledger-missing")
	}
	return compareRawLedgers(saved, current)
}
