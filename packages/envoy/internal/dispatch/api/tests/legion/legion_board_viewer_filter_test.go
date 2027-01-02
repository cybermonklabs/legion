//go:build testhooks

package legion_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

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

func newBoardNumbersRig(t *testing.T) (http.Handler, *store.Store, core.Deps) {
	t.Helper()
	options := telemetrytest.EnvOptions()
	options.Logger = envoybustest.Logger(t)
	eventStore := telemetrytest.Start(t, options)
	eventStore.MigrateSchema(t)
	eventStore.GrantReaders(t)
	now := time.Now().UTC()
	storeBoardTimelines(t, eventStore, now)
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{
		Telemetry: telemetry.NewReader(telemetry.Config{URL: eventStore.URL, Read: telemetrytest.DispatchReader}),
	})
	apitest.SeedLegionProjects(t, handler, "INFRA", "VAULT")
	apitest.NameLegionDaemon(t, handler, "INFRA", "http://legion-infra.invalid:13370")
	for _, key := range []string{
		apitest.SeedLegionIssue(t, database, "INFRA", 1, "INFRA's issue", "a", nil, ""),
		apitest.SeedLegionIssue(t, database, "VAULT", 1, "VAULT's issue", "a", nil, ""),
	} {
		apitest.SeedLegionObservation(t, database, "INFRA", key, legion.FieldPhase, `"`+legion.PhaseImplementing+`"`, now.Add(-time.Hour))
	}
	apitest.SeedLegionRead(t, database, "INFRA", now.Add(-time.Minute), "")
	return handler, database, deps
}

func rowsByIssue(numbers core.LegionBoardTelemetryForTest) map[string]int {
	rows := map[string]int{}
	for _, segment := range numbers.Segments {
		rows[segment.IssueKey]++
	}
	for _, stage := range numbers.Stages {
		rows[stage.IssueKey]++
	}
	return rows
}

func requireVaultRows(t *testing.T, when string, board core.LegionBoardResponseForTest, want int) {
	t.Helper()
	if board.Telemetry.State != core.TelemetryConfiguredForTest {
		t.Fatalf("%s, alice's read of INFRA's board: telemetry state %q note %v, want configured", when, board.Telemetry.State, board.Telemetry.Note)
	}
	testserver.LegionCard(t, board, "INFRA-1")
	testserver.LegionCard(t, board, "VAULT-1")
	rows := rowsByIssue(board.Telemetry)
	if rows["INFRA-1"] != 2 {
		t.Errorf("%s, INFRA's board shows alice %d rows of INFRA-1's numbers, want its segment and its stage visit", when, rows["INFRA-1"])
	}
	if rows["VAULT-1"] != want {
		t.Errorf("%s, INFRA's board shows alice %d rows of VAULT-1's numbers, want %d", when, rows["VAULT-1"], want)
	}
}

// INFRA's daemon reports INFRA-1 and VAULT-1, an issue of another project. While VAULT is public, INFRA's
// board gives alice the segment and the stage visit of each. Once VAULT is private the board shows
// VAULT-1's to nobody: alice still sees the card, and reads INFRA-1's rows alone. The read reaches the
// event store as Dispatch's read login.
//
//nolint:paralleltest // it starts the event store (telemetrytest.Start), which on the servers the environment names drops the store another test of them holds, and otherwise starts a ClickHouse.
func TestABoardShowsNobodyTheNumbersOfAPrivateProject(t *testing.T) {
	handler, database, deps := newBoardNumbersRig(t)
	requireVaultRows(t, "while VAULT is public", infraBoardFor(t, handler, "/api/v2", "alice"), 2)
	testserver.MakeProjectPrivate(t, database, deps, "VAULT")
	requireVaultRows(t, "once VAULT is private", infraBoardFor(t, handler, "/api/v2", "alice"), 0)
}
