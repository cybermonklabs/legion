//go:build testhooks

package legion_test

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestABoardWithoutTheEventStoreShowsCurrentStateAndSaysTelemetryIsNotConfigured: a deployment
// with no telemetry reader answers the board from what Dispatch recorded alone. Each card shows its
// issue's phase, its holder (the slot and the roles in a turn) and when it entered its phase,
// which is legion_current.changed_at: INFRA-1 moved from planning to implementing at hour 2, and a
// later row repeating implementing at hour 3 moved its observed_at and not its changed_at, so the
// card's phase_since is hour 2. Where the numbers would be, the telemetry member says
// not_configured and "telemetry not configured", every list of it empty and not null, over the
// seven days up to the read.
func TestABoardWithoutTheEventStoreShowsCurrentStateAndSaysTelemetryIsNotConfigured(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.SeedLegionProjects(t, handler, "INFRA")
	apitest.NameLegionDaemon(t, handler, "INFRA", "http://legion-infra.invalid:13370")
	hour := func(hours int) time.Time { return time.Date(2026, 12, 21, hours, 0, 0, 0, time.UTC) }
	key := apitest.SeedLegionIssue(t, database, "INFRA", 1, "The implementer's root", "a", nil, "")
	apitest.SeedLegionObservation(t, database, "INFRA", key, legion.FieldPhase, `"planning"`, hour(1))
	apitest.SeedLegionObservation(t, database, "INFRA", key, legion.FieldPhase, `"implementing"`, hour(2))
	apitest.SeedLegionObservation(t, database, "INFRA", key, legion.FieldSlot, `0`, hour(2))
	apitest.SeedLegionObservation(t, database, "INFRA", key, legion.ClaimFieldPrefix+"implementer", `"working"`, hour(2))
	apitest.SeedLegionObservation(t, database, "INFRA", legion.AdmissionKey, legion.FieldAdmission, `{"cap": 2, "active": ["INFRA-1"], "waiting": [], "blocked": []}`, hour(2))
	apitest.SeedLegionObservation(t, database, "INFRA", key, legion.FieldPhase, `"implementing"`, hour(3))
	apitest.SeedLegionRead(t, database, "INFRA", hour(3), "")
	var observedAt, changedAt time.Time
	if err := database.Pool.QueryRow(t.Context(), `
		select observed_at, changed_at from legion_current where project = 'INFRA' and issue_key = $1 and field = $2
	`, key, legion.FieldPhase).Scan(&observedAt, &changedAt); err != nil {
		t.Fatalf("read INFRA-1's phase row: %v", err)
	}
	if !observedAt.Equal(hour(3)) || !changedAt.Equal(hour(2)) {
		t.Fatalf("INFRA-1's phase row observed at %s, changed at %s, want hour 3 and hour 2", observedAt, changedAt)
	}

	for _, version := range []string{"/api/v1", "/api/v2"} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, version+"/projects/INFRA/legion/board", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s board: status=%d body=%s", version, response.Code, response.Body.String())
		}
		for _, empty := range []string{`"segments":[]`, `"stages":[]`, `"stage_stats":[]`, `"type_summaries":[]`} {
			if !strings.Contains(response.Body.String(), empty) {
				t.Errorf("%s board: the body holds no %s: %s", version, empty, response.Body.String())
			}
		}
		board := apitest.DecodeBody[core.LegionBoardResponseForTest](t, response)
		card := testserver.LegionCard(t, board, key)
		if card.Phase != legion.PhaseImplementing || card.Slot == nil || *card.Slot != 0 ||
			strings.Join(card.Roles, ",") != "implementer" || card.PhaseSince == nil || !card.PhaseSince.Equal(changedAt) {
			t.Errorf("%s board: card %+v, want implementing, slot 0, the implementer in a turn and phase_since %s (changed_at)", version, card, changedAt)
		}
		if keys := legionColumnKeys(t, board, legion.ColumnImplementing); strings.Join(keys, ",") != key {
			t.Errorf("%s board: the implementing column holds %v, want %s", version, keys, key)
		}
		numbers := board.Telemetry
		if numbers.State != core.TelemetryNotConfiguredForTest || numbers.Note == nil || *numbers.Note != "telemetry not configured" {
			t.Errorf("%s board: telemetry state %q note %v, want not_configured and \"telemetry not configured\"", version, numbers.State, numbers.Note)
		}
		if len(numbers.Segments)+len(numbers.Stages)+len(numbers.StageStats)+len(numbers.TypeSummaries) != 0 {
			t.Errorf("%s board: telemetry holds numbers %+v, want none without a reader", version, numbers)
		}
		if !numbers.Window.To.Equal(board.ComputedAt) || !numbers.Window.From.Equal(board.ComputedAt.AddDate(0, 0, -core.LegionBoardTelemetryDaysForTest)) {
			t.Errorf("%s board: window %+v, want the seven days up to computed_at %s", version, numbers.Window, board.ComputedAt)
		}
	}
}

func newBoardOnEventStore(t *testing.T, answer func(statement string) string) (http.Handler, *store.Store, core.Deps) {
	t.Helper()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Telemetry: newEventStoreReader(t, answer)})
	seedBoardOnEventStore(t, handler, database)
	return handler, database, deps
}

func newEventStoreReader(t *testing.T, answer func(statement string) string) *telemetry.Reader {
	t.Helper()
	eventStore := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		statement, _ := io.ReadAll(r.Body)
		_, _ = io.WriteString(w, answer(string(statement)))
	}))
	testcleanup.Add(t, eventStore.Close)
	return telemetry.NewReader(telemetry.Config{URL: eventStore.URL, Read: telemetrytest.DispatchReader})
}

func seedBoardOnEventStore(t *testing.T, handler http.Handler, database *store.Store) {
	t.Helper()
	apitest.SeedLegionProjects(t, handler, "INFRA", "VAULT")
	apitest.NameLegionDaemon(t, handler, "INFRA", "http://legion-infra.invalid:13370")
	at := time.Date(2026, 12, 21, 2, 0, 0, 0, time.UTC)
	key := apitest.SeedLegionIssue(t, database, "INFRA", 1, "The implementer's root", "a", nil, "")
	apitest.SeedLegionObservation(t, database, "INFRA", key, legion.FieldPhase, `"implementing"`, at)
	apitest.SeedLegionObservation(t, database, "INFRA", key, legion.FieldSlot, `0`, at)
	apitest.SeedLegionRead(t, database, "INFRA", at, "")
}

func answerBoardStatement(t *testing.T) func(statement string) string {
	return func(statement string) string {
		switch {
		case strings.Contains(statement, "FROM events.issue_segment_figures\n"):
			return `{"project":"INFRA","issue_key":"INFRA-1","issue_type":"bug","kind":"stage","segment":"implementer","segments":1,"minutes":60,"open":0,"computed_at":"2026-12-21 05:00:00.000"}`
		case strings.Contains(statement, "FROM events.issue_stage_figures\n"):
			return `{"project":"INFRA","issue_key":"INFRA-1","issue_type":"bug","stage":"implementer","visits":1,"minutes":60,"open_since":null,"computed_at":"2026-12-21 05:00:00.000"}`
		case strings.Contains(statement, "FROM events.stage_stats("):
			return `{"project":"INFRA","issue_type":"bug","kind":"stage","segment":"implementer","ended":2,"hours":1.5}`
		case strings.Contains(statement, "FROM events.issue_type_summaries("):
			return `{"project":"INFRA","issue_type":"bug","finished":3,"open_visits":1,"open_visit_minutes":[90.5]}`
		default:
			t.Errorf("the board sent the event store a statement on none of its four views: %s", statement)
			return ""
		}
	}
}

func answerStatementByIssue(t *testing.T) func(statement string) string {
	infra := answerBoardStatement(t)
	return func(statement string) string {
		answer := infra(statement)
		switch {
		case strings.Contains(statement, "project = 'VAULT'"):
			return strings.ReplaceAll(answer, "INFRA", "VAULT")
		case strings.Contains(statement, "'INFRA-2'"):
			return answer + "\n" + strings.ReplaceAll(answer, "INFRA-1", "INFRA-2")
		default:
			return answer
		}
	}
}

func seedVaultCard(t *testing.T, database *store.Store) {
	t.Helper()
	key := apitest.SeedLegionIssue(t, database, "VAULT", 1, "VAULT's issue", "a", nil, "")
	apitest.SeedLegionObservation(t, database, "INFRA", key, legion.FieldPhase, `"implementing"`, time.Date(2026, 12, 21, 2, 0, 0, 0, time.UTC))
}

func infraBoardFor(t *testing.T, handler http.Handler, version, login string) core.LegionBoardResponseForTest {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, version+"/projects/INFRA/legion/board", nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("%s's GET %s board: status=%d body=%s", login, version, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[core.LegionBoardResponseForTest](t, response)
}

const privateProjectNote = "This board shows no time per stage and no averages, because the project is private."

const privateCardsNote = "This board shows no time per stage for a card of a private project."

// TestAPrivateProjectsBoardAsksTheEventStoreForNothing: while INFRA is private, its board sends the
// event store no statement at either version of the route: the stand-in for the store fails the test
// on one. The telemetry member says not_configured, its note gives the private project as the
// reason, and every list of it is empty and not null, over the seven days up to the read. The header
// and the columns, with INFRA-1's card, are those of the board read while INFRA was public.
func TestAPrivateProjectsBoardAsksTheEventStoreForNothing(t *testing.T) {
	t.Parallel()
	var private atomic.Bool
	handler, database, deps := newBoardOnEventStore(t, func(statement string) string {
		if private.Load() {
			t.Errorf("the board of a private project sent the event store: %s", statement)
		}
		return ""
	})
	public := testserver.LegionBoardOf(t, handler, "INFRA")
	if public.Telemetry.State != core.TelemetryConfiguredForTest {
		t.Fatalf("INFRA's board while INFRA is public: telemetry state %q, want configured", public.Telemetry.State)
	}
	testserver.LegionCard(t, public, "INFRA-1")
	testserver.MakeProjectPrivate(t, database, deps, "INFRA")
	private.Store(true)

	for _, version := range []string{"/api/v1", "/api/v2"} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, version+"/projects/INFRA/legion/board", nil, "alice")
		body := response.Body.String()
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s board: status=%d body=%s", version, response.Code, body)
		}
		for _, empty := range []string{`"segments":[]`, `"stages":[]`, `"stage_stats":[]`, `"type_summaries":[]`} {
			if !strings.Contains(body, empty) {
				t.Errorf("%s board: the body holds no %s: %s", version, empty, body)
			}
		}
		board := apitest.DecodeBody[core.LegionBoardResponseForTest](t, response)
		numbers := board.Telemetry
		if numbers.State != core.TelemetryNotConfiguredForTest || numbers.Note == nil || *numbers.Note != privateProjectNote {
			t.Errorf("%s board: want telemetry not_configured with the note %q: %s", version, privateProjectNote, body)
		}
		if !numbers.Window.To.Equal(board.ComputedAt) || !numbers.Window.From.Equal(board.ComputedAt.AddDate(0, 0, -core.LegionBoardTelemetryDaysForTest)) {
			t.Errorf("%s board: window %+v, want the seven days up to computed_at %s", version, numbers.Window, board.ComputedAt)
		}
		if !reflect.DeepEqual(board.Header, public.Header) || !reflect.DeepEqual(board.Columns, public.Columns) {
			t.Errorf("%s board: header %+v and columns %+v, want those of the public board, %+v and %+v",
				version, board.Header, board.Columns, public.Header, public.Columns)
		}
	}
}

// TestAPrivateProjectsBoardWithoutTheEventStoreSaysThatTelemetryIsNotConfigured: a deployment has no
// event store and INFRA is private. INFRA's board gives the missing event store as the reason, at both
// versions of the route, and not the private project: it would show no number either way. Control: have
// telemetryStatusOf look at the project first and the note names the private project.
func TestAPrivateProjectsBoardWithoutTheEventStoreSaysThatTelemetryIsNotConfigured(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	seedBoardOnEventStore(t, handler, database)
	testserver.MakeProjectPrivate(t, database, deps, "INFRA")

	for _, version := range []string{"/api/v1", "/api/v2"} {
		numbers := infraBoardFor(t, handler, version, "alice").Telemetry
		if numbers.State != core.TelemetryNotConfiguredForTest || numbers.Note == nil || *numbers.Note != "telemetry not configured" {
			t.Errorf("%s board: telemetry %+v, want not_configured with the note \"telemetry not configured\"", version, numbers)
		}
	}
}

// TestAPublicProjectsBoardShowsTheEventStoresNumbers: INFRA is public while VAULT, another project,
// is private. INFRA's board shows the rows of the event store's four views as the store answers
// them, with telemetry configured and no note, at both versions of the route.
func TestAPublicProjectsBoardShowsTheEventStoresNumbers(t *testing.T) {
	t.Parallel()
	handler, database, deps := newBoardOnEventStore(t, answerBoardStatement(t))
	testserver.MakeProjectPrivate(t, database, deps, "VAULT")

	computedAt := time.Date(2026, 12, 21, 5, 0, 0, 0, time.UTC)
	for _, version := range []string{"/api/v1", "/api/v2"} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, version+"/projects/INFRA/legion/board", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s board: status=%d body=%s", version, response.Code, response.Body.String())
		}
		numbers := apitest.DecodeBody[core.LegionBoardResponseForTest](t, response).Telemetry
		want := core.LegionBoardTelemetryForTest{
			State:  core.TelemetryConfiguredForTest,
			Window: numbers.Window,
			Segments: []telemetry.IssueSegment{{Project: "INFRA", IssueKey: "INFRA-1", IssueType: "bug", Kind: "stage",
				Segment: "implementer", Segments: 1, Minutes: new(60.0), ComputedAt: &computedAt}},
			Stages: []telemetry.IssueStage{{Project: "INFRA", IssueKey: "INFRA-1", IssueType: "bug", Stage: "implementer",
				Visits: 1, Minutes: new(60.0), ComputedAt: &computedAt}},
			StageStats: []telemetry.StageStat{{Project: "INFRA", IssueType: "bug", Kind: "stage", Segment: "implementer",
				Ended: 2, Hours: new(1.5)}},
			TypeSummaries: []telemetry.TypeSummary{{Project: "INFRA", IssueType: "bug", Finished: 3, OpenVisits: 1,
				OpenVisitMinutes: []float64{90.5}}},
		}
		if !reflect.DeepEqual(numbers, want) {
			t.Errorf("%s board: telemetry %+v, want the store's rows %+v", version, numbers, want)
		}
	}
}

// TestAPublicBoardAsksTheEventStoreForNothingOfAPrivateCard: INFRA's board holds VAULT-1, an issue
// of another project that alice sees, and shows its times while VAULT is public. Once VAULT is
// private, the board sends the event store no statement on VAULT: the stand-in for the store fails
// the test on one. The card stays as it was, no row of the answer is VAULT-1's, and telemetry stays
// configured, with a note that gives the private project as the reason.
func TestAPublicBoardAsksTheEventStoreForNothingOfAPrivateCard(t *testing.T) {
	t.Parallel()
	var private atomic.Bool
	answer := answerStatementByIssue(t)
	handler, database, deps := newBoardOnEventStore(t, func(statement string) string {
		if private.Load() && (strings.Contains(statement, "project = 'VAULT'") || strings.Contains(statement, "'VAULT-")) {
			t.Errorf("INFRA's board sent the event store a statement on VAULT, a private project: %s", statement)
		}
		return answer(statement)
	})
	seedVaultCard(t, database)
	public := infraBoardFor(t, handler, "/api/v2", "alice")
	if rows := rowsByIssue(public.Telemetry); !maps.Equal(rows, map[string]int{"INFRA-1": 2, "VAULT-1": 2}) || public.Telemetry.Note != nil {
		t.Fatalf("INFRA's board while VAULT is public: rows %v and note %v, want two rows of each card and no note", rows, public.Telemetry.Note)
	}
	testserver.MakeProjectPrivate(t, database, deps, "VAULT")
	private.Store(true)

	for _, version := range []string{"/api/v1", "/api/v2"} {
		board := infraBoardFor(t, handler, version, "alice")
		if card, want := testserver.LegionCard(t, board, "VAULT-1"), testserver.LegionCard(t, public, "VAULT-1"); !reflect.DeepEqual(card, want) {
			t.Errorf("%s board: VAULT-1's card %+v, want it as it was while VAULT was public, %+v", version, card, want)
		}
		numbers := board.Telemetry
		if rows := rowsByIssue(numbers); !maps.Equal(rows, map[string]int{"INFRA-1": 2}) {
			t.Errorf("%s board: rows %v, want INFRA-1's two and none of VAULT-1", version, rows)
		}
		if numbers.State != core.TelemetryConfiguredForTest || numbers.Note == nil || *numbers.Note != privateCardsNote {
			t.Errorf("%s board: telemetry %+v, want configured with the note %q", version, numbers, privateCardsNote)
		}
	}
}

// TestAPublicProjectsNumbersStayWholeBesideAPrivateCard: INFRA is public and VAULT is private.
// INFRA's board shows the times of its two cards, its stage stats and its type summaries. A card of
// VAULT then joins the board, and each of these rows stays as it was, for alice, who sees the card
// and the note on it, and for bob, who sees neither.
func TestAPublicProjectsNumbersStayWholeBesideAPrivateCard(t *testing.T) {
	t.Parallel()
	handler, database, deps := newBoardOnEventStore(t, answerStatementByIssue(t))
	second := apitest.SeedLegionIssue(t, database, "INFRA", 2, "The second root", "b", nil, "")
	apitest.SeedLegionObservation(t, database, "INFRA", second, legion.FieldPhase, `"testing"`, time.Date(2026, 12, 21, 2, 0, 0, 0, time.UTC))
	const bobLogin = "bob@example.com"
	testserver.SeedMember(t, database, deps, bobLogin, "full", "")
	testserver.MakeProjectPrivate(t, database, deps, "VAULT")
	alone := infraBoardFor(t, handler, "/api/v2", "alice").Telemetry
	if rows := rowsByIssue(alone); alone.State != core.TelemetryConfiguredForTest || alone.Note != nil ||
		!maps.Equal(rows, map[string]int{"INFRA-1": 2, "INFRA-2": 2}) || len(alone.StageStats) != 1 || len(alone.TypeSummaries) != 1 {
		t.Fatalf("INFRA's board without a card of VAULT: telemetry %+v, want two rows of each card, one stage stat, one type summary and no note", alone)
	}
	seedVaultCard(t, database)

	for login, note := range map[string]*string{"alice": new(privateCardsNote), bobLogin: nil} {
		for _, version := range []string{"/api/v1", "/api/v2"} {
			board := infraBoardFor(t, handler, version, login)
			if _, held := testserver.LegionCardHeld(board, "VAULT-1"); held != (note != nil) {
				t.Errorf("%s board: holds a card of VAULT-1 for %s: %t, want %t: only alice sees VAULT", version, login, held, !held)
			}
			want := alone
			want.Window, want.Note = board.Telemetry.Window, note
			if !reflect.DeepEqual(board.Telemetry, want) {
				t.Errorf("%s board: %s's telemetry %+v, want the rows of the board without VAULT's card, %+v", version, login, board.Telemetry, want)
			}
		}
	}
}

// TestABoardShowsNoZeroForATimeTheEventStoreLeavesOut: the event store answers each of the board's
// four reads with success and one row whose times are missing, as columns left out or as nulls. The
// board stays configured, each row keeps what the store gave, and each of its times is there as null,
// never left out, never 0 and never the zero time.
func TestABoardShowsNoZeroForATimeTheEventStoreLeavesOut(t *testing.T) {
	t.Parallel()
	views := []struct {
		from, list, row string
		times           []string
	}{
		{"FROM events.issue_segment_figures\n", "segments",
			`{"project":"INFRA","issue_key":"INFRA-1","issue_type":"bug","kind":"stage","segment":"implementer","segments":1,"open":0`,
			[]string{"minutes", "computed_at"}},
		{"FROM events.issue_stage_figures\n", "stages",
			`{"project":"INFRA","issue_key":"INFRA-1","issue_type":"bug","stage":"implementer","visits":1`,
			[]string{"minutes", "repeat_minutes", "open_since", "computed_at"}},
		{"FROM events.stage_stats(", "stage_stats",
			`{"project":"INFRA","issue_type":"bug","kind":"stage","segment":"implementer","ended":2`,
			[]string{"p50_minutes", "p90_minutes", "hours", "share"}},
		{"FROM events.issue_type_summaries(", "type_summaries",
			`{"project":"INFRA","issue_type":"bug","finished":3,"open_visits":1`,
			[]string{"p50_hours_to_finish", "p90_hours_to_finish", "oldest_open_visit_minutes", "open_visit_minutes", "largest_share"}},
	}
	for name, null := range map[string]bool{"the row leaves its times out": false, "the times of the row are null": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			handler, _, _ := newBoardOnEventStore(t, func(statement string) string {
				for _, view := range views {
					if !strings.Contains(statement, view.from) {
						continue
					}
					row := view.row
					if null {
						for _, column := range view.times {
							row += `,"` + column + `":null`
						}
					}
					return row + "}"
				}
				t.Errorf("the board sent the event store a statement on none of its four views: %s", statement)
				return ""
			})
			for _, version := range []string{"/api/v1", "/api/v2"} {
				response := apitest.DispatchRequest(t, handler, http.MethodGet, version+"/projects/INFRA/legion/board", nil, "alice")
				if response.Code != http.StatusOK {
					t.Fatalf("GET %s board: status=%d body=%s", version, response.Code, response.Body.String())
				}
				numbers := apitest.DecodeBody[struct {
					Telemetry map[string]json.RawMessage `json:"telemetry"`
				}](t, response).Telemetry
				if state := string(numbers["state"]); state != `"configured"` {
					t.Errorf("%s board: telemetry state %s, want configured", version, state)
				}
				for _, view := range views {
					var rows []map[string]any
					if err := json.Unmarshal(numbers[view.list], &rows); err != nil {
						t.Fatalf("%s board: read %s: %v", version, view.list, err)
					}
					if len(rows) != 1 || rows[0]["issue_type"] != "bug" {
						t.Errorf("%s board: %s holds %s, want the store's one row", version, view.list, numbers[view.list])
						continue
					}
					for _, column := range view.times {
						if shown, given := rows[0][column]; !given || shown != nil {
							t.Errorf("%s board: %s gives %s: %t, as %v, want it given as null: the store gave none", version, view.list, column, given, shown)
						}
					}
				}
			}
		})
	}
}

// TestABoardIsNotServedWhenTheVisibilityCannotBeRead: the statement that reads which projects are
// private fails, and it alone: the project's Legion settings are still there to read. Dispatch then
// cannot tell whether it may ask the event store about INFRA, so it sends the store nothing and
// answers the whole board with 500. The test checks that each read met the failure, so a build that
// decides without that statement fails here.
func TestABoardIsNotServedWhenTheVisibilityCannotBeRead(t *testing.T) {
	t.Parallel()
	visibility := &apitest.FailingStatement{Marker: "select array(select key from projects where visibility = 'private')", Passes: 1}
	var unreadable atomic.Bool
	answer := answerBoardStatement(t)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: visibility, Telemetry: newEventStoreReader(t, func(statement string) string {
		if unreadable.Load() {
			t.Errorf("a board whose project's visibility cannot be read sent the event store: %s", statement)
		}
		return answer(statement)
	})})
	seedBoardOnEventStore(t, handler, database)
	infraBoardFor(t, handler, "/api/v2", "alice")
	unreadable.Store(true)
	for _, version := range []string{"/api/v1", "/api/v2"} {
		before := visibility.Failed.Load()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, version+"/projects/INFRA/legion/board", nil, "alice")
		if response.Code != http.StatusInternalServerError {
			t.Errorf("GET %s board: status=%d body=%s, want 500", version, response.Code, response.Body.String())
		}
		if visibility.Failed.Load() == before {
			t.Errorf("GET %s board: the read of the visibility did not meet the injected failure", version)
		}
	}
	if _, err := legion.GetSettings(t.Context(), database.Pool, "INFRA"); err != nil {
		t.Errorf("INFRA's Legion settings cannot be read: %v, want only the visibility unreadable", err)
	}
}

// TestALimitedMemberIsRefusedAHiddenProjectsBoard: VAULT is private and names neither
// reader. At both versions of the route a full member reads INFRA's board and is answered 404
// PROJECT_NOT_FOUND for VAULT's, as every other read of a hidden project is answered, and a
// restricted member named on INFRA is answered one 403 RESTRICTED_MEMBER for both boards. VAULT's
// owner reads its board.
func TestALimitedMemberIsRefusedAHiddenProjectsBoard(t *testing.T) {
	t.Parallel()
	rig := testserver.NewHubRig(t, nil)
	now := rig.Clock.Now()
	apitest.SeedLegionProjects(t, rig.Handler, "INFRA", "VAULT")
	for _, project := range []string{"INFRA", "VAULT"} {
		apitest.NameLegionDaemon(t, rig.Handler, project, "http://legion-"+strings.ToLower(project)+".invalid:13370")
		apitest.SeedLegionState(t, rig.Database, project, now)
	}
	const bob, outsider = "bob@example.com", "outsider@example.com"
	testserver.SeedMember(t, rig.Database, rig.Deps, bob, "restricted", "INFRA")
	testserver.SeedMember(t, rig.Database, rig.Deps, outsider, "full", "")
	by := model.Actor{Kind: "user", ID: "alice"}
	apitest.AccessWrite(t, rig.Database, "make VAULT private", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(t.Context(), tx, rig.Deps.Events, "VAULT", by.ID, by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, rig.Deps.Events, "VAULT", model.ProjectPrivate, by)
		return err
	})

	for _, version := range []string{"/api/v1", "/api/v2"} {
		for _, refused := range []struct {
			login, project string
			status         int
			code           string
		}{
			{outsider, "VAULT", http.StatusNotFound, "PROJECT_NOT_FOUND"},
			{bob, "VAULT", http.StatusForbidden, "RESTRICTED_MEMBER"},
			{bob, "INFRA", http.StatusForbidden, "RESTRICTED_MEMBER"},
		} {
			read := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, version+"/projects/"+refused.project+"/legion/board", nil, refused.login)
			if answer := apitest.DecodeBody[apitest.RefusalAnswer](t, read); read.Code != refused.status || answer.Code != refused.code {
				t.Errorf("%s's GET %s %s board: status=%d body=%s, want %d %s", refused.login, version, refused.project, read.Code, read.Body.String(), refused.status, refused.code)
			}
		}
		for _, read := range []struct{ login, project string }{{outsider, "INFRA"}, {"alice", "VAULT"}} {
			seen := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, version+"/projects/"+read.project+"/legion/board", nil, read.login)
			if seen.Code != http.StatusOK {
				t.Errorf("%s's GET %s %s board: status=%d body=%s, want 200", read.login, version, read.project, seen.Code, seen.Body.String())
			}
		}
	}
}
