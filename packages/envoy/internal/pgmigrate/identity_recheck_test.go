package pgmigrate

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testpg"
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
	}
	scenarios := []scenario{
		{"every repo migration recorded", "bigint", repo, recorded},
		{"every seventh repo migration unnamed", "bigint", repo, unnamed},
		{"one repo migration's applied text edited", "bigint", repo, edited},
		{"every repo migration recorded, a version past the files", "bigint", repo, append(slices.Clone(recorded), recheckRow{99991231235959, "99991231235959_z.up.sql", "c", "c"})},
		{"empty", "bigint", crafted, nil},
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
	}
	for name, rows := range craftedRows {
		for _, versionType := range []string{"bigint", "integer"} {
			scenarios = append(scenarios, scenario{name + ", " + versionType, versionType, crafted, rows})
		}
	}
	refused, backfilled := 0, 0
	for i, s := range scenarios {
		old, fresh := fmt.Sprintf("recheck_old_%d", i), fmt.Sprintf("recheck_new_%d", i)
		recheckTable(t, ctx, conn, old, s.versionType, s.rows)
		recheckTable(t, ctx, conn, fresh, s.versionType, s.rows)
		read, err := readRecorded(ctx, conn, old, IdentityColumnNames)
		if err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
		wantFixes, wantErr := reconcileRows(ctx, conn, old, s.migrations, read)
		gotFixes, gotErr := recheckAll(ctx, conn, fresh, s.migrations)
		if !reflect.DeepEqual(gotFixes, wantFixes) || fmt.Sprint(gotErr) != fmt.Sprint(wantErr) {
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
