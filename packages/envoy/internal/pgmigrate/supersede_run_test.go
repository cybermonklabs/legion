package pgmigrate

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/testpg"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestPlanRunSkipsOnlyWhereTheRunHasTheSuperseder(t *testing.T) {
	t.Parallel()
	old := Migration{Version: 1, Name: "0001_old.up.sql", Checksum: sha256Hex("old")}
	id := old.Identity()
	newer := Migration{Version: 3, Name: "0003_new.up.sql", Checksum: sha256Hex("new"), Supersedes: &id}
	set := []Migration{old, {Version: 2, Name: "0002_between.up.sql"}, newer}
	for _, tc := range []struct {
		name     string
		recorded map[int]bool
		selected []int
		mode     RunMode
		want     []int
	}{
		{name: "both selected", selected: []int{1, 2, 3}, want: []int{2, 3}},
		{name: "prefix leaves N out", selected: []int{1, 2}, want: []int{1, 2}},
		{name: "exact runs both", selected: []int{1, 3}, mode: ExactRun, want: []int{1, 3}},
		{name: "N already recorded repairs L", selected: []int{1, 2, 3}, recorded: map[int]bool{3: true}, want: []int{2, 3}},
		{name: "recorded N repairs selected L below target", selected: []int{1}, recorded: map[int]bool{3: true}, want: []int{3}},
		{name: "applied L runs N", selected: []int{1, 2, 3}, recorded: map[int]bool{1: true}, want: []int{2, 3}},
		{name: "skip without N reruns N", selected: []int{1, 2, 3}, recorded: map[int]bool{1: true, 2: true}, want: []int{3}},
		{name: "everything recorded", selected: []int{1, 2, 3}, recorded: map[int]bool{1: true, 2: true, 3: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan := PlanRun(set, tc.recorded, func(v int) bool { return slices.Contains(tc.selected, v) }, tc.mode)
			if got := versionsOf(plan.Steps); !slices.Equal(got, tc.want) {
				t.Fatalf("steps = %v; want %v", got, tc.want)
			}
			if tc.mode == ExactRun {
				for _, step := range plan.Steps {
					if step.Supersedes != nil {
						t.Fatalf("exact step %s would record a skip", step.Name)
					}
				}
			}
		})
	}
	set = append(set, Migration{Version: 4, Name: "0004_baseline.up.sql", Baseline: &Baseline{Covers: []Covered{CoveredRecord(old), CoveredRecord(newer)}}})
	if plan := PlanRun(set, nil, Through(4), NormalRun); plan.Baseline == nil {
		t.Fatal("normal run did not select the baseline covering both")
	}
	if plan := PlanRun(set, nil, Through(4), ExactRun); plan.Baseline != nil || !slices.Equal(versionsOf(plan.Steps), []int{1, 2, 3, 4}) {
		t.Fatalf("exact run = %+v; want individual files and no baseline execution", plan)
	}
}

func TestRecordSupersedingWritesBothRowsAtomically(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                                  string
		existingOld, existingNew, earlierText bool
		suppressedVersion                     int
		transactional, repair, wantError      bool
		wantRecorded                          []int
	}{
		{name: "both new", wantRecorded: []int{2, 1}},
		{name: "preserve applied L", existingOld: true, wantRecorded: []int{2}},
		{name: "N conflict writes neither", existingNew: true, wantError: true},
		{name: "N records an earlier accepted text", earlierText: true, wantRecorded: []int{2, 1}},
		{name: "suppressed N writes neither", suppressedVersion: 2, wantError: true},
		{name: "suppressed required L writes neither", suppressedVersion: 1, wantError: true},
		{name: "preserve applied L when duplicate insert is suppressed", existingOld: true, suppressedVersion: 1, wantRecorded: []int{2}},
		{name: "suppressed N rolls back migration SQL", suppressedVersion: 2, transactional: true, wantError: true},
		{name: "suppressed required L rolls back migration SQL", suppressedVersion: 1, transactional: true, wantError: true},
		{name: "repair refuses suppressed absent L", existingNew: true, suppressedVersion: 1, repair: true, wantError: true},
		{name: "repair preserves applied L when duplicate insert is suppressed", existingOld: true, existingNew: true, suppressedVersion: 1, repair: true},
		{name: "repair records absent L", existingNew: true, repair: true, wantRecorded: []int{1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			conn := connect(t, ctx, testpg.URL(t))
			if _, err := conn.Exec(ctx, "create table versions (version bigint primary key, applied_at timestamptz not null default now(), "+IdentityColumns+")"); err != nil {
				t.Fatal(err)
			}
			first := Identity{Name: "0001_first.up.sql", Checksum: sha256Hex("first")}
			old := Migration{Version: 1, Name: "0001_old.up.sql", Checksum: sha256Hex("old"), Replaces: []Identity{first}}
			id := old.Identity()
			newer := Migration{Version: 2, Name: "0002_new.up.sql", Checksum: sha256Hex("new"), Supersedes: &id}
			if tc.earlierText {
				newer.Replaces = []Identity{{Name: newer.Name, Checksum: sha256Hex("earlier N")}}
				newer.AppliedAs = newer.Replaces[0].Checksum
			}
			set := []Migration{old, newer}
			if tc.existingOld {
				if err := Record(ctx, conn, "versions", old); err != nil {
					t.Fatal(err)
				}
				if _, err := conn.Exec(ctx, "update versions set applied_at = '2000-01-01 UTC'"); err != nil {
					t.Fatal(err)
				}
			}
			if tc.existingNew {
				if err := Record(ctx, conn, "versions", newer); err != nil {
					t.Fatal(err)
				}
			}
			if tc.suppressedVersion != 0 {
				for _, statement := range []string{
					"create function suppress_version() returns trigger language plpgsql as $$ begin return null; end $$",
					fmt.Sprintf("create trigger suppress_version before insert on versions for each row when (new.version = %d) execute function suppress_version()", tc.suppressedVersion),
				} {
					if _, err := conn.Exec(ctx, statement); err != nil {
						t.Fatal(err)
					}
				}
			}
			q := versionTable(conn)
			var tx pgx.Tx
			var err error
			if tc.transactional {
				tx, err = conn.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(ctx)
				if _, err := tx.Exec(ctx, "create table migration_effect (id integer)"); err != nil {
					t.Fatal(err)
				}
				q = tx
			}
			var result RecordResult
			if tc.repair {
				result, err = RepairSuperseded(ctx, q, "versions", set, newer)
			} else {
				result, err = RecordSuperseding(ctx, q, "versions", set, newer)
			}
			recorded := result.Versions
			if !slices.Equal(recorded, tc.wantRecorded) || (recorded == nil) != (tc.wantRecorded == nil) {
				t.Errorf("recorded = %#v; want %#v", recorded, tc.wantRecorded)
			}
			if tc.wantError {
				if err == nil {
					t.Error("record succeeded although a required insert was refused")
				}
				if tx != nil {
					if err := tx.Rollback(ctx); err != nil {
						t.Fatal(err)
					}
					var absent bool
					if err := conn.QueryRow(ctx, "select to_regclass('migration_effect') is null").Scan(&absent); err != nil || !absent {
						t.Errorf("migration SQL rolled back = %t, %v", absent, err)
					}
				}
				rows, err := ReadRecorded(ctx, conn, "versions")
				if err != nil {
					t.Fatal(err)
				}
				var want []Recorded
				if tc.existingOld {
					want = append(want, Recorded{Version: 1, Identity: first, Applied: old.Checksum})
				}
				if tc.existingNew {
					want = append(want, Recorded{Version: 2, Identity: Identity{Name: "0002_new.up.sql", Checksum: sha256Hex("new")}, Applied: sha256Hex("new")})
				}
				if !slices.Equal(rows, want) {
					t.Errorf("rows after refusal = %+v; want %+v", rows, want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			rows, err := ReadRecorded(ctx, conn, "versions")
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) != 2 || rows[0].Identity != first || rows[1].Identity != newer.RecordedIdentity() {
				t.Fatalf("rows = %+v", rows)
			}
			want := newer.AppliedChecksum()
			if tc.existingOld {
				want = old.Checksum
			}
			if rows[0].Applied != want || rows[1].Applied != newer.AppliedChecksum() {
				t.Fatalf("rows = %+v; want L text %s", rows, want)
			}
			if tc.existingOld {
				var unchanged bool
				if err := conn.QueryRow(ctx, "select applied_at = '2000-01-01 UTC' from versions where version = 1").Scan(&unchanged); err != nil || !unchanged {
					t.Fatalf("applied_at preserved = %t, %v", unchanged, err)
				}
			}
		})
	}
}

func TestJudgeAcceptsSupersederTextsAndRefusesAnOlderReleaseSafely(t *testing.T) {
	t.Parallel()
	old := Migration{Version: 1, Name: "0001_old.up.sql", Checksum: sha256Hex("old")}
	id := old.Identity()
	first := Identity{Name: "0002_first.up.sql", Checksum: sha256Hex("new first")}
	newer := Migration{Version: 2, Name: "0002_new.up.sql", Checksum: sha256Hex("new"), Replaces: []Identity{first}, Supersedes: &id}
	for _, text := range []string{first.Checksum, newer.Checksum} {
		rows := []Recorded{{Version: 1, Identity: id, Applied: text}, {Version: 2, Identity: first, Applied: text}}
		if _, err := Reconcile([]Migration{old, newer}, rows); err != nil {
			t.Fatal(err)
		}
		_, err := Reconcile([]Migration{old}, rows)
		if err == nil || !strings.Contains(err.Error(), old.Name) || !strings.Contains(err.Error(), first.Name) || !strings.Contains(err.Error(), "newest release") {
			t.Fatalf("older refusal = %v", err)
		}
		if strings.Contains(err.Error(), "reset") || strings.Contains(err.Error(), "replaces") {
			t.Fatalf("unsafe advice: %v", err)
		}
	}
	rows := []Recorded{{Version: 1, Identity: id, Applied: newer.Checksum}}
	_, err := Reconcile([]Migration{old}, rows)
	if err == nil || !strings.Contains(err.Error(), old.Name) || strings.Contains(err.Error(), "reset") || strings.Contains(err.Error(), "replaces") {
		t.Fatalf("refusal after N rollback = %v", err)
	}
	check := CheckRecorded([]Migration{old, newer}, nil)
	var report strings.Builder
	check.Write(&report)
	if !strings.Contains(report.String(), "next boot skips "+old.Name) || !strings.Contains(report.String(), newer.Name) {
		t.Fatalf("pending report: %s", report.String())
	}
	check = CheckRecorded([]Migration{old, newer}, []Recorded{{Version: 1, Identity: id, Applied: first.Checksum}, {Version: 2, Identity: first, Applied: first.Checksum}})
	report.Reset()
	check.Write(&report)
	if !strings.Contains(report.String(), "skipped "+old.Name) || !strings.Contains(report.String(), newer.Name) {
		t.Fatalf("skipped report: %s", report.String())
	}
}
