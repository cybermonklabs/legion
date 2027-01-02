//go:build testhooks

package sight_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAnActorNamesNoProjectThatItsTokenLost(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t, apitest.ServeDelegationForTest)
	key, one := testserver.NewBrokerCaller(t), []string{veiledProject}
	for _, loss := range append(projectLosses(),
		projectLoss{name: "a job's public token", listed: one, lost: one, answer: func(jkt string) ciphertoken.Introspection { return apitest.LiveJobPublicToken(jkt) }},
		projectLoss{name: "a consented token", listed: one, lost: one, answer: func(jkt string) ciphertoken.Introspection {
			return apitest.ConsentedToken(jkt, model.ScopePerson)
		}},
		projectLoss{name: "a delegated token", listed: one, lost: one, answer: func(jkt string) ciphertoken.Introspection {
			answer := apitest.PersonScopedTokenAnswer(jkt)
			answer.Subject, answer.Scope, answer.ProjectScope = answer.Session, "", cipheroauth.ProjectScopeDelegated
			answer.Act = &cipheroauth.Actor{Subject: cipheroauth.LegionDaemonSessionPrefix + veiledProject}
			return answer
		}},
	) {
		answer := loss.after(loss.answer(key.Jkt))
		rig.Broker.Says(loss.name, answer)
		caller, err := rig.Deps.BrokerTokens.Verify(t.Context(), key.Presenting(t, http.MethodGet, "/api/v2/me", loss.name, nil))
		if err != nil {
			t.Fatalf("%s: verify its answer after the loss: %v", loss.name, err)
		}
		actor := core.BrokerSessionActor(caller)
		if actor.Project != nil {
			t.Errorf("%s: its actor names the project %q", loss.name, *actor.Project)
		}
		if !slices.Equal(actor.Credential.Projects, answer.Projects) || !slices.Equal(actor.Credential.LostProjects, loss.lost) {
			t.Errorf("%s: its credential lists %q and lost %q, want %q and %q", loss.name, actor.Credential.Projects, actor.Credential.LostProjects, answer.Projects, loss.lost)
		}
		tie := core.TieOf(actor)
		bound := answer.ProjectScope == cipheroauth.ProjectScopeNamed || answer.ProjectScope == cipheroauth.ProjectScopeDelegated
		if tie.Tied() != bound || tie.Key() != "" || strings.Contains(tie.Named(), veiledProject) {
			t.Errorf("%s: its credential is bound %t to %q (%s), want bound %t to no key", loss.name, tie.Tied(), tie.Key(), tie.Named(), bound)
		}
		for _, project := range []string{veiledProject, keptProject, ""} {
			if is := !bound && project == ""; tie.Is(project) != is || tie.Allows(project) == bound {
				t.Errorf("%s: its binding is to %q %t and leaves it open %t, want %t and %t", loss.name, project, tie.Is(project), tie.Allows(project), is, !bound)
			}
		}
	}
}

func TestAnAnswerWithoutALossGivesOneActorInEachForm(t *testing.T) {
	t.Parallel()
	actorOf := func(name string, answer ciphertoken.Introspection, projects, issued []string) model.Actor {
		t.Helper()
		answer.Projects, answer.IssuedProjects = projects, issued
		caller, err := ciphertoken.SessionCaller(answer)
		if err != nil {
			t.Fatalf("%s: SessionCaller of the projects %q beside the issued %q: %v", name, projects, issued, err)
		}
		return core.BrokerSessionActor(caller)
	}
	for _, loss := range projectLosses() {
		listed := actorOf(loss.name, loss.answer("a-key"), loss.listed, nil)
		if both := actorOf(loss.name, loss.answer("a-key"), loss.listed, loss.listed); both.Credential.LostProjects != nil || !reflect.DeepEqual(both, listed) {
			t.Errorf("%s: an answer that issued just the projects it lists gives %+v with %+v, want %+v with %+v", loss.name, both, both.Credential, listed, listed.Credential)
		}
	}
	for name, answer := range map[string]ciphertoken.Introspection{
		"an account's named token":     apitest.PersonlessAccountToken("a-key"),
		"a full member's named token":  personsToken(lossFullMember, cipheroauth.ProjectScopeNamed)("a-key"),
		"a full member's person token": personsToken(lossFullMember, cipheroauth.ProjectScopePerson)("a-key"),
	} {
		never := actorOf(name, answer, nil, nil)
		for _, issued := range [][]string{nil, {}} {
			if empty := actorOf(name, answer, []string{}, issued); empty.Credential.LostProjects != nil || !reflect.DeepEqual(empty, never) {
				t.Errorf("%s: an empty list beside the issued %#v gives %+v with %+v, want %+v with %+v", name, issued, empty, empty.Credential, never, never.Credential)
			}
		}
	}
}

func TestTheCallerReadsSayThatATokenLostItsProjectAndNotWhich(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	testserver.SeedProject(t, rig, veiledProject, "Veiled")
	seedLossMembers(t, rig.Database, rig.Deps, "")
	never := projectLoss{name: "an account's token that never named a project", answer: apitest.PersonlessAccountToken}
	for _, loss := range append(projectLosses(), never) {
		answer := loss.answer(caller.Jkt)
		bound := answer.ProjectScope == cipheroauth.ProjectScopeNamed && len(loss.lost) > 0
		for _, told := range []struct {
			when   string
			answer ciphertoken.Introspection
			lost   bool
		}{{"before the loss", loss.before(answer), false}, {"after the loss", loss.after(answer), bound}} {
			token := loss.name + " " + told.when
			rig.Broker.Says(token, told.answer)
			for _, path := range []string{"/api/v1/whoami", "/api/v2/me"} {
				read := rig.Serve(caller.Presenting(t, http.MethodGet, path, token, nil))
				apitest.WantStatus(t, "GET "+path+" of "+token, read, http.StatusOK)
				if lost := apitest.DecodeBody[apitest.WhoamiAnswer](t, read).ProjectLost; (lost != nil) != told.lost || told.lost && !*lost {
					t.Errorf("GET %s of %s answers %s, want a true project_lost: %t, and else none", path, token, read.Body, told.lost)
				}
				if told.when == "after the loss" && strings.Contains(read.Body.String(), veiledProject) {
					t.Errorf("GET %s of %s names the lost project: %s", path, token, read.Body)
				}
			}
		}
	}
}

func TestAReaderIsHeldToAListedProjectAndNotToALostOne(t *testing.T) {
	t.Parallel()
	reader := model.Viewer{Sees: []string{keptProject}}
	for listed, want := range map[string][]string{veiledProject: {keptProject, veiledProject}, "": {keptProject}} {
		ctx := core.WithHeldViewer(t.Context(), reader)
		access.HoldListedProjectForTest(ctx, &model.Credential{ResultsOnly: true}, reader, listed)
		if held, carried := core.ViewerFrom(ctx); !carried || !slices.Equal(held.Sees, want) {
			t.Errorf("a reader of %q whose token's project is %q reads %q, want %q", reader.Sees, listed, held.Sees, want)
		}
	}
}

func TestALimitedMembersTokenThatLostItsWholeListReachesNoProject(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	projects := []apitest.ProjectFixture{testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Broker"), testserver.SeedProject(t, rig, veiledProject, "Veiled")}
	seedLossMembers(t, rig.Database, rig.Deps, apitest.BrokerTestProject)
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, veiledProject)
	reads := map[string]string{"read-named": cipheroauth.ScopeRead, "read-person": cipheroauth.ScopeRead}
	for _, scope := range []string{cipheroauth.ProjectScopeNamed, cipheroauth.ProjectScopePerson, "read-named", "read-person"} {
		for person, want := range map[string][3]string{
			lossLimitedMember: {veiledProject, "", apitest.BrokerTestProject},
			lossFullMember:    {apitest.BrokerTestProject + " " + veiledProject, apitest.BrokerTestProject, apitest.BrokerTestProject},
		} {
			answer := personsToken(person, scope)(caller.Jkt)
			if word, reads := reads[scope]; reads {
				answer.Scope = word
			}
			loss := projectLoss{listed: []string{veiledProject}, lost: []string{veiledProject}}
			never := answer
			never.Projects = nil
			for at, told := range []ciphertoken.Introspection{loss.before(answer), loss.after(answer), never} {
				token := strings.Join([]string{person, scope, []string{"before", "after", "never"}[at]}, " ")
				rig.Broker.Says(token, told)
				var seen []string
				for _, project := range projects {
					switch read := rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v2/issues/"+project.Issue, token, nil)); read.Code {
					case http.StatusOK:
						seen = append(seen, project.Key)
					case http.StatusNotFound:
					default:
						t.Fatalf("%s: read %s: status=%d body=%s", token, project.Issue, read.Code, read.Body.String())
					}
				}
				if got := strings.Join(seen, " "); got != want[at] {
					t.Errorf("%s: the token reads the projects %q, want %q", token, got, want[at])
				}
			}
		}
	}
}

func TestAPersonsTokenThatLostItsLastProjectClosesNoIssueOfIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, project, person, kind string
		private                     bool
	}{
		{name: "a limited member's token", project: "LOSTA", person: lossLimitedMember, kind: "restricted"},
		{name: "a full member's token of a private project", project: "LOSTB", person: lossFullMember, kind: "full", private: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewCloseRig(t, tc.project)
			rig.ProtectedMerge(t, 70)
			deps := *api.ServerDepsForTest(rig.Served)
			testserver.SeedMember(t, rig.Database, deps, tc.person, tc.kind, tc.project)
			if tc.private {
				testserver.MakeProjectPrivate(t, rig.Database, deps, tc.project)
			}
			loss := projectLoss{}.of(tc.project)
			key := testserver.NewBrokerCaller(t)
			answer := personsToken(tc.person, cipheroauth.ProjectScopePerson)(key.Jkt)
			listing := testserver.TourCaller{Token: "a-token-that-lists-" + tc.project, Broker: key}
			lost := testserver.TourCaller{Token: "a-token-that-lost-" + tc.project, Broker: key}
			rig.BrokerSays(listing.Token, loss.before(answer))
			rig.BrokerSays(lost.Token, loss.after(answer))
			request, revision := uuid.NewString(), rig.Revision(t)

			testserver.WantCloseError(t, rig.Close(t, lost, request, revision), apicode.IssueNotFound)
			if status, records := rig.Status(t), rig.CloseRecords(t); status == "done" || records != 0 {
				t.Fatalf("the refused close left the issue %s with %d close records, want it open and none", status, records)
			}
			testserver.WantClosed(t, rig.Close(t, listing, request, revision), core.CloseOutcomeClosedForTest)
			testserver.WantCloseError(t, rig.Close(t, lost, request, revision), apicode.IssueNotFound)
		})
	}
}

func TestARepeatedCreateAnswersNoIssueOfALostProject(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	rig.MakePrivate(t)
	loss := lossNamed(t, "a workflow's named token").of(apitest.PrivateTestProject)
	const listing, lost = "a-token-that-lists-the-project", "a-token-that-lost-the-project"
	rig.Broker.Says(listing, loss.before(loss.answer(rig.Caller.Jkt)))
	rig.Broker.Says(lost, loss.after(loss.answer(rig.Caller.Jkt)))
	for _, path := range []string{"/api/v1/issues", "/api/v2/issues"} {
		t.Run(path, func(t *testing.T) {
			key, title := uuid.NewString(), "Filed at "+path+" before the loss"
			create := func(token string) *httptest.ResponseRecorder {
				request := rig.Caller.Presenting(t, http.MethodPost, path, token, map[string]any{
					"project": apitest.PrivateTestProject, "title": title, "force": true,
				})
				request.Header.Set(contracts.IdempotencyKeyHeader, key)
				return rig.Serve(request)
			}
			filed := apitest.CreatedIssue(t, "the create", create(listing))
			again := create(listing)
			if repeated := apitest.CreatedIssue(t, "the repeated create", again); repeated.Key != filed.Key || again.Header().Get(contracts.IdempotencyReplayedHeader) == "" {
				t.Fatalf("the repeated create answered %s, replayed %q, want the stored answer about %s", repeated.Key, again.Header().Get(contracts.IdempotencyReplayedHeader), filed.Key)
			}
			refused := create(lost)
			if body := refused.Body.String(); refused.Code != http.StatusNotFound || refusalCode(refused) != apicode.NotFound.V1Name() ||
				strings.Contains(body, filed.Key) || strings.Contains(body, title) {
				t.Errorf("the repeated create after the loss: status=%d body=%s, want 404 %s without the issue", refused.Code, body, apicode.NotFound.V1Name())
			}
		})
	}
}

func TestALostProjectIsNotTheEmptyTeamProjectOfARecord(t *testing.T) {
	t.Parallel()
	source, taker, team, take := testserver.ManualOutsideTask(t)
	attempt, binding := take(), uuid.NewString()
	worker := taker.Worker(t, "session-of-the-outside-worker")
	apitest.WantStatus(t, "bind the outside worker", source.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, taker.Daemon, map[string]any{
		"team_run": team, "session": worker.Token, "binding_id": binding, "readiness_revision": source.LaunchRevision(t, attempt),
	}), http.StatusOK)
	facts := report.Facts{Summary: "Made the work", Commit: apitest.TaskWorkflowHead, Body: "{}"}
	apitest.WantStatus(t, "report the outside work", source.Submit(t, attempt, binding, worker, facts), http.StatusOK)
	apitest.SeedExec(t, source.Database, "an attempt that names no team project",
		`update workflow_task_attempts set team_project = '' where issue_key = $1 and id = $2::uuid`, source.Issue.Key, attempt)

	names, told := source.BrokerAnswer(worker.Token)
	if !told || len(names.Projects) != 1 {
		t.Fatalf("the worker's token lists %q, want one project", names.Projects)
	}
	lost, never := names, names
	lost.Projects, lost.IssuedProjects = []string{}, names.Projects
	never.Projects = nil
	for _, token := range []struct {
		name   string
		answer ciphertoken.Introspection
		status int
		code   string
	}{
		{"a token that names its project", names, http.StatusForbidden, "RUN_REPORT_FORBIDDEN"},
		{"a token that lost its project", lost, http.StatusForbidden, "RUN_REPORT_FORBIDDEN"},
		{"a token that never had a project", never, http.StatusOK, ""},
	} {
		source.BrokerSays(token.name, token.answer)
		answered := source.Submit(t, attempt, binding, testserver.TourCaller{Token: token.name, Broker: worker.Broker}, facts)
		if answered.Code != token.status || refusalCode(answered) != token.code {
			t.Errorf("%s repeats the report of an attempt without a team project: %d %s, want %d %s", token.name,
				answered.Code, strings.TrimSpace(answered.Body.String()), token.status, token.code)
		}
	}
}

func TestARepeatedReportIsRefusedOnceTheWorkersPersonIsOffTheProjectsList(t *testing.T) {
	t.Parallel()
	const limited = "limited@example.com"
	rig := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "work", "role": "implementer"})
	project, deps := core.LegionProjectOfForTest(rig.Issue.Key), *api.ServerDepsForTest(rig.Served)
	testserver.SeedMember(t, rig.Database, deps, limited, "restricted", project)
	attempt, worker := rig.Take(t, "work", rig.Team), rig.Worker(t, "session-of-a-limited-members-agent")
	answer, _ := rig.BrokerAnswer(worker.Token)
	answer.Person = limited
	rig.BrokerSays(worker.Token, answer)
	made := report.Submission{Launch: 1, BindingID: rig.Confirm(t, attempt, rig.Team, worker), Facts: report.Facts{
		Summary: "Made the work", Commit: apitest.TaskWorkflowHead, Body: "{}",
	}}
	key := uuid.NewString()
	submit := func(attempt string) *httptest.ResponseRecorder {
		return rig.Serve(rig.ReportRequest(t, attempt, worker, made, key))
	}

	taken := apitest.WantStatus(t, "the report while the person is on the project's list", submit(attempt), http.StatusOK)
	receipt := apitest.DecodeBody[report.Receipt](t, taken).ID
	takeOffTheList(t, rig.Database, deps, project, limited)
	absent := uuid.NewString()
	refused, missing := submit(attempt), submit(absent)
	apitest.RequireRefused(t, refused, http.StatusForbidden, apicode.ProjectScope.Name())
	if want := strings.ReplaceAll(missing.Body.String(), absent, attempt); refused.Code != missing.Code || refused.Body.String() != want || strings.Contains(refused.Body.String(), receipt) {
		t.Errorf("the repeat answers %s, and the report of a run that does not exist %d %s, want one refusal that names nothing of receipt %s",
			refused.Body, missing.Code, missing.Body, receipt)
	}
	testserver.SeedMember(t, rig.Database, deps, limited, "restricted", project)
	repeated := apitest.WantStatus(t, "the repeat once the person is on the list again", submit(attempt), http.StatusOK)
	if got := apitest.DecodeBody[report.Receipt](t, repeated).ID; got != receipt || !apitest.Replayed(repeated) {
		t.Errorf("the repeat answers receipt %s (replayed: %t), want the stored answer with %s", got, apitest.Replayed(repeated), receipt)
	}
}

func TestAResultsTokenThatLostItsProjectWritesNoResult(t *testing.T) {
	t.Parallel()
	for _, target := range []struct {
		name, project string
		repositories  map[string]string
	}{
		{name: "its own project", project: apitest.SpecResultsProject},
		{name: "another project of the run's repository", project: "OTHER", repositories: map[string]string{
			apitest.SpecResultsProject: "example-org/another-repo", "OTHER": apitest.SpecResultsRepository,
		}},
	} {
		t.Run(target.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewSpecResultsRig(t)
			for _, project := range slices.Sorted(maps.Keys(target.repositories)) {
				testserver.SetDefaultRepository(t, rig.Handler, project, target.repositories[project])
			}
			lost := rig.Token(func(answer *ciphertoken.Introspection) {
				answer.IssuedProjects, answer.Projects = answer.Projects, []string{}
			})
			rig.RefusedWith(t, rig.Post(t, target.project, lost, apitest.PassOf(apitest.ProbeCheck)), http.StatusForbidden, apicode.ProjectScope.Name())
		})
	}
}
