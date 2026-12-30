//go:build testhooks

package access_test

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheDaemonOfAPrivateProjectClosesItsIssueByItsChecks(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCloseRig(t, "VPRA")
	rig.ApproveVerification(t, apitest.CheckStatesBlock("k1", apitest.CiCheckOrdinary, "The command exits successfully."))
	rig.ProtectedMerge(t, 70)
	unmet := rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t))
	rig.MakePrivate(t, rig.Daemon)
	hidden := rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t))
	if code, _ := testserver.RefusalOf(t, unmet); hidden.Code != unmet.Code || !strings.Contains(hidden.Body.String(), code) || rig.Status(t) == "done" {
		t.Fatalf("with a check unmet the close answers %d %s, and %d %s before its project was private", hidden.Code, hidden.Body, unmet.Code, unmet.Body)
	}
	apitest.GiveProjectBackToTheReader(t, rig.Database, api.ServerDepsForTest(rig.Served).Events, rig.Project)
	rig.Record(t, "k1", "pass", apitest.HeadCommit)
	rig.PassStands(t, "k1", model.PassStandsYes)
	rig.MakePrivate(t, rig.Daemon)
	testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), core.CloseOutcomeClosedForTest)
	if mark := rig.ClosedMark(t); mark == nil || mark.Disposition != model.IssueCloseVerified {
		t.Fatalf("the private project's close left mark %+v, want a verified one", mark)
	}
}

func TestAnOrdinaryCloseInAPrivateProjectWaitsForItsChecks(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCloseRig(t, "VPRO")
	rig.Verification(t, apitest.CheckStatesBlock("k1", apitest.CiCheckOrdinary, "The command exits successfully."))
	apitest.LinkPullRequests(t, rig.Handler, rig.Issue, "https://github.com/acme/gadgets/pull/5")
	apitest.WritePullRequestHeads(t, rig.Database, apitest.PullRequestHead{Repo: "acme/gadgets", Number: 5, State: "merged", MergedAt: &apitest.MergedHeadsAt})
	worker := rig.Worker(t, "session-worker")
	done := map[string]any{"status": "done"}
	wantRefusal := func(what string) {
		t.Helper()
		response := rig.Send(t, http.MethodPatch, "", worker, done)
		if code, _ := testserver.RefusalOf(t, response); code != apicode.IssueChecksNotPassing.Name() || rig.Status(t) == "done" {
			t.Fatalf("%s a close with a check unmet answers %d %s, want %s", what, response.Code, response.Body, apicode.IssueChecksNotPassing.Name())
		}
	}
	wantRefusal("while its project is public")
	rig.MakePrivate(t, worker)
	wantRefusal("in the private project")
	apitest.GiveProjectBackToTheReader(t, rig.Database, api.ServerDepsForTest(rig.Served).Events, rig.Project)
	rig.Record(t, "k1", "pass", fmt.Sprintf("%040d", 5))
	rig.MakePrivate(t, worker)
	apitest.WantStatus(t, "close the private project's issue once its check passes", rig.Send(t, http.MethodPatch, "", worker, done), http.StatusOK)
}

func TestAResultInAPrivateProjectIsHeldToItsIssue(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCloseRigOn(t, "VPRR", map[string]bool{apitest.CloseRepo: true}, map[string]bool{apitest.HeadCommit: true})
	rig.Verification(t, apitest.TwoChecks)
	rig.ProtectedMerge(t, 70)
	worker := rig.Worker(t, "session-tester")
	holders := map[string]any{"holders": []map[string]any{{"role": "tester", "session": "session-tester"}}}
	result := func(commit string) map[string]any {
		return map[string]any{"check": "k1", "verdict": "pass", "commit": commit, "negative_control": "Broke what the check proves and the run failed."}
	}
	const unknown = "9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d"
	apitest.WantStatus(t, "publish the tester's session", rig.Send(t, http.MethodPut, "/role-holder-session-set", rig.Daemon, holders), http.StatusOK)
	public := apitest.DecodeBody[api.CheckResultDryRunForTest](t, apitest.WantStatus(t, "preview the result while its project is public",
		rig.Send(t, http.MethodPost, "/results/dry-run", worker, result(apitest.HeadCommit)), http.StatusOK))
	if !strings.Contains(public.Line, "tester") {
		t.Fatalf("the public preview %q names no role, so it compares nothing", public.Line)
	}
	refuseUnknown := func(what string) {
		t.Helper()
		for _, path := range []string{"/results/dry-run", "/results"} {
			response := rig.Send(t, http.MethodPost, path, worker, result(unknown))
			if code, text := testserver.RefusalOf(t, response); code != "RESULT_COMMIT_UNKNOWN" || !strings.Contains(text, apitest.CloseRepo) {
				t.Fatalf("%s %s of a commit that %s doesn't hold answers %d %s, want RESULT_COMMIT_UNKNOWN", what, path, apitest.CloseRepo, response.Code, response.Body)
			}
		}
	}
	refuseUnknown("while its project is public")
	rig.MakePrivate(t, worker)
	refuseUnknown("in the private project")
	apitest.WantStatus(t, "repeat the same role holders in the private project", rig.Send(t, http.MethodPut, "/role-holder-session-set", rig.Daemon, holders), http.StatusOK)
	private := apitest.DecodeBody[api.CheckResultDryRunForTest](t, apitest.WantStatus(t, "preview the result in the private project",
		rig.Send(t, http.MethodPost, "/results/dry-run", worker, result(apitest.HeadCommit)), http.StatusOK))
	if private != public {
		t.Errorf("the preview reads %q in the private project, and %q before", private.Line, public.Line)
	}
	apitest.WantStatus(t, "record the result at the pull request's head", rig.Send(t, http.MethodPost, "/results", worker, result(apitest.HeadCommit)), http.StatusCreated)
}

func TestAResultsLaterResolutionStillFindsALinkedRepositorysCommit(t *testing.T) {
	t.Parallel()
	const linked, commit = "acme/gadgets", "9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d"
	for index, test := range []struct {
		name, path, check, later string
		status                   int
	}{
		{"a result whose check is reworded meanwhile", "/results", "k1", apitest.SiblingChecksReworded, http.StatusCreated},
		{"a pinned preview beside another check's edit", "/results/dry-run", "dispatch://%s/artifact/verification-md#b-k1@v1",
			strings.Replace(apitest.SiblingChecks, "nobody reworded", "somebody reworded", 1), http.StatusOK},
	} {
		for _, private := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, private=%t", test.name, private), func(t *testing.T) {
				t.Parallel()
				held, release, stop := make(chan struct{}), make(chan struct{}), t.Context().Done()
				var first sync.Once
				project := fmt.Sprintf("VPL%c%c", 'A'+index, map[bool]rune{false: 'P', true: 'H'}[private])
				rig := testserver.NewCloseRigOn(t, project, map[string]bool{apitest.CloseRepo: true, linked: true}, nil, apitest.GitHubRoute{
					Pattern: "GET /repos/" + apitest.CloseRepo + "/commits/" + commit,
					Handler: func(w http.ResponseWriter, _ *http.Request) {
						first.Do(func() {
							if apitest.OfferCheckRead(held, struct{}{}, stop) == nil {
								_ = apitest.AwaitCheckGate(release, stop)
							}
						})
						w.WriteHeader(http.StatusUnprocessableEntity)
						fmt.Fprintf(w, `{"message":"No commit found for SHA: %s"}`, commit)
					},
				}, apitest.GitHubRoute{
					Pattern: "GET /repos/" + linked + "/pulls/5",
					Handler: func(w http.ResponseWriter, _ *http.Request) {
						fmt.Fprintf(w, `{"number":5,"state":"open","merged":false,"head":{"sha":%q,"ref":"work"},"base":{"ref":"main"}}`, commit)
					},
				})
				rig.Verification(t, apitest.SiblingChecks)
				apitest.LinkPullRequests(t, rig.Handler, rig.Issue, "https://github.com/"+linked+"/pull/5")
				apitest.WritePullRequestHeads(t, rig.Database, apitest.PullRequestHead{Repo: linked, Number: 5, State: "open"})
				worker, check := rig.Worker(t, "session-tester"), test.check
				if strings.Contains(check, "%s") {
					check = fmt.Sprintf(check, rig.Issue)
				}
				artifacts := "/api/v1/issues/" + rig.Issue + "/artifacts"
				edit := map[string]any{"name": "verification.md", "content": test.later,
					"precondition": apitest.UploadBaseNamed(t, rig.Handler, artifacts, "verification.md")}
				if private {
					rig.MakePrivate(t, worker)
				}
				answered := make(chan *httptest.ResponseRecorder, 1)
				go func() {
					answered <- rig.Send(t, http.MethodPost, test.path, worker, map[string]any{
						"check": check, "verdict": "pass", "commit": commit, "negative_control": "Broke what the check proves and the run failed.",
					})
				}()
				func() {
					defer close(release)
					testwait.Receive(t, "the first resolution to ask the issue's own repository for the commit", held)
					apitest.WantStatus(t, "edit the checks", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, artifacts, edit, apitest.BrokerTestPerson), http.StatusCreated)
				}()
				answer := apitest.WantStatus(t, "resolve the commit again", testwait.Receive(t, "the later resolution to answer", answered), test.status)
				if test.status != http.StatusCreated {
					return
				}
				recorded := apitest.DecodeBody[apitest.RecordedResult](t, answer).Result
				if repo := apitest.StoredCommitRepo(t, rig.Database, recorded); recorded.CheckVersion != 2 || repo == nil || *repo != linked {
					t.Errorf("the result records version %d and repository %v, want the reworded check's version 2 and %s", recorded.CheckVersion, repo, linked)
				}
			})
		}
	}
}

var oneEventID = regexp.MustCompile(`"event_ids":\[[0-9]+\]`)

func TestAProjectWriteCountsTheOpenQuestionsOfItsListedProject(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	apitest.SeedIssueWriteProjects(t, database)
	apitest.SeedExec(t, database, "another project", `insert into projects (key, name, default_assignee) values ('ELSE', 'ELSE', 'alice')`)
	for rank, issue := range map[string][2]string{"A": {"PRIV-1", "todo"}, "B": {"PRIV-2", "done"}, "C": {"ELSE-1", "todo"}} {
		apitest.SeedIssueWriteRow(t, database, issue[0], "", issue[1], rank, nil)
	}
	apitest.SeedExec(t, database, "open questions on the issues", `insert into asks (issue_key, author, question)
		select unnest(array['PRIV-1', 'PRIV-1', 'PRIV-2', 'ELSE-1', 'ELSE-1', 'ELSE-1', 'ELSE-1']), '{"kind":"user","id":"alice"}', 'Which way?'`)
	request, owner := testserver.NewListedTour(t, database, true, nil), testserver.NewListedTour(t, database, false, nil)
	document := apitest.UploadDocument(t, request.Handler, "/api/v1/projects/PRIV", "notes.md", "# Notes\n\nThe notes.\n").Artifact.ID
	apitest.SeedExec(t, database, "an open question on the project's document", `insert into asks (artifact_id, author, question)
		values ($1, '{"kind":"user","id":"alice"}', 'Which way?')`, document)
	caller := testserver.NewBrokerCaller(t)
	session := apitest.LiveNamedToken(caller.Jkt)
	session.Projects = []string{"PRIV"}
	for _, tour := range []*testserver.RouteTour{request, owner} {
		tour.BrokerSays("the-listed-session", session)
		tour.BrokerSays("the-listed-daemon", testserver.LiveDaemonTokenOf(caller.Jkt, "PRIV"))
	}
	bySession := testserver.TourCaller{Token: "the-listed-session", Broker: caller}
	byDaemon := testserver.TourCaller{Token: "the-listed-daemon", Broker: caller}
	apitest.RequireTaken(t, "publish the session as the project's controller", testserver.PeopleRequest(t, request, http.MethodPut, apitest.ControllerAPIPath("PRIV"), byDaemon,
		map[string]any{"session": apitest.BrokerTestSession, "revision": 1}), http.StatusOK)
	request.MakePrivateToItsWriter(t, "PRIV")
	apitest.MakeProjectPrivateTo(t, database, api.ServerDepsForTest(request.Served).Events, "ELSE", "bob")
	steps := func(actor map[string]any, steps ...string) map[string]any {
		return map[string]any{"gated_steps": steps, "actor": actor}
	}
	ofSession := map[string]any{"kind": "session", "id": apitest.BrokerTestSession}
	const stored = `select concat_ws(' ', gated_steps::text, proven_sessions) from projects where key = 'PRIV'`
	for _, write := range []struct {
		name, method, target string
		as                   testserver.TourCaller
		body                 any
		before               bool
		stored               string
	}{
		{"the gated steps by a session", http.MethodPatch, "/api/v2/projects/PRIV", bySession, steps(ofSession, "spec"), false, "{spec} f"},
		{"the gated steps by the daemon", http.MethodPatch, "/api/v2/projects/PRIV", byDaemon, steps(apitest.DaemonSessionOf("PRIV"), "criteria", "spec"), false, "{criteria,spec} f"},
		{"the proven sessions on, by the controller", http.MethodPut, "/api/v1/projects/PRIV/proven-sessions", bySession, map[string]any{"actor": ofSession}, false, "{} t"},
		{"the proven sessions off, by the controller", http.MethodDelete, "/api/v1/projects/PRIV/proven-sessions", bySession, nil, true, "{} f"},
	} {
		send := func(tour *testserver.RouteTour) (*httptest.ResponseRecorder, string) {
			apitest.SeedExec(t, database, "the settings before the write", `update projects set gated_steps = '{}', proven_sessions = $1 where key = 'PRIV'`, write.before)
			answer := testserver.PeopleRequest(t, tour, write.method, write.target, write.as, write.body)
			return answer, oneEventID.ReplaceAllString(answer.Body.String(), `"event_ids":[one]`)
		}
		answer, body := send(request)
		apitest.RequireTaken(t, write.name, answer, http.StatusOK)
		if open := apitest.DecodeBody[struct {
			OpenAsks int `json:"open_asks"`
		}](t, answer).OpenAsks; open != 3 {
			t.Errorf("%s answers %d open questions, want the 3 of its open issue and its document", write.name, open)
		}
		var now string
		if err := database.Pool.QueryRow(t.Context(), stored).Scan(&now); err != nil || now != write.stored {
			t.Errorf("%s stores %q (%v), want %q", write.name, now, err, write.stored)
		}
		if whole, wanted := send(owner); whole.Code != answer.Code || body != wanted {
			t.Errorf("%s answers %s, and %d %s on the owner's pool", write.name, body, whole.Code, wanted)
		}
	}
	for _, tour := range []*testserver.RouteTour{request, owner} {
		if refused := testserver.PeopleRequest(t, tour, http.MethodPatch, "/api/v2/projects/ELSE", bySession, steps(ofSession, "spec")); refused.Code != http.StatusForbidden && refused.Code != http.StatusNotFound {
			t.Errorf("the gated steps of a project that the credential does not list answer %d %s", refused.Code, refused.Body)
		}
	}
	listed := apitest.DecodeBody[core.PageForTest[api.ProjectV2ForTest]](t, apitest.WantStatus(t, "list the projects", testserver.PeopleRequest(t, request, http.MethodGet, "/api/v2/projects", bySession, nil), http.StatusOK))
	counts := map[string]int{}
	for _, project := range listed.Items {
		counts[project.Key] = project.OpenAsks
	}
	if want := map[string]int{"PUB": 0, "PRIV": 3, "ELSE": 0}; len(listed.Items) != len(want) || !maps.Equal(counts, want) {
		t.Errorf("a read lists the projects with %v open questions, want %v, those that its caller sees", counts, want)
	}
}
