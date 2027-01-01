//go:build testhooks

package legion_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

type legionReading struct {
	waits         bool
	readAt        time.Time
	failure, note string
	body          string
}

func (world blockedAcrossProjects) readings(t *testing.T, login, issue string) (boards, issues map[string]legionReading) {
	t.Helper()
	get := func(path string) []byte {
		response := apitest.DispatchRequest(t, world.rig.Handler, http.MethodGet, path, nil, login)
		apitest.RequireTaken(t, login+" reads "+path, response, http.StatusOK)
		return response.Body.Bytes()
	}
	text := func(value *string) string {
		if value == nil {
			return ""
		}
		return *value
	}
	boards, issues = map[string]legionReading{}, map[string]legionReading{}
	for what, body := range map[string][]byte{
		"the v1 board": get("/api/v1/projects/SEEN/legion/board"), "the v2 board": get("/api/v2/projects/SEEN/legion/board"),
		"the live board": world.liveBoard(t, login),
	} {
		var board core.LegionBoardResponseForTest
		if err := json.Unmarshal(body, &board); err != nil {
			t.Fatalf("%s of %s: %v: %s", what, login, err, body)
		}
		if board.Header.ReadAt == nil {
			t.Fatalf("%s of %s names no read of the daemon: %s", what, login, body)
		}
		boards[what] = legionReading{
			waits: testserver.LegionCard(t, board, issue).WaitingOn != nil, readAt: *board.Header.ReadAt,
			failure: text(board.Header.ReadError), note: text(board.Telemetry.Note), body: string(body),
		}
	}
	var parts struct {
		Legion json.RawMessage `json:"legion"`
	}
	if err := json.Unmarshal(get("/api/v2/issues/"+issue+"?include=legion"), &parts); err != nil {
		t.Fatal(err)
	}
	for what, body := range map[string][]byte{
		"the v1 Legion part": get("/api/v1/issues/" + issue + "/legion"), "the v2 Legion part": parts.Legion,
		"the live Legion part": world.live(t, login, legionIssueSubscription(issue)),
	} {
		part := apitest.DecodeLegionIssue(t, body)
		if part.State == nil || part.Read == nil {
			t.Fatalf("%s of %s gives no state or no read: %s", what, login, body)
		}
		issues[what] = legionReading{waits: string(part.State.WaitingOn) != "null", readAt: part.Read.At, failure: text(part.Read.Error), body: string(body)}
	}
	return boards, issues
}

// TestALegionWaitForADocumentIsShownOnlyToWhoSeesTheDocument has three visible issues wait for the approval of a document,
// two of them for a document in a project that turns private. A reader outside that project sees no wait and no id there, on
// each board and in each form of the issue's Legion part, and sees the third issue's wait. A reader of both projects sees all.
func TestALegionWaitForADocumentIsShownOnlyToWhoSeesTheDocument(t *testing.T) {
	t.Parallel()
	world := newBlockedAcrossProjects(t)
	database := world.rig.Database
	at := time.Date(2026, 12, 20, 9, 1, 0, 0, time.UTC)
	hidden := testserver.CreateProjectDocument(t, world.rig.Handler, "HIDE", "hidden.md", "Hidden").ID
	seen := testserver.CreateProjectDocument(t, world.rig.Handler, "SEEN", "seen.md", "Seen").ID
	waits := map[string]string{
		apitest.SeedLegionIssue(t, database, "SEEN", 2, "Waits for a hidden document", "b", nil, ""):  hidden,
		apitest.SeedLegionIssue(t, database, "SEEN", 3, "Waits for a visible document", "c", nil, ""): seen,
	}
	apitest.SeedLegionRead(t, database, "SEEN", at, "")
	for issue, document := range waits {
		apitest.SeedLegionObservation(t, database, "SEEN", issue, legion.FieldPhase, `"awaiting_person"`, at)
		apitest.SeedLegionObservation(t, database, "SEEN", issue, legion.FieldWaitingOn,
			fmt.Sprintf(`{"kind":"gate","artifactId":%q,"gateVersion":2}`, document), at)
	}
	unread := apitest.SeedLegionIssue(t, database, "SEEN", 4, "Waits in a form that the issue's part does not read", "d", nil, "")
	apitest.SeedLegionObservation(t, database, "SEEN", unread, legion.FieldPhase, `"awaiting_person"`, at)
	apitest.SeedLegionObservation(t, database, "SEEN", unread, legion.FieldWaitingOn,
		fmt.Sprintf(`{"kind":"gate","artifactId":%q,"gateVersion":"2"}`, hidden), at)
	apitest.TakeProjectFromTheReader(t, database, world.rig.Deps.Events, "HIDE")
	for _, login := range []string{"alice", "full@example.com", "limited@example.com"} {
		boards, _ := world.readings(t, login, unread)
		for what, got := range boards {
			if want := login == "alice"; got.waits != want {
				t.Errorf("%s of %s shows a wait whose document cannot be told as %t, want %t: %s", what, login, got.waits, want, got.body)
			}
		}
		for issue, document := range waits {
			want := document == seen || login == "alice"
			boards, issues := world.readings(t, login, issue)
			for _, readings := range []map[string]legionReading{boards, issues} {
				for what, got := range readings {
					if got.waits != want {
						t.Errorf("%s of %s shows the wait of %s as %t, want %t: %s", what, login, issue, got.waits, want, got.body)
					}
					if !want && strings.Contains(got.body, document) {
						t.Errorf("%s of %s names the hidden document: %s", what, login, got.body)
					}
				}
			}
		}
	}
}

// TestTheWordsOfAFailedReadReachOnlyAReaderOfEveryProject lets the read of the daemon and the read of the event store fail with
// words that name an issue of another project. While every project is public each full member gets the words. Once that project is
// private, only who still sees every project does, and anyone else learns that the reads failed.
func TestTheWordsOfAFailedReadReachOnlyAReaderOfEveryProject(t *testing.T) {
	t.Parallel()
	eventStore := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "the row of HIDE-1 is broken", http.StatusInternalServerError)
	}))
	testcleanup.Add(t, eventStore.Close)
	world := newBlockedAcrossProjectsWith(t, testserver.TestServerOptions{
		Telemetry: telemetry.NewReader(telemetry.Config{URL: eventStore.URL, Read: telemetrytest.DispatchReader}),
	})
	database := world.rig.Database
	const words = "the state of HIDE-1 does not decode"
	apitest.SeedLegionRead(t, database, "SEEN", time.Date(2026, 12, 20, 9, 1, 0, 0, time.UTC), words)
	require := func(when, login string, told bool) {
		t.Helper()
		boards, issues := world.readings(t, login, world.held)
		failure := "The state of the daemon could not be read."
		if told {
			failure = words
		}
		for _, readings := range []map[string]legionReading{boards, issues} {
			for what, got := range readings {
				if got.failure != failure {
					t.Errorf("%s, %s of %s gives the daemon's failure as %q, want %q", when, what, login, got.failure, failure)
				}
			}
		}
		for what, got := range boards {
			if strings.HasPrefix(got.note, "telemetry read failed: ") != told || strings.Contains(got.note, "HIDE-1") != told ||
				!told && got.note != "telemetry read failed" {
				t.Errorf("%s, %s of %s gives the event store's failure as %q, want its words: %t", when, what, login, got.note, told)
			}
		}
	}
	require("with every project public", "alice", true)
	require("with every project public", "full@example.com", true)
	require("with every project public", "limited@example.com", false)
	apitest.TakeProjectFromTheReader(t, database, world.rig.Deps.Events, "HIDE")
	require("with the other project private", "alice", true)
	require("with the other project private", "full@example.com", false)
	require("with the other project private", "limited@example.com", false)
}

// TestTheTimeOfADaemonsReadFollowsWhatItsReaderSees records a whole read, a batch about the visible project, a batch about both
// and a batch whose projects are not known, in this order. A reader of every project gets the time of the last one, and anyone
// else the time of the last one whose projects they all see.
func TestTheTimeOfADaemonsReadFollowsWhatItsReaderSees(t *testing.T) {
	t.Parallel()
	world := newBlockedAcrossProjects(t)
	database := world.rig.Database
	whole := time.Date(2026, 12, 20, 9, 1, 0, 0, time.UTC)
	visible, last := whole.Add(time.Minute), whole.Add(3*time.Minute)
	apitest.SeedLegionRead(t, database, "SEEN", whole, "")
	for _, batch := range []struct {
		at       time.Time
		projects []string
	}{{visible, []string{"SEEN"}}, {whole.Add(2 * time.Minute), []string{"HIDE", "SEEN"}}, {last, nil}} {
		apitest.LegionExec(t, database, `insert into legion_reads (project, read_at, ok, bytes, kind, projects)
			values ('SEEN', $1, true, 512, 'events', $2)`, batch.at, batch.projects)
	}
	require := func(when, login string, want time.Time) {
		t.Helper()
		boards, issues := world.readings(t, login, world.held)
		for _, readings := range []map[string]legionReading{boards, issues} {
			for what, got := range readings {
				if !got.readAt.Equal(want) {
					t.Errorf("%s, %s of %s gives the read of %s, want %s", when, what, login, got.readAt, want)
				}
			}
		}
	}
	require("with every project public", "alice", last)
	require("with every project public", "full@example.com", last)
	require("with every project public", "limited@example.com", visible)
	apitest.TakeProjectFromTheReader(t, database, world.rig.Deps.Events, "HIDE")
	require("with the other project private", "alice", last)
	require("with the other project private", "full@example.com", visible)
	require("with the other project private", "limited@example.com", visible)
}
