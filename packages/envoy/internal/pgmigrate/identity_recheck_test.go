package pgmigrate

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testpg"
)

type recheckRow struct {
	version                 int
	name, checksum, applied any
}

func recheckTable(t *testing.T, ctx context.Context, conn *pgx.Conn, name string, scenario recheckScenario) {
	t.Helper()
	columns := IdentityColumns
	if scenario.nameType != "" {
		columns = strings.Replace(columns, "name text,", "name "+scenario.nameType+",", 1)
	}
	if _, err := conn.Exec(ctx, "create table "+name+" (version "+scenario.versionType+" primary key, applied_at timestamptz not null default now(), "+columns+")"); err != nil {
		t.Fatal(err)
	}
	for _, row := range scenario.rows {
		if _, err := conn.Exec(ctx, "insert into "+name+" (version, name, checksum, applied_checksum) values ($1, $2, $3, $4)", row.version, row.name, row.checksum, row.applied); err != nil {
			t.Fatal(err)
		}
	}
}

func recheckTableRows(t *testing.T, ctx context.Context, conn *pgx.Conn, name string) string {
	t.Helper()
	var rows string
	if err := conn.QueryRow(ctx, "select coalesce(string_agg(format('%s|%s|%s|%s', version, coalesce(name::text, '<null>'), coalesce(checksum, '<null>'), coalesce(applied_checksum, '<null>')), ',' order by version), '') from "+name).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

type recheckScenario struct {
	name        string
	versionType string
	nameType    string
	migrations  []Migration
	rows        []recheckRow
	unreadable  bool
	edited      int
	accepts     bool
	emptyName   bool
	wantRows    string
}

func recheckCorpus(t *testing.T, dir string, minimum int) []recheckScenario {
	t.Helper()
	migrations, err := LoadBuilt(os.DirFS(dir), "migrations")
	if err != nil {
		t.Fatal(err)
	}
	if len(migrations) < minimum {
		t.Fatalf("%s has %d forward migrations, expected at least %d", dir, len(migrations), minimum)
	}
	t.Logf("%s: %d forward migrations", dir, len(migrations))
	recorded := make([]recheckRow, 0, len(migrations))
	for _, m := range migrations {
		identity := m.RecordedIdentity()
		recorded = append(recorded, recheckRow{m.Version, identity.Name, identity.Checksum, m.AppliedChecksum()})
	}
	unnamed := slices.Clone(recorded)
	for i := 0; i < len(unnamed); i += 7 {
		unnamed[i].name, unnamed[i].checksum, unnamed[i].applied = nil, nil, nil
	}
	edited := slices.Clone(recorded)
	middle := len(edited) / 2
	edited[middle].applied = "edited"
	edited[middle].name = nil
	extra := append(slices.Clone(recorded), recheckRow{99991231235959, "99991231235959_z.up.sql", "c", "c"})
	return []recheckScenario{
		{name: dir + ": all recorded", versionType: "bigint", migrations: migrations, rows: recorded, accepts: true},
		{name: dir + ": every seventh unnamed", versionType: "bigint", migrations: migrations, rows: unnamed, accepts: true},
		{name: dir + ": one applied text edited", versionType: "bigint", migrations: migrations, rows: edited, edited: edited[middle].version},
		{name: dir + ": a version past the files", versionType: "bigint", migrations: migrations, rows: extra, accepts: true},
	}
}

func recheckReference(ctx context.Context, conn *pgx.Conn, table string) ([]Recorded, error) {
	rows, err := conn.Query(ctx, "select version, name, checksum, applied_checksum from "+pgx.Identifier{table}.Sanitize()+" order by version", pgx.QueryExecModeExec)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", table, err)
	}
	recorded, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Recorded, error) {
		var version int
		var name, checksum, applied *string
		if err := row.Scan(&version, &name, &checksum, &applied); err != nil {
			return Recorded{}, err
		}
		return recordedRow(version, name, checksum, applied), nil
	})
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", table, err)
	}
	return recorded, nil
}

func TestRecheckAllJudgesEveryRowAsReconcileDoes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connect(t, ctx, testpg.URL(t))
	crafted := []Migration{
		{Version: 1, Name: "1_a.up.sql", Checksum: "c1"},
		{Version: 2, Name: "2_b.up.sql", Checksum: "c2", Replaces: []Identity{{Name: "2_b.up.sql", Checksum: "c2old"}, {Name: "2_b.up.sql", Checksum: "c2mid"}}},
		{Version: 3, Name: "3_c.up.sql", Checksum: "c3"},
	}
	scenarios := append(recheckCorpus(t, "../dispatch/store", 601), recheckCorpus(t, "../cipher/store", 77)...)
	scenarios = append(scenarios, recheckScenario{
		name: "empty", versionType: "bigint", migrations: crafted, accepts: true,
	})
	extremes := []Migration{
		{Version: -1, Name: "negative.up.sql", Checksum: "negative"},
		{Version: math.MaxInt, Name: "maximum.up.sql", Checksum: "maximum"},
	}
	scenarios = append(scenarios, recheckScenario{
		name: "signed and maximum versions", versionType: "bigint", migrations: extremes, accepts: true,
		rows: []recheckRow{{-1, nil, nil, nil}, {math.MaxInt, "maximum.up.sql", "maximum", "maximum"}},
	})
	wrongApplied := slices.Clone(crafted)
	wrongApplied[0].AppliedAs = "edited"
	scenarios = append(scenarios, recheckScenario{
		name: "configured applied text still needs a matching file or replacement", versionType: "bigint",
		migrations: wrongApplied, rows: []recheckRow{{1, "1_a.up.sql", "c1", "edited"}}, edited: 1,
	})
	craftedRows := map[string][]recheckRow{
		"matching":                  {{1, "1_a.up.sql", "c1", "c1"}, {2, "2_b.up.sql", "c2old", "c2mid"}, {3, "3_c.up.sql", "c3", nil}},
		"applied empty":             {{1, "1_a.up.sql", "c1", ""}},
		"applied an earlier text":   {{2, "2_b.up.sql", "c2old", "c2old"}},
		"the file's own identity":   {{2, "2_b.up.sql", "c2", "c2"}},
		"a later replaced identity": {{2, "2_b.up.sql", "c2mid", "c2"}},
		"unnamed":                   {{1, nil, nil, nil}, {3, nil, "c3", nil}},
		"empty name":                {{1, "", "c1", "c1"}},
		"no checksum":               {{1, "1_a.up.sql", nil, "c1"}},
		"another identity":          {{1, "1_a.up.sql", "other", "c1"}},
		"another text":              {{1, "1_a.up.sql", "c1", "bogus"}},
		"no file":                   {{9, "9_z.up.sql", "c9", "c9"}},
		"every kind":                {{1, nil, nil, nil}, {2, "2_b.up.sql", "c2", "c2"}, {3, "3_c.up.sql", "c3", "bogus"}, {9, "9_z.up.sql", "c9", "c9"}},
		"backfill and no file":      {{1, nil, nil, nil}, {2, "2_b.up.sql", "c2old", nil}, {9, "9_z.up.sql", "c9", nil}},
		"two refusals":              {{1, "1_a.up.sql", "other", "c1"}, {3, "3_c.up.sql", "c3", "bogus"}},
	}
	for name, rows := range craftedRows {
		var wantRows string
		if name == "unnamed" {
			wantRows = "1|1_a.up.sql|c1|<null>,3|3_c.up.sql|c3|<null>"
		}
		for _, versionType := range []string{"bigint", "integer", "smallint"} {
			scenarios = append(scenarios, recheckScenario{
				name: name + ", " + versionType, versionType: versionType, migrations: crafted, rows: rows,
				accepts:   name == "applied an earlier text" || name == "unnamed",
				emptyName: name == "empty name", wantRows: wantRows,
			})
		}
	}
	scenarios = append(scenarios, recheckScenario{
		name: "matching, a version column scanning cannot read", versionType: "oid", migrations: crafted,
		rows: craftedRows["matching"], unreadable: true,
	})
	scenarios = append(scenarios, recheckScenario{
		name: "PostgreSQL bytea column uses the string scan", versionType: "bigint", nameType: "bytea",
		migrations: crafted, rows: []recheckRow{{1, []byte("1_a.up.sql"), "c1", "c1"}},
	})
	refused, backfilled := 0, 0
	for i, s := range scenarios {
		old, fresh := fmt.Sprintf("recheck_old_%d", i), fmt.Sprintf("recheck_new_%d", i)
		recheckTable(t, ctx, conn, old, s)
		recheckTable(t, ctx, conn, fresh, s)
		before := recheckTableRows(t, ctx, conn, fresh)
		read, wantErr := recheckReference(ctx, conn, old)
		if (wantErr != nil) != s.unreadable {
			t.Fatalf("%s: reading every row answered %v, want an error %t", s.name, wantErr, s.unreadable)
		}
		actual, readErr := readRecorded(ctx, conn, old, IdentityColumnNames)
		if !reflect.DeepEqual(actual, read) || fmt.Sprint(readErr) != fmt.Sprint(wantErr) {
			t.Errorf("%s: shared reader returned %v, %v; PostgreSQL string scan returned %v, %v", s.name, actual, readErr, read, wantErr)
		}
		var wantFixes []Fix
		if wantErr == nil {
			wantFixes, wantErr = reconcileRows(ctx, conn, old, s.migrations, read)
		}
		gotFixes, gotErr := recheckAll(ctx, conn, fresh, s.migrations)
		if s.accepts && gotErr != nil {
			t.Errorf("%s: known migration records must be accepted: %v", s.name, gotErr)
		}
		if s.edited != 0 {
			var refusal *Refusal
			if !errors.As(gotErr, &refusal) || !refusal.Text || refusal.Recorded.Version != s.edited || refusal.Recorded.Unnamed || refusal.Recorded.Applied != "edited" {
				t.Errorf("%s: want an applied-text refusal for named version %d, got %v", s.name, s.edited, gotErr)
			}
		}
		if s.emptyName {
			var refusal *Refusal
			if !errors.As(gotErr, &refusal) || refusal.Text || refusal.Recorded.Unnamed || refusal.Recorded.Identity.Name != "" {
				t.Errorf("%s: want an identity refusal for a present but empty name, got %v", s.name, gotErr)
			}
		}
		if !reflect.DeepEqual(gotFixes, wantFixes) || strings.ReplaceAll(fmt.Sprint(gotErr), fresh, old) != fmt.Sprint(wantErr) {
			t.Errorf("%s: recheckAll answered %v, %v; reading every row and Reconcile answered %v, %v", s.name, gotFixes, gotErr, wantFixes, wantErr)
		}
		persisted := recheckTableRows(t, ctx, conn, fresh)
		if want := recheckTableRows(t, ctx, conn, old); persisted != want {
			t.Errorf("%s: recheckAll left the rows %s; reading every row and Reconcile left %s", s.name, persisted, want)
		}
		if gotErr != nil && persisted != before {
			t.Errorf("%s: a refusal changed rows from %s to %s", s.name, before, persisted)
		}
		if s.wantRows != "" && persisted != s.wantRows {
			t.Errorf("%s: backfill stored %s, want %s", s.name, persisted, s.wantRows)
		}
		if wantErr != nil {
			refused++
		}
		if len(wantFixes) > 0 {
			backfilled++
		}
	}
	if refused == 0 || backfilled == 0 {
		t.Fatalf("%d scenarios refused and %d backfilled, so the comparison does not reach every judgement", refused, backfilled)
	}
}
