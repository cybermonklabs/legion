package pgmigrate

import (
	"context"
	"fmt"
	"math"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg"
)

type recheckRow struct {
	version                 int
	name, checksum, applied any
}

func recheckTable(t *testing.T, ctx context.Context, conn *pgx.Conn, name, versionType string, rows []recheckRow) {
	t.Helper()
	if _, err := conn.Exec(ctx, "create table "+name+" (version "+versionType+" primary key, applied_at timestamptz not null default now(), "+IdentityColumns+")"); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if _, err := conn.Exec(ctx, "insert into "+name+" (version, name, checksum, applied_checksum) values ($1, $2, $3, $4)", row.version, row.name, row.checksum, row.applied); err != nil {
			t.Fatal(err)
		}
	}
}

func recheckTableRows(t *testing.T, ctx context.Context, conn *pgx.Conn, name string) string {
	t.Helper()
	var rows string
	if err := conn.QueryRow(ctx, "select coalesce(string_agg(format('%s|%s|%s|%s', version, coalesce(name, '<null>'), coalesce(checksum, '<null>'), coalesce(applied_checksum, '<null>')), ',' order by version), '') from "+name).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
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
	repo, err := LoadBuilt(os.DirFS("../dispatch/store"), "migrations")
	if err != nil {
		t.Fatal(err)
	}
	if len(repo) <= 600 {
		t.Fatalf("the store's migrations hold %d files, and the test reads more than 600: its path is no longer the store's migrations", len(repo))
	}
	var recorded, unnamed, edited []recheckRow
	for i, m := range repo {
		identity := m.RecordedIdentity()
		row := recheckRow{m.Version, identity.Name, identity.Checksum, m.AppliedChecksum()}
		recorded = append(recorded, row)
		if i%7 == 0 {
			row.name, row.checksum, row.applied = nil, nil, nil
		}
		unnamed = append(unnamed, row)
		if i == len(repo)/2 {
			row.applied = "edited"
		}
		edited = append(edited, row)
	}
	type scenario struct {
		name        string
		versionType string
		migrations  []Migration
		rows        []recheckRow
		unreadable  bool
	}
	scenarios := []scenario{
		{"every repo migration recorded", "bigint", repo, recorded, false},
		{"every seventh repo migration unnamed", "bigint", repo, unnamed, false},
		{"one repo migration's applied text edited", "bigint", repo, edited, false},
		{"every repo migration recorded, a version past the files", "bigint", repo, append(slices.Clone(recorded), recheckRow{99991231235959, "99991231235959_z.up.sql", "c", "c"}), false},
		{"empty", "bigint", crafted, nil, false},
	}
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
		for _, versionType := range []string{"bigint", "integer"} {
			scenarios = append(scenarios, scenario{name + ", " + versionType, versionType, crafted, rows, false})
		}
	}
	scenarios = append(scenarios, scenario{"matching, a version column scanning cannot read", "oid", crafted, craftedRows["matching"], true})
	refused, backfilled := 0, 0
	for i, s := range scenarios {
		old, fresh := fmt.Sprintf("recheck_old_%d", i), fmt.Sprintf("recheck_new_%d", i)
		recheckTable(t, ctx, conn, old, s.versionType, s.rows)
		recheckTable(t, ctx, conn, fresh, s.versionType, s.rows)
		read, wantErr := readRecorded(ctx, conn, old, IdentityColumnNames)
		if (wantErr != nil) != s.unreadable {
			t.Fatalf("%s: reading every row answered %v, want an error %t", s.name, wantErr, s.unreadable)
		}
		var wantFixes []Fix
		if wantErr == nil {
			wantFixes, wantErr = reconcileRows(ctx, conn, old, s.migrations, read)
		}
		gotFixes, gotErr := recheckAll(ctx, conn, fresh, s.migrations)
		if !reflect.DeepEqual(gotFixes, wantFixes) || strings.ReplaceAll(fmt.Sprint(gotErr), fresh, old) != fmt.Sprint(wantErr) {
			t.Errorf("%s: recheckAll answered %v, %v; reading every row and Reconcile answered %v, %v", s.name, gotFixes, gotErr, wantFixes, wantErr)
		}
		if got, want := recheckTableRows(t, ctx, conn, fresh), recheckTableRows(t, ctx, conn, old); got != want {
			t.Errorf("%s: recheckAll left the rows %s; reading every row and Reconcile left %s", s.name, got, want)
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

func TestRawVersionReadsADigitVersionAsScanningItDoes(t *testing.T) {
	t.Parallel()
	for _, text := range []string{"", "0", "7", "007", "-1", "+1", "1a", " 1", "1 ", "20261224052013", strconv.Itoa(math.MaxInt), strconv.Itoa(math.MaxInt) + "0", "9223372036854775808", "99999999999999999999"} {
		got, ok := rawVersion([]byte(text))
		want, err := strconv.ParseInt(text, 10, strconv.IntSize)
		digits := text != ""
		for _, c := range text {
			digits = digits && '0' <= c && c <= '9'
		}
		switch {
		case !digits && ok:
			t.Errorf("rawVersion(%q) read %d; want it left to scanning, as the text is not all digits", text, got)
		case digits && (ok != (err == nil) || ok && int64(got) != want):
			t.Errorf("rawVersion(%q) = %d, %t; strconv.ParseInt reads %d, %v", text, got, ok, want, err)
		}
	}
}
