//go:build testhooks

package access_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAnActorNamesNoProjectThatItsTokenLost(t *testing.T) {
	t.Parallel()
	for _, loss := range projectLosses() {
		answer := loss.after(loss.answer("a-key"))
		caller, err := ciphertoken.SessionCaller(answer)
		if err != nil {
			t.Fatalf("%s: SessionCaller: %v", loss.name, err)
		}
		actor := core.BrokerSessionActor(caller)
		if actor.Project != nil {
			t.Errorf("%s: its actor names the project %q", loss.name, *actor.Project)
		}
		if !slices.Equal(actor.Credential.Projects, answer.Projects) || actor.Credential.LostProjects != (len(answer.Projects) == 0) {
			t.Errorf("%s: its credential lists %q and lost its list %t, want %q", loss.name, actor.Credential.Projects, actor.Credential.LostProjects, answer.Projects)
		}
		tie, bound := core.TieOf(actor), answer.ProjectScope == ciphertoken.ProjectScopeNamed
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

func TestAReaderIsHeldToAListedProjectAndNotToALostOne(t *testing.T) {
	t.Parallel()
	reader := model.Viewer{Sees: []string{keptProject}}
	for listed, want := range map[string][]string{veiledProject: {keptProject, veiledProject}, "": {keptProject}} {
		ctx := core.WithHeldViewer(t.Context(), reader)
		api.HoldListedProjectForTest(ctx, reader, listed)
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
	reads := map[string]string{"read-named": ciphertoken.ScopeRead, "read-person": ciphertoken.ScopeRead}
	for _, scope := range []string{ciphertoken.ProjectScopeNamed, ciphertoken.ProjectScopePerson, "read-named", "read-person"} {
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
			answer := personsToken(tc.person, ciphertoken.ProjectScopePerson)(key.Jkt)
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
	lost.Projects, lost.OmittedProjects = nil, names.Projects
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
