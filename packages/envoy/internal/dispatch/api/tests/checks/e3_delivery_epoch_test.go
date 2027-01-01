//go:build testhooks

package checks_test

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// TestABoardsReaderWhoIsGivenABlockersProjectIsToldTheBlocker: OPEN-1 waits for VAULT-1, whose project
// is hidden from bob, so his live board of OPEN names no blocker. He is given VAULT and OPEN-1 changes
// its title: the frame that shows the new title names the blocker.
func TestABoardsReaderWhoIsGivenABlockersProjectIsToldTheBlocker(t *testing.T) {
	t.Parallel()
	const bob, sub, blocker = "bob@example.com", "board", "VAULT-1"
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
	client.Send(t, testserver.DeliverySubscribe(sub, testserver.LegionView("OPEN")))
	if body := string(client.Snapshot(t, sub).Body); !strings.Contains(body, issue) || strings.Contains(body, blocker) {
		t.Fatalf("the board of a reader outside VAULT = %s, want one that holds %s and does not name %s", body, issue, blocker)
	}
	hub.Settle(t)

	epoch := api.ServerSocketAccessForTest(rig.Served).Epoch()
	apitest.AccessWrite(t, database, "grant Bob access to VAULT", func(tx pgx.Tx) error {
		_, _, err := access.AddPrincipal(t.Context(), tx, api.ServerDepsForTest(rig.Served).Events, "VAULT", access.PrincipalPerson, bob, model.BrowserActor("alice"))
		return err
	})
	testwait.Receive(t, "the access notice to invalidate the socket epoch", epoch)

	const retitled = "Held once bob sees why"
	apitest.ChangeIssue(t, rig.Handler, issue, map[string]any{"title": retitled}, "alice")
	hub.PassQuiet(t)
	for shown := ""; !strings.Contains(shown, retitled); {
		switch frame := client.Next(t, "the board with "+issue+"'s new title").(type) {
		case core.DeliveryLiveSnapshot:
			shown = string(frame.Body)
		case core.DeliveryLiveDelta:
			shown = string(frame.Set["columns"])
		default:
			t.Fatalf("frame = %+v; want the board", frame)
		}
		if strings.Contains(shown, retitled) && !strings.Contains(shown, blocker) {
			t.Fatalf("the board after bob was given VAULT = %s, want it to name %s", shown, blocker)
		}
	}
}
