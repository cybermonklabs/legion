//go:build testhooks

package legion_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

const boardMember = "bob@example.com"

func storeBoardTimelines(t *testing.T, eventStore *telemetrytest.Store, now time.Time) {
	t.Helper()
	at := func(hours int) string {
		return now.Add(-time.Duration(hours) * time.Hour).Format("2006-01-02 15:04:05.000")
	}
	var rows strings.Builder
	for _, issue := range []struct{ project, key string }{{"INFRA", "INFRA-1"}, {"VAULT", "VAULT-1"}} {
		row, err := json.Marshal(map[string]any{
			"project": issue.project, "issue_key": issue.key, "computed_at": at(1),
			"visits": []map[string]any{{"issue_type": "bug", "stage": "implementer", "visit": 1, "started_at": at(3), "ended_at": at(2), "minutes": 60}},
			"segments": []map[string]any{{"issue_type": "bug", "position": 1, "from_at": at(3), "to_at": at(2), "minutes": 60,
				"kind": "stage", "segment": "implementer"}},
			"life": map[string]any{"issue_type": "bug", "filed_at": at(3), "done_at": nil},
		})
		if err != nil {
			t.Fatal(err)
		}
		rows.Write(row)
		rows.WriteByte('\n')
	}
	if err := eventStore.Client(telemetrytest.Admin).Exec(t.Context(),
		"INSERT INTO events.issue_timeline_rows (project, issue_key, visits, segments, life, computed_at) FORMAT JSONEachRow\n"+rows.String()); err != nil {
		t.Fatalf("store INFRA-1's and VAULT-1's timelines: %v", err)
	}
}

func newBoardNumbersRig(t *testing.T) http.Handler {
	t.Helper()
	eventStore := telemetrytest.Start(t, telemetrytest.EnvOptions())
	eventStore.MigrateSchema(t)
	eventStore.GrantReaders(t)
	now := time.Now().UTC()
	storeBoardTimelines(t, eventStore, now)
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{
		Telemetry: telemetry.NewReader(telemetry.Config{URL: eventStore.URL, Read: telemetrytest.DispatchReader}),
	})
	apitest.SeedLegionProjects(t, handler, "INFRA", "VAULT")
	apitest.NameLegionDaemon(t, handler, "INFRA", "http://legion-infra.invalid:13370")
	by := model.Actor{Kind: "user", ID: "alice"}
	apitest.AccessWrite(t, database, "make VAULT private", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(t.Context(), tx, deps.Events, "VAULT", by.ID, by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, deps.Events, "VAULT", model.ProjectPrivate, by)
		return err
	})
	testserver.SeedMember(t, database, deps, boardMember, "restricted", "INFRA")
	for _, key := range []string{
		apitest.SeedLegionIssue(t, database, "INFRA", 1, "INFRA's issue", "a", nil, ""),
		apitest.SeedLegionIssue(t, database, "VAULT", 1, "VAULT's issue", "a", nil, ""),
	} {
		apitest.SeedLegionObservation(t, database, "INFRA", key, legion.FieldPhase, `"`+legion.PhaseImplementing+`"`, now.Add(-time.Hour))
	}
	apitest.SeedLegionRead(t, database, "INFRA", now.Add(-time.Minute), "")
	return handler
}

func boardIssueNumbers(t *testing.T, handler http.Handler, login string) map[string]int {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/INFRA/legion/board", nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("%s's GET of INFRA's board: status=%d body=%s", login, response.Code, response.Body.String())
	}
	board := apitest.DecodeBody[core.LegionBoardResponseForTest](t, response)
	if board.Telemetry.State != core.TelemetryConfiguredForTest {
		t.Fatalf("%s's read of INFRA's board: telemetry state %q note %v, want configured", login, board.Telemetry.State, board.Telemetry.Note)
	}
	testserver.LegionCard(t, board, "INFRA-1")
	if _, held := testserver.LegionCardHeld(board, "VAULT-1"); held != (login == "alice") {
		t.Errorf("INFRA's board holds a card of VAULT-1 for %s: %t, want %t: only alice sees VAULT", login, held, !held)
	}
	rows := map[string]int{}
	for _, segment := range board.Telemetry.Segments {
		rows[segment.IssueKey]++
	}
	for _, stage := range board.Telemetry.Stages {
		rows[stage.IssueKey]++
	}
	return rows
}

func hiddenIssueNumbers(t *testing.T, handler http.Handler) int {
	t.Helper()
	rows := boardIssueNumbers(t, handler, boardMember)
	if rows["INFRA-1"] != 2 {
		t.Errorf("INFRA's board shows %s %d rows of INFRA-1's numbers, want its segment and its stage visit", boardMember, rows["INFRA-1"])
	}
	return rows["VAULT-1"]
}

// A limited member's board shows no number of a hidden project: boardMember, named on INFRA alone,
// reads INFRA's board, whose daemon reports INFRA-1 and VAULT-1, an issue of VAULT, a private
// project hidden from them, and the board carries INFRA-1's segment and stage visit and nothing of
// VAULT-1; alice, who sees VAULT, reads VAULT-1's two rows on the same board, so it has numbers to
// hide. The read reaches the event store as Dispatch's read login, and the viewer's projects reach
// it in the board's statements alone.
//
//nolint:paralleltest // it starts the event store (telemetrytest.Start), which on the servers the environment names drops the store another test of them holds, and otherwise starts a ClickHouse.
func TestALimitedMembersBoardShowsNoNumberOfAHiddenProject(t *testing.T) {
	handler := newBoardNumbersRig(t)
	if hidden := hiddenIssueNumbers(t, handler); hidden != 0 {
		t.Errorf("INFRA's board shows %s, a restricted member who does not see VAULT, %d rows of VAULT-1's numbers, want none", boardMember, hidden)
	}
	if rows := boardIssueNumbers(t, handler, "alice"); rows["VAULT-1"] != 2 {
		t.Errorf("INFRA's board shows alice, who sees VAULT, %d rows of VAULT-1's numbers, want its segment and its stage visit", rows["VAULT-1"])
	}
}
