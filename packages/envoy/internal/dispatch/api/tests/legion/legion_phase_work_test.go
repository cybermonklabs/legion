//go:build testhooks

package legion_test

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func requirePhaseWork(t *testing.T, database *store.Store, asked []string, want ...string) {
	t.Helper()
	worked, err := legion.PhaseWorkOf(t.Context(), database.Pool, asked)
	if err != nil {
		t.Fatalf("read which of %v carry Legion phase work: %v", asked, err)
	}
	if got := slices.Sorted(maps.Keys(worked)); !slices.Equal(got, want) {
		t.Errorf("of %v the issues %v carry Legion phase work, want %v", asked, got, want)
	}
}

// TestPhaseWorkFollowsTheNewestTitleOfASession has a session write on a tracking issue under a title that names it, and then on the
// issue below under a title that names that one. The newest title decides, so the issue below carries phase work and the tracking
// issue carries none.
func TestPhaseWorkFollowsTheNewestTitleOfASession(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.SeedLegionProjects(t, handler, "INFRA")
	now := time.Now().UTC()
	tracking := apitest.SeedLegionIssue(t, database, "INFRA", 861, "The tracking issue the renamed session wrote on", "a", nil, "")
	below := apitest.SeedLegionIssue(t, database, "INFRA", 862, "The issue below it", "b", nil, tracking)

	seedLegionRoleEvent(t, database, tracking, "s-860", "implementer", tracking, now.Add(-time.Hour))
	requirePhaseWork(t, database, []string{tracking, below}, tracking)

	seedLegionRoleEvent(t, database, below, "s-860", "implementer", below, now.Add(-30*time.Minute))
	requirePhaseWork(t, database, []string{tracking, below}, below)
}

// TestATitlelessEventOfARoleSessionGivesItsIssuePhaseWork has a role session write on an issue with no title. The event counts under the
// newest title of the session, which is on an event of another issue, so it gives its issue phase work.
func TestATitlelessEventOfARoleSessionGivesItsIssuePhaseWork(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.SeedLegionProjects(t, handler, "INFRA")
	now := time.Now().UTC()
	named := apitest.SeedLegionIssue(t, database, "INFRA", 991, "The issue that the session's title names", "a", nil, "")
	other := apitest.SeedLegionIssue(t, database, "INFRA", 992, "The issue that the session wrote on first", "b", nil, named)

	seedLegionRoleEvent(t, database, other, "s-990", "implementer", named, now.Add(-45*time.Minute))
	requirePhaseWork(t, database, []string{named, other})

	seedSessionEvent(t, database, named, "s-990", "", now.Add(-30*time.Minute))
	requirePhaseWork(t, database, []string{named, other}, named)
}
