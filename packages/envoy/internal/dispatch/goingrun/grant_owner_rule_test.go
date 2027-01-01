package goingrun

import (
	"errors"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/ownerrule"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestARunsGrantIsRecordedOnlyUnderItsOwnerRule(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	execTest(t, database.Pool, `alter table going_run_grants enable row level security`)
	requests := storetest.Request(t, database).Pool
	ctx := store.WithViewer(t.Context(), store.Viewer{Person: "alice", Open: true})
	rules := []ownerrule.Rule{store.OwnerChecksGoingRunLimits, store.OwnerRecordsGoingRunGrant, store.OwnerStatesDerivedGraph}
	for _, only := range rules {
		alone := store.WithOwnerRules(ctx, "a route of this test", []ownerrule.Rule{only})
		if _, err := createRun(alone, requests, "alice", nil); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
			t.Fatalf("a route that declares only the rule %q creates a run: %v", only, err)
		}
	}
	declared := store.WithOwnerRules(ctx, "a route of this test", rules)
	run, err := createRun(declared, requests, "alice", nil)
	if err != nil {
		t.Fatal(err)
	}
	var runs, grants int
	var kind, login string
	if err := database.Pool.QueryRow(t.Context(), `select (select count(*) from going_runs), count(*) over (), kind, login
		from going_run_grants where run_id = $1`, run.ID).Scan(&runs, &grants, &kind, &login); err != nil {
		t.Fatal(err)
	}
	if runs != 1 || grants != 1 || kind != "header" || login != "alice" {
		t.Fatalf("%d runs hold %d grants, of kind %s for %s; want the one run with its grant", runs, grants, kind, login)
	}
	if err := requests.QueryRow(ctx, `select count(*) from going_run_grants`).Scan(&grants); err != nil || grants != 0 {
		t.Fatalf("a request reads %d grants, %v; want none", grants, err)
	}
}
