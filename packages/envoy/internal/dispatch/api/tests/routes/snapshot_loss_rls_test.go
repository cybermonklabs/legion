//go:build testhooks

package routes_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var wholeUUID = regexp.MustCompile(`([0-9a-f]{8})-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

func TestEveryV1ReadGoesByTheGrantsOfItsSnapshot(t *testing.T) {
	t.Parallel()
	loseAProjectBeforeTheSnapshot(t, false, apitest.HiddenAncestorsProject, 0, 2)
}

func TestEveryV1ReadGoesByTheGrantsOfItsSnapshotPart2(t *testing.T) {
	t.Parallel()
	loseAProjectBeforeTheSnapshot(t, false, apitest.HiddenAncestorsProject, 1, 2)
}

func TestEveryV2ReadGoesByTheGrantsOfItsSnapshot(t *testing.T) {
	t.Parallel()
	loseAProjectBeforeTheSnapshot(t, true, apitest.HiddenAncestorsProject, 0, 1)
}

func TestEveryV1ReadOfALostProjectGoesByTheGrantsOfItsSnapshot(t *testing.T) {
	t.Parallel()
	loseAProjectBeforeTheSnapshot(t, false, apitest.DriveProject, 0, 1)
}

func TestEveryV2ReadOfALostProjectGoesByTheGrantsOfItsSnapshot(t *testing.T) {
	t.Parallel()
	loseAProjectBeforeTheSnapshot(t, true, apitest.DriveProject, 0, 1)
}

func keptListLinks(t *testing.T, database *store.Store, answer *httptest.ResponseRecorder) []string {
	t.Helper()
	links := slices.Clone(answer.Header()["Link"])
	for index, link := range links {
		if !strings.Contains(link, "page_token=") {
			continue
		}
		_, token := apitest.NextLinkOf(t, answer)
		list := apitest.ReadStoredContinuation(t, database, token.ID)
		links[index] = strings.Replace(link, token.Encode(),
			fmt.Sprintf("place %d of %d in %v: %v", token.Place, list.Total, list.Projects, list.KeptKeys()), 1)
	}
	return links
}

func loseAProjectBeforeTheSnapshot(t *testing.T, v2 bool, lost string, part, parts int) {
	world := testserver.NewWorldBelowAnotherProject(t)
	hook := &testserver.AfterTheViewerRead{}
	server := testserver.NewAllPublicPairOn(t, world.Rig.Deps, storetest.TracedStore(t, world.Raw, hook)).Request
	apitest.SeedExec(t, world.Raw, "admit the lost project's holder", `insert into people (email, member_kind) values ($1, 'full')`, apitest.EveryProjectsHolder)
	var owner *string
	if err := world.Raw.Pool.QueryRow(t.Context(), `select owner from projects where key = $1`, lost).Scan(&owner); err != nil {
		t.Fatalf("read who holds %s: %v", lost, err)
	}
	give := func(owner *string, visibility string) error {
		_, err := world.Raw.Pool.Exec(t.Context(), `update projects set owner = $2, visibility = $3 where key = $1`, lost, owner, visibility)
		return err
	}
	lose := func() error { return give(new(apitest.EveryProjectsHolder), model.ProjectPrivate) }
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("change who sees %s: %v", lost, err)
		}
	}
	var lossFailed error
	hook.Act = func() { lossFailed = lose() }

	drives := maps.Clone(testserver.ReadRowDrives)
	maps.Copy(drives, apitest.GetWriteDrives)
	senders := []apitest.DriveSend{world.BrokerSend("a session's token", world.Writer), testserver.PersonalSend("a person's token", world.PersonalWriter)}
	at, snapshots, unread := 0, 0, map[string]bool{}
	for _, route := range api.ServerRoutesForTest(server.Served) {
		name := route.Method + " " + route.Pattern
		if route.Method != http.MethodGet || strings.HasPrefix(route.Pattern, "/api/v2/") != v2 {
			continue
		}
		at++
		if at%parts != part {
			continue
		}
		drive, driven := drives[name]
		if !driven {
			t.Errorf("%s has no drive, so nothing takes a project from its caller", name)
			continue
		}
		for _, sender := range senders {
			whole := world.Fill(t, drive.Target)
			path, query, _ := strings.Cut(whole, "?")
			targets := []string{whole}
			if short := wholeUUID.ReplaceAllString(path, "$1"); short != path {
				targets = append(targets, strings.TrimSuffix(short+"?"+query, "?"))
			}
			for _, target := range targets {
				send := func() *httptest.ResponseRecorder {
					response := server.Serve(t, sender.Request(t, target))
					server.AwaitWork(t)
					return response
				}
				must(lose())
				without := send()
				must(give(owner, model.ProjectPublic))

				hook.Ran.Store(false)
				before := hook.Snapshots.Load()
				hook.Armed.Store(true)
				answer := send()
				hook.Armed.Store(false)
				opened := hook.Snapshots.Load() - before
				must(lossFailed)
				must(give(owner, model.ProjectPublic))
				if !hook.Ran.Load() {
					unread[name] = true
					continue
				}
				if opened == 0 {
					continue
				}
				snapshots++
				if difference := apitest.AllPublicDifference(answer, without, drive.Volatile); difference != "" {
					t.Errorf("%s of %s by %s, which lost %s between its gates and its snapshot, does not answer as without it:\n%s", name, target, sender.Who, lost, difference)
				}
				if got, want := keptListLinks(t, world.Raw, answer), keptListLinks(t, world.Raw, without); !slices.Equal(got, want) {
					t.Errorf("%s of %s by %s, which lost %s between its gates and its snapshot, answers the header Link %q, and %q as without it", name, target, sender.Who, lost, got, want)
				}
			}
		}
	}
	if snapshots == 0 {
		t.Error("no read opened a snapshot, so the sweep proves nothing")
	}
	t.Logf("%d answers from a snapshot after the loss; reads that resolve no grants: %v", snapshots, slices.Sorted(maps.Keys(unread)))
}

func TestIssueListsStartAgainWithTheGrantsOfTheirSnapshot(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	apitest.SeedIssueWriteProjects(t, database)
	hook := &testserver.AfterTheViewerRead{}
	mounted := testserver.NewRLSServer(t, database, true, testserver.TestServerOptions{Tracer: hook})
	apitest.CreateTestPriority(t, mounted.Handler, map[string]any{"id": "harbour", "title": "The harbour"}, "alice")
	create := func(project, title string, more map[string]any) model.Issue {
		body := map[string]any{"project": project, "title": title, "force": true}
		maps.Copy(body, more)
		return apitest.CreateAdvancingIssue(t, mounted.Handler, body, "alice")
	}
	parent := create("PRIV", "Amber bridge above", map[string]any{"priority": 1, "advances": []string{"harbour"}})
	blocker := create("PRIV", "Violet harbor before", nil)
	child := create("PUB", "Quartz lantern below", map[string]any{"parent": parent.Key, "blocked_by": []string{blocker.Key}})
	var beforeAll int64
	if err := database.Pool.QueryRow(t.Context(), `select max(id) from events`).Scan(&beforeAll); err != nil {
		t.Fatal(err)
	}
	retitle := func(key, title string) {
		t.Helper()
		apitest.RequireTaken(t, "retitle "+key, testserver.IssueWriteRequest(t, mounted, "alice", http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"title": title}), http.StatusOK)
	}
	retitle(parent.Key, "Amber bridge above, retitled")
	retitle(child.Key, "Quartz lantern below, retitled")

	hook.Act = func() {
		if _, err := database.Pool.Exec(t.Context(), `update projects set owner = 'alice', visibility = 'private' where key = 'PRIV'`); err != nil {
			t.Error(err)
		}
	}
	afterTheLoss := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		apitest.SeedExec(t, database, "make PRIV public again", `update projects set visibility = 'public' where key = 'PRIV'`)
		hook.Ran.Store(false)
		hook.Armed.Store(true)
		response := testserver.IssueWriteRequest(t, mounted, "bob", http.MethodGet, path, nil)
		apitest.RequireTaken(t, path, response, http.StatusOK)
		if !hook.Ran.Load() {
			t.Fatalf("%s read no grants, so PRIV was not lost during it", path)
		}
		if strings.Contains(response.Body.String(), "PRIV-") {
			t.Errorf("%s names an issue of PRIV: %s", path, response.Body)
		}
		return response
	}
	requireChild := func(path string, rows []displaymodel.IssueSummary, total int) {
		t.Helper()
		if len(rows) != 1 || total != 1 || rows[0].Key != child.Key || rows[0].ResolvedPriority == nil || *rows[0].ResolvedPriority != 1 {
			t.Errorf("%s answers %s and a total of %d, want %s alone with the priority 1 it inherits", path, apitest.JsonOf(rows), total, child.Key)
		}
	}
	for _, path := range []string{"/api/v1/issues?project=PUB", "/api/v1/issues", "/api/v1/issues?priority=1"} {
		rows := apitest.DecodeBody[[]displaymodel.IssueSummary](t, afterTheLoss(path))
		requireChild(path, rows, len(rows))
		paged := path + "&limit=20"
		if !strings.Contains(path, "?") {
			paged = path + "?limit=20"
		}
		listed := apitest.DecodeBody[displaymodel.IssueSummaryPage](t, afterTheLoss(paged))
		requireChild(paged, listed.Issues, listed.Total)
	}
	for _, path := range []string{
		"/api/v2/issues", "/api/v2/issues?project=PUB", "/api/v2/issues?roots=true", "/api/v2/issues?priority=1", "/api/v2/issues?advances=none",
		"/api/v2/issues?key=" + child.Key, "/api/v2/projects/PUB/issues",
	} {
		listed := apitest.DecodeBody[core.PageForTest[displaymodel.IssueSummary]](t, afterTheLoss(path))
		requireChild(path, listed.Items, listed.Total)
	}
	if listed := apitest.DecodeBody[core.PageForTest[displaymodel.IssueSummary]](t, afterTheLoss("/api/v2/issues?advances=harbour")); len(listed.Items) != 0 || listed.Total != 0 {
		t.Errorf("advances=harbour finds %s and a total of %d by an entry that only the hidden parent states", apitest.JsonOf(listed.Items), listed.Total)
	}
	changed := "/api/v2/issues?changed_after=" + strconv.FormatInt(beforeAll, 10)
	later := apitest.DecodeBody[core.PageForTest[displaymodel.IssueSummary]](t, afterTheLoss(changed)).Items
	if len(later) != 1 || later[0].Key != child.Key {
		t.Errorf("%s answers %s, want the change of %s, which stands behind one that the caller lost", changed, apitest.JsonOf(later), child.Key)
	}
	apitest.SeedExec(t, database, "make PRIV public again", `update projects set visibility = 'public' where key = 'PRIV'`)
	hook.Ran.Store(false)
	hook.Armed.Store(true)
	if gone := testserver.IssueWriteRequest(t, mounted, "bob", http.MethodGet, "/api/v2/projects/PRIV/issues", nil); gone.Code != http.StatusNotFound || !hook.Ran.Load() {
		t.Errorf("the list of a project lost during its read answers %d %s, want 404", gone.Code, apitest.CutBody(gone.Body.String()))
	}
}

func TestAnUnchangedSetOfRoleHoldersGoesByTheGrantsOfItsSnapshot(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	apitest.SeedIssueWriteProjects(t, database)
	apitest.SeedIssueWriteRow(t, database, "PRIV-1", "", "triage", "A", nil)
	hook := &testserver.AfterTheViewerRead{}
	mounted := testserver.NewRLSServer(t, database, true, testserver.TestServerOptions{Tracer: hook})
	put := func() *httptest.ResponseRecorder {
		t.Helper()
		return apitest.BearerRequest(t, mounted.Handler, http.MethodPut, "/api/v2/issues/PRIV-1/role-holder-set", map[string]any{
			"holders": []map[string]any{{"role": "architect", "session": "session-0123456789abcdef"}}, "actor": apitest.DaemonSessionOf("PRIV"),
		})
	}
	apitest.RequireTaken(t, "record the holder", put(), http.StatusOK)
	apitest.RequireTaken(t, "record it again", put(), http.StatusOK)
	hook.Act = func() {
		if _, err := database.Pool.Exec(t.Context(), `update projects set owner = 'alice', visibility = 'private' where key = 'PRIV'`); err != nil {
			t.Error(err)
		}
	}
	hook.Armed.Store(true)
	lost := put()
	if code, _ := testserver.RefusalOf(t, lost); !hook.Ran.Load() || lost.Code != http.StatusNotFound || code != "ISSUE_NOT_FOUND" {
		t.Errorf("the same set once its project is lost (%t): %d %s, want 404 ISSUE_NOT_FOUND", hook.Ran.Load(), lost.Code, lost.Body)
	}
}

type beforeTheSnapshot struct {
	armed atomic.Bool
	act   func()
}

func (h *beforeTheSnapshot) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if _, carried := ctx.Value(core.RequestViewerKeyForTest{}).(*core.LazyViewerForTest); carried &&
		strings.HasPrefix(data.SQL, "begin isolation level repeatable read") && h.armed.CompareAndSwap(true, false) {
		h.act()
	}
	return ctx
}

func (*beforeTheSnapshot) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestAnotherProjectsHoldShowsNoRoleHoldersOfALostIssue(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	apitest.SeedIssueWriteProjects(t, database)
	apitest.SeedIssueWriteRow(t, database, "PRIV-1", "", "triage", "A", nil)
	apitest.SeedIssueWriteRow(t, database, "PUB-1", "", "triage", "B", nil)
	hook := &beforeTheSnapshot{}
	tour := testserver.NewListedTour(t, database, true, hook)
	apitest.MakeProjectPrivateTo(t, database, api.ServerDepsForTest(tour.Served).Events, "PRIV", "bob")
	caller := testserver.NewBrokerCaller(t)
	tour.BrokerSays("the-listed-daemon", testserver.LiveDaemonTokenOf(caller.Jkt, "PRIV"))
	daemon := testserver.TourCaller{Token: "the-listed-daemon", Broker: caller}
	const held, other = "session-0123456789abcdef", "session-fedcba9876543210"
	put := func(issue, shape, session string) *httptest.ResponseRecorder {
		t.Helper()
		return testserver.PeopleRequest(t, tour, http.MethodPut, "/api/v2/issues/"+issue+shape, daemon, map[string]any{
			"holders": []map[string]any{{"role": "architect", "session": session}}, "actor": apitest.DaemonSessionOf("PRIV"),
		})
	}
	stored := func() string {
		t.Helper()
		var rows string
		if err := database.Pool.QueryRow(t.Context(), `select jsonb_build_array(
			(select jsonb_agg(jsonb_build_array(h, h.xmin::text) order by h.issue_key, h.role, h.session) from issue_role_session_holders h),
			(select jsonb_agg(jsonb_build_array(h, h.xmin::text) order by h.issue_key, h.role) from issue_role_holders h),
			(select count(*) from events))::text`).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	hook.act = func() {
		if _, err := database.Pool.Exec(t.Context(), `update projects set owner = 'bob', visibility = 'private' where key = 'PUB'`); err != nil {
			t.Error(err)
		}
	}
	for _, shape := range []string{"/role-holder-set", "/role-holder-session-set"} {
		for _, issue := range []string{"PRIV-1", "PUB-1"} {
			apitest.RequireTaken(t, "record the holder of "+issue, put(issue, shape, held), http.StatusOK)
			recorded := stored()
			apitest.RequireTaken(t, "record the same holder of "+issue, put(issue, shape, held), http.StatusOK)
			if repeated := stored(); repeated != recorded {
				t.Errorf("%s of the holder that %s has stores %s, want %s", shape, issue, repeated, recorded)
			}
		}
		before := stored()
		for _, session := range []string{held, other} {
			hook.armed.Store(true)
			lost := put("PUB-1", shape, session)
			if code, _ := testserver.RefusalOf(t, lost); hook.armed.Load() || lost.Code != http.StatusNotFound || code != "ISSUE_NOT_FOUND" || strings.Contains(lost.Body.String(), held) {
				t.Errorf("%s of %s once its project is lost (%t): %d %s, want 404 ISSUE_NOT_FOUND", shape, session, !hook.armed.Load(), lost.Code, lost.Body)
			}
			if after := stored(); after != before {
				t.Errorf("%s of %s once its project is lost stores %s, want %s", shape, session, after, before)
			}
			apitest.SeedExec(t, database, "make PUB public again", `update projects set visibility = 'public' where key = 'PUB'`)
		}
	}
}
