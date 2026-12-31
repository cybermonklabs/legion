//go:build testhooks

package delivery_test

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverytest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	listedMember  = "listed@example.com"
	outsideMember = "outside@example.com"
	secondOutside = "outside-too@example.com"

	vaultSession = "019a1c0b-7777-7000-8000-000000000001"
	hubSession   = "019a1c0b-7777-7000-8000-000000000002"
	crewSession  = "019a1c0b-7777-7000-8000-000000000003"

	outsiderLeavingPull = 9084
)

var outsiderViews = map[string]string{
	"timeline": core.DeliveryLiveTimelineForTest,
	"measures": core.DeliveryLiveMeasuresForTest,
	"pipeline": core.DeliveryLivePipelineForTest,
}

type outsiderViewWorld struct {
	rig                         *testserver.LiveSocketRig
	hub                         *testserver.HubRig
	notices                     *apitest.NoticeHub
	vault, plum, agentToken     string
	vaultMarkers, shownToListed []string
}

func newOutsiderViewWorld(t *testing.T) *outsiderViewWorld {
	t.Helper()
	return newOutsiderViewWorldOn(t, storetest.Open(t))
}

func newOutsiderViewWorldOn(t *testing.T, database *store.Store) *outsiderViewWorld {
	t.Helper()
	clock := clocktest.New(core.NextUTCMidnightForTest(time.Now()).Add(-12 * time.Hour))
	notices := apitest.NewNoticeHub(database)
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{Store: database, Notices: notices.Hub, Clock: clock}, nil)
	world := &outsiderViewWorld{rig: rig, hub: rig.HubOnClock(clock), notices: notices}
	apitest.SeedHubSettings(t, database)
	apitest.SeedLegionProjects(t, rig.Handler, "HUB", "VAULT")
	testserver.SeedMember(t, database, world.hub.Deps, listedMember, "full", "")
	testserver.SeedMember(t, database, world.hub.Deps, outsideMember, "full", "")
	testserver.SeedMember(t, database, world.hub.Deps, secondOutside, "full", "")
	for project, component := range map[string]string{"HUB": "Orchard", "VAULT": "Pangolin burrow"} {
		apitest.SeedExec(t, database, project+"'s architecture source", `insert into architecture_sources (project_key, id, repo, branch, installation_id, created_by)
			values ($1, 1, 'acme/' || lower($1), 'main', 1, '{"kind":"system","id":"test"}')`, project)
		apitest.SeedExec(t, database, project+"'s architecture snapshot", `insert into architecture_snapshots (id, project_key, commit, files)
			values (case $1 when 'HUB' then 901 else 902 end, $1, 'c1', '{}')`, project)
		apitest.SeedExec(t, database, project+"'s component", `insert into components (project_key, id, title, prose, parent, snapshot_id, source_id)
			values ($1, 'part', $2, '', null, case $1 when 'HUB' then 901 else 902 end, 1)`, project, component)
	}
	world.entitle(t, "VAULT", vaultSession, "Okapi notes")
	world.entitle(t, "HUB", hubSession, "Plum notes")
	world.entitle(t, "HUB", crewSession, "Medlar notes")
	apitest.SeedExec(t, database, "the projects that the sessions work for", `insert into session_projects (session_id, project_key)
		values ($1, 'VAULT'), ($2, 'HUB'), ($3, 'HUB') on conflict do nothing`, vaultSession, hubSession, crewSession)
	apitest.SeedExec(t, database, "the mark that every session's projects are recorded", `insert into session_projects_filled default values on conflict do nothing`)
	for name, sessions := range map[string][]string{"Numbat crew": {vaultSession, crewSession}, "Damson crew": {hubSession}} {
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			_, err := delivery.CreateSessionGroup(t.Context(), tx, name, sessions, model.Actor{Kind: "user", ID: listedMember})
			return err
		}); err != nil {
			t.Fatalf("make the group %s: %v", name, err)
		}
	}

	world.vault = world.file(t, "VAULT", "Quokka ledger", nil)
	outage := world.file(t, "VAULT", "Axolotl outage", map[string]any{"priority": 0})
	world.plum = world.file(t, "HUB", "Plum harvest", nil)
	world.file(t, "HUB", "Cherry outage", map[string]any{"priority": 0})
	fig := world.file(t, "HUB", "Fig repair", map[string]any{"parent": outage})

	vaultWaits, hubWaits := world.file(t, "VAULT", "Potoroo backlog", nil), world.file(t, "HUB", "Sorrel backlog", nil)

	for _, pull := range []outsiderMerge{
		{number: 9071, ago: 9 * time.Hour, title: "feat: narwhal export", delivered: world.vault, head: world.vault, session: vaultSession},
		{number: 9072, ago: 8 * time.Hour, title: "feat: plum jam", delivered: world.plum, head: world.plum},
		{number: 9073, ago: 7 * time.Hour, title: "feat: wombat import", head: world.vault},
		{number: 9074, ago: 6 * time.Hour, title: "feat: tapir index", delivered: world.vault},
		{number: 9075, ago: 5 * time.Hour, title: "feat: fig repair", delivered: fig, head: fig},
		{number: 9077, ago: 3 * time.Hour, title: "chore: kiwi bump"},
		{number: 9078, ago: 10 * time.Hour, title: "feat: serval audit", delivered: world.vault, head: world.plum},
		{number: 9079, ago: 11 * time.Hour, title: "feat: dingo audit", delivered: world.plum, head: world.vault},
		{number: 9080, ago: 12 * time.Hour, title: "fix: the tayra wording of " + world.vault, delivered: world.plum, head: world.plum},
		{number: 9081, ago: 13 * time.Hour, title: "feat: fossa wording", branch: "legion/" + world.vault + "-wording"},
		{number: 9085, ago: 14 * time.Hour, title: "feat: margay link", delivered: world.plum, head: world.plum},
		{number: 9086, ago: 15 * time.Hour, title: "feat: medlar jelly", delivered: world.plum, head: world.plum, session: crewSession},
		{number: 9087, ago: 16 * time.Hour, title: "feat: caracal link"},
		{number: 9088, ago: 17 * time.Hour, title: "feat: quoll link"},
		{number: 9089, ago: 18 * time.Hour, title: "feat: loquat link"},
		{number: 9090, ago: 19 * time.Hour, title: "feat: rowan jelly", delivered: world.plum, head: world.plum, session: vaultSession},
		{number: 9082, ago: 200 * time.Hour, title: "feat: potoroo", delivered: vaultWaits, head: vaultWaits},
		{number: 9083, ago: 201 * time.Hour, title: "feat: sorrel", delivered: hubWaits, head: hubWaits},
		{number: outsiderLeavingPull, ago: 7*24*time.Hour - 10*time.Minute, title: "feat: sloe wine", delivered: world.plum, head: world.plum},
	} {
		world.merge(t, pull)
	}
	for issue, linked := range map[string][]string{world.vault: {"pull/9085", "pull/9087", "pull/9088"}, world.plum: {"issues/9088", "pull/9089"}} {
		apitest.SeedExec(t, database, "the links of "+issue, `insert into issue_external_links (issue_key, url, kind)
			select $1, 'https://github.com/acme/widgets/' || page, 'url' from unnest($2::text[]) as linked(page)`, issue, linked)
	}
	now := world.hub.Clock.Now()
	upsertDeploy(t, database, 500, now.Add(-time.Hour), now.Add(-50*time.Minute))
	deliverytest.ShipAsALinearHistory(t, database.Pool)
	world.fail(t, "record issue.deployed for acme/widgets#9071 on "+world.vault+": no such session")
	world.agentToken = apitest.MintListingToken(t, rig.Handler, listedMember, "an agent of the listed member's", []string{"HUB"})

	names := []string{"VAULT", "Quokka", "narwhal", "wombat", "tapir", "serval", "dingo", "tayra", "fossa", "margay", "caracal", "quoll", "Pangolin", "Okapi", "Numbat", "Axolotl", "Potoroo"}
	world.vaultMarkers = append([]string{"potoroo", "no such session"}, names...)
	world.shownToListed = append([]string{vaultSession, "#9071", "#9073", "#9074", "#9078", "#9079", "#9080", "#9081", "#9085", "#9087", "#9088"}, names...)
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

func (world *outsiderViewWorld) entitle(t *testing.T, project, session, title string) {
	t.Helper()
	testserver.AppendHubEvent(t, world.hub, core.OwnerEventForTest(core.ProjectOwnerForTest(project), "user_state.updated",
		model.Actor{Kind: "session", ID: session, Origin: &model.ActorOrigin{SessionTitle: title}}, model.UserStateEventPayload{}))
}

type outsiderMerge struct {
	number                   int
	ago                      time.Duration
	title, branch            string
	delivered, head, session string
}

func (world *outsiderViewWorld) merge(t *testing.T, pull outsiderMerge) {
	t.Helper()
	pr := apitest.HubPR(pull.number, world.hub.Clock.Now().Add(-pull.ago))
	pr.Title, pr.Sessions = pull.title, []string{cmp.Or(pull.session, hubSession)}
	if pull.delivered != "" {
		pr.IssueKey = &pull.delivered
	}
	apitest.UpsertPR(t, world.rig.Database, pr)
	if pull.head != "" || pull.branch != "" {
		apitest.WriteHeadOnBase(t, world.rig.Database, pr.Repo, pull.number, fmt.Sprintf("%040d", pull.number), "merged", pull.head, "main")
		apitest.SeedExec(t, world.rig.Database, "the pull request's own title and branch", `update pull_request_heads
			set title = $1, head_ref = coalesce(nullif($2, ''), head_ref) where number = $3`, pull.title, pull.branch, pull.number)
	}
}

func (world *outsiderViewWorld) fail(t *testing.T, message string) {
	t.Helper()
	apitest.SeedExec(t, world.rig.Database, "the last error of the deliveries", `update delivery_settings set last_error = $1`, message)
}

func (world *outsiderViewWorld) makeVault(t *testing.T, visibility string) {
	t.Helper()
	by := model.Actor{Kind: "user", ID: listedMember}
	if err := pgx.BeginFunc(t.Context(), world.rig.Database.Pool, func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(t.Context(), tx, world.hub.Deps.Events, "VAULT", listedMember, by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, world.hub.Deps.Events, "VAULT", visibility, by)
		return err
	}); err != nil {
		t.Fatalf("make VAULT %s: %v", visibility, err)
	}
}

func (world *outsiderViewWorld) turnVault(t *testing.T, visibility string) {
	t.Helper()
	epoch, mark := api.ServerSocketAccessForTest(world.rig.Served).Epoch(), world.hub.Mark()
	world.makeVault(t, visibility)
	testwait.Receive(t, "the access notice to invalidate the socket epoch", epoch)
	world.hub.WaitFor(t, mark, "the check that VAULT's change owes", testserver.NoteIs("access checked"))
}

type outsiderPage struct {
	who    string
	client *testserver.SocketClient
	bodies map[string]json.RawMessage
	frames map[string]int
}

func (world *outsiderViewWorld) open(t *testing.T, who string, as http.Header) *outsiderPage {
	t.Helper()
	page := &outsiderPage{who: who, client: world.rig.DialBuild(t, "dev", as), bodies: map[string]json.RawMessage{}, frames: map[string]int{}}
	page.client.Send(t, testserver.DeliverySubscribe("timeline", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
	page.client.Send(t, testserver.DeliverySubscribe("measures", testserver.PresetView(core.DeliveryLiveMeasuresForTest, 7, "")))
	page.client.Send(t, testserver.DeliverySubscribe("pipeline", testserver.LivePipelineView(nil)))
	for len(page.bodies) < len(outsiderViews) {
		page.take(t, who+"'s first snapshot of each view")
	}
	return page
}

func (world *outsiderViewWorld) openListed(t *testing.T) *outsiderPage {
	t.Helper()
	return world.open(t, "the listed member", apitest.AsUser(listedMember))
}

func (world *outsiderViewWorld) openOutsiders(t *testing.T) []*outsiderPage {
	t.Helper()
	pages := []*outsiderPage{
		world.open(t, "the outsider", apitest.AsUser(outsideMember)),
		world.open(t, "the listed member's agent", apitest.WithBearer(world.agentToken)),
	}
	for _, page := range pages {
		page.takeUntil(t, "the freshness of each view it opened", func(page *outsiderPage) bool { return page.frames[""] >= len(outsiderViews) })
		clear(page.frames)
	}
	return pages
}

func (world *outsiderViewWorld) openAll(t *testing.T) (listed *outsiderPage, outsiders []*outsiderPage) {
	t.Helper()
	world.notices.Run(t)
	listed = world.openListed(t)
	world.hub.SettleConnected(t)
	world.hub.SettlePastQuiet(t)
	return listed, world.openOutsiders(t)
}

type outsiderFrame struct {
	sent     []byte
	view     string
	answered json.RawMessage
}

func (page *outsiderPage) take(t *testing.T, what string) outsiderFrame {
	t.Helper()
	taken := outsiderFrame{sent: page.client.Take(t, what)}
	switch frame := testserver.DecodeSocketFrame(t, taken.sent).(type) {
	case core.DeliveryLiveSnapshot:
		page.bodies[frame.Sub] = frame.Body
		taken.view, taken.answered = frame.Sub, frame.Body
	case core.DeliveryLiveDelta:
		page.bodies[frame.Sub] = testserver.ApplyLiveDelta(t, outsiderViews[frame.Sub], page.bodies[frame.Sub], frame)
		taken.view, taken.answered = frame.Sub, page.bodies[frame.Sub]
	case dispatchwire.LiveError:
		t.Fatalf("waiting for %s: the socket sent %+v", what, frame)
	}
	page.frames[taken.view]++
	return taken
}

func (page *outsiderPage) takeUntil(t *testing.T, what string, reached func(page *outsiderPage) bool) (frames []outsiderFrame) {
	t.Helper()
	for !reached(page) {
		frames = append(frames, page.take(t, page.who+"'s "+what))
	}
	return frames
}

func (page *outsiderPage) takeUntilError(t *testing.T, words string) {
	t.Helper()
	for !strings.Contains(string(page.take(t, page.who+"'s freshness with the error "+words).sent), words) {
	}
}

func (page *outsiderPage) shows(view, words string) bool {
	return strings.Contains(string(page.bodies[view]), words)
}

func showsP0(title string) func(page *outsiderPage) bool {
	return func(page *outsiderPage) bool { return page.shows("timeline", title) && page.shows("measures", title) }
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

func requireAnError(t *testing.T, what string, body json.RawMessage) {
	t.Helper()
	var view struct {
		Freshness struct {
			LastError string `json:"last_error"`
		} `json:"freshness"`
	}
	if err := json.Unmarshal(body, &view); err != nil || view.Freshness.LastError == "" {
		t.Errorf("%s says nothing of the last error (%v): %s", what, err, body)
	}
}

// TestAnOutsiderFindsNothingOfAPrivateProjectInTheDeliveryViews: VAULT is private and names one of two
// full members. Both hold the timeline, the measures and the pipeline over real sockets, and so does
// an agent of the listed member whose token names HUB alone. The listed member's timeline shows
// VAULT's issue, its unowned P0, its component, its session, the group of that session and one of
// HUB's, the issue of its pull request that waited for a deploy as the window began, and ten pull
// requests that VAULT hides: by the issue of the delivery, of the stored head or of both, beside one
// of HUB's too, by a link of VAULT's issue, alone, beside a link of HUB's or on a pull request of
// HUB's, or by a key in the pull request's own title or branch. Each view tells the listed member the
// last error, which names VAULT's issue. The outsider's and the agent's views show none of that, nor
// the key of the VAULT parent that HUB's Fig repair has its priority from: they keep what HUB holds or
// alone links, the group of HUB's session alone, the pull request of HUB's session in the other group
// under that session's own title, HUB's pull request by VAULT's session without that session's title,
// the pull request that names no issue, and that there is an error. Another error of VAULT's, a P0, a
// merge and a new title of its session then reach the listed member, and no frame that the two others
// are sent up to HUB's next P0 names them. The error is all that the pipeline shows anybody of a
// project.
func TestAnOutsiderFindsNothingOfAPrivateProjectInTheDeliveryViews(t *testing.T) {
	t.Parallel()
	world := newOutsiderViewWorld(t)
	world.makeVault(t, model.ProjectPrivate)
	listed, outsiders := world.openAll(t)

	requireAllOf(t, "the listed member's timeline", listed.bodies["timeline"], append([]string{"no such session"}, world.shownToListed...))
	requireAllOf(t, "the listed member's measures", listed.bodies["measures"], []string{"VAULT", "Axolotl", "no such session"})
	requireAllOf(t, "the listed member's pipeline", listed.bodies["pipeline"], []string{"VAULT", "no such session"})
	for _, page := range outsiders {
		for view, body := range page.bodies {
			requireNothingOfVault(t, page.who+"'s "+view, body, world.vaultMarkers)
			requireAnError(t, page.who+"'s "+view, body)
		}
		requireAllOf(t, page.who+"'s timeline", page.bodies["timeline"], []string{"Plum harvest", "plum jam", "Fig repair", "fig repair",
			"Cherry outage", "Orchard", "kiwi bump", "Sorrel backlog", "Damson crew", "Plum notes", "medlar jelly", "Medlar notes", "loquat link", "rowan jelly",
			"#9072", "#9075", "#9077", "#9086", "#9089", "#9090"})
		requireAllOf(t, page.who+"'s measures", page.bodies["measures"], []string{"Cherry outage", "Fig repair"})
	}

	world.fail(t, "record issue.deployed for acme/widgets#9071 on "+world.vault+": the ibis session ended")
	listed.takeUntilError(t, "the ibis session ended")
	world.merge(t, outsiderMerge{number: 9076, ago: 4 * time.Hour, title: "feat: ibex export", delivered: world.vault, head: world.vault, session: vaultSession})
	world.file(t, "VAULT", "Ibex outage", map[string]any{"priority": 0})
	world.entitle(t, "VAULT", vaultSession, "Ibex notes")
	world.hub.PassQuiet(t)
	listed.takeUntil(t, "views with VAULT's P0, merge and new session title", func(page *outsiderPage) bool {
		return showsP0("Ibex outage")(page) && page.shows("timeline", "ibex export") && page.shows("timeline", "Ibex notes")
	})
	world.file(t, "HUB", "Quince outage", map[string]any{"priority": 0})
	world.hub.PassQuiet(t)
	for _, page := range outsiders {
		for _, frame := range page.takeUntil(t, "views with HUB's next P0", showsP0("Quince outage")) {
			requireNothingOfVault(t, "a frame to "+page.who+" after VAULT's error, P0 and merge", frame.sent, append([]string{"ibis", "Ibex", "ibex"}, world.vaultMarkers...))
		}
	}
}

// TestADeliveryPageLosesAProjectThatTurnsPrivateWhileItIsOpen: the members and the listed member's
// agent hold the three views while VAULT is public, and all see it. VAULT then turns private to the
// listed member, and each later answer of the timeline and the measures holds nothing of it for the
// two others. That is so where another error of VAULT's, a P0 of VAULT's and one of HUB's follow, and
// no frame has the words of that error or of VAULT's P0; and where nothing is written and only the
// clock moves on, until a pull request of HUB's leaves the window. Each view comes whole first, so no
// frame names what the page held of VAULT's, nor the last error of before the switch.
func TestADeliveryPageLosesAProjectThatTurnsPrivateWhileItIsOpen(t *testing.T) {
	t.Parallel()
	for name, follows := range map[string]struct {
		drive   func(t *testing.T, world *outsiderViewWorld, listed *outsiderPage)
		reached func(page *outsiderPage) bool
	}{
		"a write follows": {
			drive: func(t *testing.T, world *outsiderViewWorld, listed *outsiderPage) {
				world.fail(t, "record issue.deployed for acme/widgets#9071 on "+world.vault+": the ibis session ended")
				listed.takeUntilError(t, "the ibis session ended")
				world.file(t, "VAULT", "Ibex outage", map[string]any{"priority": 0})
				world.file(t, "HUB", "Quince outage", map[string]any{"priority": 0})
				world.hub.PassQuiet(t)
			},
			reached: showsP0("Quince outage"),
		},
		"only the clock moves on": {
			drive: func(t *testing.T, world *outsiderViewWorld, _ *outsiderPage) {
				world.hub.Settle(t)
				world.hub.Clock.Advance(11 * time.Minute)
			},
			reached: func(page *outsiderPage) bool {
				return !page.shows("timeline", "sloe wine") && page.frames["measures"] > 0
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			world := newOutsiderViewWorld(t)
			listed, outsiders := world.openAll(t)
			for _, page := range outsiders {
				requireAllOf(t, page.who+"'s timeline while VAULT is public", page.bodies["timeline"], append([]string{"sloe wine"}, world.shownToListed...))
			}

			clear(listed.frames)
			world.turnVault(t, model.ProjectPrivate)
			follows.drive(t, world, listed)
			listed.takeUntil(t, "views once "+name, follows.reached)
			requireAllOf(t, "the listed member's timeline", listed.bodies["timeline"], world.shownToListed)
			for _, page := range outsiders {
				for _, frame := range page.takeUntil(t, "views once "+name, follows.reached) {
					requireNothingOfVault(t, "a frame to "+page.who+" after VAULT turned private", frame.sent, append([]string{"Ibex", "ibis"}, world.vaultMarkers...))
					if frame.view != "" {
						requireNothingOfVault(t, "after a frame since VAULT turned private "+page.who+"'s "+frame.view, frame.answered, world.vaultMarkers)
					}
				}
			}
		})
	}
}

// TestAViewThatIsCheckedFirstTellsNoWordsThatAnotherWouldStillSee: the outsiders hold the three views
// while VAULT is public, and VAULT turns private to the listed member while the check of the open
// views stands still, so each view asks what its reader sees at its own next read. A P0 of HUB's has
// the timeline and the measures read, and never the pipeline, which goes on as the reader of before.
// The last error, which names VAULT's issue, then comes with neither of the two answers.
func TestAViewThatIsCheckedFirstTellsNoWordsThatAnotherWouldStillSee(t *testing.T) {
	t.Parallel()
	world := newOutsiderViewWorld(t)
	held, stands := make(chan struct{}), atomic.Bool{}
	observe := (*core.DeliveryHubObserveForTest(world.hub.Hub))
	(*core.DeliveryHubObserveForTest(world.hub.Hub)) = func(note core.DeliveryHubNoteForTest) {
		observe(note)
		if stands.Load() && testserver.NoteIs("access check begin")(note) {
			<-held
		}
	}
	testcleanup.Add(t, func() { close(held) })
	_, outsiders := world.openAll(t)

	stands.Store(true)
	epoch := api.ServerSocketAccessForTest(world.rig.Served).Epoch()
	world.makeVault(t, model.ProjectPrivate)
	testwait.Receive(t, "the access notice to invalidate the socket epoch", epoch)
	world.file(t, "HUB", "Quince outage", map[string]any{"priority": 0})
	world.hub.WaitForEventCursor(t, apitest.EventHead(t, world.rig.Database), "HUB's next P0")
	world.hub.Clock.Advance(core.ViewQuietForTest)
	for _, page := range outsiders {
		for _, frame := range page.takeUntil(t, "views with HUB's next P0 and the freshness of each", func(page *outsiderPage) bool {
			return showsP0("Quince outage")(page) && page.frames[""] >= 2
		}) {
			requireNothingOfVault(t, "a frame to "+page.who+" whose other views were not checked yet", frame.sent, world.vaultMarkers)
		}
	}
}

// TestTheDeliveryViewsAreTheSameBytesForEveryMemberWhileNothingIsPrivate: with VAULT public both
// members and the listed member's agent are sent the same bytes in each of the three views, but for
// the window's ends and the time of the read, which are the clock's. The listed member is sent them
// again while VAULT is private, and the two others once it is public again.
func TestTheDeliveryViewsAreTheSameBytesForEveryMemberWhileNothingIsPrivate(t *testing.T) {
	t.Parallel()
	world := newOutsiderViewWorld(t)
	listed, outsiders := world.openAll(t)
	same := func(when string, page *outsiderPage) {
		t.Helper()
		for view, want := range listed.bodies {
			if got, want := withoutClock(page.bodies[view]), withoutClock(want); got != want {
				t.Errorf("%s %s: but for the clock's times the %s is\n%s\nwant the bytes the listed member was sent first\n%s", page.who, when, view, got, want)
			}
		}
	}
	for _, page := range outsiders {
		same("while VAULT is public", page)
	}
	world.turnVault(t, model.ProjectPrivate)
	same("while VAULT is private", world.openListed(t))
	world.turnVault(t, model.ProjectPublic)
	for _, page := range world.openOutsiders(t) {
		same("once VAULT is public again", page)
	}
}

// TestAPullRequestThatMovesBeforeItIsJudgedStaysOut: VAULT is private, and the outsider opens the
// timeline alone. Once its rows are read, and before the stored rows say which of them are hidden, one
// pull request that VAULT-1 held is HUB's, and another no longer names it in its title. The rows still
// say so, and the first timeline names neither.
func TestAPullRequestThatMovesBeforeItIsJudgedStaysOut(t *testing.T) {
	t.Parallel()
	gate := storetest.NewStatementGate()
	world := newOutsiderViewWorldOn(t, apitest.TracePublicSocketStore(t, storetest.Open(t), gate))
	world.makeVault(t, model.ProjectPrivate)
	world.notices.Run(t)
	moved := make(chan error, 1)
	gate.Arm(func(query pgx.TraceQueryStartData) bool { return strings.Contains(query.SQL, "as given(number)") },
		func(ctx context.Context, _ *pgx.Conn) {
			_, err := world.rig.Database.Pool.Exec(ctx, `
				with delivered as (
					update delivery_pull_requests set issue_key = $1, title = replace(title, $2, 'it') where number in (9071, 9080)
				)
				update pull_request_heads set issue_key = $1, title = replace(title, $2, 'it') where number in (9071, 9080)`, world.plum, world.vault)
			moved <- err
		})

	page := &outsiderPage{who: "the outsider", client: world.rig.DialBuild(t, "dev", apitest.AsUser(outsideMember)), bodies: map[string]json.RawMessage{}, frames: map[string]int{}}
	page.client.Send(t, testserver.DeliverySubscribe("timeline", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
	page.takeUntil(t, "first timeline", func(page *outsiderPage) bool { return page.frames["timeline"] > 0 })
	select {
	case err := <-moved:
		if err != nil {
			t.Fatalf("move the pull requests: %v", err)
		}
	default:
		t.Fatal("the timeline came before anything read which pull requests are hidden")
	}
	requireNothingOfVault(t, "the first timeline", page.bodies["timeline"], append([]string{"#9071", "#9080"}, world.vaultMarkers...))
	requireAllOf(t, "the first timeline", page.bodies["timeline"], []string{"plum jam"})
}

// TestPeopleWhoSeeTheSameShareADeliveryView: VAULT is private, and the outsider holds the three views. A
// second person who sees as little then opens them and gets the same bytes, and the hub reads nothing
// again.
func TestPeopleWhoSeeTheSameShareADeliveryView(t *testing.T) {
	t.Parallel()
	world := newOutsiderViewWorld(t)
	world.makeVault(t, model.ProjectPrivate)
	_, outsiders := world.openAll(t)
	world.hub.SettlePastQuiet(t)
	mark := world.hub.Mark()
	second := world.open(t, "the second outsider", apitest.AsUser(secondOutside))
	if reads := world.hub.Count(mark, testserver.NoteIs("recompute begin")); reads != 0 {
		t.Errorf("the hub read %d views again for a second person who sees the same, want none", reads)
	}
	for view, body := range second.bodies {
		if got, want := string(body), string(outsiders[0].bodies[view]); got != want {
			t.Errorf("the second outsider's %s is\n%s\nwant the outsider's\n%s", view, got, want)
		}
	}
}
