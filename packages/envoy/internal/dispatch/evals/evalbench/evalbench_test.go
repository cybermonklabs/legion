package evalbench_test

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/evals"
	"github.com/sjawhar/envoy/internal/dispatch/evals/evalbench"
	"github.com/sjawhar/envoy/internal/dispatch/evals/evalfixture"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

// builtBy is the build a test's loads in this head's mode name, as job.sh names the stamped
// commit of the server that migrated the database.
const builtBy = "main-at-the-base"

// small is a load small enough for a test: a thousandth of INFRA's stated rate, its history ending
// a week after the readings' floor (evals.MeasuredAtFloor), so a load in this head's mode spreads
// its readings over seven days.
func small(base bool, built string) evalbench.Spec {
	return evalbench.Spec{Now: evals.MeasuredAtFloor.AddDate(0, 0, 7), Seed: 2916, Scale: 0.001, Base: base, BuiltBy: built}
}

// load runs evalbench.Load into database and answers its counts, the lines it logged and its
// error.
func load(t *testing.T, database *store.Store, spec evalbench.Spec) (evalbench.Counts, []string, error) {
	t.Helper()
	var lines []string
	counts, err := evalbench.Load(t.Context(), database, spec, func(format string, args ...any) {
		lines = append(lines, fmt.Sprintf(format, args...))
	})
	return counts, lines, err
}

// count is one number a statement answers.
func count(t *testing.T, database *store.Store, statement string, args ...any) int64 {
	t.Helper()
	var answer int64
	if err := database.Pool.QueryRow(t.Context(), statement, args...).Scan(&answer); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
	return answer
}

// requireLoggedLoad checks the workload's two registered versions of a logged metric, a stored
// reading and a stored day row, then checks the supplied build on every loaded day row.
func requireLoggedLoad(t *testing.T, database *store.Store, built string) {
	t.Helper()
	const evalID = "INFRA/review-latency"
	var version int
	var source string
	if err := database.Pool.QueryRow(t.Context(), `select version, source from evals_current where eval_id = $1`, evalID).
		Scan(&version, &source); err != nil {
		t.Fatalf("read the workload's review-latency definition: %v", err)
	}
	if version != 2 || source != "logged" {
		t.Errorf("review-latency has version %d and source %q, want two registered versions of a logged eval", version, source)
	}
	var unit string
	if err := database.Pool.QueryRow(t.Context(), `select unit, source from eval_readings where eval_id = $1 and series = 'value' order by measured_at, id limit 1`, evalID).
		Scan(&unit, &source); err != nil {
		t.Fatalf("read a workload reading of review-latency: %v", err)
	}
	if unit != "minutes" || source != "evalbench" {
		t.Errorf("review-latency's reading has unit %q and source %q, want the workload's minutes from evalbench", unit, source)
	}
	var recordedBuild string
	if err := database.Pool.QueryRow(t.Context(), `select built_by from eval_days where eval_id = $1 and series = 'value' order by day limit 1`, evalID).
		Scan(&recordedBuild); err != nil {
		t.Fatalf("read the workload's logged day row: %v", err)
	}
	if recordedBuild != built {
		t.Errorf("the workload's day row records build %q, want the load's build %q", recordedBuild, built)
	}
	if other := count(t, database, `select count(*) from eval_days where built_by is distinct from $1`, built); other != 0 {
		t.Errorf("%d loaded day rows record another build, want every one to record %q", other, built)
	}
}

// drop drops tables from database, with what depends on them.
func drop(t *testing.T, database *store.Store, tables ...string) {
	t.Helper()
	for _, table := range tables {
		if _, err := database.Pool.Exec(t.Context(), `drop table `+table+` cascade`); err != nil {
			t.Fatalf("drop %s: %v", table, err)
		}
	}
}

// TestTheBaseModeLoadsABaseOfEveryDerivedTableInThisHeadsMode: -base into a database whose
// catalog holds every one of this head's derived tables, as main's does once a merge of main
// brings this head's migrations (this head's schema stands for it here), loads it in this head's
// mode, as head mode's main arm then needs: every day row it leaves records the build named. The
// days a rebuild of the migrating server recorded as moved over the empty store
// (eval_rebuild_moved) do not survive the load, which resets the refresher's rebuilds. Without a
// build named it is refused as this head's mode refuses one, before it writes a row.
func TestTheBaseModeLoadsABaseOfEveryDerivedTableInThisHeadsMode(t *testing.T) {
	database := storetest.Open(t)
	if _, _, err := load(t, database, small(true, "")); err == nil || !strings.Contains(err.Error(), "name the build") {
		t.Fatalf("-base with no build named into a base of every derived table answered %v, want the refusal that asks for the build", err)
	}
	if _, err := database.Pool.Exec(t.Context(), `insert into eval_rebuild_moved (rebuild_id, project_key, eval_id, day)
		values (1, 'INFRA', 'INFRA/deploy-frequency', current_date), (1, 'OPS', 'OPS/deploy-frequency', current_date - 1)`); err != nil {
		t.Fatalf("record two days a rebuild saw moved: %v", err)
	}
	counts, lines, err := load(t, database, small(true, builtBy))
	if err != nil {
		t.Fatalf("-base into a base of every derived table: %v; load log: %v", err, lines)
	}
	requireLoggedLoad(t, database, builtBy)
	if moved := count(t, database, `select count(*) from eval_rebuild_moved`); moved != 0 {
		t.Errorf("the load left %d of the days a rebuild saw moved before it, want none: its reset of the refresher's rebuilds leaves their records", moved)
	}
	t.Logf("-base loaded a base of every derived table in this head's mode: %v", counts.Lines())
}

// TestTheBaseModeLoadsABaseOfEveryDerivedTableLackingTheRecordOfMovedDaysInThisHeadsMode: the
// day-row refresher's record of the days statements moved (eval_rebuild_moved) is none of this
// head's derived tables, and a base whose migration of the stored figures created their tables and
// not that record holds every derived table without it. Such a base is of this head's mode, and
// -base loads it, its reset clearing that record only where the catalog holds it. Here the base is
// this head's schema less that record.
func TestTheBaseModeLoadsABaseOfEveryDerivedTableLackingTheRecordOfMovedDaysInThisHeadsMode(t *testing.T) {
	database := storetest.Open(t)
	drop(t, database, "eval_rebuild_moved")
	if head, lacks, err := evalfixture.BaseMode(t.Context(), database.Pool); err != nil || !head || len(lacks) != 0 {
		t.Fatalf("BaseMode of a base of every derived table lacking eval_rebuild_moved answered head %t lacking %v (%v), want this head's mode", head, lacks, err)
	}
	if _, lines, err := load(t, database, small(true, builtBy)); err != nil {
		t.Fatalf("-base into a base of every derived table lacking eval_rebuild_moved: %v; load log: %v", err, lines)
	}
	requireLoggedLoad(t, database, builtBy)
}

// TestTheBaseModeRefusesABaseThatHoldsTheDayRowsAndPartOfTheRest: a base that holds this head's
// day rows (evalfixture.HeadTable) and lacks two of the other derived tables is neither mode's:
// this head's needs every derived table, and the base's waits for no refresher of the day rows.
// -base refuses it, naming the day rows and both tables it lacks, before it writes a row.
func TestTheBaseModeRefusesABaseThatHoldsTheDayRowsAndPartOfTheRest(t *testing.T) {
	database := storetest.Open(t)
	lacked := []string{"issue_filings", "eval_figure_cuts_stale"}
	drop(t, database, lacked...)
	_, _, err := load(t, database, small(true, builtBy))
	if err == nil {
		t.Fatalf("-base into a base that holds %s and lacks %v was taken", evalfixture.HeadTable, lacked)
	}
	for _, table := range append([]string{evalfixture.HeadTable}, lacked...) {
		if !strings.Contains(err.Error(), table) {
			t.Errorf("-base into a base that holds %s and lacks %v answered %q, which does not name %s", evalfixture.HeadTable, lacked, err, table)
		}
	}
	if written := count(t, database, `select count(*) from projects`); written != 0 {
		t.Errorf("the refused load left %d projects, want none", written)
	}
}

// TestTheBaseModeLoadsABaseOfNoDayRowsInTheBasesMode: a base whose catalog holds none of this
// head's day rows (evalfixture.HeadTable) is loaded in the base's mode, whatever else of the
// derived tables it holds: Load names the tables it lacks, takes no build, and writes the history
// with no eval and no reading. Here the base is this head's schema less the day rows' table. Main at
// the commit this head merges, whose catalog holds two of the derived tables, is loaded so in the
// bench's Job, and evalfixture's TestTheBaseModeWritesTheSameHistoryIntoTheBaseSchema writes the
// smaller projects' history into it.
func TestTheBaseModeLoadsABaseOfNoDayRowsInTheBasesMode(t *testing.T) {
	database := storetest.Open(t)
	drop(t, database, evalfixture.HeadTable)
	counts, lines, err := load(t, database, small(true, ""))
	if err != nil {
		t.Fatalf("-base into a base of no day rows: %v; load log: %v", err, lines)
	}
	// The explicit scale 0.001 rounds the workload's 13,103-issue project to 13 issues.
	if issues := count(t, database, `select count(*) from issues where project_key = $1`, evalbench.Project); issues != 13 {
		t.Errorf("the scaled workload project holds %d issues, want 13", issues)
	}
	if counts["eval_versions"] != 0 || counts["eval_readings"] != 0 {
		t.Errorf("the base-mode load wrote %d eval versions and %d readings, want neither (counts %v)",
			counts["eval_versions"], counts["eval_readings"], counts.Lines())
	}
	if _, held := counts[evalfixture.HeadTable]; held {
		t.Errorf("the load counted %s, which the base does not hold (counts %v)", evalfixture.HeadTable, counts.Lines())
	}
}
