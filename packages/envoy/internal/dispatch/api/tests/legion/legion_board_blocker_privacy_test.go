//go:build testhooks

package legion_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type blockedAcrossProjects struct {
	rig                *testserver.HubRig
	held, blocker, ask string
}

func newBlockedAcrossProjects(t *testing.T) blockedAcrossProjects {
	t.Helper()
	return newBlockedAcrossProjectsWith(t, testserver.TestServerOptions{})
}

// newBlockedAcrossProjectsWith makes a world whose live views of a reader who does not see every row run in the role of requests. Its
// routes run as the tables' owner, so a test that reads a value in both proves the server's own checks too.
func newBlockedAcrossProjectsWith(t *testing.T, options testserver.TestServerOptions) blockedAcrossProjects {
	t.Helper()
	handler, database, deps := testserver.NewTestServer(t, options)
	deps.Requests = storetest.Request(t, database)
	world := blockedAcrossProjects{rig: testserver.HubOn(t, handler, database, deps, testserver.NewStillHubClock(), nil)}
	apitest.SeedLegionProjects(t, handler, "SEEN", "HIDE")
	apitest.NameLegionDaemon(t, handler, "SEEN", "http://legion-seen.internal:13370")
	world.held = apitest.SeedLegionIssue(t, database, "SEEN", 1, "Held by work of another project", "a", nil, "")
	world.blocker = apitest.SeedLegionIssue(t, database, "HIDE", 1, "The work that holds it", "a", nil, "")
	world.ask = apitest.CreateSessionAsk(t, handler, world.blocker, "Which way?")
	at := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	apitest.SeedLegionObservation(t, database, "SEEN", world.held, legion.FieldPhase, `"awaiting_person"`, at)
	apitest.SeedLegionObservation(t, database, "SEEN", world.held, legion.FieldWaitingOn, fmt.Sprintf(`{"kind":"ask","ask":%q}`, world.ask), at)
	testserver.SeedMember(t, database, deps, "limited@example.com", "restricted", "SEEN")
	testserver.SeedMember(t, database, deps, "full@example.com", "full", "")
	return world
}

func (world blockedAcrossProjects) liveBoard(t *testing.T, login string) []byte {
	t.Helper()
	return world.live(t, login, testserver.LegionView("SEEN"))
}

func (world blockedAcrossProjects) live(t *testing.T, login string, view core.DeliveryLiveView) []byte {
	t.Helper()
	return world.subscribe(t, login, view).Snapshot(t, legionIssueSub).Body
}

func (world blockedAcrossProjects) subscribe(t *testing.T, login string, view core.DeliveryLiveView) *testserver.FakeLiveConn {
	t.Helper()
	caller := model.BrowserActor(login)
	viewer, err := api.ServerViewerOfForTest(api.DeliveryHubServerForTest(world.rig.Hub), t.Context(), caller)
	if err != nil {
		t.Fatalf("read the projects %s sees: %v", login, err)
	}
	caller.Viewer = &viewer
	frame := testserver.SubscribeFrame(legionIssueSub, view)
	frame.Caller, (*core.DeliverySubscriptionReaderEpochForTest(&frame)), frame.Visible = caller, api.ServerSocketAccessForTest(api.DeliveryHubServerForTest(world.rig.Hub)).Epoch(), viewer.Sees
	conn := testserver.NewFakeLiveConn()
	world.rig.Hub.Subscribe(conn, frame)
	passLegionDue(t, world.rig)
	return conn
}

// TestALegionCardThatAHiddenIssueBlocksSaysThatItIsBlocked reads one board while every project is public, and again once the
// blocker's project is private. A card keeps its column and the word for its wait for every reader, on the route and in the live
// view, whether or not the daemon's line names the blocker. A reader outside the blocker's project finds it nowhere in the answer.
func TestALegionCardThatAHiddenIssueBlocksSaysThatItIsBlocked(t *testing.T) {
	t.Parallel()
	for name, lineEnd := range map[string]string{"the line names the blocker": `,"HIDE-1"`, "the line does not name it": ""} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			world := newBlockedAcrossProjects(t)
			database := world.rig.Database
			at := time.Date(2026, 12, 20, 9, 1, 0, 0, time.UTC)
			phases := []string{legion.PhaseAdmitted, legion.PhaseAdmitted, legion.PhaseAdmitted, legion.PhaseImplementing, legion.PhaseAwaitingChildren}
			for index, phase := range phases {
				number := index + 2
				key := apitest.SeedLegionIssue(t, database, "SEEN", number, fmt.Sprintf("Card %d", number), fmt.Sprintf("b%d", number), nil, "")
				apitest.SeedLegionObservation(t, database, "SEEN", key, legion.FieldPhase, fmt.Sprintf("%q", phase), at)
			}
			child := apitest.SeedLegionIssue(t, database, "HIDE", 2, "The open child", "c", nil, "SEEN-6")
			apitest.SeedLegionObservation(t, database, "SEEN", child, legion.FieldPhase, fmt.Sprintf("%q", legion.PhaseAdmitted), at)
			apitest.SeedLegionObservation(t, database, "SEEN", child, legion.FieldTree, `"SEEN-6"`, at)
			apitest.SeedLegionObservation(t, database, "SEEN", legion.AdmissionKey, legion.FieldAdmission, `{"cap":1,"active":[],"waiting":["SEEN-4","SEEN-5"`+lineEnd+`],
				"blocked":[{"issue":"SEEN-2","blockedBy":["HIDE-1"]},{"issue":"SEEN-3","blockedBy":["HIDE-1","SEEN-4"]},
				{"issue":"SEEN-6","blockedBy":["HIDE-2"]}]}`, at)

			named := map[string]string{
				"SEEN-1": `awaiting_person: person [], 0 children`,
				"SEEN-2": `queue: blocked ["HIDE-1"], 0 children`,
				"SEEN-3": `queue: blocked ["HIDE-1","SEEN-4"], 0 children`,
				"SEEN-4": `queue: ready [], 0 children`,
				"SEEN-5": `implementing: slot [], 0 children`,
				"SEEN-6": `awaiting_children: blocked ["HIDE-2"], 1 children`,
			}
			unnamed := maps.Clone(named)
			unnamed["SEEN-2"] = `queue: blocked [], 0 children`
			unnamed["SEEN-3"] = `queue: blocked ["SEEN-4"], 0 children`
			unnamed["SEEN-6"] = `awaiting_children: blocked [], 0 children`

			requireBoard := func(what string, body []byte, want map[string]string, hides bool) {
				t.Helper()
				var board core.LegionBoardResponseForTest
				if err := json.Unmarshal(body, &board); err != nil {
					t.Fatalf("%s: %v: %s", what, err, body)
				}
				got := map[string]string{}
				for _, column := range board.Columns {
					for _, card := range column.Cards {
						if card.Waiting == nil {
							got[card.Key] = column.ID + ": waits for nothing"
							continue
						}
						lists := [][]string{card.BlockedBy, card.Needs, card.Waiting.BlockedBy, card.Waiting.Needs}
						blockers, _ := json.Marshal(lists[0])
						for _, list := range lists[1:] {
							if other, _ := json.Marshal(list); string(other) != string(blockers) {
								t.Errorf("%s: %s names its blockers as %s and as %s", what, card.Key, blockers, other)
							}
						}
						got[card.Key] = fmt.Sprintf("%s: %s %s, %d children", column.ID, card.Waiting.Reason, blockers, card.Children)
					}
				}
				if !maps.Equal(got, want) {
					t.Errorf("%s shows the cards\n%v\nwant\n%v", what, got, want)
				}
				if board.Header.QueueLength != 3 {
					t.Errorf("%s: a queue of %d, want 3", what, board.Header.QueueLength)
				}
				for _, secret := range []string{"HIDE", "The work that holds it", "The open child", world.ask} {
					if hides && strings.Contains(string(body), secret) {
						t.Errorf("%s holds %q of a hidden issue: %s", what, secret, body)
					}
				}
			}
			requireBoards := func(when string, hidden bool) {
				t.Helper()
				for _, login := range []string{"alice", "full@example.com", "limited@example.com"} {
					hides := login == "limited@example.com" || hidden && login != "alice"
					want := named
					if hides {
						want = unnamed
					}
					for _, version := range []string{"v1", "v2"} {
						path := "/api/" + version + "/projects/SEEN/legion/board"
						response := apitest.DispatchRequest(t, world.rig.Handler, http.MethodGet, path, nil, login)
						apitest.RequireTaken(t, login+" reads "+path, response, http.StatusOK)
						requireBoard(when+", GET "+path+" as "+login, response.Body.Bytes(), want, hides)
					}
					live := world.liveBoard(t, login)
					requireBoard(when+", the live view of "+login, live, want, hides)
				}
			}
			requireBoards("with every project public", false)
			apitest.TakeProjectFromTheReader(t, database, world.rig.Deps.Events, "HIDE")
			requireBoards("with the blocker's project private", true)
		})
	}
}

// TestALegionBoardCountsNoHiddenIssue puts a hidden P0 issue in a slot, above a visible one that takes its priority from it. The
// board of a reader outside its project counts one slot, one P0 issue and no tree, keeps the visible card's priority without
// saying whose it is, and gives the card its own tree. The owner's board counts and names both.
func TestALegionBoardCountsNoHiddenIssue(t *testing.T) {
	t.Parallel()
	world := newBlockedAcrossProjects(t)
	database := world.rig.Database
	at := time.Date(2026, 12, 20, 9, 1, 0, 0, time.UTC)
	apitest.LegionExec(t, database, `update issues set priority = 0 where key = $1`, world.blocker)
	apitest.LegionExec(t, database, `update issues set parent_key = $1 where key = $2`, world.blocker, world.held)
	apitest.SeedLegionObservation(t, database, "SEEN", world.held, legion.FieldTree, fmt.Sprintf("%q", world.blocker), at)
	apitest.SeedLegionObservation(t, database, "SEEN", legion.AdmissionKey, legion.FieldAdmission,
		fmt.Sprintf(`{"cap":3,"p0Holders":2,"active":[%[1]q,%[2]q],"trees":[%[1]q]}`, world.blocker, world.held), at)
	apitest.TakeProjectFromTheReader(t, database, world.rig.Deps.Events, "HIDE")

	inside := fmt.Sprintf(`2 of 3 slots, 2 P0, 1 trees; priority 0 from %q in tree %[1]s`, world.blocker)
	outside := fmt.Sprintf(`1 of 3 slots, 1 P0, 0 trees; priority 0 from "" in tree %s`, world.held)
	for login, want := range map[string]string{"alice": inside, "full@example.com": outside, "limited@example.com": outside} {
		bodies := map[string][]byte{"the live view": world.liveBoard(t, login)}
		for _, version := range []string{"v1", "v2"} {
			path := "/api/" + version + "/projects/SEEN/legion/board"
			response := apitest.DispatchRequest(t, world.rig.Handler, http.MethodGet, path, nil, login)
			apitest.RequireTaken(t, login+" reads "+path, response, http.StatusOK)
			bodies["GET "+path] = response.Body.Bytes()
		}
		for what, body := range bodies {
			var board core.LegionBoardResponseForTest
			if err := json.Unmarshal(body, &board); err != nil {
				t.Fatalf("%s of %s: %v: %s", what, login, err, body)
			}
			card := testserver.LegionCard(t, board, world.held)
			if board.Header.SlotCap == nil || board.Header.P0Holders == nil || card.ResolvedPriority == nil {
				t.Fatalf("%s of %s lacks a number: %s", what, login, body)
			}
			from := ""
			if card.PriorityFrom != nil {
				from = *card.PriorityFrom
			}
			got := fmt.Sprintf("%d of %d slots, %d P0, %d trees; priority %d from %q in tree %s", board.Header.SlotsInUse, *board.Header.SlotCap,
				*board.Header.P0Holders, board.Header.Trees, *card.ResolvedPriority, from, card.Tree)
			if got != want {
				t.Errorf("%s of %s gives %s, want %s", what, login, got, want)
			}
			if login != "alice" && strings.Contains(string(body), "HIDE") {
				t.Errorf("%s of %s names the hidden project: %s", what, login, body)
			}
		}
	}
}

// TestTheDaemonsSettingsReachOnlyAReaderOfEveryProject stores settings that name an issue of another project in a field that Dispatch
// does not know, beside a P0 count that only the daemon can give and a wait for a question that Dispatch does not have. While every
// project is public each full member gets the settings as they are stored. Once the other project is private, the one person who still
// sees every project keeps their whole board. For anyone else the settings are those of a daemon that reported none.
func TestTheDaemonsSettingsReachOnlyAReaderOfEveryProject(t *testing.T) {
	t.Parallel()
	world := newBlockedAcrossProjects(t)
	database := world.rig.Database
	at := time.Date(2026, 12, 20, 9, 1, 0, 0, time.UTC)
	asking := apitest.SeedLegionIssue(t, database, "SEEN", 2, "Waits for a question that is gone", "b", nil, "")
	settings := fmt.Sprintf(`{"some_new_field":{"about":%q}}`, world.blocker)
	for _, row := range []struct{ issue, field, value string }{
		{asking, legion.FieldPhase, `"awaiting_person"`},
		{asking, legion.FieldWaitingOn, `{"kind":"ask","ask":"00000000-0000-4000-8000-000000000001"}`},
		{legion.AdmissionKey, legion.FieldAdmission, fmt.Sprintf(`{"cap":3,"p0Holders":3,"active":[%q]}`, world.held)},
		{legion.AdmissionKey, legion.FieldSettings, settings},
	} {
		apitest.SeedLegionObservation(t, database, "SEEN", row.issue, row.field, row.value, at)
	}
	boards := func(login string) map[string]string {
		t.Helper()
		bodies := map[string][]byte{"the live view": world.liveBoard(t, login)}
		for _, version := range []string{"v1", "v2"} {
			path := "/api/" + version + "/projects/SEEN/legion/board"
			response := apitest.DispatchRequest(t, world.rig.Handler, http.MethodGet, path, nil, login)
			apitest.RequireTaken(t, login+" reads "+path, response, http.StatusOK)
			bodies["GET "+path] = response.Body.Bytes()
		}
		kept := map[string]string{}
		for what, body := range bodies {
			var board core.LegionBoardResponseForTest
			if err := json.Unmarshal(body, &board); err != nil {
				t.Fatalf("%s of %s: %v: %s", what, login, err, body)
			}
			board.ComputedAt, board.Telemetry = time.Time{}, core.LegionBoardTelemetryForTest{}
			encoded, err := json.Marshal(board)
			if err != nil {
				t.Fatal(err)
			}
			kept[what] = string(encoded)
		}
		return kept
	}
	require := func(when, login, want string) {
		t.Helper()
		for what, board := range boards(login) {
			if !strings.Contains(board, `"settings":`+want+`,`) {
				t.Errorf("%s, %s of %s does not give the settings as %s: %s", when, what, login, want, board)
			}
			if want == "{}" && strings.Contains(board, "some_new_field") {
				t.Errorf("%s, %s of %s names a setting: %s", when, what, login, board)
			}
		}
	}
	public := boards("alice")
	require("with every project public", "alice", settings)
	require("with every project public", "full@example.com", settings)
	require("with every project public", "limited@example.com", "{}")
	apitest.TakeProjectFromTheReader(t, database, world.rig.Deps.Events, "HIDE")
	require("with the other project private", "alice", settings)
	require("with the other project private", "full@example.com", "{}")
	require("with the other project private", "limited@example.com", "{}")
	for what, board := range boards("alice") {
		if board != public[what] {
			t.Errorf("%s of a reader of every project changes as a project becomes private:\n%s\nwas\n%s", what, board, public[what])
		}
	}
}
