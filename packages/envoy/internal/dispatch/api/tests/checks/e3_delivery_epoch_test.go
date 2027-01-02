//go:build testhooks

package checks_test

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAnIssuesReaderWhoIsGivenABlockersProjectIsToldTheBlocker: OPEN-1 waits for VAULT-1, whose project
// is hidden from bob, so his live view of OPEN-1 names no blocker. He is given VAULT, and a later read of
// the daemon fails: the frame that shows the failure leaves him with a view that names the blocker.
func TestAnIssuesReaderWhoIsGivenABlockersProjectIsToldTheBlocker(t *testing.T) {
	t.Parallel()
	const bob, sub, blocker = "bob@example.com", "issue", "VAULT-1"
	database := storetest.Open(t)
	apitest.SeedPeople(t, database, bob)
	notices := apitest.NewNoticeHub(database)
	now := time.Now().UTC()
	clock := clocktest.New(now)
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{Store: database, Notices: notices.Hub, Clock: clock}, nil)
	hub := rig.HubOnClock(clock)
	apitest.SeedLegionProjects(t, rig.Handler, "OPEN", "VAULT")
	apitest.NameLegionDaemon(t, rig.Handler, "OPEN", "http://legion-open.invalid:13370")
	issue := apitest.SeedLegionIssue(t, database, "OPEN", 1, "Held by work of another project", "a", nil, "")
	apitest.SeedLegionIssue(t, database, "VAULT", 1, "The work that holds it", "a", nil, "")
	apitest.SeedLegionObservation(t, database, "OPEN", issue, legion.FieldPhase, strconv.Quote(legion.PhaseAdmitted), now)
	apitest.SeedLegionObservation(t, database, "OPEN", legion.AdmissionKey, legion.FieldAdmission,
		`{"cap":1,"active":[],"waiting":[],"blocked":[{"issue":"`+issue+`","blockedBy":["`+blocker+`"]}]}`, now)
	testserver.MakeMessageProjectPrivate(t, (*api.ServerDepsForTest(rig.Served)))
	notices.Run(t)

	client := rig.DialBuild(t, "dev", apitest.AsUser(bob))
	client.Send(t, testserver.DeliverySubscribe(sub, testserver.LegionIssueView(issue)))
	held := client.Snapshot(t, sub).Body
	if strings.Contains(string(held), blocker) {
		t.Fatalf("the issue for a reader outside VAULT = %s, want one that does not name %s", held, blocker)
	}
	hub.Settle(t)

	epoch := api.ServerSocketAccessForTest(rig.Served).Epoch()
	apitest.AccessWrite(t, database, "grant Bob access to VAULT", func(tx pgx.Tx) error {
		_, _, err := access.AddPrincipal(t.Context(), tx, api.ServerDepsForTest(rig.Served).Events, "VAULT", access.PrincipalPerson, bob, model.BrowserActor("alice"))
		return err
	})
	testwait.Receive(t, "the access notice to invalidate the socket epoch", epoch)

	const failure = "The daemon did not answer once bob sees why"
	mark := hub.Mark()
	apitest.RecordLegionRead(t, database, "OPEN", failure)
	hub.WaitFor(t, mark, "the hub hearing of the daemon's read", testserver.NoteIs("notified"))
	hub.PassQuiet(t)
	for !strings.Contains(string(held), failure) {
		switch frame := client.Next(t, "the view of "+issue+" with the daemon's failure").(type) {
		case core.DeliveryLiveSnapshot:
			held = frame.Body
		case core.DeliveryLiveDelta:
			held = testserver.ApplyLiveDelta(t, core.LegionIssueViewForTest, held, frame)
		default:
			t.Fatalf("frame = %+v; want the issue", frame)
		}
	}
	if !strings.Contains(string(held), blocker) {
		t.Fatalf("the issue after bob was given VAULT = %s, want it to name %s", held, blocker)
	}
}
