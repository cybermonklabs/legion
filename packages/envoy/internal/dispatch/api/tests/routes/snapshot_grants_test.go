//go:build testhooks

package routes_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func requireTwoViewerReads(t *testing.T, served *api.ServerForTest, hook *apitest.AfterTheViewerRead, what string, send func() int) {
	t.Helper()
	testserver.AwaitBackgroundWrites(t, served)
	before := hook.Reads.Load()
	code := send()
	testserver.AwaitBackgroundWrites(t, served)
	if reads := hook.Reads.Load() - before; reads != 2 {
		t.Errorf("%s (status %d) read what its caller sees %d times, want 2: the gate's and its snapshot's", what, code, reads)
	}
}

// A delivery rank holds the issues it reads to the grants of its own snapshot: the reader loses
// PRIV between the sight gate's read of what it sees and the rank's snapshot, and an issue of PRIV
// written after that, which lends its rank to the reader's issue, is not in the answer. The owner,
// who still reads PRIV, is lent that rank by the same request: the control that the lender is one
// the answer would name.
func TestADeliveryRankHoldsItsRowsToTheGrantsOfItsOwnSnapshot(t *testing.T) {
	t.Parallel()
	const lenderTitle = "Lender written after the revoke"
	for _, version := range []string{"v1", "v2"} {
		for _, route := range []struct {
			name string
			path string
			body func(blocked string) any
		}{
			{"across", "/delivery-rank", func(blocked string) any { return api.DeliveryRankOrderRequestForTest{Issues: []string{blocked}} }},
			{"project", "/projects/" + apitest.BrokerTestProject + "/delivery-rank", func(blocked string) any {
				return api.DeliveryRankRequestForTest{Returned: []string{}, Starting: []string{blocked}}
			}},
		} {
			t.Run(version+"/"+route.name, func(t *testing.T) {
				t.Parallel()
				hook := &apitest.AfterTheViewerRead{}
				rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: hook})
				apitest.SeedSnapshotReader(t, rig.Database)
				blocked := rig.Issue(t, apitest.BrokerTestProject, "Blocked by a later lender", nil)
				apitest.SetBoardRank(t, rig.Database, blocked, "t")
				var lender string
				hook.Act = func() {
					apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.PrivateTestProject)
					lender = rig.Issue(t, apitest.PrivateTestProject, lenderTitle, map[string]any{"blocked_by": []string{blocked}})
					apitest.SetBoardRank(t, rig.Database, lender, "a")
				}
				path, body := "/api/"+version+route.path, route.body(blocked)
				hook.Armed.Store(true)
				response := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPost, path, body, "", ""), apitest.SnapshotReader))
				if !hook.Ran.Load() {
					t.Fatalf("%s as %s read nothing of what its caller sees, so nothing was taken from it: %d %s",
						path, apitest.SnapshotReader, response.Code, response.Body.String())
				}
				if response.Code != http.StatusOK {
					t.Fatalf("%s as %s: %d %s, want 200", path, apitest.SnapshotReader, response.Code, response.Body.String())
				}
				for _, secret := range []string{lender, lenderTitle, apitest.PrivateTestProject} {
					if strings.Contains(response.Body.String(), secret) {
						t.Errorf("%s as %s, who lost %s before the rank's snapshot, names %q, written after: %s",
							path, apitest.SnapshotReader, apitest.PrivateTestProject, secret, response.Body.String())
					}
				}
				owner := rig.AsPerson(t, http.MethodPost, path, body)
				if owner.Code != http.StatusOK || !strings.Contains(owner.Body.String(), lender) {
					t.Fatalf("control: %s as %s, who reads %s: %d %s, want the lender %s in the answer",
						path, apitest.BrokerTestPerson, apitest.PrivateTestProject, owner.Code, owner.Body.String(), lender)
				}
				requireTwoViewerReads(t, rig.Served, hook, path+" as "+apitest.BrokerTestPerson, func() int {
					return rig.AsPerson(t, http.MethodPost, path, body).Code
				})
			})
		}
	}
}

// A read of a project's controller holds the project to the grants of the snapshot it reads the
// binding in: the reader loses the project between the sight gate's read of what it sees and that
// snapshot, and the binding written after is not answered; the project answers as one that does
// not exist. The owner reads the new binding: the control that it was written.
func TestAControllerReadHoldsItsProjectToTheGrantsOfItsOwnSnapshot(t *testing.T) {
	t.Parallel()
	const before, after = "controller-before-the-revoke", "controller-after-the-revoke"
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			hook := &apitest.AfterTheViewerRead{}
			rig := testserver.NewControllerAPIRig(t, testserver.TestServerOptions{Tracer: hook})
			apitest.SeedSnapshotReader(t, rig.Database)
			rig.PublishRevision(t, apitest.BrokerTestProject, nil, 0)
			rig.PublishRevision(t, apitest.BrokerTestProject, new(before), 1)
			hook.Act = func() {
				apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.BrokerTestProject)
				apitest.SeedExec(t, rig.Database, "a binding written after the revoke",
					`update project_controllers set session = $2, status_session = $2 where project_key = $1`, apitest.BrokerTestProject, after)
			}
			path := "/api/" + version + "/projects/" + apitest.BrokerTestProject + "/controller"
			hook.Armed.Store(true)
			response := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, path, nil, "", ""), apitest.SnapshotReader))
			if !hook.Ran.Load() {
				t.Fatalf("%s as %s read nothing of what its caller sees, so nothing was taken from it: %d %s",
					path, apitest.SnapshotReader, response.Code, response.Body.String())
			}
			if strings.Contains(response.Body.String(), after) {
				t.Errorf("%s as %s, who lost %s before the binding's snapshot, answers the binding written after: %d %s",
					path, apitest.SnapshotReader, apitest.BrokerTestProject, response.Code, response.Body.String())
			}
			if response.Code != http.StatusNotFound || !strings.Contains(response.Body.String(), "PROJECT_NOT_FOUND") {
				t.Errorf("%s as %s: %d %s, want 404 PROJECT_NOT_FOUND, as for a project that does not exist",
					path, apitest.SnapshotReader, response.Code, response.Body.String())
			}
			if owner := rig.ReadController(t, apitest.BrokerTestProject); owner.Session == nil || *owner.Session != after {
				t.Fatalf("control: %s's read of the controller answers %+v, want the binding %s", apitest.BrokerTestPerson, owner, after)
			}
			requireTwoViewerReads(t, rig.Served, hook, path+" as "+apitest.BrokerTestPerson, func() int {
				return rig.AsPerson(t, http.MethodGet, path, nil).Code
			})
		})
	}
}

// TestASnapshotsReadOfTheCallerKeepsWhatTheGatesReadHeld: snapshotViewerOf reads what the request's
// caller sees again, on the snapshot it is given, and answers that person's own read, which no
// project the caller lost since the gate's read is in. A project-scoped credential's write keeps
// the project its token lists on the context (holdListedProject, R-35), so the holds behind it
// (viewerFrom) read that project as the gate's read held it; a request with no hold holds none. A
// viewer held for no credential is answered as it stands, with no read; a context that carries no
// read, and a carried read that failed, fail closed.
func TestASnapshotsReadOfTheCallerKeepsWhatTheGatesReadHeld(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	apitest.SeedSnapshotReader(t, rig.Database)
	apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.PrivateTestProject)
	reader := model.BrowserActor(apitest.SnapshotReader)
	read := func(hold bool) (model.Viewer, model.Viewer) {
		t.Helper()
		ctx := core.WithRequestViewerForTest(context.Background(), reader)
		gate, err := api.ServerRequestViewerForTest(rig.Served, ctx)
		if err != nil {
			t.Fatalf("the gate's read of %s: %v", apitest.SnapshotReader, err)
		}
		if hold {
			api.HoldListedProjectForTest(ctx, gate, apitest.PrivateTestProject)
		}
		ctx, own, err := core.SnapshotViewerOfForTest(ctx, rig.Database.Pool)
		if err != nil {
			t.Fatalf("the snapshot's read of %s: %v", apitest.SnapshotReader, err)
		}
		held, carried := core.ViewerFromForTest(ctx)
		if !carried {
			t.Fatalf("the context the snapshot's read answers carries no read")
		}
		return own, held
	}
	own, held := read(true)
	if slices.Contains(own.Sees, apitest.PrivateTestProject) || !slices.Contains(own.Sees, apitest.BrokerTestProject) {
		t.Errorf("the snapshot's read answers %v, want %s's own read: %s and not %s", own.Sees, apitest.SnapshotReader, apitest.BrokerTestProject, apitest.PrivateTestProject)
	}
	if !slices.Contains(held.Sees, apitest.PrivateTestProject) {
		t.Errorf("the holds behind a token's write read %v after the snapshot's read, want the listed %s kept (R-35)", held.Sees, apitest.PrivateTestProject)
	}
	if _, unheld := read(false); slices.Contains(unheld.Sees, apitest.PrivateTestProject) {
		t.Errorf("control: a request that holds no project reads %v after the snapshot's read, want no %s", unheld.Sees, apitest.PrivateTestProject)
	}
	stands := model.Viewer{Sees: []string{apitest.BrokerTestProject}, AnyPrivate: true}
	if _, viewer, err := core.SnapshotViewerOfForTest(core.WithHeldViewerForTest(context.Background(), stands), nil); err != nil || !slices.Equal(viewer.Sees, stands.Sees) {
		t.Errorf("a held viewer answers %v, %v, want %v as it stands, read on nothing", viewer.Sees, err, stands.Sees)
	}
	if _, _, err := core.SnapshotViewerOfForTest(context.Background(), rig.Database.Pool); !errors.Is(err, core.ErrNoRequestViewerForTest) {
		t.Errorf("a context that carries no read answers %v, want %v", err, core.ErrNoRequestViewerForTest)
	}
	mismatched := core.WithRequestViewerForTest(core.WithRequestViewerForTest(context.Background(), reader), model.BrowserActor(apitest.BrokerTestPerson))
	if _, _, err := core.SnapshotViewerOfForTest(mismatched, rig.Database.Pool); !errors.Is(err, core.ErrViewerCallerMismatchForTest) {
		t.Errorf("a carried read that failed answers %v, want %v", err, core.ErrViewerCallerMismatchForTest)
	}
}

func swapTheProjectsOfTheReader(t *testing.T, rig *testserver.PrivateProjectRig) {
	t.Helper()
	apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.PrivateTestProject)
	apitest.AccessWrite(t, rig.Database, "open "+apitest.BrokerTestProject+" to the reader", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, rig.Deps.Events, apitest.BrokerTestProject, model.ProjectPublic,
			model.Actor{Kind: "user", ID: apitest.BrokerTestPerson})
		return err
	})
}

func askTheReader(t *testing.T, rig *testserver.PrivateProjectRig, issue string) string {
	t.Helper()
	asked := apitest.SessionRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
		"question": "Which way?", "asked_of": apitest.SnapshotReader, "actor": apitest.SessionActor(),
	})
	apitest.RequireTaken(t, "ask the reader", asked, http.StatusCreated)
	return apitest.DecodeBody[model.Ask](t, asked).ID
}

func readAsTheReader(t *testing.T, rig *testserver.PrivateProjectRig, path string) string {
	t.Helper()
	response := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, path, nil, "", ""), apitest.SnapshotReader))
	apitest.RequireTaken(t, "read "+path, response, http.StatusOK)
	return response.Body.String()
}

func TestTheAskListsShowAStatusCommentByTheGrantsThatChoseTheirAsks(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/api/v1/inbox", "/api/v2/asks?include=thread"} {
		for _, change := range []struct {
			name         string
			betweenTries bool
		}{
			{"the grants change after the request's own read of them", false},
			{"the grants change between two tries of a read whose route look-up is refused", true},
		} {
			t.Run(path+"/"+change.name, func(t *testing.T) {
				t.Parallel()
				var rig *testserver.PrivateProjectRig
				swap := func() { swapTheProjectsOfTheReader(t, rig) }
				gate, firstTry := &apitest.AfterTheViewerRead{Act: swap}, &testserver.HeldSnapshot{Act: swap}
				if change.betweenTries {
					rig = testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
						Tracer: firstTry, EnvoyURL: testserver.RosterListenerURL(t, &apitest.FakeRoster{}),
					})
				} else {
					rig = testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: gate})
				}
				apitest.SeedSnapshotReader(t, rig.Database)
				parent := rig.Issue(t, apitest.BrokerTestProject, "Parent of the change", nil)
				hidden := rig.Issue(t, apitest.PrivateTestProject, "Other issue of the change", nil)
				reopened := "Dispatch reopened " + parent + " because "
				apitest.SeedExec(t, rig.Database, "the status comment in the ask's thread",
					`insert into comments (issue_key, author, body, ask_id) values ($1, $2::jsonb, $3, $4::uuid)`,
					parent, core.ParentStatusRuleActorForTest, reopened+hidden+" is open.", askTheReader(t, rig, parent))
				if change.betweenTries {
					apitest.RequireTaken(t, "route the other issue",
						rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+hidden, map[string]string{"route": "role:sre"}), http.StatusOK)
					askTheReader(t, rig, hidden)
					apitest.SeedExec(t, rig.Database, "a stored listener answer that cannot be read",
						`alter table route_roster rename to route_roster_unreadable`)
				}
				apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.BrokerTestProject)
				testserver.AwaitBackgroundWrites(t, rig.Served)
				before := gate.Reads.Load()
				gate.Armed.Store(!change.betweenTries)
				firstTry.Armed.Store(change.betweenTries)
				answer := readAsTheReader(t, rig, path)
				if gate.Armed.Load() || firstTry.Armed.Load() {
					t.Fatalf("%s: the grants did not change", path)
				}
				if want := reopened + "an issue is open."; !strings.Contains(answer, want) {
					t.Errorf("%s does not hold %q: %s", path, want, answer)
				}
				if strings.Contains(answer, hidden) {
					t.Errorf("%s names %s, of a project the reader lost before its asks were chosen: %s", path, hidden, answer)
				}
				testserver.AwaitBackgroundWrites(t, rig.Served)
				if reads := gate.Reads.Load() - before; !change.betweenTries && reads != 1 {
					t.Errorf("%s read what its caller sees in %d statements of their own, want 1", path, reads)
				}
			})
		}
	}
}

func TestMyThreadsShowAStatusCommentByTheGrantsThatChoseTheirRows(t *testing.T) {
	t.Parallel()
	for _, route := range []struct {
		path  string
		asks  bool
		reads int64
	}{
		{"/api/v1/me/replies?state=inbox", false, 2},
		{"/api/v2/me/threads?state=inbox", false, 2},
		{"/api/v2/me/inbox", true, 1},
	} {
		t.Run(route.path, func(t *testing.T) {
			t.Parallel()
			hook := &apitest.AfterTheViewerRead{}
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: hook})
			apitest.SeedSnapshotReader(t, rig.Database)
			parent := rig.Issue(t, apitest.BrokerTestProject, "Parent of the change", nil)
			hidden := rig.Issue(t, apitest.PrivateTestProject, "Other issue of the change", nil)
			ask := askTheReader(t, rig, parent)
			root := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPost, "/api/v1/issues/"+parent+"/comments", map[string]any{"body": "Is it moving?"}, "", ""), apitest.SnapshotReader))
			apitest.RequireTaken(t, "the reader starts a thread", root, http.StatusCreated)
			reopened := "Dispatch reopened " + parent + " because "
			apitest.SeedExec(t, rig.Database, "the status comment in the ask's thread",
				`insert into comments (issue_key, author, body, ask_id) values ($1, $2::jsonb, $3, $4::uuid)`,
				parent, core.ParentStatusRuleActorForTest, reopened+hidden+" is open.", ask)
			apitest.SeedExec(t, rig.Database, "the status comment in the reader's thread",
				`insert into comments (issue_key, author, body, reply_to) values ($1, $2::jsonb, $3, $4::uuid)`,
				parent, core.ParentStatusRuleActorForTest, reopened+hidden+" is waiting.", apitest.DecodeBody[model.Comment](t, root).ID)
			apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.BrokerTestProject)
			hook.Act = func() { swapTheProjectsOfTheReader(t, rig) }
			hook.Armed.Store(true)
			answer := readAsTheReader(t, rig, route.path)
			if !hook.Ran.Load() {
				t.Fatalf("%s read nothing of what its caller sees, so the grants did not change", route.path)
			}
			want := []string{reopened + "an issue is waiting."}
			if route.asks {
				want = append(want, reopened+"an issue is open.")
			}
			for _, text := range want {
				if !strings.Contains(answer, text) {
					t.Errorf("%s does not hold %q: %s", route.path, text, answer)
				}
			}
			if strings.Contains(answer, hidden) {
				t.Errorf("%s names %s, of a project the reader lost before the rows were read: %s", route.path, hidden, answer)
			}
			testserver.AwaitBackgroundWrites(t, rig.Served)
			before := hook.Reads.Load()
			readAsTheReader(t, rig, route.path)
			testserver.AwaitBackgroundWrites(t, rig.Served)
			if reads := hook.Reads.Load() - before; reads != route.reads {
				t.Errorf("%s read what its caller sees in %d statements of their own, want %d", route.path, reads, route.reads)
			}
		})
	}
}
