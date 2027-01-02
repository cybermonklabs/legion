//go:build testhooks

package legion_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheLegionViewsAreReadUnderTheRowRules has a limited member read the live Legion part of two issues of their project. The row
// rules then hide one row of each table that these views read, in the role of requests alone, so the server's own checks still find
// it. A second limited member, who sees as much, gets none of what those rows hold. Once the rows of the project and of its Legion
// settings are hidden too, a third is told that an issue's project has no daemon.
func TestTheLegionViewsAreReadUnderTheRowRules(t *testing.T) {
	t.Parallel()
	world := newBlockedAcrossProjects(t)
	database := world.rig.Database
	at := time.Date(2026, 12, 20, 9, 1, 0, 0, time.UTC)
	hidden := apitest.SeedLegionIssue(t, database, "SEEN", 2, "Is hidden by a rule", "b", nil, "")
	asking := apitest.SeedLegionIssue(t, database, "SEEN", 5, "Waits for an answer", "e", nil, "")
	approving := apitest.SeedLegionIssue(t, database, "SEEN", 6, "Waits for an approval", "f", nil, "")
	ask := apitest.CreateSessionAsk(t, world.rig.Handler, asking, "Which of the two?")
	document := testserver.CreateProjectDocument(t, world.rig.Handler, "SEEN", "seen.md", "Seen").ID
	for issue, wait := range map[string]string{
		asking: fmt.Sprintf(`{"kind":"ask","ask":%q}`, ask), approving: fmt.Sprintf(`{"kind":"gate","artifactId":%q,"gateVersion":1}`, document),
	} {
		apitest.SeedLegionObservation(t, database, "SEEN", issue, legion.FieldPhase, `"implementing"`, at.Add(-time.Minute))
		apitest.SeedLegionObservation(t, database, "SEEN", issue, legion.FieldPhase, `"awaiting_person"`, at)
		apitest.SeedLegionObservation(t, database, "SEEN", issue, legion.FieldWaitingOn, wait, at)
	}
	apitest.SeedLegionRead(t, database, "SEEN", at, "")
	const second, third = "limited-too@example.com", "limited-three@example.com"
	for _, login := range []string{second, third} {
		testserver.SeedMember(t, database, world.rig.Deps, login, "restricted", "SEEN")
	}

	require := func(login string, shown bool) {
		t.Helper()
		values := map[string]bool{}
		for _, issue := range []string{asking, approving} {
			part := apitest.DecodeLegionIssue(t, world.live(t, login, issue))
			if part.State == nil {
				t.Fatalf("the Legion part of %s gives %s no state", issue, login)
			}
			values["the wait of "+issue] = string(part.State.WaitingOn) != "null"
			values["the phase before this one of "+issue] = part.State.PhaseStartSeen
			values["the read of the daemon in the part of "+issue] = part.Read != nil
		}
		for what, got := range values {
			if got != shown {
				t.Errorf("%s is shown to %s as %t, want %t", what, login, got, shown)
			}
		}
	}
	require(limitedReader, true)
	for table, rows := range map[string]string{
		"issues":              `key = '` + hidden + `'`,
		"legion_observations": `value = '"implementing"'::jsonb`,
		"legion_reads":        `project = 'SEEN'`,
		"asks":                `id = '` + ask + `'`,
		"artifacts":           `id = '` + document + `'`,
	} {
		storetest.HideFromRequests(t, database, table, rows)
	}
	require(second, false)
	world.subscribe(t, second, hidden).Refusal(t, legionIssueSub, "NOT_FOUND")

	storetest.HideFromRequests(t, database, "projects", `key = 'SEEN'`)
	storetest.HideFromRequests(t, database, "legion_settings", `project = 'SEEN'`)
	if part := apitest.DecodeLegionIssue(t, world.live(t, third, asking)); part.Configured || part.State != nil {
		t.Errorf("the Legion part of %s tells %s of a daemon that a rule hides: %+v", asking, third, part)
	}
}
