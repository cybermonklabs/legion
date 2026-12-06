package main

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/evals/evalfixture"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

// owed is what the wait in mode finds owed on its first poll of database, as the refusal of a wait
// whose time has already run out names it, or the poll's own refusal.
func owed(t *testing.T, database *store.Store, mode string) string {
	t.Helper()
	_, _, err := awaitConsumers(t.Context(), database.Pool, mode, "main-at-the-base", time.Nanosecond, nil)
	if err == nil {
		t.Fatalf("in mode %s the consumers of an empty store caught up on the first poll", mode)
	}
	return err.Error()
}

// TestTheMainArmsWaitAtABaseOfEveryDerivedTableOwesWhatThisHeadsOwes: at a base whose catalog
// holds every one of this head's derived tables, which evalbench's -base loads in this head's
// mode, main's server runs this head's consumers, so the wait of head mode's main arm
// (base-delivery) owes what this head's wait owes, the refresher's walk and a day row among it. At
// a base whose catalog holds none of this head's day rows, as main at the commit this head merges
// today, it owes none of the refresher's. A base that holds the day rows and lacks two of the
// other derived tables, which -base refuses to load, the wait refuses too, naming both.
func TestTheMainArmsWaitAtABaseOfEveryDerivedTableOwesWhatThisHeadsOwes(t *testing.T) {
	ctx := t.Context()
	full := storetest.Open(t)
	head, arm := owed(t, full, "head"), owed(t, full, "base-delivery")
	for _, part := range []string{"the delivery/ walk", "a day row"} {
		if !strings.Contains(arm, part) {
			t.Errorf("at a base of every derived table the main arm's wait owes %q, which does not name %q", arm, part)
		}
	}
	if arm != head {
		t.Errorf("at a base of every derived table the main arm's wait owes %q, want what this head's owes, %q", arm, head)
	}

	noDayRows := storetest.Open(t)
	if _, err := noDayRows.Pool.Exec(ctx, `drop table `+evalfixture.HeadTable+` cascade`); err != nil {
		t.Fatalf("drop %s: %v", evalfixture.HeadTable, err)
	}
	if got := owed(t, noDayRows, "base-delivery"); strings.Contains(got, "the delivery/ walk") || strings.Contains(got, "a day row") {
		t.Errorf("at a base of no day rows the main arm's wait owes %q, want none of the refresher's", got)
	}

	partial := storetest.Open(t)
	lacked := []string{"issue_filings", "eval_figure_cuts_stale"}
	for _, table := range lacked {
		if _, err := partial.Pool.Exec(ctx, `drop table `+table+` cascade`); err != nil {
			t.Fatalf("drop %s: %v", table, err)
		}
	}
	got := owed(t, partial, "base-delivery")
	for _, table := range append([]string{evalfixture.HeadTable}, lacked...) {
		if !strings.Contains(got, table) {
			t.Errorf("at a base that holds %s and lacks %v the main arm's wait answered %q, which does not name %s", evalfixture.HeadTable, lacked, got, table)
		}
	}
}
