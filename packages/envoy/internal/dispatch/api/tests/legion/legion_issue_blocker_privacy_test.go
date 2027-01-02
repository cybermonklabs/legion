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

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type blockedAcrossProjects struct {
	rig                *testserver.HubRig
	held, blocker, ask string
}

// newBlockedAcrossProjects makes a world whose live views of a reader who does not see every row run in the role of requests. Its
// routes run as the tables' owner, so a test that reads a value in both proves the server's own checks too.
func newBlockedAcrossProjects(t *testing.T) blockedAcrossProjects {
	t.Helper()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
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
	testserver.SeedMember(t, database, deps, limitedReader, "restricted", "SEEN")
	testserver.SeedMember(t, database, deps, "full@example.com", "full", "")
	return world
}

const limitedReader = "limited@example.com"

func (world blockedAcrossProjects) live(t *testing.T, login, issue string) []byte {
	t.Helper()
	return world.subscribe(t, login, issue).Snapshot(t, legionIssueSub).Body
}

func (world blockedAcrossProjects) subscribe(t *testing.T, login, issue string) *testserver.FakeLiveConn {
	t.Helper()
	conn := testserver.NewFakeLiveConn()
	world.rig.Hub.Subscribe(conn, readerFrame(t, world.rig, login, legionIssueSub, issue))
	passLegionDue(t, world.rig)
	return conn
}

func (world blockedAcrossProjects) parts(t *testing.T, login, issue string) map[string][]byte {
	t.Helper()
	get := func(path string) []byte {
		response := apitest.DispatchRequest(t, world.rig.Handler, http.MethodGet, path, nil, login)
		apitest.RequireTaken(t, login+" reads "+path, response, http.StatusOK)
		return response.Body.Bytes()
	}
	var whole struct {
		Legion json.RawMessage `json:"legion"`
	}
	if err := json.Unmarshal(get("/api/v2/issues/"+issue+"?include=legion"), &whole); err != nil {
		t.Fatal(err)
	}
	return map[string][]byte{
		"the v2 Legion part":   whole.Legion,
		"the live Legion part": world.live(t, login, issue),
	}
}

// TestAnIssueThatAHiddenIssueBlocksNamesOnlyItsVisibleBlockers reads three blocked issues while every project is public, and again
// once the project of two blockers is private. A reader outside that project finds neither blocker anywhere in the answer.
func TestAnIssueThatAHiddenIssueBlocksNamesOnlyItsVisibleBlockers(t *testing.T) {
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
				key := apitest.SeedLegionIssue(t, database, "SEEN", number, fmt.Sprintf("Issue %d", number), fmt.Sprintf("b%d", number), nil, "")
				apitest.SeedLegionObservation(t, database, "SEEN", key, legion.FieldPhase, fmt.Sprintf("%q", phase), at)
			}
			child := apitest.SeedLegionIssue(t, database, "HIDE", 2, "The open child", "c", nil, "SEEN-6")
			apitest.SeedLegionObservation(t, database, "SEEN", child, legion.FieldPhase, fmt.Sprintf("%q", legion.PhaseAdmitted), at)
			apitest.SeedLegionObservation(t, database, "SEEN", child, legion.FieldTree, `"SEEN-6"`, at)
			apitest.SeedLegionObservation(t, database, "SEEN", legion.AdmissionKey, legion.FieldAdmission, `{"cap":1,"active":[],"waiting":["SEEN-4","SEEN-5"`+lineEnd+`],
				"blocked":[{"issue":"SEEN-2","blockedBy":["HIDE-1"]},{"issue":"SEEN-3","blockedBy":["HIDE-1","SEEN-4"]},
				{"issue":"SEEN-6","blockedBy":["HIDE-2"]}]}`, at)

			named := map[string][]string{"SEEN-2": {"HIDE-1"}, "SEEN-3": {"HIDE-1", "SEEN-4"}, "SEEN-6": {"HIDE-2"}}
			unnamed := map[string][]string{"SEEN-2": {}, "SEEN-3": {"SEEN-4"}, "SEEN-6": {}}
			requireBlockers := func(when string, hidden bool) {
				t.Helper()
				for _, login := range []string{"alice", "full@example.com", limitedReader} {
					hides := login == limitedReader || hidden && login != "alice"
					want := named
					if hides {
						want = unnamed
					}
					for issue, blockers := range want {
						for what, body := range world.parts(t, login, issue) {
							state := apitest.DecodeLegionIssue(t, body).State
							if state == nil || !slices.Equal(state.BlockedBy, blockers) {
								t.Errorf("%s, %s of %s as %s: want it blocked by %v: %s", when, what, issue, login, blockers, body)
							}
							for _, secret := range []string{"HIDE", "The work that holds it", "The open child", world.ask} {
								if hides && strings.Contains(string(body), secret) {
									t.Errorf("%s, %s of %s as %s holds %q of a hidden issue: %s", when, what, issue, login, secret, body)
								}
							}
						}
					}
				}
			}
			requireBlockers("with every project public", false)
			apitest.TakeProjectFromTheReader(t, database, world.rig.Deps.Events, "HIDE")
			requireBlockers("with the blockers' project private", true)
		})
	}
}
