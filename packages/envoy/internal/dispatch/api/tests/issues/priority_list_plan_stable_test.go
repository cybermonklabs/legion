//go:build testhooks

package issues_test

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const planStableWarmBudget = time.Minute

// If this test fails because it is brittle, delete it.
func TestNoListingRequestReadsMoreOnTheGenericPlan(t *testing.T) {
	t.Parallel()
	corpus := seedListCorpus(t)
	t.Log(corpus.String())
	for _, request := range []struct {
		name, target string
		countsApart  bool
	}{
		{"the priorities page's parked list as the page sends it", "/api/v1/issues?advances=any&own=true&status=backlog&status=icebox&moved=true", false},
		{"the priorities page's parked list", "/api/v1/issues?advances=any&status=backlog&status=icebox&moved=true&open=true", false},
		{"the priorities page's parked list on /api/v2", "/api/v2/issues?advances=any&status=backlog&status=icebox&moved=true&open=true", false},
		{"a priority's pinned issues of two projects on /api/v2",
			"/api/v2/issues?advances=" + corpus.priorities[0] + "&pinned=true&project=PRD01&project=PRD02&updated_to=2100-01-01T00:00:00Z", true},
		{"a page of no priority of one project", "/api/v1/issues?project=PRD01&priority=none&limit=250", false},
		{"a page of priority 0 on /api/v2", "/api/v2/issues?priority=0&limit=250", false},
		{"a page of priority 0 of one project on /api/v2", "/api/v2/projects/PRD01/issues?priority=0&limit=250", false},
	} {
		t.Run(request.name, func(t *testing.T) {
			requirePlannedForItsValues(t, corpus.database, request.target, listingReadStatements)
		})
		if request.countsApart {
			t.Run("the count of "+request.name, func(t *testing.T) {
				requirePlannedForItsValues(t, corpus.database, request.target, plainV2CountTexts())
			})
		}
	}
}

func requirePlannedForItsValues(t *testing.T, database *store.Store, target string, texts []string) {
	t.Helper()
	forced := newForcedPlan(t, database, "force_generic_plan")
	began := time.Now()
	_, statements := statementsSent(t, forced.handler, forced.trace, target, texts)
	if len(statements) == 0 {
		t.Fatalf("%s sent none of the statements read here", target)
	}
	runs := forced.warm(t, target, began, planStableWarmBudget)
	tx, err := beginAsRequest(forced.server)
	if err != nil {
		t.Fatalf("begin on the one connection the forced plan's requests run on: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	for _, statement := range statements {
		generic, custom := plannedRuns(t, tx, statement)
		t.Logf("%s on a connection that forces the generic plan: %d runs under plans made for their values, %d under the generic plan: %.60s", target, custom, generic, statement.Sql)
		if generic != 0 || custom < int64(runs) {
			t.Errorf("%s ran %d times under the generic plan and %d under plans made for their values on a connection that forces the generic plan, want all of its %d runs planned for their values: %.200s",
				target, generic, custom, runs, statement.Sql)
		}
	}
}
