//go:build testhooks

package legion_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/sqlstate/sqlstatetest"
)

func requireRoles(t *testing.T, key string, answer apitest.WireLegionIssue, phase string, roles ...string) {
	t.Helper()
	if answer.State == nil {
		t.Fatalf("%s's state is null, want the phase %s", key, phase)
	}
	working := []string{}
	for _, role := range answer.State.Roles {
		if role.State == "working" {
			working = append(working, role.Role)
		}
	}
	slices.Sort(working)
	if answer.State.Phase != phase || !slices.Equal(working, roles) {
		t.Errorf("%s is in %s with the roles %v at work, want %s and %v", key, answer.State.Phase, working, phase, roles)
	}
}

const stateWithNoSequence = `{
  "daemon": {"project": "INFRA", "contract": 47, "schema": 212},
  "admission": {
    "cap": 6,
    "active": ["INFRA-1", "INFRA-2"],
    "waiting": ["INFRA-3"],
    "trees": ["INFRA-1"],
    "blocked": [{"issue": "INFRA-4", "blockedBy": ["INFRA-2"], "waitingForChildren": true}]
  },
  "issues": {
    "INFRA-1": {"key": "INFRA-1", "phase": "admitted", "status": "in_progress", "tree": "INFRA-1",
      "slot": {"index": 0, "admittedAt": "2026-11-03T10:00:00Z"}},
    "INFRA-2": {"key": "INFRA-2", "phase": "implementing", "status": "in_progress", "tree": "INFRA-1",
      "slot": {"index": 1, "admittedAt": "2026-11-03T10:05:00Z"},
      "workers": {"implementer": {"claim": {"session": "s-1", "state": "working"}, "rounds": 1}}},
    "INFRA-3": {"key": "INFRA-3", "phase": "admitted", "status": "todo", "tree": "INFRA-3"},
    "INFRA-4": {"key": "INFRA-4", "phase": "admitted", "status": "todo", "tree": "INFRA-1"}
  },
  "settings": {"admission_cap": 6, "review_round_cap": 3, "gates": {"design": true}}
}`

// TestAnIssuesLegionReadShowsTheStateOfADaemonWithNoStateSequence reads a daemon that serves no state sequence. The whole read is a
// failed one, and it records what the state holds all the same.
func TestAnIssuesLegionReadShowsTheStateOfADaemonWithNoStateSequence(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.SeedLegionProjects(t, handler, "INFRA")
	daemon := apitest.NewFakeLegionDaemon(t, handler, "INFRA")
	for _, issue := range []struct {
		number      int
		title, rank string
		parent      string
	}{
		{1, "The root", "a", ""},
		{2, "The child in a turn", "b", "INFRA-1"},
		{3, "The waiting root", "c", ""},
		{4, "The blocked child", "d", "INFRA-1"},
	} {
		apitest.SeedLegionIssue(t, database, "INFRA", issue.number, issue.title, issue.rank, nil, issue.parent)
	}
	daemon.Read(t, database, stateWithNoSequence)

	child := legionIssueOf(t, handler, "INFRA-2")
	requireRoles(t, "INFRA-2", child, legion.PhaseImplementing, "implementer")
	if child.State.Slot == nil || *child.State.Slot != 1 {
		t.Errorf("the child's state = %+v, want the slot that it holds", *child.State)
	}
	if child.Read == nil || child.Read.OK {
		t.Errorf("the child's read = %+v, want a failed one", child.Read)
	}
	if waiting := legionIssueOf(t, handler, "INFRA-3").State; waiting == nil || waiting.WaitingLine == nil || *waiting.WaitingLine != (apitest.WireLegionWaitingLine{Place: 1, Length: 1}) {
		t.Errorf("the waiting root's state = %+v, want place 1 of 1 in the line", waiting)
	}
	if blocked := legionIssueOf(t, handler, "INFRA-4").State; blocked == nil || !slices.Equal(blocked.BlockedBy, []string{"INFRA-2"}) {
		t.Errorf("the blocked child's state = %+v, want the issue that the daemon says holds it", blocked)
	}
}

// TestAnIssuesLegionReadDropsWhatTheNewestReadNoLongerCarries has a second read of the daemon that no longer carries the middle issue
// of a chain, nor the claim of the root's implementer. Neither is in the answers any more.
func TestAnIssuesLegionReadDropsWhatTheNewestReadNoLongerCarries(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.SeedLegionProjects(t, handler, "INFRA")
	daemon := apitest.NewFakeLegionDaemon(t, handler, "INFRA")
	apitest.SeedLegionIssue(t, database, "INFRA", 1, "The root", "a", nil, "")
	apitest.SeedLegionIssue(t, database, "INFRA", 2, "The middle issue", "b", nil, "INFRA-1")
	apitest.SeedLegionIssue(t, database, "INFRA", 3, "The bottom issue", "c", nil, "INFRA-2")

	daemon.Read(t, database, apitest.LegionStateOf("INFRA", `
		"INFRA-1":{"key":"INFRA-1","phase":"implementing","slot":{"index":0},"architect":{"state":"working"},
			"workers":{"implementer":{"claim":{"state":"working"}}}},
		"INFRA-2":{"key":"INFRA-2","phase":"testing","workers":{"tester":{"claim":{"state":"working"}}}},
		"INFRA-3":{"key":"INFRA-3","phase":"planning","workers":{"planner":{"claim":{"state":"working"}}}}`))
	requireRoles(t, "INFRA-1", legionIssueOf(t, handler, "INFRA-1"), legion.PhaseImplementing, "architect", "implementer")
	requireRoles(t, "INFRA-2", legionIssueOf(t, handler, "INFRA-2"), legion.PhaseTesting, "tester")

	daemon.Read(t, database, apitest.LegionStateOf("INFRA", `
		"INFRA-1":{"key":"INFRA-1","phase":"implementing","slot":{"index":0},"architect":{"state":"working"}},
		"INFRA-3":{"key":"INFRA-3","phase":"planning","workers":{"planner":{"claim":{"state":"working"}}}}`))
	requireRoles(t, "INFRA-1", legionIssueOf(t, handler, "INFRA-1"), legion.PhaseImplementing, "architect")
	gone := legionIssueOf(t, handler, "INFRA-2")
	if gone.Read == nil || !gone.Read.OK {
		t.Fatalf("INFRA-2's read = %+v, want the second read recorded as a good one", gone.Read)
	}
	if gone.State != nil {
		t.Errorf("INFRA-2's state = %+v, want null: the newest read does not carry it", *gone.State)
	}
}

// TestARecordPostgresRefusesIsAFailedReadAndTheIssueKeepsTheLastGoodRead has the daemon answer a wait whose text Postgres refuses to
// store. The read is a failed one that names the refusal, each issue keeps the state of the last good read, and no row says that the
// refused read succeeded.
func TestARecordPostgresRefusesIsAFailedReadAndTheIssueKeepsTheLastGoodRead(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.SeedLegionProjects(t, handler, "INFRA")
	daemon := apitest.NewFakeLegionDaemon(t, handler, "INFRA")
	apitest.SeedLegionIssue(t, database, "INFRA", 1, "The implementer's issue", "a", nil, "")
	apitest.SeedLegionIssue(t, database, "INFRA", 2, "The tester's issue", "b", nil, "")

	daemon.Read(t, database, apitest.LegionStateOf("INFRA", `
		"INFRA-1":{"key":"INFRA-1","phase":"implementing","workers":{"implementer":{"claim":{"state":"working"}}}},
		"INFRA-2":{"key":"INFRA-2","phase":"testing","workers":{"tester":{"claim":{"state":"working"}}}}`))
	if read := legionIssueOf(t, handler, "INFRA-1").Read; read == nil || !read.OK {
		t.Fatalf("after the first read INFRA-1's read = %+v, want a good one", read)
	}
	daemon.Read(t, database, apitest.LegionStateOf("INFRA", `
		"INFRA-1":{"key":"INFRA-1","phase":"reviewing","workers":{"reviewer":{"claim":{"state":"working"}}}},
		"INFRA-2":{"key":"INFRA-2","phase":"awaiting_person","waitingOn":{"kind":"ask","detail":"\ud800"}}`))

	first, second := legionIssueOf(t, handler, "INFRA-1"), legionIssueOf(t, handler, "INFRA-2")
	if read := first.Read; read == nil || read.OK || read.Error == nil || !strings.HasPrefix(*read.Error, "record: ") ||
		!sqlstatetest.InText(*read.Error, pgerrcode.InvalidTextRepresentation) {
		t.Errorf("INFRA-1's read = %s, want it failed, its error the refusal of its record", apitest.ShowLegionValue(read))
	}
	requireRoles(t, "INFRA-1", first, legion.PhaseImplementing, "implementer")
	requireRoles(t, "INFRA-2", second, legion.PhaseTesting, "tester")

	rows, err := database.Pool.Query(t.Context(), `select ok, coalesce(error, '') from legion_reads where project = 'INFRA' order by id`)
	if err != nil {
		t.Fatalf("read the reads: %v", err)
	}
	var reads []string
	for rows.Next() {
		var ok bool
		var failure string
		if err := rows.Scan(&ok, &failure); err != nil {
			t.Fatalf("scan a read: %v", err)
		}
		reads = append(reads, fmt.Sprintf("ok=%v %s", ok, failure))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the reads: %v", err)
	}
	if len(reads) != 2 || reads[0] != "ok=true " || !strings.HasPrefix(reads[1], "ok=false record: ") {
		t.Errorf("legion_reads = %q, want the good read and then the refused one, and no row saying the refused read succeeded", reads)
	}
}

// TestAnIssuesLegionReadShowsAFailedWholeReadWhileTheReadIsOwed has the intake apply batches of state events after a whole read that
// failed. The read of an issue is the newest row that Dispatch wrote, at the time of that row, and it shows the failure of the whole
// read until the next good whole read. A batch after that one is a good read too.
func TestAnIssuesLegionReadShowsAFailedWholeReadWhileTheReadIsOwed(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.SeedLegionProjects(t, handler, "INFRA")
	daemon := apitest.NewFakeLegionDaemon(t, handler, "INFRA")
	key := apitest.SeedLegionIssue(t, database, "INFRA", 1, "The issue", "a", nil, "")
	daemon.Read(t, database, apitest.LegionStateOf("INFRA", `"INFRA-1":{"key":"INFRA-1","phase":"planning","tree":"INFRA-1"}`))
	daemon.Read(t, database, `not json`)
	failed := legionIssueOf(t, handler, key).Read
	if failed == nil || failed.OK || failed.Error == nil {
		t.Fatalf("the read after the failed one = %s, want its failure", apitest.ShowLegionValue(failed))
	}
	batch := func(at time.Time) {
		t.Helper()
		apitest.LegionExec(t, database, `insert into legion_reads (project, read_at, ok, bytes, kind) values ('INFRA', $1, true, 512, 'events')`, at)
	}

	ahead := time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
	behind := ahead.Add(-2 * time.Hour)
	batch(ahead)
	batch(behind)
	requireLegionRead(t, "after two batches, "+key, legionIssueOf(t, handler, key), &apitest.WireLegionRead{At: behind, OK: false, Error: failed.Error})

	daemon.Read(t, database, apitest.LegionStateOf("INFRA", `"INFRA-1":{"key":"INFRA-1","phase":"testing","tree":"INFRA-1"}`))
	if read := legionIssueOf(t, handler, key).Read; read == nil || !read.OK || read.Error != nil {
		t.Errorf("the read after a good whole read = %s, want a good one", apitest.ShowLegionValue(read))
	}
	batch(behind.Add(time.Second))
	requireLegionRead(t, "after a batch that follows the good read, "+key, legionIssueOf(t, handler, key),
		&apitest.WireLegionRead{At: behind.Add(time.Second), OK: true})
}

// TestEachProjectsDaemonAnswersItsOwnIssues reads the daemons of two projects. The daemon of LINUX names an issue of INFRA in review.
// The issue's state is what the daemon of its own project reports.
func TestEachProjectsDaemonAnswersItsOwnIssues(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.SeedLegionProjects(t, handler, "INFRA", "LINUX")
	infra := apitest.NewFakeLegionDaemon(t, handler, "INFRA")
	linux := apitest.NewFakeLegionDaemon(t, handler, "LINUX")
	apitest.SeedLegionIssue(t, database, "INFRA", 1, "INFRA's issue", "a", nil, "")
	apitest.SeedLegionIssue(t, database, "LINUX", 1, "LINUX's issue", "a", nil, "")

	infra.Read(t, database, apitest.LegionStateOf("INFRA", `
		"INFRA-1":{"key":"INFRA-1","phase":"implementing","workers":{"implementer":{"claim":{"state":"working"}}}}`))
	linux.Read(t, database, apitest.LegionStateOf("LINUX", `
		"LINUX-1":{"key":"LINUX-1","phase":"testing","workers":{"tester":{"claim":{"state":"working"}}}},
		"INFRA-1":{"key":"INFRA-1","phase":"reviewing","workers":{"reviewer":{"claim":{"state":"working"}}}}`))

	requireRoles(t, "INFRA-1", legionIssueOf(t, handler, "INFRA-1"), legion.PhaseImplementing, "implementer")
	requireRoles(t, "LINUX-1", legionIssueOf(t, handler, "LINUX-1"), legion.PhaseTesting, "tester")
}

func seedLegionRoleEvent(t *testing.T, database *store.Store, issue, session, role, titled string, at time.Time) {
	t.Helper()
	seedSessionEvent(t, database, issue, session, "Legion "+role+" · "+titled, at)
}

func seedSessionEvent(t *testing.T, database *store.Store, issue, session, title string, at time.Time) {
	t.Helper()
	apitest.LegionExec(t, database, `insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select $1, coalesce(max(seq), 0) + 1, 'message.created',
			jsonb_build_object('kind', 'session', 'id', $2::text,
				'origin', jsonb_build_object('session_title', $3::text)),
			'{}', false, $4
		from events where issue_key = $1`, issue, session, title, at)
}

func TestAnIssuesLegionReadSaysWhetherAWorkerIsInATurn(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.SeedLegionProjects(t, handler, "INFRA")
	apitest.NameLegionDaemon(t, handler, "INFRA", "http://legion-infra.invalid:13370")
	at := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	for index, inTurn := range []bool{true, false} {
		key := apitest.SeedLegionIssue(t, database, "INFRA", index+1, "An issue with an implementer", string(rune('a'+index)), nil, "")
		apitest.SeedLegionObservation(t, database, "INFRA", key, legion.FieldPhase, `"implementing"`, at)
		apitest.SeedLegionObservation(t, database, "INFRA", key, legion.ClaimFieldPrefix+"implementer", `"running"`, at)
		apitest.SeedLegionObservation(t, database, "INFRA", key, legion.InTurnFieldPrefix+"implementer", fmt.Sprint(inTurn), at)
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+key+"?include=legion", nil, "alice")
		var answer struct {
			Legion struct {
				State struct {
					Roles []legion.RoleClaim `json:"roles"`
				} `json:"state"`
			} `json:"legion"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &answer); response.Code != http.StatusOK || err != nil {
			t.Fatalf("GET /api/v2/issues/%s?include=legion: status=%d body=%s (%v), want 200", key, response.Code, response.Body.String(), err)
		}
		if roles := answer.Legion.State.Roles; len(roles) != 1 || roles[0] != (legion.RoleClaim{Role: "implementer", State: "running", InTurn: inTurn}) {
			t.Errorf("%s's read answers the roles %+v, want the implementer running, in a turn %t", key, roles, inTurn)
		}
	}
}
