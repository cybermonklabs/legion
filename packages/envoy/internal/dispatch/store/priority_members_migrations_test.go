package store

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const (
	priorityMembersTableVersion = 20261203101732
	priorityMembersFillVersion  = 20261203101733
)

// TestPriorityMembersMigrationsTakeNoAccessExclusiveLockOnReadTables proves that applying the two
// priority_members migrations (20261203101732 and 20261203101733) takes no ACCESS EXCLUSIVE lock
// on any table that long reads hold (`issues`, `asks`, `graph_nodes`, `graph_tuples`,
// `artifacts`, or `priority_tuples`), verified both by reading pg_locks from a second connection
// while each migration's transaction is open and by pgmigrate's own census under a 1-byte table
// limit.
//
// Negative control: adding an ALTER TABLE issues statement (which takes AccessExclusiveLock) to
// 20261203101732 fails the pg_locks check; adding an INSERT statement to 20261203101732 removes
// its catalog-only exemption and fails the 1-byte census check.
func TestPriorityMembersMigrationsTakeNoAccessExclusiveLockOnReadTables(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	beforeVersion := migrationBefore(t, priorityMembersTableVersion)

	// Part 1: observe real pg_locks from a second connection while each migration's transaction
	// holds its locks before commit.
	db := openMigratedTestStore(t, beforeVersion)
	existingTables := map[string]bool{}
	rows, err := db.Pool.Query(ctx, `
		select relname from pg_class
		where relnamespace = current_schema()::regnamespace and relkind in ('r', 'p')
	`)
	if err != nil {
		t.Fatalf("list tables before priority_members migrations: %v", err)
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			t.Fatalf("scan existing table name: %v", err)
		}
		existingTables[name] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read existing tables: %v", err)
	}

	forbiddenAE := map[string]bool{
		"issues":          true,
		"asks":            true,
		"graph_nodes":     true,
		"graph_tuples":    true,
		"artifacts":       true,
		"priority_tuples": true,
	}

	type lockSpec struct {
		file                string
		wantAboveAccessRead map[string][]string
	}
	specs := []lockSpec{
		{
			file: "20261203101732_priority_members.up.sql",
			wantAboveAccessRead: map[string][]string{
				"issues":          {"ShareRowExclusiveLock"},
				"priority_tuples": {"ShareRowExclusiveLock"},
			},
		},
		{
			file:                "20261203101733_priority_members_fill.up.sql",
			wantAboveAccessRead: map[string][]string{},
		},
	}

	conn, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect migration runner connection: %v", err)
	}
	defer conn.Close(ctx)

	var runnerPID int32
	if err := conn.QueryRow(ctx, `select pg_backend_pid()`).Scan(&runnerPID); err != nil {
		t.Fatalf("read runner backend pid: %v", err)
	}

	for _, spec := range specs {
		sqlBytes, err := migrationFiles.ReadFile("migrations/" + spec.file)
		if err != nil {
			t.Fatalf("read %s: %v", spec.file, err)
		}
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatalf("begin %s: %v", spec.file, err)
		}
		if _, err := tx.Exec(ctx, string(sqlBytes)); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("apply %s: %v", spec.file, err)
		}

		// Read pg_locks from a second connection (db.Pool) while tx still holds all its locks.
		lockRows, err := db.Pool.Query(ctx, `
			select c.relname, l.mode
			from pg_locks l
			join pg_class c on c.oid = l.relation
			where l.pid = $1
			  and l.locktype = 'relation'
			  and l.granted
			  and l.database = (select oid from pg_database where datname = current_database())
			  and c.relnamespace = current_schema()::regnamespace
			order by c.relname, l.mode
		`, runnerPID)
		if err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("read pg_locks during %s: %v", spec.file, err)
		}
		aboveRead := map[string][]string{}
		for lockRows.Next() {
			var rel, mode string
			if err := lockRows.Scan(&rel, &mode); err != nil {
				lockRows.Close()
				_ = tx.Rollback(ctx)
				t.Fatalf("scan lock row during %s: %v", spec.file, err)
			}
			if !existingTables[rel] {
				continue
			}
			t.Logf("%s lock on existing table %s: %s", spec.file, rel, mode)
			if forbiddenAE[rel] && mode == "AccessExclusiveLock" {
				t.Errorf("%s took AccessExclusiveLock on %s, which long reads hold", spec.file, rel)
			}
			if mode != "AccessShareLock" {
				aboveRead[rel] = append(aboveRead[rel], mode)
			}
		}
		if err := lockRows.Err(); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("iterate lock rows during %s: %v", spec.file, err)
		}

		for rel, modes := range aboveRead {
			want := spec.wantAboveAccessRead[rel]
			if !slices.Equal(modes, want) {
				t.Errorf("%s locked existing table %s with %v, want %v", spec.file, rel, modes, want)
			}
		}
		for rel, want := range spec.wantAboveAccessRead {
			if got := aboveRead[rel]; !slices.Equal(got, want) {
				t.Errorf("%s locked existing table %s with %v, want %v", spec.file, rel, got, want)
			}
		}

		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit %s: %v", spec.file, err)
		}
	}

	// Part 2: pgmigrate pre-deploy census with a 1-byte table limit exempts 20261203101732 as
	// catalog-only and passes 20261203101733 with zero refusals.
	censusDB := openMigratedTestStore(t, beforeVersion)
	report, err := census(ctx, censusDB.Pool.Config().ConnString(),
		migrationsThrough(t, priorityMembersFillVersion), pgmigrate.CensusOptions{TableLimit: 1})
	if err != nil {
		t.Fatalf("census: %v", err)
	}
	if report.Refused() {
		t.Fatalf("priority_members migrations refused by 1-byte census: %v\n%s", refusals(report), reportText(report))
	}
	if len(report.Pending) != 2 {
		t.Fatalf("pending = %d, want 2 (%v)", len(report.Pending), report.Pending)
	}
	const wantExemption = "set and create table and create index and create function and create trigger"
	if got := report.Pending[0].TableSizeExemption; got != wantExemption {
		t.Errorf("20261203101732 TableSizeExemption = %q, want %q", got, wantExemption)
	}
	for _, tbl := range report.Pending[1].Tables {
		if tbl.Exists {
			t.Errorf("20261203101733 touched existing table %s, want only new table priority_members_fill", tbl.Name)
		}
	}

	// Part 3: verify trigger creation order in 20261203101732 matches writer lock order
	// (issues before priority_tuples).
	sqlBytes, err := migrationFiles.ReadFile("migrations/20261203101732_priority_members.up.sql")
	if err != nil {
		t.Fatalf("read 20261203101732: %v", err)
	}
	text := string(sqlBytes)
	placed := -1
	for _, trig := range []struct{ name, table string }{
		{"issues_priority_members_insert", "issues"},
		{"issues_priority_members_parent", "issues"},
		{"priority_tuples_priority_members", "priority_tuples"},
	} {
		re := regexp.MustCompile(`(?s)create constraint trigger ` + trig.name + `\s.*? on ` + trig.table + `\s`)
		at := re.FindStringIndex(text)
		if at == nil {
			t.Fatalf("20261203101732 does not create constraint trigger %s on %s", trig.name, trig.table)
		}
		if at[0] < placed {
			t.Fatalf("20261203101732 creates %s at %d before the previous trigger at %d", trig.name, at[0], placed)
		}
		placed = at[0]
	}
	if got := pgmigrate.TouchedTables(text); !slices.Equal(got, []string{"issues", "priority_members", "priority_tuples"}) {
		t.Errorf("20261203101732 TouchedTables = %v, want [issues priority_members priority_tuples]", got)
	}
	if !strings.Contains(reportText(report), "from which the migration is exempt because its statements are only "+wantExemption) {
		t.Errorf("census report missing exemption line:\n%s", reportText(report))
	}
}
