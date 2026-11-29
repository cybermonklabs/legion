package evalbench_test

import (
	"fmt"
	"os"
	"slices"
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

// logged is whether a line of lines holds want.
func logged(lines []string, want string) bool {
	return slices.ContainsFunc(lines, func(line string) bool { return strings.Contains(line, want) })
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
// mode, as head mode's main arm then needs: Load says so, and writes INFRA's logged evals and
// their readings, whose day rows record the build named. Without a build named it is refused as
// this head's mode refuses one, before it writes a row.
func TestTheBaseModeLoadsABaseOfEveryDerivedTableInThisHeadsMode(t *testing.T) {
	database := storetest.Open(t)
	if _, _, err := load(t, database, small(true, "")); err == nil || !strings.Contains(err.Error(), "name the build") {
		t.Fatalf("-base with no build named into a base of every derived table answered %v, want the refusal that asks for the build", err)
	}
	counts, lines, err := load(t, database, small(true, builtBy))
	if err != nil {
		t.Fatalf("-base into a base of every derived table: %v", err)
	}
	if !logged(lines, "loaded in this head's mode") {
		t.Errorf("the load logged %q, none of it naming a load in this head's mode", lines)
	}
	if counts["eval_versions"] == 0 || counts["eval_readings"] == 0 {
		t.Errorf("the load wrote %d eval versions and %d readings, want INFRA's logged evals and their readings, as this head's mode writes them (counts %v)",
			counts["eval_versions"], counts["eval_readings"], counts.Lines())
	}
	if built := count(t, database, `select count(*) from eval_days where built_by = $1`, builtBy); built == 0 {
		t.Errorf("no day row records the build named, %s (counts %v)", builtBy, counts.Lines())
	}
	t.Logf("-base loaded a base of every derived table in this head's mode: %v", counts.Lines())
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
		t.Fatalf("-base into a base of no day rows: %v", err)
	}
	if !logged(lines, "lacks 1 of this head's") || !logged(lines, evalfixture.HeadTable) {
		t.Errorf("the load logged %q, none of it naming the one derived table the base lacks, %s", lines, evalfixture.HeadTable)
	}
	if counts["issues"] == 0 || counts["eval_versions"] != 0 || counts["eval_readings"] != 0 {
		t.Errorf("the load wrote %d issues, %d eval versions and %d readings, want the history with no eval and no reading (counts %v)",
			counts["issues"], counts["eval_versions"], counts["eval_readings"], counts.Lines())
	}
	if _, held := counts[evalfixture.HeadTable]; held {
		t.Errorf("the load counted %s, which the base does not hold (counts %v)", evalfixture.HeadTable, counts.Lines())
	}
}
