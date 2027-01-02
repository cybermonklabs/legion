//go:build testhooks

package legion_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

type legionReading struct {
	waits   bool
	readAt  time.Time
	failure string
	body    string
}

func (world blockedAcrossProjects) readings(t *testing.T, login, issue string) map[string]legionReading {
	t.Helper()
	readings := map[string]legionReading{}
	for what, body := range world.parts(t, login, issue) {
		part := apitest.DecodeLegionIssue(t, body)
		if part.State == nil || part.Read == nil {
			t.Fatalf("%s of %s gives no state or no read: %s", what, login, body)
		}
		reading := legionReading{waits: string(part.State.WaitingOn) != "null", readAt: part.Read.At, body: string(body)}
		if part.Read.Error != nil {
			reading.failure = *part.Read.Error
		}
		readings[what] = reading
	}
	return readings
}

// TestALegionWaitForADocumentIsShownOnlyToWhoSeesTheDocument has three visible issues wait for the approval of a document,
// two of them for a document in a project that turns private. A reader outside that project sees no wait and no id there, in
// each form of the issue's Legion part, and sees the third issue's wait. A reader of both projects sees both waits. The wait of
// one of the two has a form that the part does not read, so nobody sees it.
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
		for what, got := range world.readings(t, login, unread) {
			if got.waits || strings.Contains(got.body, hidden) {
				t.Errorf("%s of %s shows a wait that the part does not read: %s", what, login, got.body)
			}
		}
		for issue, document := range waits {
			want := document == seen || login == "alice"
			for what, got := range world.readings(t, login, issue) {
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

// TestTheWordsOfAFailedReadReachOnlyAReaderOfEveryProject lets the read of the daemon fail with words that name an issue of
// another project. While every project is public each full member gets the words. Once that project is private, only who still sees
// every project does, and anyone else learns that the read failed.
func TestTheWordsOfAFailedReadReachOnlyAReaderOfEveryProject(t *testing.T) {
	t.Parallel()
	world := newBlockedAcrossProjects(t)
	database := world.rig.Database
	const words = "the state of HIDE-1 does not decode"
	apitest.SeedLegionRead(t, database, "SEEN", time.Date(2026, 12, 20, 9, 1, 0, 0, time.UTC), words)
	require := func(when, login string, told bool) {
		t.Helper()
		failure := "The state of the daemon could not be read."
		if told {
			failure = words
		}
		for what, got := range world.readings(t, login, world.held) {
			if got.failure != failure {
				t.Errorf("%s, %s of %s gives the daemon's failure as %q, want %q", when, what, login, got.failure, failure)
			}
		}
	}
	require("with every project public", "alice", true)
	require("with every project public", "full@example.com", true)
	require("with every project public", limitedReader, false)
	apitest.TakeProjectFromTheReader(t, database, world.rig.Deps.Events, "HIDE")
	require("with the other project private", "alice", true)
	require("with the other project private", "full@example.com", false)
	require("with the other project private", limitedReader, false)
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
		for what, got := range world.readings(t, login, world.held) {
			if !got.readAt.Equal(want) {
				t.Errorf("%s, %s of %s gives the read of %s, want %s", when, what, login, got.readAt, want)
			}
		}
	}
	require("with every project public", "alice", last)
	require("with every project public", "full@example.com", last)
	require("with every project public", limitedReader, visible)
	apitest.TakeProjectFromTheReader(t, database, world.rig.Deps.Events, "HIDE")
	require("with the other project private", "alice", last)
	require("with the other project private", "full@example.com", visible)
	require("with the other project private", limitedReader, visible)
}
