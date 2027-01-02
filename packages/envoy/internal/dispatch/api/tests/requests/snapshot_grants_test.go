//go:build testhooks

package requests_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	issueswire "github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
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
			{"across", "/delivery-rank", func(blocked string) any { return issues.DeliveryRankOrderRequestForTest{Issues: []string{blocked}} }},
			{"project", "/projects/" + apitest.BrokerTestProject + "/delivery-rank", func(blocked string) any {
				return issueswire.DeliveryRankRequest{Returned: []string{}, Starting: []string{blocked}}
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

// The delivery rank of a private project by an agent's token that names it holds that project to the
// grants of the rank's snapshot too: the token's list alone does not keep the project readable once its
// person lost it. The same request answers before the loss.
func TestAnAgentsDeliveryRankHoldsItsProjectToTheGrantsOfItsOwnSnapshot(t *testing.T) {
	t.Parallel()
	hook := &apitest.AfterTheViewerRead{}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: hook})
	apitest.SeedSnapshotReader(t, rig.Database)
	hook.Act = func() {
		apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.PrivateTestProject)
	}
	const token = "the-readers-agent"
	answer := apitest.LiveNamedToken(rig.Caller.Jkt)
	answer.Person, answer.Projects = apitest.SnapshotReader, []string{apitest.PrivateTestProject}
	rig.Broker.Says(token, answer)
	send := func() *httptest.ResponseRecorder {
		return rig.Send(t, token, http.MethodPost, "/api/v2/projects/"+apitest.PrivateTestProject+"/delivery-rank",
			map[string]any{"returned": []string{}, "starting": []string{}})
	}
	if before := send(); before.Code != http.StatusOK {
		t.Fatalf("the rank while the token's person reads %s: %d %s, want 200", apitest.PrivateTestProject, before.Code, before.Body)
	}
	hook.Armed.Store(true)
	lost := send()
	if !hook.Ran.Load() {
		t.Fatalf("the rank read nothing of what its caller sees, so nothing was taken from it: %d %s", lost.Code, lost.Body)
	}
	apitest.RequireRefused(t, lost, http.StatusNotFound, "PROJECT_NOT_FOUND")
}

// A list of an issue's or of a document's questions holds it to the grants of the snapshot that the
// list reads: a reader who loses the project between the sight gate's read of what it sees and that
// snapshot gets no question, and the refusal that the gate gives to their next request.
func TestAListOfQuestionsHoldsItsOwnerToTheGrantsOfItsOwnSnapshot(t *testing.T) {
	t.Parallel()
	for _, list := range []struct{ owners, query string }{
		{"/api/v1/issues/", ""}, {"/api/v1/issues/", "?order=activity&limit=20"}, {"/api/v2/issues/", ""},
		{"/api/v1/artifacts/", ""}, {"/api/v2/artifacts/", ""},
	} {
		t.Run(list.owners+list.query, func(t *testing.T) {
			t.Parallel()
			hook := &apitest.AfterTheViewerRead{}
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: hook})
			apitest.SeedSnapshotReader(t, rig.Database)
			owner := rig.Issue(t, apitest.PrivateTestProject, "Asked for beside the revoke", nil)
			if strings.HasSuffix(list.owners, "/artifacts/") {
				written := rig.AsPerson(t, http.MethodPost, "/api/v1/projects/"+apitest.PrivateTestProject+"/artifacts",
					map[string]any{"name": "design.md", "content": "# Design\n"})
				apitest.RequireTaken(t, "a document of "+apitest.PrivateTestProject, written, http.StatusCreated)
				owner = apitest.DecodeBody[struct {
					Artifact model.Artifact `json:"artifact"`
				}](t, written).Artifact.ID
			}
			asks := list.owners + owner + "/asks"
			path := asks + list.query
			hook.Act = func() {
				apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.PrivateTestProject)
				const question = "Which vault is asked about after the revoke?"
				apitest.RequireTaken(t, "a question after the revoke", rig.AsPerson(t, http.MethodPost, asks, map[string]any{"question": question}), http.StatusCreated)
			}
			read := func() *httptest.ResponseRecorder {
				return rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, path, nil, "", ""), apitest.SnapshotReader))
			}
			hook.Armed.Store(true)
			answer := read()
			if !hook.Ran.Load() {
				t.Fatalf("%s read nothing of what its caller sees, so the grants did not change: %d %s", path, answer.Code, answer.Body)
			}
			if next := read(); next.Code != http.StatusNotFound || answer.Code != next.Code || answer.Body.String() != next.Body.String() {
				t.Errorf("%s as %s, who lost %s before its snapshot: %d %s, want what the next read answers, 404: %d %s",
					path, apitest.SnapshotReader, apitest.PrivateTestProject, answer.Code, answer.Body, next.Code, next.Body)
			}
			if control := rig.AsPerson(t, http.MethodGet, path, nil); control.Code != http.StatusOK || !strings.Contains(control.Body.String(), "Which vault") {
				t.Fatalf("control: %s as %s, who reads %s: %d %s, want the question", path, apitest.BrokerTestPerson, apitest.PrivateTestProject, control.Code, control.Body)
			}
		})
	}
}

// The questions of a document that belongs to an issue are on the issue, and the refusal that says so
// names it. A reader who loses the project before the snapshot of the list gets the refusal of their
// next request instead.
func TestAListOfAnIssuesDocumentNamesNoIssueToAReaderWhoLostIt(t *testing.T) {
	t.Parallel()
	hook := &apitest.AfterTheViewerRead{}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: hook})
	apitest.SeedSnapshotReader(t, rig.Database)
	issue := rig.Issue(t, apitest.PrivateTestProject, "Holds a document", nil)
	written := rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]any{"name": "notes.md", "content": "# Notes\n"})
	apitest.RequireTaken(t, "a document of "+issue, written, http.StatusCreated)
	path := "/api/v1/artifacts/" + apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, written).Artifact.ID + "/asks"
	hook.Act = func() { apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.PrivateTestProject) }
	read := func() *httptest.ResponseRecorder {
		return rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, path, nil, "", ""), apitest.SnapshotReader))
	}
	hook.Armed.Store(true)
	answer := read()
	if next := read(); !hook.Ran.Load() || next.Code != http.StatusNotFound || answer.Code != next.Code || answer.Body.String() != next.Body.String() {
		t.Errorf("%s as %s, who lost %s before its snapshot (taken: %t): %d %s, want what the next read answers, 404: %d %s",
			path, apitest.SnapshotReader, apitest.PrivateTestProject, hook.Ran.Load(), answer.Code, answer.Body, next.Code, next.Body)
	}
	apitest.RequireRefused(t, rig.AsPerson(t, http.MethodGet, path, nil), http.StatusBadRequest, "ARTIFACT_LINKED")
}

// A thread names the session that holds the role of its route by the access that the list was judged by.
func TestAListOfQuestionsNamesTheHolderOfARouteByTheGrantsOfItsOwnSnapshot(t *testing.T) {
	t.Parallel()
	for _, list := range []struct{ issues, threads string }{
		{"/api/v1/issues/", "/asks?thread=1"}, {"/api/v2/issues/", "/ask-threads?include=thread"},
	} {
		t.Run(list.issues+list.threads, func(t *testing.T) {
			t.Parallel()
			hook, roster := &apitest.AfterTheViewerRead{}, &apitest.FakeRoster{}
			roster.Set("ses-private", "reviewer")
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: hook, EnvoyURL: testserver.RosterListenerURL(t, roster)})
			apitest.SeedSnapshotReader(t, rig.Database)
			issue := rig.Issue(t, apitest.BrokerTestProject, "Routed to a session of another project", nil)
			askTheReader(t, rig, issue)
			apitest.SeedExec(t, rig.Database, "a route to the role of a session of "+apitest.PrivateTestProject, `
				insert into session_projects_filled default values on conflict do nothing;
				insert into session_projects (session_id, project_key) values ('ses-private', '`+apitest.PrivateTestProject+`');
				update issues set route = 'role:reviewer' where key = '`+issue+`'`)
			path := list.issues + issue + list.threads
			if before := readAsTheReader(t, rig, path); !strings.Contains(before, "ses-private") {
				t.Fatalf("control: %s as %s, who reads %s: %s, want the holder ses-private", path, apitest.SnapshotReader, apitest.PrivateTestProject, before)
			}
			hook.Act = func() { apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.PrivateTestProject) }
			hook.Armed.Store(true)
			if answer := readAsTheReader(t, rig, path); !hook.Ran.Load() || strings.Contains(answer, "ses-private") {
				t.Errorf("%s as %s, who lost %s before its snapshot (taken: %t), names the holder ses-private: %s",
					path, apitest.SnapshotReader, apitest.PrivateTestProject, hook.Ran.Load(), answer)
			}
		})
	}
}

// A read of a project's controller holds the project to the grants of the snapshot it reads the
// binding in: the reader loses the project between the sight gate's read of what it sees and that
// snapshot, and the binding written after is not answered; the project answers as one that does
// not exist. The owner reads the new binding: the control that it was written.
func TestAControllerReadHoldsItsProjectToTheGrantsOfItsOwnSnapshot(t *testing.T) {
	t.Parallel()
	const before, after = "controller-before-the-revoke", "controller-after-the-revoke"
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
	path := apitest.ControllerReadPath(apitest.BrokerTestProject)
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
}

// The read of one project holds it to the grants of the snapshot that it reads the parts in, as the
// controller's own read does: a reader who loses the project between the sight gate's read of what it
// sees and that snapshot gets what their next request gets.
func TestAProjectReadHoldsItToTheGrantsOfItsOwnSnapshot(t *testing.T) {
	t.Parallel()
	const before, after = "controller-before-the-revoke", "controller-after-the-revoke"
	hook := &apitest.AfterTheViewerRead{}
	rig := testserver.NewControllerAPIRig(t, testserver.TestServerOptions{Tracer: hook, Register: apptest.RegisterModules})
	apitest.SeedSnapshotReader(t, rig.Database)
	rig.PublishRevision(t, apitest.BrokerTestProject, nil, 0)
	rig.PublishRevision(t, apitest.BrokerTestProject, new(before), 1)
	path := "/api/v2/projects/" + apitest.BrokerTestProject + "?include=sources,labels,daemon,controller"
	read := func() *httptest.ResponseRecorder {
		return rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, path, nil, "", ""), apitest.SnapshotReader))
	}
	if sees := read(); sees.Code != http.StatusOK || !strings.Contains(sees.Body.String(), before) {
		t.Fatalf("control: %s as %s, who sees the project: %d %s, want the controller %s", path, apitest.SnapshotReader, sees.Code, sees.Body, before)
	}
	hook.Act = func() {
		apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.BrokerTestProject)
		apitest.SeedExec(t, rig.Database, "a binding written after the revoke",
			`update project_controllers set session = $2, status_session = $2 where project_key = $1`, apitest.BrokerTestProject, after)
	}
	hook.Armed.Store(true)
	answer := read()
	if next := read(); !hook.Ran.Load() || next.Code != http.StatusNotFound || answer.Code != next.Code || answer.Body.String() != next.Body.String() {
		t.Errorf("%s as %s, who lost %s before its snapshot (taken: %t): %d %s, want what the next read answers, 404: %d %s",
			path, apitest.SnapshotReader, apitest.BrokerTestProject, hook.Ran.Load(), answer.Code, answer.Body, next.Code, next.Body)
	}
	if owner := rig.AsPerson(t, http.MethodGet, path, nil); owner.Code != http.StatusOK || !strings.Contains(owner.Body.String(), after) {
		t.Fatalf("control: %s as %s, who still sees the project: %d %s, want the controller %s", path, apitest.BrokerTestPerson, owner.Code, owner.Body, after)
	}
	requireTwoViewerReads(t, rig.Served, hook, path+" as "+apitest.BrokerTestPerson, func() int {
		return rig.AsPerson(t, http.MethodGet, path, nil).Code
	})
}

// The summary of an issue's links and the pages of its mentions hold the issue and their rows to
// the grants of their own snapshot: the reader loses PRIV between the sight gate's read of what it
// sees and that snapshot. An issue of PRIV that mentions the asked one is written after, and is no
// row and no count. An asked issue of PRIV answers what an issue that does not exist answers to a
// reader who loses PRIV at the same moment, and the threads of its asks, its comments and its
// messages, which judge their issue the same way, do too. The owner, who still reads PRIV, is
// answered both by the same requests: the control that they are there.
func TestTheShortReferencesReadsHoldTheirRowsToTheGrantsOfTheirOwnSnapshot(t *testing.T) {
	t.Parallel()
	lose := func(t *testing.T, project string, after func(rig *testserver.PrivateProjectRig, asked string)) (rig *testserver.PrivateProjectRig, hook *apitest.AfterTheViewerRead, asked string) {
		t.Helper()
		hook = &apitest.AfterTheViewerRead{}
		rig = testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: hook})
		apitest.SeedSnapshotReader(t, rig.Database)
		asked = rig.Issue(t, project, "Asked for beside the revoke", nil)
		hook.Act = func() {
			apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.PrivateTestProject)
			after(rig, asked)
		}
		hook.Armed.Store(true)
		return rig, hook, asked
	}
	send := func(t *testing.T, rig *testserver.PrivateProjectRig, path string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, path, nil, "", ""), apitest.SnapshotReader))
	}
	requireRevoked := func(t *testing.T, hook *apitest.AfterTheViewerRead, path string) {
		t.Helper()
		if !hook.Ran.Load() {
			t.Fatalf("%s read nothing of what its caller sees, so the grants did not change", path)
		}
	}
	mentionsIn := func(t *testing.T, answer *httptest.ResponseRecorder) int {
		t.Helper()
		counted := apitest.DecodeBody[struct {
			Total      int `json:"total"`
			LinkedFrom struct {
				Mentions struct {
					Total int `json:"total"`
				} `json:"mentions"`
			} `json:"linked_from"`
		}](t, answer)
		return counted.Total + counted.LinkedFrom.Mentions.Total
	}
	for _, read := range []string{"/reference-summary", "/references?relation=mentions_in"} {
		t.Run("a row of the lost project"+read, func(t *testing.T) {
			t.Parallel()
			var source string
			rig, hook, asked := lose(t, apitest.BrokerTestProject, func(rig *testserver.PrivateProjectRig, asked string) {
				source = rig.Issue(t, apitest.PrivateTestProject, "Written after the revoke", map[string]any{"spec": "It mentions dispatch://" + asked + ".\n"})
			})
			path := "/api/v2/issues/" + asked + read
			answer := send(t, rig, path)
			requireRevoked(t, hook, path)
			apitest.RequireTaken(t, "read "+path, answer, http.StatusOK)
			if count := mentionsIn(t, answer); strings.Contains(answer.Body.String(), source) || count != 0 {
				t.Errorf("%s as %s, who lost %s before its snapshot, counts %d mentions in and answers %s, want no row and no count of %s, written after",
					path, apitest.SnapshotReader, apitest.PrivateTestProject, count, answer.Body, source)
			}
			owner := rig.AsPerson(t, http.MethodGet, path, nil)
			if owner.Code != http.StatusOK || !strings.Contains(owner.Body.String(), source) || mentionsIn(t, owner) != 1 {
				t.Fatalf("control: %s as %s, who reads %s: %d %s, want %s in the answer, counted once",
					path, apitest.BrokerTestPerson, apitest.PrivateTestProject, owner.Code, owner.Body, source)
			}
			requireTwoViewerReads(t, rig.Served, hook, path+" as "+apitest.BrokerTestPerson, func() int {
				return rig.AsPerson(t, http.MethodGet, path, nil).Code
			})
		})
	}
	for read, mentions := range map[string]int{
		"/reference-summary": 1, "/references?relation=mentions_in": 1, "/references?relation=mentions_out": 0, "/ask-threads": 0,
		"/comment-threads": 0, "/message-threads": 0,
	} {
		t.Run("an asked issue of the lost project"+read, func(t *testing.T) {
			t.Parallel()
			rig, hook, asked := lose(t, apitest.PrivateTestProject, func(rig *testserver.PrivateProjectRig, asked string) {
				rig.Issue(t, apitest.BrokerTestProject, "Mentions the asked issue after the revoke", map[string]any{"spec": "It mentions dispatch://" + asked + ".\n"})
			})
			path := "/api/v2/issues/" + asked + read
			answer := send(t, rig, path)
			requireRevoked(t, hook, path)
			absent := apitest.PrivateTestProject + "-999999"
			bare, bareHook, _ := lose(t, apitest.PrivateTestProject, func(*testserver.PrivateProjectRig, string) {})
			missing := send(t, bare, "/api/v2/issues/"+absent+read)
			requireRevoked(t, bareHook, "/api/v2/issues/"+absent+read)
			if want := strings.ReplaceAll(missing.Body.String(), absent, asked); answer.Code != http.StatusNotFound || missing.Code != http.StatusNotFound ||
				!strings.Contains(want, "ISSUE_NOT_FOUND") || answer.Body.String() != want {
				t.Errorf("%s as %s, who lost %s before its snapshot: %d %s, want what an issue that does not exist answers: %d %s",
					path, apitest.SnapshotReader, apitest.PrivateTestProject, answer.Code, answer.Body, missing.Code, missing.Body)
			}
			if owner := rig.AsPerson(t, http.MethodGet, path, nil); owner.Code != http.StatusOK || mentionsIn(t, owner) != mentions {
				t.Fatalf("control: %s as %s, who reads %s: %d %s, want 200 and %d mentions in",
					path, apitest.BrokerTestPerson, apitest.PrivateTestProject, owner.Code, owner.Body, mentions)
			}
		})
	}
}

// TestASnapshotsReadOfTheCallerKeepsWhatTheGatesReadHeld: snapshotViewerOf reads what the request's
// caller sees again, on the snapshot it is given, and answers that person's own read, which no
// project the caller lost since the gate's read is in. A write by a CI run's results token keeps the
// project the token lists on the context (HoldListed), so the holds behind it (viewerFrom) read that
// project as the gate's read held it; every other caller holds none. A viewer held for no credential
// is answered as it stands, with no read; a context that carries no read, and a carried read that
// failed, fail closed.
func TestASnapshotsReadOfTheCallerKeepsWhatTheGatesReadHeld(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	apitest.SeedSnapshotReader(t, rig.Database)
	apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.PrivateTestProject)
	reader := model.BrowserActor(apitest.SnapshotReader)
	results := reader
	results.Credential = &model.Credential{ResultsOnly: true}
	read := func(caller model.Actor) (model.Viewer, model.Viewer) {
		t.Helper()
		ctx := core.WithRequestViewerForTest(context.Background(), caller)
		gate, err := api.ServerRequestViewerForTest(rig.Served, ctx)
		if err != nil {
			t.Fatalf("the gate's read of %s: %v", apitest.SnapshotReader, err)
		}
		apiaccess.HoldListedProjectForTest(ctx, caller.Credential, gate, apitest.PrivateTestProject)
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
	own, held := read(results)
	if slices.Contains(own.Sees, apitest.PrivateTestProject) || !slices.Contains(own.Sees, apitest.BrokerTestProject) {
		t.Errorf("the snapshot's read answers %v, want %s's own read: %s and not %s", own.Sees, apitest.SnapshotReader, apitest.BrokerTestProject, apitest.PrivateTestProject)
	}
	if !slices.Contains(held.Sees, apitest.PrivateTestProject) {
		t.Errorf("the holds behind a results token's write read %v after the snapshot's read, want the listed %s kept", held.Sees, apitest.PrivateTestProject)
	}
	if _, unheld := read(reader); slices.Contains(unheld.Sees, apitest.PrivateTestProject) {
		t.Errorf("the holds behind a person's write read %v after the snapshot's read, want no %s", unheld.Sees, apitest.PrivateTestProject)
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

func TestAfterAWaitALimitedMembersTokenHoldsItsProjectOnlyWhileItsPersonSeesIt(t *testing.T) {
	t.Parallel()
	const limited = "limited@example.com"
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	for _, row := range []struct {
		name  string
		token model.Credential
		leave bool
		keeps bool
	}{
		{"an agent's token, whose person stays in the project", model.Credential{}, false, true},
		{"an agent's token, whose person leaves the project during the wait", model.Credential{}, true, false},
		{"a token that only writes results, whose entry's person leaves the project during the wait", model.Credential{ResultsOnly: true}, true, true},
	} {
		testserver.SeedMember(t, rig.Database, rig.Deps, limited, "restricted", apitest.PrivateTestProject)
		caller := model.BrowserActor(limited)
		caller.Credential = &row.token
		ctx := core.WithRequestViewerForTest(t.Context(), caller)
		gate, err := api.ServerRequestViewerForTest(rig.Served, ctx)
		if err != nil {
			t.Fatalf("%s: the gate's read: %v", row.name, err)
		}
		apiaccess.HoldListedProjectForTest(ctx, caller.Credential, gate, apitest.PrivateTestProject)
		if before, _ := core.ViewerFromForTest(ctx); !before.Reads(apitest.PrivateTestProject) {
			t.Fatalf("%s: before the wait the request holds %v, want %s among them", row.name, before.Sees, apitest.PrivateTestProject)
		}
		if row.leave {
			apitest.SeedExec(t, rig.Database, "the person leaves the project", `delete from project_access where project_key = $1 and principal = $2`,
				apitest.PrivateTestProject, limited)
		}
		ctx, err = rig.Served.CallerAfterWait(ctx)
		if err != nil {
			t.Fatalf("%s: the read after the wait: %v", row.name, err)
		}
		if after, _ := core.ViewerFromForTest(ctx); after.Reads(apitest.PrivateTestProject) != row.keeps {
			t.Errorf("%s: after the wait the request holds %v, want %s among them: %t", row.name, after.Sees, apitest.PrivateTestProject, row.keeps)
		}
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

func seedTheIssuesOfAStatusChange(t *testing.T, rig *testserver.PrivateProjectRig) (parent, hidden string) {
	t.Helper()
	apitest.SeedSnapshotReader(t, rig.Database)
	return rig.Issue(t, apitest.BrokerTestProject, "Parent of the change", nil),
		rig.Issue(t, apitest.PrivateTestProject, "Other issue of the change", nil)
}

func seedAStatusComment(t *testing.T, rig *testserver.PrivateProjectRig, parent, hidden, state, threadColumn, thread string) string {
	t.Helper()
	reopened := "Dispatch reopened " + parent + " because "
	apitest.SeedExec(t, rig.Database, "a status comment in the reader's thread",
		`insert into comments (issue_key, author, body, `+threadColumn+`) values ($1, $2::jsonb, $3, $4::uuid)`,
		parent, core.ParentStatusRuleActorForTest, reopened+hidden+" is "+state+".", thread)
	return reopened + "an issue is " + state + "."
}

func requireStatusComments(t *testing.T, path, answer, hidden string, want ...string) {
	t.Helper()
	for _, text := range want {
		if !strings.Contains(answer, text) {
			t.Errorf("%s does not hold %q: %s", path, text, answer)
		}
	}
	if strings.Contains(answer, hidden) {
		t.Errorf("%s names %s, of a project the reader lost before the rows were read: %s", path, hidden, answer)
	}
}

func TestTheAskListsShowAStatusCommentByTheGrantsThatChoseTheirAsks(t *testing.T) {
	t.Parallel()
	for path, priority := range map[string]string{"/api/v1/inbox": `"resolved_priority":1`, "/api/v2/asks?include=thread": ""} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			hook := &apitest.AfterTheViewerRead{}
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: hook})
			parent, hidden := seedTheIssuesOfAStatusChange(t, rig)
			want := seedAStatusComment(t, rig, parent, hidden, "open", "ask_id", askTheReader(t, rig, parent))
			for issue, change := range map[string]map[string]any{hidden: {"priority": 1}, parent: {"parent": hidden}} {
				apitest.RequireTaken(t, "give the asked issue its priority from the other one",
					rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+issue, change), http.StatusOK)
			}
			apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.BrokerTestProject)
			testserver.AwaitBackgroundWrites(t, rig.Served)
			before := hook.Reads.Load()
			hook.Act = func() { swapTheProjectsOfTheReader(t, rig) }
			hook.Armed.Store(true)
			answer := readAsTheReader(t, rig, path)
			if !hook.Ran.Load() {
				t.Fatalf("%s read nothing of what its caller sees, so the grants did not change", path)
			}
			requireStatusComments(t, path, answer, hidden, want, priority)
			testserver.AwaitBackgroundWrites(t, rig.Served)
			if reads := hook.Reads.Load() - before; reads != 1 {
				t.Errorf("%s read what its caller sees in %d statements of their own, want 1", path, reads)
			}
		})
	}
}

func TestTheAskListsShowAStatusCommentByTheGrantsOfTheTryThatAnswers(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/api/v1/inbox", "/api/v2/asks?include=thread"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			firstTry := &testserver.HeldSnapshot{}
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
				Tracer: firstTry, EnvoyURL: testserver.RosterListenerURL(t, &apitest.FakeRoster{}),
			})
			parent, hidden := seedTheIssuesOfAStatusChange(t, rig)
			want := seedAStatusComment(t, rig, parent, hidden, "open", "ask_id", askTheReader(t, rig, parent))
			apitest.RequireTaken(t, "route the other issue",
				rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+hidden, map[string]string{"route": "role:sre"}), http.StatusOK)
			askTheReader(t, rig, hidden)
			apitest.SeedExec(t, rig.Database, "a stored listener answer that cannot be read",
				`alter table route_roster rename to route_roster_unreadable`)
			apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.BrokerTestProject)
			testserver.AwaitBackgroundWrites(t, rig.Served)
			firstTry.Act = func() { swapTheProjectsOfTheReader(t, rig) }
			firstTry.Armed.Store(true)
			answer := readAsTheReader(t, rig, path)
			if firstTry.Armed.Load() {
				t.Fatalf("%s: the grants did not change between the two tries", path)
			}
			requireStatusComments(t, path, answer, hidden, want)
		})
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
			parent, hidden := seedTheIssuesOfAStatusChange(t, rig)
			root := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPost, "/api/v1/issues/"+parent+"/comments", map[string]any{"body": "Is it moving?"}, "", ""), apitest.SnapshotReader))
			apitest.RequireTaken(t, "the reader starts a thread", root, http.StatusCreated)
			want := []string{seedAStatusComment(t, rig, parent, hidden, "waiting", "reply_to", apitest.DecodeBody[model.Comment](t, root).ID)}
			ofAnAsk := seedAStatusComment(t, rig, parent, hidden, "open", "ask_id", askTheReader(t, rig, parent))
			if route.asks {
				want = append(want, ofAnAsk)
			}
			apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.BrokerTestProject)
			hook.Act = func() { swapTheProjectsOfTheReader(t, rig) }
			hook.Armed.Store(true)
			answer := readAsTheReader(t, rig, route.path)
			if !hook.Ran.Load() {
				t.Fatalf("%s read nothing of what its caller sees, so the grants did not change", route.path)
			}
			requireStatusComments(t, route.path, answer, hidden, want...)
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

func onlyRecordedPlan(t *testing.T, path, answer string) (model.Event, string) {
	t.Helper()
	var page core.LogPageForTest[model.Event]
	rows := any(&page)
	if strings.HasPrefix(path, "/api/v1/") {
		rows = &page.Items
	}
	if err := json.Unmarshal([]byte(answer), rows); err != nil {
		t.Fatalf("decode %s: %v: %s", path, err, answer)
	}
	plans := slices.DeleteFunc(page.Items, func(event model.Event) bool { return event.Type != model.PlanRecordedEventType })
	if len(plans) != 1 {
		t.Fatalf("%s holds %d recorded plans, want 1: %s", path, len(plans), answer)
	}
	payload, err := json.Marshal(plans[0].Payload)
	if err != nil {
		t.Fatal(err)
	}
	return plans[0], string(payload)
}

func TestTheEventLogShowsARecordedPlanByTheGrantsThatChoseIt(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"/api/v1/events/log", "/api/v2/events"} {
		t.Run(route, func(t *testing.T) {
			t.Parallel()
			hook := &apitest.AfterTheViewerRead{}
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: hook})
			apitest.SeedSnapshotReader(t, rig.Database)
			planned := rig.Issue(t, apitest.BrokerTestProject, "The issue of the plan", nil)
			seen := rig.Issue(t, apitest.BrokerTestProject, "An issue the plan needs", nil)
			hidden := rig.Issue(t, apitest.PrivateTestProject, "Another issue the plan needs", nil)
			path := fmt.Sprintf("%s?after=%d", route, apitest.EventHead(t, rig.Database))
			recorder := "legion-daemon:" + apitest.PrivateTestProject
			apitest.SeedExec(t, rig.Database, "a recorded plan", `
				insert into events (seq, type, actor, payload, notify) values (0, $1, $2::text::jsonb, $3::text::jsonb, false)
			`, model.PlanRecordedEventType, fmt.Sprintf(`{"kind": "session", "id": %q}`, recorder), strings.NewReplacer("PLANNED", planned, "HIDDEN", hidden, "SEEN", seen).Replace(
				`{"issue": "PLANNED", "tasks": [{"id": "a", "needs": ["HIDDEN#x", "SEEN#x"], "qualified_needs": [
					{"issue": "HIDDEN", "reference": "HIDDEN#x"}, {"issue": "SEEN", "reference": "SEEN#x"}]}]}`))
			whole, stored := onlyRecordedPlan(t, path, apitest.AwaitHorizonRead(t, rig.Database, "the recorded plan", func() string {
				response := rig.AsPerson(t, http.MethodGet, path, nil)
				apitest.RequireTaken(t, "read "+path+" as the owner", response, http.StatusOK)
				return response.Body.String()
			}, func(answer string) bool { return strings.Contains(answer, model.PlanRecordedEventType) }, func(answer string) string { return answer }))
			if whole.Actor.ID != recorder || !strings.Contains(stored, hidden) {
				t.Fatalf("control: the owner reads the plan by %+v as %s, want it by %s with %s", whole.Actor, stored, recorder, hidden)
			}
			apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.BrokerTestProject)
			hook.Act = func() { swapTheProjectsOfTheReader(t, rig) }
			hook.Armed.Store(true)
			answer := readAsTheReader(t, rig, path)
			if !hook.Ran.Load() {
				t.Fatalf("%s read nothing of what its caller sees, so the grants did not change", path)
			}
			plan, shown := onlyRecordedPlan(t, path, answer)
			if want := (model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}); plan.Actor != want {
				t.Errorf("%s names %+v as who recorded the plan, want %+v: the reader lost %s before the plan was chosen", path, plan.Actor, want, apitest.PrivateTestProject)
			}
			if strings.Contains(shown, hidden) {
				t.Errorf("%s names %s, of a project the reader lost before the plan was chosen: %s", path, hidden, shown)
			}
			if !strings.Contains(shown, seen) {
				t.Errorf("%s leaves out %s, of the project whose grant chose the plan: %s", path, seen, shown)
			}
		})
	}
}
