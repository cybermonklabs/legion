//go:build testhooks

package checks_test

import (
	"context"
	"slices"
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
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestScopedDeliveryRecomputeRenewsSocketViewerAfterAnAccessNotice(t *testing.T) {
	t.Parallel()
	const bob = "bob@example.com"
	const sub = "timeline"
	database := storetest.Open(t)
	apitest.SeedPeople(t, database, bob)
	gate := storetest.NewStatementGate()
	database = apitest.TracePublicSocketStore(t, database, gate)
	notices := apitest.NewNoticeHub(database)
	now := time.Now().UTC()
	clock := clocktest.New(now)
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{Store: database, Notices: notices.Hub, Clock: clock}, nil)
	hub := rig.HubOnClock(clock)
	issue := testserver.CreatePlainIssue(t, rig.Handler, "OPEN")
	testserver.CreatePlainIssue(t, rig.Handler, "VAULT")
	testserver.MakeMessageProjectPrivate(t, (*api.ServerDepsForTest(rig.Served)))
	apitest.SeedHubSettings(t, database)
	first := apitest.HubPR(1, now.Add(-3*time.Hour))
	first.IssueKey = &issue
	apitest.UpsertPR(t, database, first)
	notices.Run(t)

	watchTimeline := func() <-chan model.Actor {
		seen := make(chan model.Actor, 1)
		gate.Arm(func(query pgx.TraceQueryStartData) bool {
			return strings.Contains(query.SQL, "pr.merged_at < $2 and (ship.ship_at is null or ship.ship_at >= $2)")
		}, func(ctx context.Context, _ *pgx.Conn) {
			reader, _ := model.SocketReader(ctx)
			seen <- reader
		})
		return seen
	}
	assertViewer := func(phase string, viewer *model.Viewer, canSeeVault bool) {
		t.Helper()
		if viewer == nil || !viewer.AnyPrivate ||
			!slices.Contains(viewer.Sees, "OPEN") || slices.Contains(viewer.Sees, "VAULT") != canSeeVault {
			t.Fatalf("%s viewer = %+v; want one with OPEN, a private project in the deployment, and VAULT access = %t", phase, viewer, canSeeVault)
		}
	}
	assertRead := func(phase string, seen <-chan model.Actor, canSeeVault bool) {
		t.Helper()
		select {
		case reader := <-seen:
			if reader.ID != "" || reader.Viewer != nil && reader.Viewer.Person != "" {
				t.Fatalf("%s timeline SQL reader = %+v; want one that names no person, since all who see the same share the view", phase, reader)
			}
			assertViewer(phase, reader.Viewer, canSeeVault)
		default:
			t.Fatalf("%s timeline frame arrived without an observed waiting-list query", phase)
		}
	}

	client := rig.DialBuild(t, "dev", apitest.AsUser(bob))
	initial := watchTimeline()
	client.Send(t, testserver.DeliverySubscribe(sub, testserver.TimelineRange(now.Add(-48*time.Hour), now, "")))
	snapshot := client.Snapshot(t, sub)
	if _, ok := snapshot.Revs.Items["prs"]["acme/widgets#1"]; !ok {
		t.Fatalf("initial timeline snapshot revisions %v omit acme/widgets#1", snapshot.Revs.Items)
	}
	assertRead("initial", initial, false)
	hub.Settle(t)

	updated := watchTimeline()
	epoch := api.ServerSocketAccessForTest(rig.Served).Epoch()
	apitest.AccessWrite(t, database, "grant Bob access to VAULT", func(tx pgx.Tx) error {
		_, _, err := access.AddPrincipal(t.Context(), tx, api.ServerDepsForTest(rig.Served).Events, "VAULT", access.PrincipalPerson, bob, model.BrowserActor("alice"))
		return err
	})
	testwait.Receive(t, "the access notice to invalidate the socket epoch", epoch)
	viewer, err := access.Resolve(t.Context(), database.Pool, model.BrowserActor(bob))
	if err != nil {
		t.Fatalf("resolve Bob's grants after the access write: %v", err)
	}
	assertViewer("committed grant", &viewer, true)

	second := apitest.HubPR(2, now.Add(-2*time.Hour))
	second.IssueKey = &issue
	apitest.UpsertPR(t, database, second)
	hub.PassQuiet(t)
	held := map[string]string{}
	for held["acme/widgets#2"] == "" {
		switch frame := client.Next(t, "the timeline with acme/widgets#2 after the access notice").(type) {
		case core.DeliveryLiveFreshness:
		case core.DeliveryLiveSnapshot:
			if held = frame.Revs.Items["prs"]; held["acme/widgets#1"] == "" {
				t.Fatalf("the snapshot after the access notice holds %v; want acme/widgets#1 in it", held)
			}
		case core.DeliveryLiveDelta:
			if got := testserver.LiveUpsertIDs(t, frame, "prs"); held["acme/widgets#1"] == "" || !slices.Equal(got, []string{"acme/widgets#2"}) {
				t.Fatalf("a delta upserts %v onto %v; want a snapshot of the new view first, then acme/widgets#2", got, held)
			}
			held["acme/widgets#2"] = "a delta's"
		default:
			t.Fatalf("frame = %+v; want the timeline", frame)
		}
	}
	assertRead("post-notice recompute", updated, true)
}
