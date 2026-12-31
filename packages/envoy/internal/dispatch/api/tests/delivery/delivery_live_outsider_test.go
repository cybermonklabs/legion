//go:build testhooks

package delivery_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverytest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	listedMember  = "listed@example.com"
	outsideMember = "outside@example.com"

	vaultSession = "019a1c0b-7777-7000-8000-000000000001"
	hubSession   = "019a1c0b-7777-7000-8000-000000000002"
)

var outsiderViews = map[string]string{
	"timeline": core.DeliveryLiveTimelineForTest,
	"measures": core.DeliveryLiveMeasuresForTest,
	"pipeline": core.DeliveryLivePipelineForTest,
}

type outsiderViewWorld struct {
	rig          *testserver.LiveSocketRig
	hub          *testserver.HubRig
	notices      *apitest.NoticeHub
	vault, plum  string
	vaultMarkers []string
}

func newOutsiderViewWorld(t *testing.T) *outsiderViewWorld {
	t.Helper()
	clock := clocktest.New(time.Now().UTC())
	database := storetest.Open(t)
	notices := apitest.NewNoticeHub(database)
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{Store: database, Notices: notices.Hub, Clock: clock}, nil)
	world := &outsiderViewWorld{rig: rig, hub: rig.HubOnClock(clock), notices: notices}
	apitest.SeedHubSettings(t, database)
	apitest.SeedLegionProjects(t, rig.Handler, "HUB", "VAULT")
	testserver.SeedMember(t, database, world.hub.Deps, listedMember, "full", "")
	testserver.SeedMember(t, database, world.hub.Deps, outsideMember, "full", "")
	for project, component := range map[string]string{"HUB": "Orchard", "VAULT": "Pangolin burrow"} {
		apitest.SeedExec(t, database, project+"'s architecture source", `insert into architecture_sources (project_key, id, repo, branch, installation_id, created_by)
			values ($1, 1, 'acme/' || lower($1), 'main', 1, '{"kind":"system","id":"test"}')`, project)
		apitest.SeedExec(t, database, project+"'s architecture snapshot", `insert into architecture_snapshots (id, project_key, commit, files)
			values (case $1 when 'HUB' then 901 else 902 end, $1, 'c1', '{}')`, project)
		apitest.SeedExec(t, database, project+"'s component", `insert into components (project_key, id, title, prose, parent, snapshot_id, source_id)
			values ($1, 'part', $2, '', null, case $1 when 'HUB' then 901 else 902 end, 1)`, project, component)
	}
	for session, title := range map[string]string{vaultSession: "Okapi notes", hubSession: "Plum notes"} {
		testserver.AppendHubEvent(t, world.hub, core.OwnerEventForTest(core.ProjectOwnerForTest("HUB"), "user_state.updated",
			model.Actor{Kind: "session", ID: session, Origin: &model.ActorOrigin{SessionTitle: title}}, model.UserStateEventPayload{}))
	}

	world.vault = world.file(t, "VAULT", "Quokka ledger", nil)
	outage := world.file(t, "VAULT", "Axolotl outage", map[string]any{"priority": 0})
	world.plum = world.file(t, "HUB", "Plum harvest", nil)
	world.file(t, "HUB", "Cherry outage", map[string]any{"priority": 0})
	fig := world.file(t, "HUB", "Fig repair", map[string]any{"parent": outage})

	world.merge(t, 9071, "feat: narwhal export", world.vault, world.vault, vaultSession)
	world.merge(t, 9072, "feat: plum jam", world.plum, world.plum, hubSession)
	world.merge(t, 9073, "feat: wombat import", "", world.vault, hubSession)
	world.merge(t, 9074, "feat: tapir index", world.vault, "", hubSession)
	world.merge(t, 9075, "feat: fig repair", fig, fig, hubSession)
	world.merge(t, 9077, "chore: kiwi bump", "", "", hubSession)
	now := world.hub.Clock.Now()
	upsertDeploy(t, database, 500, now.Add(-time.Hour), now.Add(-50*time.Minute))
	deliverytest.ShipAsALinearHistory(t, database.Pool)

	world.vaultMarkers = []string{
		"VAULT", "Quokka", "narwhal", "wombat", "tapir", "Pangolin", "Okapi", vaultSession, "Axolotl",
		"#9071", "#9073", "#9074", "pull/9071", "pull/9073", "pull/9074",
	}
	return world
}

func (world *outsiderViewWorld) file(t *testing.T, project, title string, fields map[string]any) string {
	t.Helper()
	body := map[string]any{"project": project, "title": title, "force": true}
	for name, value := range fields {
		body[name] = value
	}
	return apitest.CreatedIssue(t, "file "+title, apitest.DispatchRequest(t, world.rig.Handler, http.MethodPost, "/api/v1/issues", body, listedMember)).Key
}

func (world *outsiderViewWorld) merge(t *testing.T, number int, title, deliveredFor, headOf, session string) {
	t.Helper()
	pr := apitest.HubPR(number, world.hub.Clock.Now().Add(-time.Duration(9080-number)*time.Hour))
	pr.Title, pr.Sessions = title, []string{session}
	if deliveredFor != "" {
		pr.IssueKey = &deliveredFor
	}
	apitest.UpsertPR(t, world.rig.Database, pr)
	if headOf != "" {
		apitest.WriteHeadOnBase(t, world.rig.Database, pr.Repo, number, fmt.Sprintf("%040d", number), "merged", headOf, "main")
	}
}

func (world *outsiderViewWorld) makeVault(t *testing.T, visibility string) {
	t.Helper()
	by := model.Actor{Kind: "user", ID: listedMember}
	apitest.AccessWrite(t, world.rig.Database, "make VAULT "+visibility, func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(t.Context(), tx, world.hub.Deps.Events, "VAULT", listedMember, by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, world.hub.Deps.Events, "VAULT", visibility, by)
		return err
	})
}

type outsiderPage struct {
	client *testserver.SocketClient
	bodies map[string]json.RawMessage
}

func (world *outsiderViewWorld) open(t *testing.T, login string) *outsiderPage {
	t.Helper()
	page := &outsiderPage{client: world.rig.DialBuild(t, "dev", apitest.AsUser(login)), bodies: map[string]json.RawMessage{}}
	page.client.Send(t, testserver.DeliverySubscribe("timeline", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
	page.client.Send(t, testserver.DeliverySubscribe("measures", testserver.PresetView(core.DeliveryLiveMeasuresForTest, 7, "")))
	page.client.Send(t, testserver.DeliverySubscribe("pipeline", testserver.LivePipelineView(nil)))
	for len(page.bodies) < len(outsiderViews) {
		page.take(t, login+"'s first snapshot of each view")
	}
	return page
}

func (world *outsiderViewWorld) openBoth(t *testing.T) (listed, outside *outsiderPage) {
	t.Helper()
	world.notices.Run(t)
	listed = world.open(t, listedMember)
	world.hub.SettleConnected(t)
	world.hub.SettlePastQuiet(t)
	return listed, world.open(t, outsideMember)
}

// outsiderFrame is one frame as a page was sent it, and the view that the page holds after it.
type outsiderFrame struct {
	sent []byte
	view string
	body json.RawMessage
}

func (page *outsiderPage) take(t *testing.T, what string) outsiderFrame {
	t.Helper()
	taken := outsiderFrame{sent: page.client.Take(t, what)}
	switch frame := testserver.DecodeSocketFrame(t, taken.sent).(type) {
	case core.DeliveryLiveSnapshot:
		taken.view, taken.body = frame.Sub, frame.Body
	case core.DeliveryLiveDelta:
		taken.view, taken.body = frame.Sub, testserver.ApplyLiveDelta(t, outsiderViews[frame.Sub], page.bodies[frame.Sub], frame)
	case dispatchwire.LiveError:
		t.Fatalf("waiting for %s: the socket sent %+v", what, frame)
	}
	if taken.view != "" {
		page.bodies[taken.view] = taken.body
	}
	return taken
}

func (page *outsiderPage) takeUntilP0(t *testing.T, title string) (frames []outsiderFrame) {
	t.Helper()
	for !strings.Contains(string(page.bodies["timeline"]), title) || !strings.Contains(string(page.bodies["measures"]), title) {
		frames = append(frames, page.take(t, "the P0 "+title+" in the timeline and the measures"))
	}
	return frames
}

func requireNothingOfVault(t *testing.T, what string, body []byte, markers []string) {
	t.Helper()
	if fields := apitest.LeakedFields(string(body), markers, apitest.SightCall{}); len(fields) > 0 {
		t.Errorf("%s holds %q of the private project in %s", what,
			apitest.HeldMarkers(markers, apitest.SightCall{}, string(body)), strings.Join(fields, ", "))
	}
}

func requireAllOf(t *testing.T, what string, body []byte, words []string) {
	t.Helper()
	held := apitest.HeldMarkers(words, apitest.SightCall{}, string(body))
	if missing := slices.DeleteFunc(slices.Clone(words), func(word string) bool { return slices.Contains(held, word) }); len(missing) > 0 {
		t.Errorf("%s lacks %q: %s", what, missing, body)
	}
}

// TestAnOutsiderFindsNothingOfAPrivateProjectInTheDeliveryViews: VAULT is private and names one of
// two full members. Both hold the timeline, the measures and the pipeline over real sockets. The
// listed member's timeline shows VAULT's issue, its unowned P0, its component, its session and its
// three pull requests: one that the delivery and the head both give to VAULT, one that the head alone
// gives to it, and one that the delivery alone does. The outsider's three views show none of that,
// nor the key of the VAULT parent that HUB's Fig repair has its priority from, and keep what HUB
// holds and the pull request that names no issue. A P0 and a merge of VAULT's then reach the listed
// member, and no frame that the outsider is sent up to HUB's next P0 names them. The pipeline names
// no issue and no pull request to anybody.
func TestAnOutsiderFindsNothingOfAPrivateProjectInTheDeliveryViews(t *testing.T) {
	t.Parallel()
	world := newOutsiderViewWorld(t)
	world.makeVault(t, model.ProjectPrivate)
	listed, outside := world.openBoth(t)

	requireAllOf(t, "the listed member's timeline", listed.bodies["timeline"], world.vaultMarkers)
	requireAllOf(t, "the listed member's measures", listed.bodies["measures"], []string{"VAULT", "Axolotl"})
	for view, body := range outside.bodies {
		requireNothingOfVault(t, "the outsider's "+view, body, world.vaultMarkers)
	}
	requireAllOf(t, "the outsider's timeline", outside.bodies["timeline"],
		[]string{"Plum harvest", "plum jam", "Fig repair", "fig repair", "Cherry outage", "Orchard", "Plum notes", "kiwi bump", "#9072", "#9075", "#9077"})
	requireAllOf(t, "the outsider's measures", outside.bodies["measures"], []string{"Cherry outage", "Fig repair"})

	world.merge(t, 9076, "feat: ibex export", world.vault, world.vault, vaultSession)
	world.file(t, "VAULT", "Ibex outage", map[string]any{"priority": 0})
	world.hub.PassQuiet(t)
	listed.takeUntilP0(t, "Ibex outage")
	world.file(t, "HUB", "Quince outage", map[string]any{"priority": 0})
	world.hub.PassQuiet(t)
	for _, frame := range outside.takeUntilP0(t, "Quince outage") {
		requireNothingOfVault(t, "a frame to the outsider after VAULT's P0 and merge", frame.sent,
			append([]string{"Ibex", "ibex", "#9076", "pull/9076"}, world.vaultMarkers...))
	}
}

// TestADeliveryPageLosesAProjectThatTurnsPrivateWhileItIsOpen: both members hold the three views
// while VAULT is public, and both see it. VAULT then turns private to the listed member. A P0 of
// VAULT's and one of HUB's follow, and the timeline and the measures bring the outsider HUB's: each
// view holds nothing of VAULT from its first frame on, and no frame names VAULT's new P0.
func TestADeliveryPageLosesAProjectThatTurnsPrivateWhileItIsOpen(t *testing.T) {
	t.Parallel()
	world := newOutsiderViewWorld(t)
	listed, outside := world.openBoth(t)
	requireAllOf(t, "the outsider's timeline while VAULT is public", outside.bodies["timeline"], world.vaultMarkers)

	world.makeVault(t, model.ProjectPrivate)
	world.hub.SettlePastQuiet(t)
	world.file(t, "VAULT", "Ibex outage", map[string]any{"priority": 0})
	world.file(t, "HUB", "Quince outage", map[string]any{"priority": 0})
	world.hub.PassQuiet(t)
	listed.takeUntilP0(t, "Quince outage")
	requireAllOf(t, "the listed member's timeline", listed.bodies["timeline"], append([]string{"Ibex outage"}, world.vaultMarkers...))
	for _, frame := range outside.takeUntilP0(t, "Quince outage") {
		requireNothingOfVault(t, "a frame to the outsider after VAULT turned private", frame.sent, []string{"Ibex"})
		if frame.view != "" {
			requireNothingOfVault(t, "after a frame since VAULT turned private the outsider's "+frame.view, frame.body, world.vaultMarkers)
		}
	}
}

var clockTimes = regexp.MustCompile(`"(from|to|computed_at|made_at)":"[^"]*"`)

func withoutClock(body json.RawMessage) string {
	return clockTimes.ReplaceAllString(string(body), `"$1":"now"`)
}

// TestTheDeliveryViewsAreTheSameBytesForEveryMemberWhileNothingIsPrivate: with VAULT public both
// members are sent the same bytes in each of the three views, but for the window's ends and the time
// of the read, which are the clock's. The listed member is sent them again while VAULT is private,
// and the outsider once it is public again.
func TestTheDeliveryViewsAreTheSameBytesForEveryMemberWhileNothingIsPrivate(t *testing.T) {
	t.Parallel()
	world := newOutsiderViewWorld(t)
	listed, outside := world.openBoth(t)
	same := func(what string, page *outsiderPage) {
		t.Helper()
		for view, want := range listed.bodies {
			if got, want := withoutClock(page.bodies[view]), withoutClock(want); got != want {
				t.Errorf("%s: but for the clock's times the %s is\n%s\nwant the bytes the listed member was sent first\n%s", what, view, got, want)
			}
		}
	}
	same("the outsider while VAULT is public", outside)
	world.makeVault(t, model.ProjectPrivate)
	world.hub.SettlePastQuiet(t)
	same("the listed member while VAULT is private", world.open(t, listedMember))
	world.makeVault(t, model.ProjectPublic)
	world.hub.SettlePastQuiet(t)
	same("the outsider once VAULT is public again", world.open(t, outsideMember))
}
