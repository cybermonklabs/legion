//go:build testhooks

package legion_test

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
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

// TestABoardShowsNoNumbersWhereTheEventStoreRefusesALaterRead: the event store answers the board's
// first two reads with a row each and refuses the third. At both versions of the route, telemetry
// says failed and every list of it is empty and not null, so the two rows do not show as if they were
// all. Control: have readTelemetry keep its lists after an error and the two rows show.
func TestABoardShowsNoNumbersWhereTheEventStoreRefusesALaterRead(t *testing.T) {
	t.Parallel()
	answer := answerBoardStatement(t)
	var reads atomic.Int32
	eventStore := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if reads.Add(1) == 3 {
			http.Error(w, "the third read is refused", http.StatusInternalServerError)
			return
		}
		statement, _ := io.ReadAll(r.Body)
		_, _ = io.WriteString(w, answer(string(statement)))
	}))
	testcleanup.Add(t, eventStore.Close)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		Telemetry: telemetry.NewReader(telemetry.Config{URL: eventStore.URL, Read: telemetrytest.DispatchReader}),
	})
	seedBoardOnEventStore(t, handler, database)

	for _, version := range []string{"/api/v1", "/api/v2"} {
		reads.Store(0)
		numbers := infraBoardFor(t, handler, version, "alice").Telemetry
		want := core.LegionBoardTelemetryForTest{
			State: "failed", Note: numbers.Note, Window: numbers.Window,
			Segments: []telemetry.IssueSegment{}, Stages: []telemetry.IssueStage{},
			StageStats: []telemetry.StageStat{}, TypeSummaries: []telemetry.TypeSummary{},
		}
		if !reflect.DeepEqual(numbers, want) {
			t.Errorf("%s board: telemetry %+v, want failed with every list empty", version, numbers)
		}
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

func newDeafSocketRig(t *testing.T, options testserver.TestServerOptions) (*testserver.LiveSocketRig, *apitest.NoticeHub) {
	t.Helper()
	options.Store = storetest.Open(t)
	notices := apitest.NewNoticeHub(options.Store)
	options.Notices = notices.Hub
	return testserver.NewLiveSocketRig(t, options, nil), notices
}

// TestALiveBoardIsNotSentWhereTheVisibilityCannotBeRead: alice's live view of INFRA's board shows the
// event store's rows, and VAULT is private to her all along, so her view stays hers. INFRA becomes private,
// and the read that this change owes loses its connection at the statement that reads which projects are
// private. Dispatch then cannot tell whether it may ask the event store about INFRA, so it sends the store
// nothing and alice no frame. The hub reads the board again five seconds later, and alice's next frame
// withholds the numbers. Control: have readLegionBoardSetting drop the error of its read and the store is
// asked about INFRA.
func TestALiveBoardIsNotSentWhereTheVisibilityCannotBeRead(t *testing.T) {
	t.Parallel()
	gate := storetest.NewStatementGate()
	var private, asked atomic.Bool
	answer := answerBoardStatement(t)
	clock := clocktest.New(time.Now().UTC())
	rig, notices := newDeafSocketRig(t, testserver.TestServerOptions{Clock: clock, Tracer: gate, Telemetry: newEventStoreReader(t, func(statement string) string {
		if private.Load() {
			asked.Store(true)
		}
		return answer(statement)
	})})
	hub := rig.HubOnClock(clock)
	seedBoardOnEventStore(t, rig.Handler, rig.Database)
	testserver.MakeProjectPrivate(t, rig.Database, hub.Deps, "VAULT")
	notices.Run(t)
	alice := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
	alice.Send(t, testserver.DeliverySubscribe("board", testserver.LegionView("INFRA")))
	alice.Snapshot(t, "board")
	hub.Settle(t)
	hub.SettlePastQuiet(t)

	lost := make(chan struct{})
	gate.Arm(func(query pgx.TraceQueryStartData) bool {
		return strings.Contains(query.SQL, "select array(select key from projects where visibility = 'private')")
	}, func(ctx context.Context, conn *pgx.Conn) {
		_ = conn.Close(ctx)
		close(lost)
	})
	private.Store(true)
	testserver.MakeProjectPrivate(t, rig.Database, hub.Deps, "INFRA")
	hub.PassQuiet(t)
	testwait.Receive(t, "the board's read of the visibility to lose its connection", lost)
	hub.Settle(t)
	if asked.Load() {
		t.Fatal("the event store was asked about INFRA, whose visibility could not be read")
	}
	alice.SentNothingUnread(t, "INFRA's visibility could not be read")

	hub.Clock.Advance(5 * time.Second)
	requireTelemetryAlone(t, alice, "INFRA's visibility could be read again", core.LegionBoardTelemetryForTest{
		State: core.TelemetryNotConfiguredForTest, Note: new(privateProjectNote),
		Segments: []telemetry.IssueSegment{}, Stages: []telemetry.IssueStage{},
		StageStats: []telemetry.StageStat{}, TypeSummaries: []telemetry.TypeSummary{},
	})
	if asked.Load() {
		t.Error("the event store was asked about INFRA, a private project")
	}
}

func requireTelemetryAlone(t *testing.T, alice *testserver.SocketClient, when string, want core.LegionBoardTelemetryForTest) {
	t.Helper()
	delta := alice.Delta(t, "board")
	if len(delta.Set) != 1 {
		t.Fatalf("%s: alice's delta sets %s, want telemetry alone", when, delta.Set)
	}
	var numbers core.LegionBoardTelemetryForTest
	if err := json.Unmarshal(delta.Set["telemetry"], &numbers); err != nil {
		t.Fatalf("%s: read the telemetry of alice's delta, which sets %s: %v", when, delta.Set, err)
	}
	want.Window = numbers.Window
	if !reflect.DeepEqual(numbers, want) {
		t.Fatalf("%s: alice's delta sets telemetry %s, want %+v", when, delta.Set["telemetry"], want)
	}
}

func requireBothCardsTimes(t *testing.T, alice *testserver.SocketClient) (public, withheld core.LegionBoardTelemetryForTest) {
	t.Helper()
	var board core.LegionBoardResponseForTest
	if err := json.Unmarshal(alice.Snapshot(t, "board").Body, &board); err != nil {
		t.Fatalf("read the board of alice's snapshot: %v", err)
	}
	public = board.Telemetry
	if public.State != core.TelemetryConfiguredForTest || public.Note != nil || len(public.Segments) != 2 || len(public.Stages) != 2 ||
		public.Segments[0].IssueKey != "INFRA-1" || public.Stages[0].IssueKey != "INFRA-1" {
		t.Fatalf("alice's snapshot: telemetry %+v, want configured, with INFRA-1's segment and stage before VAULT-1's", public)
	}
	withheld = public
	withheld.Note, withheld.Segments, withheld.Stages = new(privateCardsNote), public.Segments[:1], public.Stages[:1]
	return public, withheld
}

// TestAnOpenLiveBoardFollowsItsProjectsVisibility: alice and bob, two full members, hold live views
// of INFRA's board over real sockets while INFRA is public, and alice's snapshot shows the event
// store's rows. VAULT is private to alice all along, so what alice may see never changes and her view
// stays hers. INFRA becomes private with alice as its owner, and nothing else on the board
// changes: alice's next frame sets the telemetry member alone, not_configured with the private
// project's note and every list empty, and bob, who no longer sees INFRA, is refused
// PROJECT_NOT_FOUND. INFRA becomes public again: alice's next frame sets the telemetry member alone,
// back to the snapshot's rows with no note, and bob is sent nothing more of the board. The hub owes
// nothing before each change, so only the change can start the recompute. Control: drop
// applyEventLocked's call of dirtyLegionProjectLocked and alice is sent no frame.
func TestAnOpenLiveBoardFollowsItsProjectsVisibility(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(time.Now().UTC())
	rig, notices := newDeafSocketRig(t, testserver.TestServerOptions{Clock: clock, Telemetry: newEventStoreReader(t, answerBoardStatement(t))})
	hub := rig.HubOnClock(clock)
	seedBoardOnEventStore(t, rig.Handler, rig.Database)
	testserver.MakeProjectPrivate(t, rig.Database, hub.Deps, "VAULT")
	const bobLogin = "bob@example.com"
	testserver.SeedMember(t, rig.Database, hub.Deps, bobLogin, "full", "")
	notices.Run(t)

	alice := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
	alice.Send(t, testserver.DeliverySubscribe("board", testserver.LegionView("INFRA")))
	var board core.LegionBoardResponseForTest
	if err := json.Unmarshal(alice.Snapshot(t, "board").Body, &board); err != nil {
		t.Fatalf("read the board of alice's snapshot: %v", err)
	}
	public := board.Telemetry
	if public.State != core.TelemetryConfiguredForTest || public.Note != nil ||
		len(public.Segments) != 1 || len(public.Stages) != 1 || len(public.StageStats) != 1 || len(public.TypeSummaries) != 1 {
		t.Fatalf("alice's snapshot while INFRA is public: telemetry %+v, want configured with one row of each view", public)
	}
	hub.Settle(t)
	hub.SettlePastQuiet(t)
	bob := rig.DialBuild(t, "dev", apitest.AsUser(bobLogin))
	bob.Send(t, testserver.DeliverySubscribe("board", testserver.LegionView("INFRA")))
	bob.Snapshot(t, "board")

	testserver.MakeProjectPrivate(t, rig.Database, hub.Deps, "INFRA")
	hub.PassQuiet(t)
	requireTelemetryAlone(t, alice, "INFRA became private", core.LegionBoardTelemetryForTest{
		State: core.TelemetryNotConfiguredForTest, Note: new(privateProjectNote),
		Segments: []telemetry.IssueSegment{}, Stages: []telemetry.IssueStage{},
		StageStats: []telemetry.StageStat{}, TypeSummaries: []telemetry.TypeSummary{},
	})
	bob.Refusal(t, "board", "PROJECT_NOT_FOUND")

	apitest.AccessWrite(t, rig.Database, "make INFRA public", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, hub.Deps.Events, "INFRA", model.ProjectPublic, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	hub.PassQuiet(t)
	requireTelemetryAlone(t, alice, "INFRA became public again", public)
	hub.Settle(t)
	bob.Send(t, apiaccess.LiveUnsubscribe{Type: "unsubscribe"})
	bob.Refusal(t, "", "INVALID_FRAME")
}

// TestAnOpenLiveBoardFollowsTheVisibilityOfACardsProject: alice holds a live view of INFRA's board,
// which shows the times of INFRA-1 and of VAULT-1, an issue of another project. SEALED is private to
// her all along, so what she may see never changes and her view stays hers. VAULT becomes
// private with alice as its owner, and nothing else changes: her next frame sets the telemetry
// member alone, without VAULT-1's rows and with the note on private cards. VAULT becomes public
// again, and her next frame brings the snapshot's telemetry back. The hub owes nothing before each
// change, so only the change can start the recompute. Control: drop applyEventLocked's call of
// dirtyBoardsShowingLocked and alice is sent no frame.
func TestAnOpenLiveBoardFollowsTheVisibilityOfACardsProject(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(time.Now().UTC())
	rig, notices := newDeafSocketRig(t, testserver.TestServerOptions{Clock: clock, Telemetry: newEventStoreReader(t, answerStatementByIssue(t))})
	hub := rig.HubOnClock(clock)
	seedBoardOnEventStore(t, rig.Handler, rig.Database)
	seedVaultCard(t, rig.Database)
	apitest.SeedLegionProjects(t, rig.Handler, "SEALED")
	testserver.MakeProjectPrivate(t, rig.Database, hub.Deps, "SEALED")
	notices.Run(t)

	alice := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
	alice.Send(t, testserver.DeliverySubscribe("board", testserver.LegionView("INFRA")))
	public, withheld := requireBothCardsTimes(t, alice)
	hub.Settle(t)
	hub.SettlePastQuiet(t)

	testserver.MakeProjectPrivate(t, rig.Database, hub.Deps, "VAULT")
	hub.PassQuiet(t)
	requireTelemetryAlone(t, alice, "VAULT became private", withheld)

	apitest.AccessWrite(t, rig.Database, "make VAULT public", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, hub.Deps.Events, "VAULT", model.ProjectPublic, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	hub.PassQuiet(t)
	requireTelemetryAlone(t, alice, "VAULT became public again", public)
}

// TestALiveBoardHearsACardsProjectTurnPrivateDuringItsRead: alice's live view of INFRA's board is
// read for the first time, and the stand-in for the event store holds the statement on VAULT-1, a
// card of another project, so the board has read that VAULT is public and the hub does not yet know
// its cards. VAULT becomes private, and the hub applies that change before the store answers. The
// snapshot still shows VAULT-1's times, and her next frame withholds them. The board of OTHER, open
// and settled before, keeps what the hub owes at its start from marking this one, and OTHER is private to
// alice all along, so what she may see never changes and her view stays hers. Control: drop view.reading
// from dirtyBoardsShowingLocked and alice is sent no second frame.
func TestALiveBoardHearsACardsProjectTurnPrivateDuringItsRead(t *testing.T) {
	t.Parallel()
	reached, released := make(chan struct{}), make(chan struct{})
	reach, release := sync.OnceFunc(func() { close(reached) }), sync.OnceFunc(func() { close(released) })
	answer := answerStatementByIssue(t)
	clock := clocktest.New(time.Now().UTC())
	rig, notices := newDeafSocketRig(t, testserver.TestServerOptions{Clock: clock, Telemetry: newEventStoreReader(t, func(statement string) string {
		if strings.Contains(statement, "'VAULT-1'") {
			reach()
			<-released
		}
		return answer(statement)
	})})
	testcleanup.Add(t, release)
	hub := rig.HubOnClock(clock)
	seedBoardOnEventStore(t, rig.Handler, rig.Database)
	seedVaultCard(t, rig.Database)
	apitest.SeedLegionProjects(t, rig.Handler, "OTHER")
	apitest.NameLegionDaemon(t, rig.Handler, "OTHER", "http://legion-other.invalid:13370")
	testserver.MakeProjectPrivate(t, rig.Database, hub.Deps, "OTHER")
	notices.Run(t)
	other := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
	other.Send(t, testserver.DeliverySubscribe("other", testserver.LegionView("OTHER")))
	other.Snapshot(t, "other")
	hub.Settle(t)
	hub.SettlePastQuiet(t)

	alice := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
	alice.Send(t, testserver.DeliverySubscribe("board", testserver.LegionView("INFRA")))
	select {
	case <-reached:
	case <-time.After(time.Minute):
		t.Fatal("INFRA's board never asked the event store about VAULT-1")
	}
	testserver.MakeProjectPrivate(t, rig.Database, hub.Deps, "VAULT")
	hub.WaitForEventCursor(t, apitest.EventHead(t, rig.Database), "VAULT's change of visibility")
	release()
	_, withheld := requireBothCardsTimes(t, alice)
	hub.PassQuiet(t)
	requireTelemetryAlone(t, alice, "VAULT became private during the board's read", withheld)
}

// TestALiveBoardShowsACardOnceItsProjectTurnsPublic: bob holds a live view of INFRA's board, whose
// daemon reports VAULT-1, an issue of a private project hidden from him: his snapshot has no card of it
// and the event store is asked nothing about it. VAULT becomes public, and nothing else changes: his
// next frame is a snapshot of the board as he may see it now, with VAULT-1's card and its times, and
// the event store was asked for them in the scope of INFRA and VAULT. Control: have readAs keep
// INFRA alone as the scope and VAULT-1's times are asked for outside it.
func TestALiveBoardShowsACardOnceItsProjectTurnsPublic(t *testing.T) {
	t.Parallel()
	asked := make(chan string, 64)
	answer := answerStatementByIssue(t)
	clock := clocktest.New(time.Now().UTC())
	database := storetest.Open(t)
	notices := apitest.NewNoticeHub(database)
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{Store: database, Notices: notices.Hub, Clock: clock, Telemetry: newEventStoreReader(t, func(statement string) string {
		if strings.Contains(statement, "'VAULT-1'") {
			asked <- statement
		}
		return answer(statement)
	})}, nil)
	hub := rig.HubOnClock(clock)
	seedBoardOnEventStore(t, rig.Handler, rig.Database)
	seedVaultCard(t, rig.Database)
	testserver.MakeProjectPrivate(t, rig.Database, hub.Deps, "VAULT")
	const bobLogin = "bob@example.com"
	testserver.SeedMember(t, rig.Database, hub.Deps, bobLogin, "full", "")
	notices.Run(t)

	bob := rig.DialBuild(t, "dev", apitest.AsUser(bobLogin))
	bob.Send(t, testserver.DeliverySubscribe("board", testserver.LegionView("INFRA")))
	next := func(when string) core.LegionBoardResponseForTest {
		t.Helper()
		var board core.LegionBoardResponseForTest
		if err := json.Unmarshal(bob.Snapshot(t, "board").Body, &board); err != nil {
			t.Fatalf("read bob's board %s: %v", when, err)
		}
		return board
	}
	hidden := next("while VAULT is hidden")
	if _, held := testserver.LegionCardHeld(hidden, "VAULT-1"); held || len(asked) != 0 {
		t.Fatalf("while VAULT is hidden from bob, his board holds VAULT-1's card: %t, and the event store was asked %d times about it, want neither", held, len(asked))
	}
	hub.Settle(t)
	hub.SettlePastQuiet(t)

	apitest.AccessWrite(t, rig.Database, "make VAULT public", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, hub.Deps.Events, "VAULT", model.ProjectPublic, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	hub.Settle(t)
	shown := next("once VAULT is public")
	testserver.LegionCard(t, shown, "VAULT-1")
	if rows := rowsByIssue(shown.Telemetry); !maps.Equal(rows, map[string]int{"INFRA-1": 2, "VAULT-1": 2}) || shown.Telemetry.Note != nil {
		t.Fatalf("once VAULT is public: rows %v and note %v, want two rows of each card and no note", rows, shown.Telemetry.Note)
	}
	if statement := testwait.Receive(t, "a statement on VAULT-1", asked); !strings.Contains(statement, "['INFRA', 'VAULT']") {
		t.Errorf("VAULT-1's times are asked for outside the scope of INFRA and VAULT, which bob sees: %s", statement)
	}
}

// TestALiveBoardsReaderWhoLostItsProjectIsNotToldThatItsDaemonIsGone: alice and bob hold live views of
// INFRA's board. A statement that raises no event and sends no notification makes bob a restricted
// member whom no project lists, and INFRA's daemon is then removed, which marks the board. Its recompute
// refuses bob PROJECT_NOT_FOUND and ends his subscription, and tells alice alone LEGION_NOT_CONFIGURED.
// Bob is made a full member again, the daemon is named again and records a change: alice is sent it, and
// bob's next frame is the refusal of a malformed frame of his own, so his subscription did end. Control:
// drop holdSubsLocked's case of a project that its subscriber no longer sees and bob is told
// LEGION_NOT_CONFIGURED.
func TestALiveBoardsReaderWhoLostItsProjectIsNotToldThatItsDaemonIsGone(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(time.Now().UTC())
	rig, notices := newDeafSocketRig(t, testserver.TestServerOptions{Clock: clock})
	hub := rig.HubOnClock(clock)
	apitest.SeedLegionProjects(t, rig.Handler, "INFRA")
	apitest.NameLegionDaemon(t, rig.Handler, "INFRA", "http://legion-infra.invalid:13370")
	apitest.SeedLegionBoard(t, rig.Database, "INFRA", clock.Now())
	const bobLogin = "bob@example.com"
	testserver.SeedMember(t, rig.Database, hub.Deps, bobLogin, "full", "")
	notices.Run(t)
	open := func(login string) *testserver.SocketClient {
		client := rig.DialBuild(t, "dev", apitest.AsUser(login))
		client.Send(t, testserver.DeliverySubscribe("board", testserver.LegionView("INFRA")))
		client.Snapshot(t, "board")
		return client
	}
	alice, bob := open("alice"), open(bobLogin)
	hub.Settle(t)
	hub.SettlePastQuiet(t)

	mark := hub.Mark()
	testserver.SeedMember(t, rig.Database, hub.Deps, bobLogin, "restricted", "")
	if removed := apitest.DispatchRequest(t, rig.Handler, http.MethodDelete, "/api/v2/projects/INFRA/legion/daemon", nil, "alice"); removed.Code != http.StatusNoContent {
		t.Fatalf("remove INFRA's daemon: status=%d body=%s, want 204", removed.Code, removed.Body.String())
	}
	hub.WaitFor(t, mark, "the hub to route the removal of INFRA's daemon", notified(legion.StateChannel, ""))
	hub.PassQuiet(t)
	bob.Refusal(t, "board", "PROJECT_NOT_FOUND")
	alice.Refusal(t, "board", "LEGION_NOT_CONFIGURED")

	testserver.SeedMember(t, rig.Database, hub.Deps, bobLogin, "full", "")
	mark = hub.Mark()
	apitest.SeedLegionObservation(t, rig.Database, "INFRA", "INFRA-4", legion.FieldPhase, `"reviewing"`, clock.Now())
	apitest.NameLegionDaemon(t, rig.Handler, "INFRA", "http://legion-infra.invalid:13370")
	hub.WaitFor(t, mark, "the hub to route the naming of INFRA's daemon", notified(legion.StateChannel, ""))
	hub.PassQuiet(t)
	alice.Delta(t, "board")
	hub.Settle(t)
	bob.Send(t, apiaccess.LiveUnsubscribe{Type: "unsubscribe"})
	bob.Refusal(t, "", "INVALID_FRAME")
}

// TestALimitedMemberIsRefusedAHiddenProjectsBoardAtBothDoors: VAULT is private and names neither
// reader. At both versions of the route a full member reads INFRA's board and is answered 404
// PROJECT_NOT_FOUND for VAULT's, as every other read of a hidden project is answered, and a
// restricted member named on INFRA is answered one 403 RESTRICTED_MEMBER for both boards. A live
// legion view of VAULT, held to the projects the same resolution reads (subscribeLive's viewerOf),
// is refused the restricted member PROJECT_NOT_FOUND, while one of INFRA is answered its snapshot.
// VAULT's owner reads its board.
func TestALimitedMemberIsRefusedAHiddenProjectsBoardAtBothDoors(t *testing.T) {
	t.Parallel()
	rig := testserver.NewHubRig(t, nil)
	now := rig.Clock.Now()
	apitest.SeedLegionProjects(t, rig.Handler, "INFRA", "VAULT")
	for _, project := range []string{"INFRA", "VAULT"} {
		apitest.NameLegionDaemon(t, rig.Handler, project, "http://legion-"+strings.ToLower(project)+".invalid:13370")
		apitest.SeedLegionBoard(t, rig.Database, project, now)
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

	caller := model.BrowserActor(bob)
	viewer, err := api.ServerViewerOfForTest(api.DeliveryHubServerForTest(rig.Hub), t.Context(), caller)
	if err != nil {
		t.Fatalf("read the projects bob sees: %v", err)
	}
	conn := testserver.NewFakeLiveConn()
	if rig.Hub.Subscribe(conn, core.DeliverySubscriptionForTest{Sub: "vault", View: testserver.LegionView("VAULT"), Visible: viewer.Sees, Caller: caller}) {
		t.Fatal("bob's live view of VAULT's board was subscribed")
	}
	conn.Refusal(t, "vault", "PROJECT_NOT_FOUND")
	if !rig.Hub.Subscribe(conn, core.DeliverySubscriptionForTest{Sub: "infra", View: testserver.LegionView("INFRA"), Visible: viewer.Sees, Caller: caller}) {
		t.Fatal("bob's live view of INFRA's board was refused")
	}
	if snapshot := conn.Snapshot(t, "infra"); snapshot.Sub != "infra" {
		t.Fatalf("bob's live view of INFRA's board answered %+v, want its snapshot", snapshot)
	}
}

// TestALegionBoardsSubscriberWhoLosesItsProjectIsSentNothingMoreOfIt: a restricted member named on
// INFRA and on VAULT, a private project, holds a live view of VAULT's board. Their name is taken
// off VAULT's access list by a statement that raises no event, and VAULT's daemon records a change,
// which marks the board; its recompute reads the member's projects again before it reads the board
// (holdSubs), so they are refused PROJECT_NOT_FOUND, as a fresh subscribe is, and sent no frame
// of the board's new state. Control: have holdSubsLocked hold no subscriber and the member is
// sent the board's delta in place of the refusal.
func TestALegionBoardsSubscriberWhoLosesItsProjectIsSentNothingMoreOfIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedLegionProjects(t, rig.Handler, "INFRA", "VAULT")
	for _, project := range []string{"INFRA", "VAULT"} {
		apitest.NameLegionDaemon(t, rig.Handler, project, "http://legion-"+strings.ToLower(project)+".invalid:13370")
		apitest.SeedLegionBoard(t, rig.Database, project, rig.Clock.Now())
	}
	const bob = "bob@example.com"
	testserver.SeedMember(t, rig.Database, rig.Deps, bob, "restricted", "INFRA")
	testserver.SeedMember(t, rig.Database, rig.Deps, bob, "restricted", "VAULT")
	by := model.Actor{Kind: "user", ID: "alice"}
	apitest.AccessWrite(t, rig.Database, "make VAULT private", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(t.Context(), tx, rig.Deps.Events, "VAULT", by.ID, by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, rig.Deps.Events, "VAULT", model.ProjectPrivate, by)
		return err
	})
	caller := model.BrowserActor(bob)
	viewer, err := api.ServerViewerOfForTest(api.DeliveryHubServerForTest(rig.Hub), t.Context(), caller)
	if err != nil {
		t.Fatalf("read the projects bob sees: %v", err)
	}
	if !slices.Contains(viewer.Sees, "VAULT") {
		t.Fatalf("bob sees %v, want VAULT among them before the removal", viewer.Sees)
	}
	conn := testserver.NewFakeLiveConn()
	if !rig.Hub.Subscribe(conn, core.DeliverySubscriptionForTest{Sub: "vault", View: testserver.LegionView("VAULT"), Visible: viewer.Sees, Caller: caller}) {
		t.Fatal("bob's live view of VAULT's board was refused while bob sees VAULT")
	}
	conn.Snapshot(t, "vault")
	rig.SettlePastQuiet(t)

	takeOffUnheard(t, rig.Database, "VAULT", bob)
	now := rig.Clock.Now()
	apitest.SeedLegionObservation(t, rig.Database, "VAULT", "VAULT-4", legion.FieldPhase, `"reviewing"`, now)
	apitest.SeedLegionRead(t, rig.Database, "VAULT", now, "")
	apitest.NotifyChannel(t, rig.Database, legion.StateChannel, "VAULT")
	rig.Clock.AwaitArmedAt(t, "the hub's timer for the board's recompute, due a quiet after the notification's mark", now.Add(core.ViewQuietForTest))
	rig.Clock.Advance(core.ViewQuietForTest)
	conn.Refusal(t, "vault", "PROJECT_NOT_FOUND")
	conn.Empty(t, "the refusal of a subscriber who lost VAULT")
}

// TestASubscriberWhoJoinsALegionBoardWhileItRecomputesIsAnsweredOnlyOnceItsAccessIsRead: alice's
// live view of VAULT's board recomputes after a record of VAULT's daemon; the recompute is held once it
// has read the board, as it reads the projects of the callers it is about to answer, which are alice's
// alone. Bob, a full member, subscribes to the same view while it is held, since every project is
// public, and then becomes a restricted member whom no project lists. Released, the recompute answers
// alice its delta and Bob nothing, since it read nothing of his projects, and marks the view again; the
// next recompute reads them and refuses him PROJECT_NOT_FOUND, so he is sent no frame of VAULT's board.
// Control: answer every sub of the view from the recompute (joinedUncheckedLocked answering false)
// and Bob is sent the board's snapshot before his refusal.
func TestASubscriberWhoJoinsALegionBoardWhileItRecomputesIsAnsweredOnlyOnceItsAccessIsRead(t *testing.T) {
	t.Parallel()
	spec, refusal := core.ParseDeliveryLiveViewForTest(testserver.LegionView("VAULT"))
	if refusal == nil {
		refusal = core.DeliveryLiveSpecSeenByForTest(&spec, []string{"VAULT"})
	}
	if refusal != nil {
		t.Fatalf("read the legion view of VAULT: %+v", refusal)
	}
	reached, released := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	var armed atomic.Bool
	gate := storetest.NewStatementGate()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: gate})
	rig := testserver.HubOn(t, handler, database, deps, testserver.NewStillHubClock(), func(hub *core.DeliveryHubForTest) {
		observe := (*core.DeliveryHubObserveForTest(hub))
		(*core.DeliveryHubObserveForTest(hub)) = func(note core.DeliveryHubNoteForTest) {
			observe(note)
			if core.DeliveryHubNoteWhatForTest(&note) == "recompute read" && core.DeliveryHubNoteViewForTest(&note) == core.DeliveryLiveSpecKeyForTest(&spec) && armed.CompareAndSwap(true, false) {
				gate.Arm(func(query pgx.TraceQueryStartData) bool { return query.SQL == access.VisibleProjectsSQL }, func(context.Context, *pgx.Conn) {
					close(reached)
					<-released
				})
			}
		}
	})
	testcleanup.Add(t, release)
	apitest.SeedLegionProjects(t, rig.Handler, "VAULT")
	apitest.NameLegionDaemon(t, rig.Handler, "VAULT", "http://legion-vault.invalid:13370")
	apitest.SeedLegionBoard(t, rig.Database, "VAULT", rig.Clock.Now())
	const bob = "bob@example.com"
	testserver.SeedMember(t, rig.Database, rig.Deps, bob, "full", "")
	caller := model.BrowserActor(bob)
	viewer, err := api.ServerViewerOfForTest(api.DeliveryHubServerForTest(rig.Hub), t.Context(), caller)
	if err != nil {
		t.Fatalf("read the projects bob sees: %v", err)
	}
	if !slices.Equal(viewer.Sees, []string{"VAULT"}) {
		t.Fatalf("bob sees %v, want VAULT alone, so his view is alice's", viewer.Sees)
	}

	held := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(held, testserver.SubscribeFrame("a", testserver.LegionView("VAULT")))
	held.Snapshot(t, "a")
	rig.SettlePastQuiet(t)

	armed.Store(true)
	now := rig.Clock.Now()
	apitest.SeedLegionObservation(t, rig.Database, "VAULT", "VAULT-4", legion.FieldPhase, `"reviewing"`, now)
	apitest.SeedLegionRead(t, rig.Database, "VAULT", now, "")
	apitest.NotifyChannel(t, rig.Database, legion.StateChannel, "VAULT")
	rig.Clock.AwaitArmedAt(t, "the hub's timer for the board's recompute, due a quiet after the notification's mark", now.Add(core.ViewQuietForTest))
	rig.Clock.Advance(core.ViewQuietForTest)
	testwait.Receive(t, "the board's recompute to read whom it may answer", reached)

	joined := testserver.NewFakeLiveConn()
	if !rig.Hub.Subscribe(joined, core.DeliverySubscriptionForTest{Sub: "b", View: testserver.LegionView("VAULT"), Visible: viewer.Sees, Caller: caller}) {
		t.Fatal("bob's live view of VAULT's board was refused while bob sees VAULT")
	}
	testserver.SeedMember(t, rig.Database, rig.Deps, bob, "restricted", "")
	release()

	held.Delta(t, "a")
	joined.Refusal(t, "b", "PROJECT_NOT_FOUND")
	joined.Empty(t, "the refusal of a subscriber who lost VAULT while the board recomputed")
}
