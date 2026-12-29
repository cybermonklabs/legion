package goingrun

import (
	"errors"
	"testing"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestARunsGrantIsRecordedOnlyUnderItsOwnerRule(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	requests := storetest.Request(t, database).Pool
	ctx := store.WithViewer(t.Context(), store.Viewer{Person: "alice", Open: true})
	undeclared := store.WithOwnerRules(ctx, "a route of this test", nil)
	if _, err := createRun(undeclared, requests, "alice", nil); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
		t.Fatalf("a route that does not declare the rule records a grant: %v", err)
	}
	declared := store.WithOwnerRules(ctx, "a route of this test", []store.OwnerRule{store.OwnerRecordsGoingRunGrant})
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
	if _, err := requests.Exec(ctx, `select from going_run_grants`); !store.ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
		t.Fatalf("a request's own read of the grants: %v, want SQLSTATE %s", err, pgerrcode.InsufficientPrivilege)
	}
}
