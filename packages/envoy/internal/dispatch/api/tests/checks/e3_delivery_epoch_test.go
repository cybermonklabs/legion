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
		if viewer == nil || viewer.Person != bob || !viewer.AnyPrivate ||
			!slices.Contains(viewer.Sees, "OPEN") || slices.Contains(viewer.Sees, "VAULT") != canSeeVault {
			t.Fatalf("%s viewer = %+v; want Bob with OPEN, a private project in the deployment, and VAULT access = %t", phase, viewer, canSeeVault)
		}
	}
	assertRead := func(phase string, seen <-chan model.Actor, canSeeVault bool) {
		t.Helper()
		select {
		case reader := <-seen:
			if reader.Kind != "user" || reader.ID != bob {
				t.Fatalf("%s timeline SQL reader = %q %q; want user %q", phase, reader.Kind, reader.ID, bob)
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

	updated := watchTimeline()
	second := apitest.HubPR(2, now.Add(-2*time.Hour))
	second.IssueKey = &issue
	apitest.UpsertPR(t, database, second)
	hub.PassQuiet(t)
	for {
		frame := client.Next(t, "the timeline delta after the access notice")
		if _, ok := frame.(core.DeliveryLiveFreshness); ok {
			continue
		}
		delta, ok := frame.(core.DeliveryLiveDelta)
		if !ok || delta.Sub != sub {
			t.Fatalf("frame = %+v; want a delta of %s", frame, sub)
		}
		if got := testserver.LiveUpsertIDs(t, delta, "prs"); !slices.Equal(got, []string{"acme/widgets#2"}) {
			t.Fatalf("timeline delta upserts %v; want acme/widgets#2", got)
		}
		break
	}
	assertRead("post-notice recompute", updated, true)
}
