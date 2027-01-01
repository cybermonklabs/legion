//go:build testhooks

package delivery_test

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/attributiontext"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	apiaccess "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery/deliverytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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

	noCredentialCheckInTheTest = 48 * time.Hour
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
		BrokerTokens: apitest.StubBrokerTokens(t, broker), CredentialCheck: noCredentialCheckInTheTest}, nil)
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
	apitest.SeedExec(t, database, "a stored head under another spelling of its repository", `update pull_request_heads set repo = 'Acme/Widgets' where number = 9081`)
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
		{id: 7105, commitOf: 9072, branch: "legion/" + strings.ToLower(world.vault) + "-export", ago: 2 * time.Hour, jobs: []string{"jerboa suite"}},
		{id: 7106, number: 9098, branch: "legion/" + world.vault + "-import", ago: 2 * time.Hour, jobs: []string{"degu suite"}},
		{id: 7107, commitOf: 9997, branch: "legion/wombat-import", ago: 2 * time.Hour, jobs: []string{"jackal suite"}},
		{id: 7108, commitOf: 9081, branch: "legion/medlar-jelly", ago: 2 * time.Hour, jobs: []string{"tarsier suite"}},
		{id: 7110, commitOf: 9072, branch: "legion/wombat-import", ago: 2 * time.Hour, jobs: []string{"potto suite"}},
		{id: 7109, number: 9996, branch: "scratch-import", ago: 2 * time.Hour, jobs: []string{"wallaby suite"}},
	} {
		world.failRun(t, run)
	}
	world.fail(t, "record issue.deployed for acme/widgets#9071 on "+world.vault+": no such session")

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
	testserver.AppendHubEvent(t, world.hub, core.OwnerEventForTest(issuekit.ProjectOwnerForTest(project), "user_state.updated",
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

func (world *outsiderViewWorld) loseFetch(t *testing.T, number int) {
	t.Helper()
	if err := delivery.MarkPullRequestUnfetchable(t.Context(), world.rig.Database.Pool, "acme/widgets", number, "the pull request is gone"); err != nil {
		t.Fatalf("mark pull request %d unfetchable: %v", number, err)
	}
	world.hub.PassQuiet(t)
}

func (world *outsiderViewWorld) fail(t *testing.T, message string) {
	t.Helper()
	apitest.SeedExec(t, world.rig.Database, "the last error and event of the deliveries", `update delivery_settings set last_error = $1, last_event_at = now()`, message)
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
	return world.openViews(t, who, as, map[string]core.DeliveryLiveView{
		"timeline": testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, ""),
		"measures": testserver.PresetView(core.DeliveryLiveMeasuresForTest, 7, ""),
		"pipeline": testserver.LivePipelineView(nil),
	})
}

func (world *outsiderViewWorld) openViews(t *testing.T, who string, as http.Header, views map[string]core.DeliveryLiveView) *outsiderPage {
	t.Helper()
	page := &outsiderPage{who: who, client: world.rig.DialBuild(t, "dev", as), bodies: map[string]json.RawMessage{}, frames: map[string]int{}}
	for _, view := range slices.Backward(slices.Sorted(maps.Keys(views))) {
		page.client.Send(t, testserver.DeliverySubscribe(view, views[view]))
	}
	for len(page.bodies) < len(views) {
		page.take(t, who+"'s first snapshot of each view")
	}
	return page
}

func (page *outsiderPage) leave(t *testing.T, view string) {
	t.Helper()
	page.client.Send(t, apiaccess.LiveUnsubscribe{Type: "unsubscribe", Sub: view})
}

func (world *outsiderViewWorld) openListed(t *testing.T) *outsiderPage {
	t.Helper()
	return world.open(t, "the listed member", apitest.AsUser(listedMember))
}

func (world *outsiderViewWorld) openSession(t *testing.T, session, title string) *outsiderPage {
	t.Helper()
	return world.openWithToken(t, "the session of the "+title, session, apitest.LiveNamedToken)
}

func (world *outsiderViewWorld) openWithToken(t *testing.T, who, session string, form func(jkt string) ciphertoken.Introspection) *outsiderPage {
	t.Helper()
	caller := testserver.NewBrokerCaller(t)
	answer := form(caller.Jkt)
	answer.Session, answer.Person, answer.Projects = session, listedMember, []string{"HUB"}
	token := "the-token-of-" + session + "-" + caller.Jkt
	world.broker.Says(token, answer)
	return world.open(t, who, apitest.PresentedHeaders(caller.Presenting(t, http.MethodGet, "/ws/live", token, nil)))
}

func (world *outsiderViewWorld) openOutsiders(t *testing.T) []*outsiderPage {
	t.Helper()
	pages := []*outsiderPage{
		world.open(t, "the outsider", apitest.AsUser(outsideMember)),
		world.openWithToken(t, "the listed member's agent", apitest.BrokerTestSession, apitest.PersonScopedTokenAnswer),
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

func (page *outsiderPage) takeUntilUnfetchable(t *testing.T, want int) {
	t.Helper()
	for {
		frame := page.take(t, fmt.Sprintf("%s's freshness with %d unfetchable pull requests", page.who, want))
		if frame.view == "" && unfetchableIn(t, frame.sent) == want {
			return
		}
	}
}

func unfetchableIn(t *testing.T, sent []byte) int {
	t.Helper()
	var shown struct {
		Freshness delivery.DeliveryFreshnessView
	}
	if err := json.Unmarshal(sent, &shown); err != nil {
		t.Fatalf("read the freshness of %s: %v", sent, err)
	}
	return shown.Freshness.UnfetchableCount
}

func positionIn(t *testing.T, sent []byte) (seq string, changedAt *time.Time) {
	t.Helper()
	var shown struct {
		Seq       string     `json:"seq"`
		ChangedAt *time.Time `json:"changed_at"`
	}
	if err := json.Unmarshal(sent, &shown); err != nil {
		t.Fatalf("read the position of %s: %v", sent, err)
	}
	return shown.Seq, shown.ChangedAt
}

func (page *outsiderPage) takeFirstVerdicts(t *testing.T) {
	t.Helper()
	page.takeUntil(t, "the freshness of each view it opened", func(page *outsiderPage) bool {
		return page.frames[""] >= len(outsiderViews)
	})
	clear(page.frames)
}

func (page *outsiderPage) takeWhatWasSent(t *testing.T) (came map[string]int) {
	t.Helper()
	page.client.Send(t, testserver.DeliverySubscribe("fence", core.DeliveryLiveView{Kind: "a view that no socket serves"}))
	for refused := (*dispatchwire.LiveError)(nil); refused == nil; {
		_, refused = page.next(t, "the refusal behind the frames that "+page.who+" was sent so far")
	}
	came = maps.Clone(page.frames)
	clear(page.frames)
	return came
}

func (page *outsiderPage) shows(view, words string) bool {
	return strings.Contains(string(page.bodies[view]), words)
}

func cameEach(page *outsiderPage) bool {
	return page.frames["timeline"] > 0 && page.frames["measures"] > 0 && page.frames["pipeline"] > 0
}

func withoutTheLeavingPull(page *outsiderPage) bool {
	return !page.shows("timeline", "sloe wine") && page.frames["measures"] > 0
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
			LastEventAt *time.Time `json:"last_event_at"`
			LastError   string     `json:"last_error"`
		} `json:"freshness"`
	}
	if err := json.Unmarshal(body, &view); err != nil || view.Freshness.LastError != "The last delivery reconcile failed." {
		t.Errorf("%s gives the last error as %q (%v), want the fixed sentence that there is one", what, view.Freshness.LastError, err)
	}
	if view.Freshness.LastEventAt != nil {
		t.Errorf("%s gives the last event's time %s, want none", what, view.Freshness.LastEventAt)
	}
}
