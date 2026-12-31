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

	"github.com/sjawhar/envoy/attributiontext"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverytest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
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
	newcomer      = "newcomer@example.com"

	vaultSession = "019a1c0b-7777-7000-8000-000000000001"
	hubSession   = "019a1c0b-7777-7000-8000-000000000002"
	crewSession  = "019a1c0b-7777-7000-8000-000000000003"
	loneSession  = "019a1c0b-7777-7000-8000-000000000004"

	outsiderLeavingPull = 9084
)

var outsiderViews = map[string]string{
	"timeline": core.DeliveryLiveTimelineForTest,
	"measures": core.DeliveryLiveMeasuresForTest,
	"pipeline": core.DeliveryLivePipelineForTest,
}

var vaultSessionWords = []string{"Okapi", "Numbat", "Civet", "Genet"}

type outsiderViewWorld struct {
	rig                         *testserver.LiveSocketRig
	hub                         *testserver.HubRig
	notices                     *apitest.NoticeHub
	broker                      *ciphertokentest.StubBroker
	vault, outage, plum         string
	agentToken                  string
	vaultMarkers, shownToListed []string
	vaultJobs                   []string
}

func newOutsiderViewWorld(t *testing.T) *outsiderViewWorld {
	t.Helper()
	return newOutsiderViewWorldOn(t, storetest.Open(t))
}

func newOutsiderViewWorldOn(t *testing.T, database *store.Store) *outsiderViewWorld {
	t.Helper()
	clock := clocktest.New(core.NextUTCMidnightForTest(time.Now()).Add(-12 * time.Hour))
	notices := apitest.NewNoticeHub(database)
	broker := ciphertokentest.NewStubBroker(t)
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{Store: database, Notices: notices.Hub, Clock: clock,
		BrokerTokens: apitest.StubBrokerTokens(t, broker)}, nil)
	world := &outsiderViewWorld{rig: rig, hub: rig.HubOnClock(clock), notices: notices, broker: broker}
	apitest.SeedHubSettings(t, database)
	apitest.SeedLegionProjects(t, rig.Handler, "HUB", "VAULT")
	testserver.SeedMember(t, database, world.hub.Deps, listedMember, "full", "")
	testserver.SeedMember(t, database, world.hub.Deps, outsideMember, "full", "")
	testserver.SeedMember(t, database, world.hub.Deps, secondOutside, "full", "")
	testserver.SeedMember(t, database, world.hub.Deps, newcomer, "full", "")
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
	world.entitle(t, "HUB", loneSession, "Bullace notes")
	apitest.SeedExec(t, database, "the projects that the sessions work for", `insert into session_projects (session_id, project_key)
		values ($1, 'VAULT'), ($1, 'HUB'), ($2, 'HUB'), ($3, 'HUB'), ($4, 'HUB') on conflict do nothing`, vaultSession, hubSession, crewSession, loneSession)
	apitest.SeedExec(t, database, "the mark that every session's projects are recorded", `insert into session_projects_filled default values on conflict do nothing`)
	person := model.Actor{Kind: "user", ID: listedMember}
	hidden := func(title string) model.Actor {
		agent := sessionTitled(vaultSession, title)
		agent.Owner, agent.Project = new(listedMember), new("VAULT")
		return agent
	}
	seen := sessionTitled(hubSession, "Mirabelle notes")
	world.group(t, "Numbat crew", []string{vaultSession, crewSession}, person, person)
	world.group(t, "Damson crew", []string{hubSession}, hidden("Civet notes"), seen)
	world.group(t, "Bullace crew", []string{loneSession}, seen, hidden("Genet notes"))

	world.vault = world.file(t, "VAULT", "Quokka ledger", nil)
	world.outage = world.file(t, "VAULT", "Axolotl outage", map[string]any{"priority": 0})
	world.plum = world.file(t, "HUB", "Plum harvest", nil)
	world.file(t, "HUB", "Cherry outage", map[string]any{"priority": 0})
	fig := world.file(t, "HUB", "Fig repair", map[string]any{"parent": world.outage})

	vaultWaits, hubWaits := world.file(t, "VAULT", "Potoroo backlog", nil), world.file(t, "HUB", "Sorrel backlog", nil)

	for _, pull := range []outsiderMerge{
		{number: 9071, ago: 9 * time.Hour, title: "feat: narwhal export", delivered: world.vault, head: world.vault, session: vaultSession},
		{number: 9072, ago: 8 * time.Hour, title: "feat: plum jam", delivered: world.plum, head: world.plum},
		{number: 9073, ago: 7 * time.Hour, title: "feat: wombat import", branch: "legion/wombat-import", head: world.vault},
		{number: 9074, ago: 6 * time.Hour, title: "feat: tapir index", delivered: world.vault},
		{number: 9075, ago: 5 * time.Hour, title: "feat: fig repair", delivered: fig, head: fig},
		{number: 9077, ago: 3 * time.Hour, title: "chore: kiwi bump"},
		{number: 9078, ago: 10 * time.Hour, title: "feat: serval audit", delivered: world.vault, head: world.plum},
		{number: 9079, ago: 11 * time.Hour, title: "feat: dingo audit", delivered: world.plum, head: world.vault},
		{number: 9080, ago: 12 * time.Hour, title: "fix: the tayra wording of " + world.vault, delivered: world.plum, head: world.plum},
		{number: 9081, ago: 13 * time.Hour, title: "feat: fossa wording", branch: "legion/" + world.vault + "-wording"},
		{number: 9085, ago: 14 * time.Hour, title: "feat: margay link", delivered: world.plum, head: world.plum},
		{number: 9086, ago: 15 * time.Hour, title: "feat: medlar jelly", branch: "legion/medlar-jelly", delivered: world.plum, head: world.plum, session: crewSession},
		{number: 9087, ago: 16 * time.Hour, title: "feat: caracal link"},
		{number: 9088, ago: 17 * time.Hour, title: "feat: quoll link"},
		{number: 9089, ago: 18 * time.Hour, title: "feat: loquat link"},
		{number: 9090, ago: 19 * time.Hour, title: "feat: rowan jelly", delivered: world.plum, head: world.plum, session: vaultSession},
		{number: 9091, ago: 20 * time.Hour, title: "fix: the ocelot wording of VAULT-999"},
		{number: 9092, ago: 21 * time.Hour, title: "feat: coypu wording", branch: "legion/" + strings.ToLower(world.vault) + "-wording"},
		{number: 9093, ago: 22 * time.Hour, title: "feat: markhor link", delivered: world.plum, head: world.plum},
		{number: 9094, ago: 23 * time.Hour, title: "feat: kowari link"},
		{number: 9095, ago: 24 * time.Hour, title: "feat: tuatara link"},
		{number: 9096, ago: 25 * time.Hour, title: "feat: zebu link"},
		{number: 9082, ago: 200 * time.Hour, title: "feat: potoroo", delivered: vaultWaits, head: vaultWaits},
		{number: 9083, ago: 201 * time.Hour, title: "feat: sorrel", delivered: hubWaits, head: hubWaits},
		{number: outsiderLeavingPull, ago: 7*24*time.Hour - 10*time.Minute, title: "feat: sloe wine", delivered: world.plum, head: world.plum},
	} {
		world.merge(t, pull)
	}
	for issue, linked := range map[string][]string{
		world.vault: {"pull/9085", "pull/9087", "pull/9088", "pull/9093/files", "pull/9094#issuecomment-4001", "pull/9095#pullrequestreview-4002", "pull/9096/", "pull/90720/files"},
		world.plum:  {"issues/9088", "pull/9081", "pull/9089", "pull/9098"},
	} {
		apitest.SeedExec(t, database, "the links of "+issue, `insert into issue_external_links (issue_key, url, kind)
			select $1, 'https://github.com/acme/widgets/' || page, 'url' from unnest($2::text[]) as linked(page)`, issue, linked)
	}
	now := world.hub.Clock.Now()
	upsertDeploy(t, database, 500, now.Add(-time.Hour), now.Add(-50*time.Minute))
	deliverytest.ShipAsALinearHistory(t, database.Pool)
	for _, run := range []outsiderRun{
		{id: outsiderPlumRun, number: 9072, ago: 3 * time.Hour, jobs: []string{"plum suite"}},
		{id: outsiderMedlarRun, commitOf: 9086, branch: "scratch", ago: 3 * time.Hour, jobs: []string{"medlar suite"}},
		{id: outsiderQuandongRun, commitOf: 9998, branch: "legion/medlar-jelly", ago: 3 * time.Hour, jobs: []string{"quandong suite"}},
		{id: 7101, number: 9071, ago: 2 * time.Hour, jobs: []string{"echidna suite", "plum suite"}},
		{id: 7102, commitOf: 9081, branch: "scratch", ago: 2 * time.Hour, jobs: []string{"kinkajou suite"}},
		{id: 7103, commitOf: 9999, branch: "scratch", ago: 2 * time.Hour, jobs: []string{"bilby suite"}},
		{id: 7105, commitOf: 9072, branch: "legion/" + world.vault + "-export", ago: 2 * time.Hour, jobs: []string{"jerboa suite"}},
		{id: 7106, number: 9098, branch: "legion/" + world.vault + "-import", ago: 2 * time.Hour, jobs: []string{"degu suite"}},
		{id: 7107, commitOf: 9997, branch: "legion/wombat-import", ago: 2 * time.Hour, jobs: []string{"jackal suite"}},
		{id: 7108, commitOf: 9081, branch: "legion/medlar-jelly", ago: 2 * time.Hour, jobs: []string{"tarsier suite"}},
		{id: 7110, commitOf: 9072, branch: "legion/wombat-import", ago: 2 * time.Hour, jobs: []string{"potto suite"}},
		{id: 7109, number: 9996, branch: "scratch-import", ago: 2 * time.Hour, jobs: []string{"wallaby suite"}},
	} {
		world.failRun(t, run)
	}
	world.fail(t, "record issue.deployed for acme/widgets#9071 on "+world.vault+": no such session")
	world.agentToken = apitest.MintListingToken(t, rig.Handler, listedMember, "an agent of the listed member's", []string{"HUB"})

	names := []string{"VAULT", "Quokka", "narwhal", "wombat", "tapir", "serval", "dingo", "tayra", "fossa", "margay", "caracal", "quoll", "ocelot", "coypu", "markhor", "kowari", "tuatara", "zebu", "Pangolin", "Axolotl", "Potoroo",
		"#9071", "#9073", "#9074", "#9078", "#9079", "#9080", "#9081", "#9085", "#9087", "#9088", "#9091", "#9092", "#9093", "#9094", "#9095", "#9096"}
	names = append(names, vaultSessionWords...)
	world.vaultJobs = []string{"echidna", "kinkajou", "bilby", "jerboa", "degu", "jackal", "tarsier", "wallaby", "potto",
		"runs/7101", "runs/7102", "runs/7103", "runs/7105", "runs/7106", "runs/7107", "runs/7108", "runs/7109", "runs/7110"}
	world.vaultMarkers = slices.Concat([]string{"no such session"}, names, world.vaultJobs)
	world.shownToListed = append([]string{vaultSession}, names...)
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

func sessionTitled(session, title string) model.Actor {
	return model.Actor{Kind: "session", ID: session, Origin: &model.ActorOrigin{SessionTitle: title}}
}

func (world *outsiderViewWorld) group(t *testing.T, name string, sessions []string, createdBy, updatedBy model.Actor) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), world.rig.Database.Pool, func(tx pgx.Tx) error {
		group, err := delivery.CreateSessionGroup(t.Context(), tx, name+" at first", sessions, createdBy)
		if err != nil {
			return err
		}
		_, err = delivery.UpdateSessionGroup(t.Context(), tx, group.ID, delivery.SessionGroupUpdate{Name: &name}, updatedBy)
		return err
	}); err != nil {
		t.Fatalf("make the group %s: %v", name, err)
	}
}

const (
	outsiderPlumRun     = 7001
	outsiderMedlarRun   = 7002
	outsiderQuandongRun = 7004
)

type outsiderRun struct {
	id               int64
	number, commitOf int
	branch           string
	ago              time.Duration
	jobs             []string
}

func outsiderRunURL(id int64) string {
	return fmt.Sprintf("https://github.com/acme/widgets/actions/runs/%d", id)
}

func (world *outsiderViewWorld) failRun(t *testing.T, failed outsiderRun) {
	t.Helper()
	started := world.hub.Clock.Now().Add(-failed.ago)
	ended := started.Add(20 * time.Minute)
	run := delivery.DeliveryRun{
		Repo: "acme/widgets", RunID: failed.id, Kind: delivery.DeliveryRunKindPRChecks, HeadSHA: fmt.Sprintf("%040d", cmp.Or(failed.commitOf, failed.number)),
		HeadCommitAt: started, StartedAt: started, CompletedAt: &ended, Conclusion: new(delivery.DeliveryRunConclusionFailure),
		URL: outsiderRunURL(failed.id), HeadBranch: new(cmp.Or(failed.branch, "legion/work")), Event: new("pull_request"),
	}
	if failed.number != 0 {
		run.PRNumber = &failed.number
	}
	if err := delivery.UpsertRun(t.Context(), world.rig.Database.Pool, run); err != nil {
		t.Fatalf("store run %d: %v", failed.id, err)
	}
	jobs := make([]delivery.DeliveryRunJob, len(failed.jobs))
	for i, name := range failed.jobs {
		jobs[i] = delivery.DeliveryRunJob{Repo: run.Repo, RunID: run.RunID, Name: name, StartedAt: &started, CompletedAt: &ended,
			Conclusion: new(delivery.DeliveryJobConclusionFailure)}
	}
	if err := delivery.UpsertRunJobs(t.Context(), world.rig.Database.Pool, run.Repo, run.RunID, nil, jobs, delivery.ListedAfterEnd(nil)); err != nil {
		t.Fatalf("store the jobs of run %d: %v", failed.id, err)
	}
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
	if pull.branch != "" {
		pr.Attribution = &delivery.AttributionInputs{BranchKeys: attributiontext.Keys(strings.ToUpper(pull.branch))}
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
	world.checked(t, "VAULT's change", func() { world.makeVault(t, visibility) })
}

func (world *outsiderViewWorld) views() int {
	core.DeliveryHubMuForTest(world.hub.Hub).Lock()
	defer core.DeliveryHubMuForTest(world.hub.Hub).Unlock()
	return len(core.HubGenerationViewsForTest(core.DeliveryHubGenerationForTest(world.hub.Hub)))
}

func (world *outsiderViewWorld) checked(t *testing.T, change string, write func()) {
	t.Helper()
	epoch, mark := api.ServerSocketAccessForTest(world.rig.Served).Epoch(), world.hub.Mark()
	write()
	testwait.Receive(t, "the access notice to invalidate the socket epoch", epoch)
	world.hub.WaitFor(t, mark, "the check that "+change+" owes", testserver.NoteIs("access checked"))
}

func (world *outsiderViewWorld) hearNotices(t *testing.T) {
	t.Helper()
	epoch := api.ServerSocketAccessForTest(world.rig.Served).Epoch()
	world.notices.Run(t)
	testwait.Receive(t, "the notices' first connection to invalidate the socket epoch", epoch)
}

func (world *outsiderViewWorld) addNest(t *testing.T) func(tx pgx.Tx) error {
	return func(tx pgx.Tx) error {
		_, _, err := access.CreateProject(t.Context(), tx, world.hub.Deps.Events,
			access.NewProject{Key: "NEST", Name: "Nest", DefaultAssignee: secondOutside}, model.Actor{Kind: "user", ID: secondOutside})
		return err
	}
}

func (world *outsiderViewWorld) hideNest(t *testing.T) func(tx pgx.Tx) error {
	return func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, world.hub.Deps.Events, "NEST", model.ProjectPrivate, model.Actor{Kind: "user", ID: secondOutside})
		return err
	}
}

func (world *outsiderViewWorld) listForVault(t *testing.T, person string) {
	t.Helper()
	apitest.AccessWrite(t, world.rig.Database, "put "+person+" on VAULT's list", func(tx pgx.Tx) error {
		_, _, err := access.AddPrincipal(t.Context(), tx, world.hub.Deps.Events, "VAULT", access.PrincipalPerson, person, model.Actor{Kind: "user", ID: listedMember})
		return err
	})
}

func (world *outsiderViewWorld) dropFromVault(t *testing.T, person string) {
	t.Helper()
	world.checked(t, person+"'s leave from VAULT", func() {
		apitest.AccessWrite(t, world.rig.Database, "take "+person+" off VAULT's list", func(tx pgx.Tx) error {
			_, _, err := access.RemovePrincipal(t.Context(), tx, world.hub.Deps.Events, "VAULT", access.PrincipalPerson, person, model.Actor{Kind: "user", ID: listedMember})
			return err
		})
	})
}

func (world *outsiderViewWorld) linkFromVault(t *testing.T, title string, pull int) {
	t.Helper()
	issue, address := world.file(t, "VAULT", title, nil), fmt.Sprintf("https://github.com/acme/widgets/pull/%d", pull)
	if response := apitest.DispatchRequest(t, world.rig.Handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{
		"external_links": []map[string]string{{"url": address, "kind": "github_pr"}},
	}, listedMember); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), address) {
		t.Fatalf("link %s from %s: %d %s", address, issue, response.Code, response.Body)
	}
	world.hub.WaitForEventCursor(t, apitest.EventHead(t, world.rig.Database), title+"'s link to "+address)
	world.hub.SettlePastQuiet(t)
}

type outsiderPage struct {
	who    string
	client *testserver.SocketClient
	bodies map[string]json.RawMessage
	frames map[string]int

	taken []outsiderFrame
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

func (world *outsiderViewWorld) openSession(t *testing.T, session, title string) *outsiderPage {
	t.Helper()
	caller := testserver.NewBrokerCaller(t)
	answer := apitest.LiveNamedToken(caller.Jkt)
	answer.Session, answer.Person, answer.Projects = session, listedMember, []string{"HUB"}
	token := "the-token-of-" + session
	world.broker.Says(token, answer)
	return world.open(t, "the session of the "+title, apitest.PresentedHeaders(caller.Presenting(t, http.MethodGet, "/ws/live", token, nil)))
}

func (world *outsiderViewWorld) openOutsiders(t *testing.T) []*outsiderPage {
	t.Helper()
	pages := []*outsiderPage{
		world.open(t, "the outsider", apitest.AsUser(outsideMember)),
		world.open(t, "the listed member's agent", apitest.WithBearer(world.agentToken)),
	}
	for _, page := range pages {
		page.takeFirstVerdicts(t)
	}
	return pages
}

func (world *outsiderViewWorld) openAll(t *testing.T) (listed *outsiderPage, outsiders []*outsiderPage) {
	t.Helper()
	world.hearNotices(t)
	listed = world.openListed(t)
	world.hub.Settle(t)
	world.hub.SettlePastQuiet(t)
	return listed, world.openOutsiders(t)
}

type outsiderFrame struct {
	sent  []byte
	view  string
	whole bool
}

func (page *outsiderPage) take(t *testing.T, what string) outsiderFrame {
	t.Helper()
	taken, refused := page.next(t, what)
	if refused != nil {
		t.Fatalf("waiting for %s: the socket sent %+v", what, *refused)
	}
	return taken
}

func (page *outsiderPage) next(t *testing.T, what string) (outsiderFrame, *dispatchwire.LiveError) {
	t.Helper()
	taken := outsiderFrame{sent: page.client.Take(t, what)}
	switch frame := testserver.DecodeSocketFrame(t, taken.sent).(type) {
	case core.LiveHeartbeat:
		return page.next(t, what)
	case core.DeliveryLiveSnapshot:
		page.bodies[frame.Sub], taken.view, taken.whole = frame.Body, frame.Sub, true
	case core.DeliveryLiveDelta:
		page.bodies[frame.Sub], taken.view = testserver.ApplyLiveDelta(t, outsiderViews[frame.Sub], page.bodies[frame.Sub], frame), frame.Sub
	case dispatchwire.LiveError:
		return taken, &frame
	}
	page.frames[taken.view]++
	page.taken = append(page.taken, taken)
	return taken, nil
}

func (page *outsiderPage) takeUntil(t *testing.T, what string, reached func(page *outsiderPage) bool) {
	t.Helper()
	for !reached(page) {
		page.take(t, page.who+"'s "+what)
	}
}

func (page *outsiderPage) takeWithout(t *testing.T, markers []string, what string, reached func(page *outsiderPage) bool) (frames []outsiderFrame) {
	t.Helper()
	for !reached(page) {
		frame := page.take(t, page.who+"'s "+what)
		if requireNothingOfVault(t, "a frame to "+page.who+" on the way to the "+what, frame.sent, markers); t.Failed() {
			t.FailNow()
		}
		frames = append(frames, frame)
	}
	return frames
}

func (page *outsiderPage) takeUntilError(t *testing.T, words string) {
	t.Helper()
	for !strings.Contains(string(page.take(t, page.who+"'s freshness with the error "+words).sent), words) {
	}
}

func (page *outsiderPage) takeFirstVerdicts(t *testing.T) {
	t.Helper()
	page.takeUntil(t, "the freshness of each view it opened", func(page *outsiderPage) bool {
		return page.frames[""] >= len(outsiderViews)
	})
	clear(page.frames)
}

func (page *outsiderPage) takeWhatWasSent(t *testing.T) {
	t.Helper()
	page.client.Send(t, testserver.DeliverySubscribe("fence", core.DeliveryLiveView{Kind: "a view that no socket serves"}))
	for refused := (*dispatchwire.LiveError)(nil); refused == nil; {
		_, refused = page.next(t, "the refusal behind the frames that "+page.who+" was sent so far")
	}
	clear(page.frames)
}

func (page *outsiderPage) shows(view, words string) bool {
	return strings.Contains(string(page.bodies[view]), words)
}

func cameEach(page *outsiderPage) bool {
	return page.frames["timeline"] > 0 && page.frames["measures"] > 0 && page.frames["pipeline"] > 0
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

func (page *outsiderPage) requireNothingOfVaultSoFar(t *testing.T, when string, markers []string) {
	t.Helper()
	for _, frame := range page.taken {
		requireNothingOfVault(t, "a frame of the "+cmp.Or(frame.view, "freshness")+" to "+page.who+" "+when, frame.sent, markers)
		if frame.view == "" {
			requireTheFixedError(t, "a freshness frame to "+page.who+" "+when, frame.sent)
		}
	}
}

func requireAllOf(t *testing.T, what string, body []byte, words []string) {
	t.Helper()
	held := apitest.HeldMarkers(words, apitest.SightCall{}, string(body))
	if missing := slices.DeleteFunc(slices.Clone(words), func(word string) bool { return slices.Contains(held, word) }); len(missing) > 0 {
		t.Errorf("%s lacks %q: %s", what, missing, body)
	}
}

func requireChecks(t *testing.T, what string, body json.RawMessage, wantRuns int, wantFailing, wantSlowest []string) {
	t.Helper()
	var view struct {
		Checks struct {
			Run struct {
				Total struct {
					N int `json:"n"`
				} `json:"total"`
			} `json:"run"`
			Slowest []struct {
				Name string `json:"name"`
			} `json:"slowest_jobs"`
			Failing []struct {
				Name     string `json:"name"`
				Failures int    `json:"failures"`
				Results  int    `json:"results"`
				URL      string `json:"last_run_url"`
			} `json:"failing_jobs"`
		} `json:"pr_checks"`
	}
	if err := json.Unmarshal(body, &view); err != nil {
		t.Fatalf("read the checks of %s: %v: %s", what, err, body)
	}
	failing, slowest := []string{}, []string{}
	for _, job := range view.Checks.Failing {
		failing = append(failing, fmt.Sprintf("%s: %d of %d, last in %s", job.Name, job.Failures, job.Results, job.URL))
	}
	for _, job := range view.Checks.Slowest {
		slowest = append(slowest, job.Name)
	}
	slices.Sort(failing)
	if view.Checks.Run.Total.N != wantRuns || !slices.Equal(failing, wantFailing) || !slices.Equal(slowest, wantSlowest) {
		t.Errorf("%s counts %d runs, the failing jobs %q and the slowest %q, want %d, %q and %q", what,
			view.Checks.Run.Total.N, failing, slowest, wantRuns, wantFailing, wantSlowest)
	}
}

func requireTheFixedError(t *testing.T, what string, body json.RawMessage) {
	t.Helper()
	var view struct {
		Freshness struct {
			LastError string `json:"last_error"`
		} `json:"freshness"`
	}
	if err := json.Unmarshal(body, &view); err != nil || view.Freshness.LastError != "The last delivery reconcile failed." {
		t.Errorf("%s gives the last error as %q (%v), want the fixed sentence that there is one", what, view.Freshness.LastError, err)
	}
}

// TestAnOutsiderFindsNothingOfAPrivateProjectInTheDeliveryViews: VAULT is private to one full member.
// That member and another hold the timeline, the measures and the pipeline over real sockets, and so
// does an agent of the listed member whose token names HUB alone. The listed member's timeline shows
// VAULT's issue, its unowned P0, its component, its session, the group of that session and one of
// HUB's, that session as the first or the last writer of two groups of HUB's sessions, the issue of its
// pull request that waited for a deploy as the window began, and sixteen pull requests that VAULT
// hides: by the issue of the delivery, of the stored head or of both, beside one of HUB's too, by a
// link of VAULT's issue, alone, beside a link of HUB's or on a pull request of HUB's, to the pull
// request itself, also with a slash at its end, to its files or to a comment or a review of it, or by a
// key in the pull request's own title or branch, also one that no issue has, in small letters in a
// branch, or beside a link of HUB's. Its pipeline counts the runs of three of those, by the run's pull
// request number, by its commit alone, by its branch alone, or by one of these beside the other of a
// pull request of HUB's; two of no known pull request, by the commit and by the number; and two whose
// own branch names VAULT's issue: on the commit of a pull request of HUB's, and with the number of one
// that is not stored and that HUB's issue links. Each view tells the listed member the last error,
// which names VAULT's issue. The outsider's and the agent's views show none of that, nor the key of the
// VAULT parent that HUB's Fig repair has its priority from: they keep what HUB holds or alone links,
// the group of HUB's session alone, the two groups that VAULT's session wrote to, without its title and
// with that of HUB's session, the pull request of HUB's session in the other group under that session's
// own title, HUB's pull request by VAULT's session without that session's title, the pull request that
// names no issue, the runs of HUB's pull requests, by the number, the commit or the branch, a failing
// job of both projects with HUB's run alone, HUB's slowest job alone, and that there is an error.
// Another error of VAULT's, a P0, a merge, a new title of its session and a failed run then reach the
// listed member, and no frame that the two others are sent up to HUB's next P0 and failed run names
// them.
func TestAnOutsiderFindsNothingOfAPrivateProjectInTheDeliveryViews(t *testing.T) {
	t.Parallel()
	world := newOutsiderViewWorld(t)
	for i := range int64(measures.SlowestMinResults) {
		world.failRun(t, outsiderRun{id: 6000 + i, number: 9071, ago: 30 * time.Hour, jobs: []string{"numbat suite"}})
		world.failRun(t, outsiderRun{id: 6500 + i, number: 9072, ago: 30 * time.Hour, jobs: []string{"damson suite"}})
	}
	world.makeVault(t, model.ProjectPrivate)
	listed, outsiders := world.openAll(t)

	requireAllOf(t, "the listed member's timeline", listed.bodies["timeline"], append([]string{"no such session", "Mirabelle notes", `"priority_from":"` + world.outage + `"`}, world.shownToListed...))
	requireAllOf(t, "the listed member's measures", listed.bodies["measures"], []string{`"key":"` + world.outage + `"`, "Axolotl", "no such session"})
	requireAllOf(t, "the listed member's pipeline", listed.bodies["pipeline"], []string{"no such session"})
	requireChecks(t, "the listed member's pipeline", listed.bodies["pipeline"], 2*measures.SlowestMinResults+12, []string{
		"bilby suite: 1 of 1, last in " + outsiderRunURL(7103),
		"degu suite: 1 of 1, last in " + outsiderRunURL(7106),
		"echidna suite: 1 of 1, last in " + outsiderRunURL(7101),
		"jackal suite: 1 of 1, last in " + outsiderRunURL(7107),
		"jerboa suite: 1 of 1, last in " + outsiderRunURL(7105),
		"kinkajou suite: 1 of 1, last in " + outsiderRunURL(7102),
		"medlar suite: 1 of 1, last in " + outsiderRunURL(outsiderMedlarRun),
		"plum suite: 2 of 2, last in " + outsiderRunURL(7101),
		"potto suite: 1 of 1, last in " + outsiderRunURL(7110),
		"quandong suite: 1 of 1, last in " + outsiderRunURL(outsiderQuandongRun),
		"tarsier suite: 1 of 1, last in " + outsiderRunURL(7108),
		"wallaby suite: 1 of 1, last in " + outsiderRunURL(7109),
	}, []string{"damson suite", "numbat suite"})
	for _, page := range outsiders {
		page.requireNothingOfVaultSoFar(t, "at first", append([]string{"numbat"}, world.vaultMarkers...))
		for view, body := range page.bodies {
			requireTheFixedError(t, page.who+"'s "+view, body)
		}
		requireAllOf(t, page.who+"'s timeline", page.bodies["timeline"], []string{"Plum harvest", "plum jam", "Fig repair", "fig repair",
			"Cherry outage", "Orchard", "kiwi bump", "Sorrel backlog", "Damson crew", "Bullace crew", "Mirabelle notes", "Plum notes", "medlar jelly", `"parent_agent":"Medlar notes"`,
			"loquat link", "rowan jelly", `"created_by":{"kind":"session","id":"` + vaultSession + `"}`, `"updated_by":{"kind":"session","id":"` + vaultSession + `"}`, "#9072", "#9075", "#9077", "#9086", "#9089", "#9090"})
		requireAllOf(t, page.who+"'s measures", page.bodies["measures"], []string{"Cherry outage", "Fig repair"})
		requireChecks(t, page.who+"'s pipeline", page.bodies["pipeline"], measures.SlowestMinResults+3, []string{
			"medlar suite: 1 of 1, last in " + outsiderRunURL(outsiderMedlarRun),
			"plum suite: 1 of 1, last in " + outsiderRunURL(outsiderPlumRun),
			"quandong suite: 1 of 1, last in " + outsiderRunURL(outsiderQuandongRun),
		}, []string{"damson suite"})
	}

	world.fail(t, "record issue.deployed for acme/widgets#9071 on "+world.vault+": the ibis session ended")
	listed.takeUntilError(t, "the ibis session ended")
	world.merge(t, outsiderMerge{number: 9076, ago: 4 * time.Hour, title: "feat: ibex export", delivered: world.vault, head: world.vault, session: vaultSession})
	world.file(t, "VAULT", "Ibex outage", map[string]any{"priority": 0})
	world.entitle(t, "VAULT", vaultSession, "Ibex notes")
	world.failRun(t, outsiderRun{id: 7104, number: 9071, ago: time.Hour, jobs: []string{"ibex suite"}})
	world.hub.PassQuiet(t)
	listed.takeUntil(t, "views with VAULT's P0, merge, new session title and failed run", func(page *outsiderPage) bool {
		return showsP0("Ibex outage")(page) && page.shows("timeline", "ibex export") && page.shows("timeline", "Ibex notes") && page.shows("pipeline", "ibex suite")
	})
	world.file(t, "HUB", "Quince outage", map[string]any{"priority": 0})
	world.failRun(t, outsiderRun{id: 7003, number: 9072, ago: time.Hour, jobs: []string{"quince suite"}})
	world.hub.PassQuiet(t)
	for _, page := range outsiders {
		page.takeWithout(t, append([]string{"ibis", "Ibex", "ibex", "numbat", "runs/7104"}, world.vaultMarkers...), "views with HUB's next P0 and failed run", func(page *outsiderPage) bool {
			return showsP0("Quince outage")(page) && page.shows("pipeline", "quince suite")
		})
	}
}

// TestAnErrorOfAProjectThatStartsWhileAPageIsOpenReachesNoOneOutsideIt: VAULT is private and all three
// pages are open; the listed member's page, which sees every project, has the words of the last error.
// A third member then starts NEST, private at once or public until each page is sent a P0 of HUB's, and
// the last error names one of its issues. No frame of any page has the words of that error, and each
// page is sent that there is an error.
func TestAnErrorOfAProjectThatStartsWhileAPageIsOpenReachesNoOneOutsideIt(t *testing.T) {
	t.Parallel()
	for name, start := range map[string]func(t *testing.T, world *outsiderViewWorld, pages []*outsiderPage){
		"private at once": func(t *testing.T, world *outsiderViewWorld, _ []*outsiderPage) {
			world.checked(t, "NEST's start", func() {
				apitest.AccessWrite(t, world.rig.Database, "start NEST as a private project", func(tx pgx.Tx) error {
					return cmp.Or(world.addNest(t)(tx), world.hideNest(t)(tx))
				})
			})
		},
		"public at first": func(t *testing.T, world *outsiderViewWorld, pages []*outsiderPage) {
			apitest.AccessWrite(t, world.rig.Database, "start NEST", world.addNest(t))
			world.file(t, "HUB", "Greengage outage", map[string]any{"priority": 0})
			world.hub.PassQuiet(t)
			for _, page := range pages {
				page.takeUntil(t, "views read while NEST is public", showsP0("Greengage outage"))
				page.takeWhatWasSent(t)
			}
			world.checked(t, "NEST's change", func() {
				apitest.AccessWrite(t, world.rig.Database, "make NEST private", world.hideNest(t))
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			world := newOutsiderViewWorld(t)
			world.makeVault(t, model.ProjectPrivate)
			listed, outsiders := world.openAll(t)
			world.fail(t, "record issue.deployed for acme/widgets#9071 on "+world.vault+": the ibis session ended")
			listed.takeUntilError(t, "the ibis session ended")
			for _, page := range outsiders {
				page.takeUntil(t, "freshness with VAULT's error", func(page *outsiderPage) bool { return page.frames[""] > 0 })
			}
			for _, page := range append(outsiders, listed) {
				page.takeWhatWasSent(t)
			}

			start(t, world, append(outsiders, listed))
			world.fail(t, "record issue.deployed for acme/widgets#9099 on NEST-1: the dugong session ended")
			world.file(t, "HUB", "Quince outage", map[string]any{"priority": 0})
			world.hub.PassQuiet(t)
			for _, page := range append(outsiders, listed) {
				for _, frame := range page.takeWithout(t, []string{"NEST", "dugong"}, "views with HUB's next P0 and the freshness with NEST's error", func(page *outsiderPage) bool {
					return showsP0("Quince outage")(page) && page.frames[""] > 0
				}) {
					if frame.view == "" {
						requireTheFixedError(t, "a freshness frame to "+page.who+" since NEST's start", frame.sent)
					}
				}
			}
		})
	}
}

// TestADeliveryPageLosesAProjectThatTurnsPrivateWhileItIsOpen: the members and the listed member's
// agent hold the three views while VAULT is public, and all see it. VAULT then turns private to the
// listed member, and no later frame to the two others holds anything of it, a removed row's key
// included: each of the three views is sent whole, without VAULT. That is so where another error of
// VAULT's, a P0 of VAULT's and one of HUB's follow, and where nothing is written and only the clock
// moves on, until a pull request of HUB's leaves the window.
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
				listed.takeUntil(t, "views with VAULT's P0", showsP0("Ibex outage"))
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
				requireAllOf(t, page.who+"'s measures while VAULT is public", page.bodies["measures"], []string{"Axolotl"})
				requireAllOf(t, page.who+"'s pipeline while VAULT is public", page.bodies["pipeline"], world.vaultJobs)
			}
			clear(listed.frames)
			world.turnVault(t, model.ProjectPrivate)
			follows.drive(t, world, listed)
			listed.takeUntil(t, "views once "+name, follows.reached)
			requireAllOf(t, "the listed member's timeline", listed.bodies["timeline"], world.shownToListed)
			for _, page := range outsiders {
				came := map[string]bool{"": true}
				for _, frame := range page.takeWithout(t, append([]string{"Ibex", "ibis"}, world.vaultMarkers...), "views once "+name+" and a pipeline without VAULT", func(page *outsiderPage) bool {
					return follows.reached(page) && !page.shows("pipeline", "echidna")
				}) {
					if !came[frame.view] && !frame.whole {
						t.Errorf("the first %s that %s is sent after VAULT turned private is no snapshot: %.300s", frame.view, page.who, frame.sent)
					}
					came[frame.view] = true
				}
				for view, body := range page.bodies {
					requireNothingOfVault(t, page.who+"'s "+view+" once "+name, body, world.vaultMarkers)
				}
			}
		})
	}
}

// TestAPageThatResumesAfterAProjectTurnedPrivateGetsTheViewWhole: the outsider's page has the timeline of
// a public VAULT and loses its socket. VAULT turns private, and the page comes back with what it holds.
// It gets the timeline whole and without VAULT: a delta would say which of its rows went.
func TestAPageThatResumesAfterAProjectTurnedPrivateGetsTheViewWhole(t *testing.T) {
	t.Parallel()
	world := newOutsiderViewWorld(t)
	world.hearNotices(t)
	subscribe := testserver.DeliverySubscribe("timeline", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, ""))
	client := world.rig.DialBuild(t, "dev", apitest.AsUser(outsideMember))
	client.Send(t, subscribe)
	before := client.Snapshot(t, "timeline")
	requireAllOf(t, "the timeline while VAULT is public", before.Body, world.shownToListed)
	_ = client.Conn.Close()
	world.makeVault(t, model.ProjectPrivate)

	var err error
	if subscribe.Resume, err = json.Marshal(core.DeliveryLiveResume{Seq: before.Seq, Revs: before.Revs}); err != nil {
		t.Fatalf("write the resume: %v", err)
	}
	client = world.rig.DialBuild(t, "dev", apitest.AsUser(outsideMember))
	client.Send(t, subscribe)
	requireNothingOfVault(t, "the answer to the resume", client.Snapshot(t, "timeline").Body, world.vaultMarkers)
}

// TestAReaderWhoJoinsWhileAViewIsMadeWaitsForItsOwnRead: VAULT is private, and the outsider's timeline
// shows HUB's plum jam. While the hub makes the timeline again, an issue of VAULT's links that pull
// request, which marks no view, and a second person who sees as little opens the timeline. The body that
// the hub was making comes from rows of before the link: once from the rows that it kept, as the oldest
// pull request leaves the timeline's week, and once from a read that already has its rows. The first body
// that the second person gets is without plum jam.
func TestAReaderWhoJoinsWhileAViewIsMadeWaitsForItsOwnRead(t *testing.T) {
	t.Parallel()
	for name, made := range map[string]struct {
		holds func(core.DeliveryHubNoteForTest) bool
		drive func(t *testing.T, world *outsiderViewWorld)
		gone  []string
	}{
		"from the rows that it kept": {
			holds: testserver.RecomputeBegin(core.DeliveryCauseExpiryForTest),
			drive: func(t *testing.T, world *outsiderViewWorld) { world.hub.Clock.Advance(11 * time.Minute) },
			gone:  []string{"sloe wine"},
		},
		"from a read that has its rows": {
			holds: testserver.NoteIs("recompute read"),
			drive: func(t *testing.T, world *outsiderViewWorld) {
				world.file(t, "HUB", "Quince outage", map[string]any{"priority": 0})
				world.hub.WaitForEventCursor(t, apitest.EventHead(t, world.rig.Database), "HUB's next P0")
				world.hub.Clock.Advance(core.ViewQuietForTest)
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			world := newOutsiderViewWorld(t)
			pause := pauseNotes(world.hub.Hub)
			world.makeVault(t, model.ProjectPrivate)
			world.hearNotices(t)
			view := testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")
			client := world.rig.DialBuild(t, "dev", apitest.AsUser(outsideMember))
			client.Send(t, testserver.DeliverySubscribe("timeline", view))
			requireAllOf(t, "the outsider's timeline", client.Snapshot(t, "timeline").Body, []string{"plum jam"})
			world.hub.Settle(t)
			world.hub.SettlePastQuiet(t)
			caller := model.BrowserActor(secondOutside)
			viewer, err := access.Resolve(t.Context(), world.rig.Database.Pool, caller)
			if err != nil {
				t.Fatalf("read what the second outsider sees: %v", err)
			}
			caller.Viewer = &viewer

			making := pause.At(made.holds)
			made.drive(t, world)
			making.Wait(t, "of the timeline that is made "+name)
			apitest.SeedExec(t, world.rig.Database, "a link of VAULT's issue", `insert into issue_external_links (issue_key, url, kind)
				values ($1, 'https://github.com/acme/widgets/pull/9072', 'url')`, world.vault)
			second, joining := testserver.NewFakeLiveConn(), testserver.SubscribeFrame("timeline", view)
			joining.Caller, joining.MissesProject = caller, true
			joining.ReaderEpoch = api.ServerSocketAccessForTest(world.rig.Served).Epoch()
			world.hub.Hub.Subscribe(second, joining)
			making.proceed()

			for {
				switch frame := second.Next(t, "the second outsider's first timeline").(type) {
				case core.DeliveryLiveFreshness:
				case core.DeliveryLiveSnapshot:
					requireNothingOfVault(t, "the second outsider's first timeline", frame.Body, slices.Concat([]string{"plum jam", "#9072"}, made.gone, world.vaultMarkers))
					requireAllOf(t, "the second outsider's first timeline", frame.Body, []string{"medlar jelly"})
					return
				default:
					t.Fatalf("frame = %+v, want the timeline whole", frame)
				}
			}
		})
	}
}

// TestAViewThatIsCheckedFirstTellsNoWordsThatAnotherWouldStillSee: the outsiders hold the three views
// while VAULT is public, and VAULT turns private to the listed member while the check of the open
// views stands still, so each view asks what its reader sees at its own next read. A P0 of HUB's has
// the timeline and the measures read, and never the pipeline, which goes on as the reader of before:
// the last error, which names VAULT's issue, comes with neither of the two answers. Where nothing is
// written, and only the clock moves on until a pull request of HUB's leaves the window, the timeline is
// read as today's reader too.
func TestAViewThatIsCheckedFirstTellsNoWordsThatAnotherWouldStillSee(t *testing.T) {
	t.Parallel()
	for name, follows := range map[string]struct {
		drive   func(t *testing.T, world *outsiderViewWorld)
		reached func(page *outsiderPage) bool
		read    []string
		unread  string
	}{
		"a P0 of HUB's follows": {
			drive: func(t *testing.T, world *outsiderViewWorld) {
				world.file(t, "HUB", "Quince outage", map[string]any{"priority": 0})
				world.hub.WaitForEventCursor(t, apitest.EventHead(t, world.rig.Database), "HUB's next P0")
				world.hub.Clock.Advance(core.ViewQuietForTest)
			},
			reached: func(page *outsiderPage) bool { return showsP0("Quince outage")(page) && page.frames[""] >= 2 },
			read:    []string{"timeline", "measures"},
			unread:  "pipeline",
		},
		"only the clock moves on": {
			drive:   func(t *testing.T, world *outsiderViewWorld) { world.hub.Clock.Advance(11 * time.Minute) },
			reached: func(page *outsiderPage) bool { return !page.shows("timeline", "sloe wine") },
			read:    []string{"timeline"},
		},
	} {
		t.Run(name, func(t *testing.T) {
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
			follows.drive(t, world)
			for _, page := range outsiders {
				page.takeWithout(t, world.vaultMarkers, "views once "+name, follows.reached)
				for _, view := range follows.read {
					requireNothingOfVault(t, page.who+"'s "+view+" once "+name, page.bodies[view], world.vaultMarkers)
				}
				if sent := page.frames[follows.unread]; follows.unread != "" && sent != 0 {
					t.Errorf("%s was sent the %s %d times, want the case of a view that nothing read again", page.who, follows.unread, sent)
				}
			}
		})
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
// pull request that VAULT-1 held is HUB's, and two others no longer name it, in the title and in the
// branch. The rows still say so, and the first timeline names none of them.
func TestAPullRequestThatMovesBeforeItIsJudgedStaysOut(t *testing.T) {
	t.Parallel()
	gate := storetest.NewStatementGate()
	world := newOutsiderViewWorldOn(t, apitest.TracePublicSocketStore(t, storetest.Open(t), gate))
	world.makeVault(t, model.ProjectPrivate)
	world.hearNotices(t)
	moved := make(chan error, 1)
	gate.Arm(func(query pgx.TraceQueryStartData) bool {
		return strings.Contains(query.SQL, "split_part(substring(lower(link.url)")
	},
		func(ctx context.Context, _ *pgx.Conn) {
			var deliveries, heads int
			err := world.rig.Database.Pool.QueryRow(ctx, `
				with delivered as (
					update delivery_pull_requests set issue_key = $1, title = replace(title, $2, 'it'), attribution_branch_keys = array_remove(attribution_branch_keys, $2)
					where number in (9071, 9080, 9081) returning number
				), headed as (
					update pull_request_heads set issue_key = $1, title = replace(title, $2, 'it'), head_ref = replace(head_ref, $2, 'it')
					where number in (9071, 9080, 9081) returning number
				)
				select (select count(*) from delivered), (select count(*) from headed)`, world.plum, world.vault).Scan(&deliveries, &heads)
			if err == nil && (deliveries != 3 || heads != 3) {
				err = fmt.Errorf("%d deliveries and %d stored heads moved, want 3 of each", deliveries, heads)
			}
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
	requireNothingOfVault(t, "the first timeline", page.bodies["timeline"], world.vaultMarkers)
	requireAllOf(t, "the first timeline", page.bodies["timeline"], []string{"plum jam"})
}

// TestPeopleWhoSeeTheSameShareADeliveryView: VAULT is private, and the outsider holds the three views.
// A second person who sees as little then opens them and gets the same bytes, but for the clock's
// times. The hub keeps no view of their own for them, and reads views three times for them at most.
func TestPeopleWhoSeeTheSameShareADeliveryView(t *testing.T) {
	t.Parallel()
	world := newOutsiderViewWorld(t)
	world.makeVault(t, model.ProjectPrivate)
	_, outsiders := world.openAll(t)
	world.hub.SettlePastQuiet(t)
	mark, views := world.hub.Mark(), world.views()
	second := world.open(t, "the second outsider", apitest.AsUser(secondOutside))
	if now := world.views(); now != views {
		t.Errorf("the hub keeps %d views once a second person who sees the same opened three, want the %d of before", now, views)
	}
	if reads := world.hub.Count(mark, testserver.NoteIs("recompute begin")); reads > len(outsiderViews) {
		t.Errorf("the hub read views %d times for a second person who sees the same, want %d at most", reads, len(outsiderViews))
	}
	for view, body := range second.bodies {
		if got, want := withoutClock(body), withoutClock(outsiders[0].bodies[view]); got != want {
			t.Errorf("the second outsider's %s is\n%s\nwant the outsider's\n%s", view, got, want)
		}
	}
}

// TestAPersonWhoJoinsADeliveryViewFindsNothingHiddenSinceItsLastRead: VAULT is private, and two members
// outside it hold the three views. One of them is put on its list, and their open page gets all of it.
// The other's views show a pull request that no issue names, and its run. An issue of VAULT's then
// links that pull request, which has nobody's view of HUB alone read again, and a newcomer who sees
// what the outsider sees opens the three views: they hold neither the pull request nor its run. Another
// issue of VAULT's links a pull request of HUB's, and the second member is taken off the list: no frame
// that their page is sent until each of the three views came again holds anything of VAULT or of the
// two pull requests. The listed member still finds both.
func TestAPersonWhoJoinsADeliveryViewFindsNothingHiddenSinceItsLastRead(t *testing.T) {
	t.Parallel()
	world := newOutsiderViewWorld(t)
	world.failRun(t, outsiderRun{id: 7201, number: 9077, ago: 2 * time.Hour, jobs: []string{"kiwi suite"}})
	world.makeVault(t, model.ProjectPrivate)
	readsOfHUBAlone := func(since int) int {
		return world.hub.Count(since, func(note core.DeliveryHubNoteForTest) bool {
			view := core.DeliveryHubNoteViewForTest(&note)
			return testserver.NoteIs("recompute begin")(note) && strings.Contains(view, "\x00") && !strings.Contains(view, "VAULT")
		})
	}
	mark := world.hub.Mark()
	_, outsiders := world.openAll(t)
	if reads := readsOfHUBAlone(mark); reads < len(outsiderViews) {
		t.Fatalf("the hub read %d views of HUB alone for the outsider, want each of the %d", reads, len(outsiderViews))
	}
	member := world.open(t, "the second member", apitest.AsUser(secondOutside))
	member.takeFirstVerdicts(t)
	world.checked(t, "the second member's place on VAULT's list", func() { world.listForVault(t, secondOutside) })
	member.takeUntil(t, "views with VAULT", func(page *outsiderPage) bool {
		return page.shows("timeline", "narwhal") && page.shows("measures", "Axolotl") && page.shows("pipeline", "echidna")
	})
	requireAllOf(t, "the second member's timeline once VAULT's list names them", member.bodies["timeline"], world.shownToListed)
	requireAllOf(t, "the outsider's timeline before VAULT links the pull requests", outsiders[0].bodies["timeline"], []string{"kiwi bump", "#9077", "rowan jelly", "#9090"})
	requireAllOf(t, "the outsider's pipeline before VAULT links the pull requests", outsiders[0].bodies["pipeline"], []string{"kiwi suite", "runs/7201"})

	world.hub.SettlePastQuiet(t)
	mark = world.hub.Mark()
	world.linkFromVault(t, "Kinglet ledger", 9077)
	if reads := readsOfHUBAlone(mark); reads != 0 {
		t.Errorf("the hub read %d views of HUB alone after VAULT's link, want the case of views that nothing read again", reads)
	}
	joined := world.open(t, "the newcomer", apitest.AsUser(newcomer))
	joined.takeFirstVerdicts(t)
	hidden := append([]string{"Kinglet", "kiwi", "#9077", "runs/7201"}, world.vaultMarkers...)
	joined.requireNothingOfVaultSoFar(t, "after VAULT's link", hidden)
	requireAllOf(t, "the newcomer's timeline", joined.bodies["timeline"], []string{"plum jam", "rowan jelly"})

	world.linkFromVault(t, "Lapwing ledger", 9090)
	member.takeWhatWasSent(t)
	world.dropFromVault(t, secondOutside)
	member.takeWithout(t, append([]string{"Lapwing", "rowan", "#9090"}, hidden...), "views without VAULT", cameEach)
	requireAllOf(t, "the listed member's timeline", world.openListed(t).bodies["timeline"], []string{"kiwi bump", "rowan jelly"})
}

// TestARunningReadOfAProjectThatTurnsPrivateReachesNoOneOutsideIt: the outsiders share the three views with the listed
// member while nothing is private. A P0 and a merge of VAULT owe each view a read; the hub makes the three beside one
// another, and all of them have their rows when VAULT turns private and one of its deliveries fails. The check that
// VAULT's change owes every reader waits until they ended, so only the one that each read makes for itself, or the
// one that the failure makes, stands between VAULT and the outsiders, whichever read ends first.
func TestARunningReadOfAProjectThatTurnsPrivateReachesNoOneOutsideIt(t *testing.T) {
	t.Parallel()
	const failure = "the ibis session ended"
	timeline, measures, pipeline := core.DeliveryLiveTimelineForTest, core.DeliveryLiveMeasuresForTest, core.DeliveryLivePipelineForTest
	for name, row := range map[string]struct {
		order       []string
		failedFirst bool
	}{
		"the timeline first":            {order: []string{timeline, measures, pipeline}},
		"the measures first":            {order: []string{measures, pipeline, timeline}},
		"the pipeline first":            {order: []string{pipeline, timeline, measures}},
		"the failure before every read": {order: []string{timeline, measures, pipeline}, failedFirst: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			world := newOutsiderViewWorld(t)
			pauses := map[string]*notePause{}
			for _, kind := range row.order {
				pauses[kind] = pauseNotes(world.hub.Hub)
			}
			checks := pauseNotes(world.hub.Hub)
			listed, outsiders := world.openAll(t)
			world.hub.SettlePastQuiet(t)
			listed.takeWhatWasSent(t)
			for _, page := range outsiders {
				page.takeWhatWasSent(t)
				page.taken = nil
			}

			world.merge(t, outsiderMerge{number: 9101, ago: time.Minute, title: "feat: ibex export", delivered: world.vault})
			world.file(t, "VAULT", "Ibex outage", map[string]any{"priority": 0})
			reads := map[string]*pausePoint{}
			for _, kind := range row.order {
				reads[kind] = pauses[kind].At(func(note core.DeliveryHubNoteForTest) bool {
					return core.DeliveryHubNoteWhatForTest(&note) == "recompute read" && strings.HasPrefix(core.DeliveryHubNoteViewForTest(&note), kind+"|")
				})
			}
			world.hub.PassQuiet(t)
			views := map[string]string{}
			for _, kind := range row.order {
				note := reads[kind].Wait(t, "of the "+kind+"'s read, beside the others")
				views[kind] = core.DeliveryHubNoteViewForTest(&note)
			}
			check := checks.At(testserver.NoteIs("access check begin"))
			world.makeVault(t, model.ProjectPrivate)
			check.Wait(t, "of the check that VAULT's change owes")
			fail := func() {
				world.fail(t, "record issue.deployed for acme/widgets#9101 on "+world.vault+": "+failure)
				listed.takeUntilError(t, failure)
			}
			if row.failedFirst {
				fail()
			}
			for _, kind := range row.order {
				mark := world.hub.Mark()
				reads[kind].proceed()
				world.hub.WaitFor(t, mark, "the end of the "+kind+"'s read", func(note core.DeliveryHubNoteForTest) bool {
					return core.DeliveryHubNoteWhatForTest(&note) == "recompute end" && core.DeliveryHubNoteViewForTest(&note) == views[kind]
				})
			}
			if !row.failedFirst {
				fail()
			}
			listed.takeUntil(t, "views with VAULT's P0", showsP0("Ibex outage"))
			check.proceed()
			world.hub.SettlePastQuiet(t)
			markers := append([]string{"Ibex", "ibex", "#9101", failure}, world.vaultMarkers...)
			for _, page := range outsiders {
				page.takeWithout(t, markers, "views without VAULT", cameEach)
				page.takeWhatWasSent(t)
				page.requireNothingOfVaultSoFar(t, "since VAULT turned private", markers)
			}
		})
	}
}

// TestAReaderWhoLeavesAPrivateProjectWhileACheckMovesThemIsSentNothingOfIt: VAULT is private and the listed member's
// three views are made. The outsider comes onto VAULT's list, and the check that this owes has read what they see now
// when they are taken off it again. That check then moves them into the listed member's views, and none of the bodies
// kept there reaches them.
func TestAReaderWhoLeavesAPrivateProjectWhileACheckMovesThemIsSentNothingOfIt(t *testing.T) {
	t.Parallel()
	world := newOutsiderViewWorld(t)
	pause := pauseNotes(world.hub.Hub)
	world.makeVault(t, model.ProjectPrivate)
	_, outsiders := world.openAll(t)
	world.hub.SettlePastQuiet(t)
	outsider := outsiders[0]
	outsider.takeWhatWasSent(t)

	check := pause.At(testserver.NoteIs("readers read"))
	world.listForVault(t, outsideMember)
	check.Wait(t, "of the check that the outsider's place on VAULT's list owes")
	epoch := api.ServerSocketAccessForTest(world.rig.Served).Epoch()
	apitest.AccessWrite(t, world.rig.Database, "take the outsider off VAULT's list", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, world.hub.Deps.Events, "VAULT", access.PrincipalPerson, outsideMember, model.Actor{Kind: "user", ID: listedMember})
		return err
	})
	testwait.Receive(t, "the access notice to invalidate the socket epoch", epoch)
	check.proceed()
	outsider.takeWithout(t, world.vaultMarkers, "views after they left VAULT's list", cameEach)
}

// TestASessionFindsItselfInItsOwnDeliveryViewsAndNoOtherReaderDoes: VAULT is private, and one of its
// sessions, which works in HUB too, opens the three views with a token for HUB alone. It finds its own
// title and the groups that hold it or that it wrote to, and nothing else of VAULT. Another session of
// the same person, the outsider and the listed member's agent open the views after it, and none of them
// is sent what the first one's views say of itself.
func TestASessionFindsItselfInItsOwnDeliveryViewsAndNoOtherReaderDoes(t *testing.T) {
	t.Parallel()
	world := newOutsiderViewWorld(t)
	world.makeVault(t, model.ProjectPrivate)
	world.hearNotices(t)
	itself := world.openSession(t, vaultSession, "Okapi notes")
	world.hub.Settle(t)
	world.hub.SettlePastQuiet(t)
	requireAllOf(t, itself.who+"'s timeline", itself.bodies["timeline"], append([]string{"Plum harvest"}, vaultSessionWords...))
	ofVault := slices.DeleteFunc(slices.Clone(world.vaultMarkers), func(marker string) bool {
		return marker == "VAULT" || slices.Contains(vaultSessionWords, marker)
	})
	for view, body := range itself.bodies {
		requireNothingOfVault(t, itself.who+"'s "+view, body, append([]string{"VAULT-", "VAULT/"}, ofVault...))
	}
	others := append(world.openOutsiders(t), world.openSession(t, hubSession, "Plum notes"))
	others[len(others)-1].takeFirstVerdicts(t)
	for _, page := range others {
		requireAllOf(t, page.who+"'s timeline", page.bodies["timeline"], []string{"Plum harvest", "Damson crew"})
		page.requireNothingOfVaultSoFar(t, "after the session of the Okapi notes", world.vaultMarkers)
	}
}
