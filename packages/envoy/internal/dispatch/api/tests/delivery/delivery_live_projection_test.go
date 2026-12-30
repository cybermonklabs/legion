//go:build testhooks

package delivery_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	projectedReader = "full@example.com"
	projectedKey    = "HIDE-999"
)

type projectedView struct {
	rig     *testserver.HubRig
	refused func(refuse bool)
}

func newProjectedView(t *testing.T) projectedView {
	t.Helper()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	refused := apitest.NewRefusedAcquires(t, database)
	rig := testserver.HubOnStore(t, handler, database, deps, deps.Store, testserver.NewStillHubClock(), func(hub *core.DeliveryHubForTest) {
		api.ServerDepsForTest(api.DeliveryHubServerForTest(hub)).Store = refused.Store
	})
	visible := testserver.CreatePlainIssue(t, handler, "SEEN")
	testserver.CreatePlainIssue(t, handler, "HIDE")
	apitest.MakeProjectPrivateTo(t, database, deps.Events, "HIDE", "alice")
	testserver.SeedMember(t, database, deps, projectedReader, "full", "SEEN")
	if _, err := delivery.PutSettings(t.Context(), database.Pool, delivery.DeliverySettings{
		DeployRepo: "acme/widgets", DeployWorkflowPath: ".github/workflows/deploy.yml",
		ProductionJobNames: []string{"release " + projectedKey + " gate"}, PRChecksWorkflowPath: ".github/workflows/pr-checks.yml",
		PopulationAuthors: []string{"octocat"},
	}, model.Actor{Kind: "system", ID: "test"}); err != nil {
		t.Fatalf("seed settings: %v", err)
	}
	if err := delivery.RecordReconcileError(t.Context(), database.Pool, "GitHub lost "+projectedKey+" today"); err != nil {
		t.Fatalf("record a reconcile error: %v", err)
	}
	now := rig.Clock.Now()
	for number, merged := range map[int]time.Time{1: now.Add(-7*24*time.Hour + time.Hour), 2: now.Add(-time.Hour)} {
		pr := prNaming(number, merged, visible)
		pr.Title = "Visible " + projectedKey + " plain marker"
		pr.Attribution = &delivery.AttributionInputs{TitleKeys: []string{projectedKey}, BranchKeys: []string{visible}, HeadRepo: new("acme/widgets")}
		if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, delivery.PullRequestHead{
			Repo: pr.Repo, Number: number, HeadSHA: fmt.Sprintf("%040d", number), HeadRef: "legion/" + visible, BaseRef: "main", State: "merged",
			IssueKey: &visible, AttributionSource: "branch", AttributionComplete: true, Title: pr.Title, URL: pr.URL, EventAt: &merged,
		}); err != nil {
			t.Fatalf("seed the head of %s#%d: %v", pr.Repo, number, err)
		}
		apitest.UpsertPR(t, database, pr)
	}
	return projectedView{rig: rig, refused: refused.Refusing.Store}
}

type projectedPage struct {
	conn *testserver.FakeLiveConn
	kind string
	body json.RawMessage
}

func (world projectedView) open(t *testing.T, login string, view core.DeliveryLiveView) *projectedPage {
	t.Helper()
	return world.openAs(t, model.BrowserActor(login), view)
}

func (world projectedView) openAs(t *testing.T, caller model.Actor, view core.DeliveryLiveView) *projectedPage {
	t.Helper()
	served := api.DeliveryHubServerForTest(world.rig.Hub)
	epoch := api.ServerSocketAccessForTest(served).Epoch()
	viewer, err := api.ServerViewerOfForTest(served, t.Context(), caller)
	if err != nil {
		t.Fatalf("read the projects that %+v sees: %v", caller, err)
	}
	caller.Viewer = &viewer
	frame := testserver.SubscribeFrame("p", view)
	frame.Caller, frame.ReaderEpoch = caller, epoch
	page := &projectedPage{conn: testserver.NewFakeLiveConn(), kind: view.Kind}
	world.rig.Hub.Subscribe(page.conn, frame)
	page.body = page.conn.Snapshot(t, "p").Body
	return page
}

func (page *projectedPage) take(t *testing.T) int {
	t.Helper()
	for taken := 0; ; taken++ {
		select {
		case sent := <-page.conn.Frames:
			switch frame := sent.Frame.(type) {
			case core.DeliveryLiveSnapshot:
				page.body = frame.Body
			case core.DeliveryLiveDelta:
				page.body = testserver.ApplyLiveDelta(t, page.kind, page.body, frame)
			}
		default:
			return taken
		}
	}
}

func (world projectedView) settleToExpiry(t *testing.T, pages ...*projectedPage) time.Time {
	t.Helper()
	world.rig.SettleConnected(t)
	world.rig.SettlePastQuiet(t)
	for _, page := range pages {
		page.take(t)
	}
	var latest time.Time
	core.DeliveryHubMuForTest(world.rig.Hub).Lock()
	defer core.DeliveryHubMuForTest(world.rig.Hub).Unlock()
	for key, view := range core.HubGenerationViewsForTest(core.DeliveryHubGenerationForTest(world.rig.Hub)) {
		expiry := core.DeliveryViewExpiryForTest(view)
		if expiry.IsZero() {
			t.Fatalf("the view %s names no expiry", key)
		}
		if expiry.After(latest) {
			latest = expiry
		}
	}
	return latest
}

func expiryIs(what string) func(core.DeliveryHubNoteForTest) bool {
	return func(note core.DeliveryHubNoteForTest) bool {
		return core.DeliveryHubNoteWhatForTest(&note) == what && core.DeliveryHubNoteCauseForTest(&note) == core.DeliveryCauseExpiryForTest
	}
}

func TestADeliveryViewHidesTheSameKeysWhenItExpiresAsWhenItIsRead(t *testing.T) {
	t.Parallel()
	timeline, measures := core.DeliveryLiveTimelineForTest, core.DeliveryLiveMeasuresForTest
	for name, row := range map[string]struct {
		view  core.DeliveryLiveView
		finds string
	}{
		"timeline":                       {view: testserver.PresetView(timeline, 7, "")},
		"timeline that searches the key": {view: testserver.PresetView(timeline, 7, "q="+projectedKey), finds: `"acme/widgets#2"`},
		"measures":                       {view: testserver.PresetView(measures, 7, "")},
		"measures that search the key":   {view: testserver.PresetView(measures, 7, "q="+projectedKey), finds: `"median_minutes":120`},
		"pipeline":                       {view: testserver.LivePipelineView(nil)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			world := newProjectedView(t)
			outside, inside := world.open(t, projectedReader, row.view), world.open(t, "alice", row.view)
			expiry := world.settleToExpiry(t, outside, inside)
			require := func(when string) {
				t.Helper()
				if strings.Contains(string(outside.body), "HIDE") {
					t.Errorf("%s, the page of a reader outside HIDE names its key: %s", when, outside.body)
				}
				if !strings.Contains(string(inside.body), projectedKey) {
					t.Errorf("%s, the page of HIDE's owner does not name %s, so this shows nothing: %s", when, projectedKey, inside.body)
				}
				if row.finds != "" && (strings.Contains(string(outside.body), row.finds) || !strings.Contains(string(inside.body), row.finds)) {
					t.Errorf("%s, the search for %s shows a reader outside HIDE %s and its owner %s, want %s for the owner alone", when, projectedKey, outside.body, inside.body, row.finds)
				}
			}
			require("as it is read")

			from := world.rig.Mark()
			world.rig.Clock.Set(expiry.Add(time.Second))
			apitest.WaitUntil(t, "both views to expire", func() bool { return world.rig.Count(from, expiryIs("recompute end")) >= 2 })
			outside.take(t)
			inside.take(t)
			require("as it expires")
		})
	}
}

func TestADeliveryViewWhoseReaderChangesAsItExpiresIsReadAgain(t *testing.T) {
	t.Parallel()
	world := newProjectedView(t)
	testserver.SeedMember(t, world.rig.Database, world.rig.Deps, projectedReader, "full", "HIDE")
	page := world.open(t, projectedReader, testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, ""))
	expiry := world.settleToExpiry(t, page)
	if !strings.Contains(string(page.body), projectedKey) {
		t.Fatalf("the page of a reader of HIDE does not name %s: %s", projectedKey, page.body)
	}
	pause := testserver.PauseNotes(world.rig.Hub)
	begun := pause.At(expiryIs("recompute begin"))
	world.rig.Clock.Set(expiry.Add(time.Second))
	begun.Wait(t, "that the view expires")
	apitest.AccessWrite(t, world.rig.Database, "take the reader off HIDE", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, world.rig.Deps.Events, "HIDE", access.PrincipalPerson, projectedReader, model.BrowserActor("alice"))
		return err
	})
	api.ServerSocketAccessForTest(api.DeliveryHubServerForTest(world.rig.Hub)).Invalidate()
	ended := pause.At(expiryIs("recompute end"))
	begun.Proceed()
	ended.Wait(t, "that the expiry ended")
	page.conn.Empty(t, "an expiry whose reader lost a project meanwhile")
	ended.Proceed()
	apitest.WaitUntil(t, "the page to lose "+projectedKey, func() bool {
		page.take(t)
		return !strings.Contains(string(page.body), projectedKey)
	})
}

func TestADeliveryViewThatCannotHideWhatItKeptAsItExpiresIsReadAgain(t *testing.T) {
	t.Parallel()
	world := newProjectedView(t)
	page := world.open(t, projectedReader, testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, ""))
	expiry := world.settleToExpiry(t, page)
	world.refused(true)
	from := world.rig.Mark()
	world.rig.Clock.Set(expiry)
	world.rig.WaitFor(t, from, "the end of the expiry", expiryIs("recompute end"))
	retry := expiry.Add(core.DeliveryLiveRetryForTest)
	world.rig.Clock.AwaitArmedAt(t, "the read in place of the expiry", retry)
	page.conn.Empty(t, "an expiry that could not hide what the view kept")
	world.refused(false)
	world.rig.Clock.Set(retry)
	delta := page.conn.Delta(t, "p")
	if got := delta.Items["prs"].Remove; len(got) != 1 || got[0] != "acme/widgets#1" {
		t.Errorf("the read after the failed expiry removes %v, want acme/widgets#1, which left the window", got)
	}
	if sent, _ := json.Marshal(delta); strings.Contains(string(sent), "HIDE") {
		t.Errorf("the read after the failed expiry names the hidden key: %s", sent)
	}
}

func TestALiveViewIsReadUnderTheOwnerRulesOfItsRoute(t *testing.T) {
	t.Parallel()
	world := newProjectedView(t)
	viewer := model.Viewer{Person: projectedReader, Open: true, AnyPrivate: true, Sees: []string{"SEEN"}}
	reader := model.BrowserActor(projectedReader)
	reader.Viewer = &viewer
	shared, refusal := core.ParseDeliveryLiveViewForTest(testserver.LivePipelineView(nil))
	if refusal != nil {
		t.Fatalf("the view is refused: %+v", refusal)
	}
	scoped := shared
	core.DeliveryLiveSpecForReaderForTest(&scoped, reader, nil)
	for name, spec := range map[string]core.DeliveryLiveSpecForTest{"a shared view": shared, "a reader's own view": scoped} {
		ctx := core.DeliveryHubViewContextForTest(world.rig.Hub, t.Context(), spec)
		if got, want := store.RouteOf(ctx), "GET "+core.LiveSocketPatternForTest; got != want {
			t.Errorf("%s is read for the route %q, want %q", name, got, want)
		}
		if err := store.RequireOwnerRule(ctx, delivery.OwnerManagesSessionGroups); err != nil {
			t.Errorf("%s may not read the session groups: %v", name, err)
		}
		if err := store.RequireOwnerRule(ctx, store.OwnerJudgesSpecForm); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
			t.Errorf("%s may use the rule %q, which no live view needs: %v", name, store.OwnerJudgesSpecForm, err)
		}
	}
}

func TestADeliveryViewIsReadForOneCredentialAlone(t *testing.T) {
	t.Parallel()
	for _, order := range [][]string{{"browser", "token"}, {"token", "browser"}} {
		for _, noticed := range []bool{true, false} {
			t.Run(fmt.Sprintf("the %s first, the grant noticed %t", order[0], noticed), func(t *testing.T) {
				t.Parallel()
				world := newProjectedView(t)
				callers := map[string]model.Actor{
					"browser": model.BrowserActor(projectedReader),
					"token":   {Kind: "session", Owner: new(projectedReader), Credential: &model.Credential{TokenID: uuid.NewString(), TokenName: "a token that lists no project"}},
				}
				now, pages := world.rig.Clock.Now(), map[string]*projectedPage{}
				for _, who := range order {
					pages[who] = world.openAs(t, callers[who], testserver.TimelineRange(now.Add(-48*time.Hour), now, ""))
					if strings.Contains(string(pages[who].body), projectedKey) {
						t.Fatalf("the %s is sent %s before the grant: %s", who, projectedKey, pages[who].body)
					}
				}
				world.rig.SettleConnected(t)
				world.rig.SettlePastQuiet(t)

				testserver.SeedMember(t, world.rig.Database, world.rig.Deps, projectedReader, "full", "HIDE")
				if noticed {
					api.ServerSocketAccessForTest(api.DeliveryHubServerForTest(world.rig.Hub)).Invalidate()
				}
				for number := 3; number < 6; number++ {
					apitest.UpsertPR(t, world.rig.Database, apitest.HubPR(number, now.Add(-time.Duration(number)*time.Hour)))
					world.rig.SettlePastQuiet(t)
					pages["token"].take(t)
					if body := string(pages["token"].body); strings.Contains(body, projectedKey) || !strings.Contains(body, fmt.Sprintf("feat: change %d", number)) {
						t.Errorf("after change %d the token holds %s, want the change and nothing of HIDE, which the token does not see", number, body)
					}
				}
				pages["browser"].take(t)
				if body := string(pages["browser"].body); !strings.Contains(body, projectedKey) {
					t.Errorf("the browser, which sees HIDE since the grant, holds %s, want it to name %s", body, projectedKey)
				}
			})
		}
	}
}
