//go:build testhooks

package sight_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestABoundTokenReachesAPrivateProjectOnlyWhereItsPersonSeesIt(t *testing.T) {
	t.Parallel()
	const bound, other, public, none = "BOUND", "OTHER", "PUBLIC", ""
	private := map[string]bool{bound: true, other: true, public: false, none: false}
	named := model.Credential{ProjectScope: cipheroauth.ProjectScopeNamed, Projects: []string{bound}}
	results := model.Credential{ResultsOnly: true, Projects: []string{bound}}
	seesAll := model.Viewer{Open: true, Sees: []string{bound, other, public}}
	seesOther := model.Viewer{Open: true, Sees: []string{other, public}}
	limited := func(reader model.Viewer) model.Viewer {
		reader.Open, reader.Restricted = false, true
		return reader
	}
	for _, row := range []struct {
		name    string
		token   model.Credential
		lost    bool
		reader  model.Viewer
		reaches []string
	}{
		{"a full member who sees its project", named, false, seesAll, []string{none, bound, public}},
		{"a full member who does not see its project", named, false, seesOther, []string{none, public}},
		{"a limited member who sees its project", named, false, limited(seesAll), []string{bound}},
		{"a limited member who does not see its project", named, false, limited(seesOther), nil},
		{"a results token of a person who does not see its project", results, false, limited(seesOther), []string{bound}},
		{"a full member who sees the project it lost", named, true, seesAll, []string{none, public}},
		{"a full member who does not see the project it lost", named, true, seesOther, []string{none, public}},
		{"a limited member who sees the project it lost", named, true, limited(seesAll), nil},
		{"a limited member who does not see the project it lost", named, true, limited(seesOther), nil},
		{"a results token that lost its project", results, true, limited(seesAll), nil},
	} {
		token := row.token
		actor := model.Actor{Kind: "session", ID: "ses_bound", Project: new(bound), Credential: &token}
		if row.lost {
			token.Projects, token.LostProjects, actor.Project = nil, []string{bound}, nil
		}
		tie := core.TieOf(actor)
		if !tie.Tied() {
			t.Errorf("%s: the token counts as one that is bound to no project", row.name)
		}
		for _, project := range slices.Sorted(maps.Keys(private)) {
			got := access.CredentialCovers(tie.Credential(row.reader, &token), project, private[project])
			if want := slices.Contains(row.reaches, project); got != want {
				t.Errorf("%s: reaches %q (private %t) = %t, want %t", row.name, project, private[project], got, want)
			}
		}
	}
}

type reachAttempt struct {
	name     string
	fullOnly bool
	send     func(token, issue, project string) *httptest.ResponseRecorder
}

func reachAttempts(t *testing.T, rig *testserver.PrivateProjectRig) []reachAttempt {
	return []reachAttempt{
		{"a v1 read of the issue", false, func(token, issue, _ string) *httptest.ResponseRecorder {
			return rig.Send(t, token, http.MethodGet, "/api/v1/issues/"+issue, nil)
		}},
		{"a v2 read of the issue", false, func(token, issue, _ string) *httptest.ResponseRecorder {
			return rig.Send(t, token, http.MethodGet, "/api/v2/issues/"+issue, nil)
		}},
		{"a comment on the issue", false, func(token, issue, _ string) *httptest.ResponseRecorder {
			return rig.Send(t, token, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A remark."})
		}},
		{"a new title of the issue", false, func(token, issue, _ string) *httptest.ResponseRecorder {
			return rig.Send(t, token, http.MethodPatch, "/api/v2/issues/"+issue, map[string]any{"title": "Another title"})
		}},
		{"a new issue of the project", true, func(token, _, project string) *httptest.ResponseRecorder {
			return rig.Send(t, token, http.MethodPost, "/api/v2/issues", map[string]any{"project": project, "title": "A new issue", "force": true})
		}},
	}
}

func takeOffTheList(t *testing.T, database *store.Store, deps core.Deps, project, person string) {
	t.Helper()
	apitest.AccessWrite(t, database, "take "+person+" off "+project+"'s access list", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, deps.Events, project, access.PrincipalPerson, person, model.Actor{Kind: "user", ID: apitest.BrokerTestPerson})
		return err
	})
}

func TestALimitedMembersTokenWritesToAnOpenProjectOnlyWhileItsPersonSeesIt(t *testing.T) {
	t.Parallel()
	const limited, agent, daemon = "limited@example.com", "the token of a limited member's agent", "the project's daemon's token, acting for the limited member"
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issue := rig.Issue(t, apitest.BrokerTestProject, "An issue of the open project", nil)
	testserver.SeedMember(t, rig.Database, rig.Deps, limited, "restricted", "")
	for token, answer := range map[string]ciphertoken.Introspection{agent: apitest.LiveNamedToken(rig.Caller.Jkt), daemon: testserver.LiveDaemonToken(rig.Caller.Jkt)} {
		answer.Person = limited
		rig.Broker.Says(token, answer)
	}
	made := func(what, under string, body map[string]any) *httptest.ResponseRecorder {
		answer := rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+issue+under, body)
		apitest.RequireTaken(t, what, answer, http.StatusCreated)
		return answer
	}
	document := apitest.DecodeBody[apitest.UploadedArtifact](t, made("add a document", "/artifacts", map[string]any{"name": "notes.md", "content": "A note."})).Artifact.ID
	comment := apitest.DecodeBody[model.Comment](t, made("add a comment", "/comments", map[string]any{"body": "A remark of a person."})).ID
	absentID := uuid.NewString()
	type write struct {
		name, method, under, target, absent, path, key string
		body                                           map[string]any
	}
	writes := []write{
		{"a comment", http.MethodPost, "/issues/", issue, apitest.MissingIssue, "/comments", uuid.NewString(), map[string]any{"body": "A remark."}},
		{"a title", http.MethodPatch, "/issues/", issue, apitest.MissingIssue, "", uuid.NewString(), map[string]any{"title": "Another title"}},
		{"an edit of a document", http.MethodPost, "/artifacts/", document, absentID, "/edits", uuid.NewString(), map[string]any{"ops": []any{map[string]any{"op": "insert", "after": "end", "markdown": "Another note."}}}},
		{"a follower of a comment", http.MethodPut, "/comments/", comment, absentID, "/followers/" + apitest.BrokerTestSession, uuid.NewString(), nil},
	}
	send := func(token, target string, write write) *httptest.ResponseRecorder {
		request := rig.Caller.Presenting(t, write.method, "/api/v2"+write.under+target+write.path, token, write.body)
		request.Header.Set(contracts.IdempotencyKeyHeader, write.key)
		return rig.Serve(request)
	}
	refusedAsMissing := func(when string) {
		t.Helper()
		before := rig.Written(t, issue)
		for _, write := range writes {
			refused, absent := send(agent, write.target, write), send(agent, write.absent, write)
			if want := strings.ReplaceAll(absent.Body.String(), write.absent, write.target); refused.Code < http.StatusBadRequest || refused.Code != absent.Code || refused.Body.String() != want {
				t.Errorf("%s, %s answers %d %s, and on a target that does not exist %d %s, want one refusal",
					when, write.name, refused.Code, refused.Body, absent.Code, absent.Body)
			}
		}
		if after := rig.Written(t, issue); after != before {
			t.Errorf("%s, the refused writes changed %s to %s", when, before, after)
		}
	}

	refusedAsMissing("before the person is on the project's list")
	testserver.SeedMember(t, rig.Database, rig.Deps, limited, "restricted", apitest.BrokerTestProject)
	for _, write := range writes {
		if taken := send(agent, write.target, write); taken.Code >= http.StatusBadRequest {
			t.Errorf("while the person is on the project's list, %s answers %d %s, want it taken", write.name, taken.Code, taken.Body)
		}
	}
	takeOffTheList(t, rig.Database, rig.Deps, apitest.BrokerTestProject, limited)
	refusedAsMissing("repeated after the person left the project's list")

	own := write{name: "a title", method: http.MethodPatch, under: "/issues/", key: uuid.NewString(), body: map[string]any{"title": "Retitled by the daemon"}}
	if taken := send(daemon, issue, own); taken.Code != http.StatusOK {
		t.Errorf("%s by %s answers %d %s, want it taken", own.name, daemon, taken.Code, taken.Body)
	}
}

func TestATokenThatLostItsProjectReachesNoOtherPrivateProject(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	hidden := rig.Issue(t, apitest.PrivateTestProject, "An issue of the private project", nil)
	open := rig.Issue(t, apitest.BrokerTestProject, "An issue of the public project", nil)
	apitest.RequireTaken(t, "create the project to lose",
		rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": veiledProject, "name": veiledProject}), http.StatusCreated)
	rig.MakePrivate(t)
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, veiledProject)
	attempts := reachAttempts(t, rig)
	refusedAsMissing := func(who, token string) {
		for _, attempt := range attempts {
			before := rig.Written(t, hidden)
			refused, absent := attempt.send(token, hidden, apitest.PrivateTestProject), attempt.send(token, apitest.MissingIssue, apitest.MissingProject)
			want := strings.NewReplacer(apitest.MissingIssue, hidden, apitest.MissingProject, apitest.PrivateTestProject).Replace(absent.Body.String())
			if refused.Code < http.StatusBadRequest || refused.Code != absent.Code || refused.Body.String() != want {
				t.Errorf("%s: %s in the private project answers %d %s, and in one that does not exist %d %s, want one refusal",
					who, attempt.name, refused.Code, refused.Body, absent.Code, absent.Body)
			}
			if after := rig.Written(t, hidden); after != before {
				t.Errorf("%s: %s in the private project changed %s to %s", who, attempt.name, before, after)
			}
		}
	}
	reaches := func(who, token, kind, issue, project string, want bool) {
		for _, attempt := range attempts {
			if kind == "restricted" && attempt.fullOnly {
				continue
			}
			if answer := attempt.send(token, issue, project); (answer.Code < http.StatusBadRequest) != want {
				t.Errorf("%s: %s in %s answers %d %s, want it taken: %t", who, attempt.name, project, answer.Code, answer.Body, want)
			}
		}
	}
	newProject := func(token, key string) (int, string) {
		answer := rig.Send(t, token, http.MethodPost, "/api/v1/projects", map[string]any{"key": key, "name": key})
		return answer.Code, refusalCode(answer)
	}
	for _, person := range []struct {
		name, kind string
		listed     bool
		projects   [2]string
	}{
		{"a full member on the private project's list", "full", true, [2]string{"FONA", "FONB"}},
		{"a full member off the private project's list", "full", false, [2]string{"FOFFA", "FOFFB"}},
		{"a limited member on the private project's list", "restricted", true, [2]string{"LONA", "LONB"}},
		{"a limited member off the private project's list", "restricted", false, [2]string{"LOFFA", "LOFFB"}},
	} {
		login := strings.ToLower(person.projects[0]) + "@example.com"
		testserver.SeedMember(t, rig.Database, rig.Deps, login, person.kind, veiledProject)
		testserver.SeedMember(t, rig.Database, rig.Deps, login, person.kind, apitest.BrokerTestProject)
		if person.listed {
			testserver.SeedMember(t, rig.Database, rig.Deps, login, person.kind, apitest.PrivateTestProject)
		}
		for _, scope := range []string{cipheroauth.ProjectScopeNamed, cipheroauth.ProjectScopePerson} {
			who := person.name + ", by a token of scope " + scope
			token := func(state string, issued, projects []string) string {
				answer := personsToken(login, scope)(rig.Caller.Jkt)
				answer.IssuedProjects, answer.Projects = issued, projects
				rig.Broker.Says(who+" "+state, answer)
				return who + " " + state
			}
			lost := token("that lost its project", []string{veiledProject}, []string{})
			never := token("that never named one", nil, nil)
			names := token("that names the private project", nil, []string{apitest.PrivateTestProject})

			refusedAsMissing(who+" that lost its project", lost)
			if person.listed {
				reaches(who+" that names the private project", names, person.kind, hidden, apitest.PrivateTestProject, true)
			} else {
				refusedAsMissing(who+" that names the private project", names)
			}
			reaches(who+" that lost its project", lost, person.kind, open, apitest.BrokerTestProject, person.kind == "full")
			reaches(who+" that never named one", never, person.kind, open, apitest.BrokerTestProject, true)
			if scope != cipheroauth.ProjectScopeNamed || person.kind != "full" {
				continue
			}
			if status, code := newProject(lost, person.projects[0]); status != http.StatusForbidden || code != apicode.ProjectScopeDeployment.V1Name() {
				t.Errorf("%s that lost its project: a new project answers %d %s, want 403 %s", who, status, code, apicode.ProjectScopeDeployment.V1Name())
			}
			if status, code := newProject(never, person.projects[1]); code == apicode.ProjectScopeDeployment.V1Name() {
				t.Errorf("%s that never named one: a new project answers %d %s, want no refusal of a bound token", who, status, code)
			}
		}
	}
}

func TestATokenFilesNoIssueInAPrivateProjectThatItsPersonDoesNotSee(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	held := rig.Issue(t, apitest.PrivateTestProject, "An issue of the private project", nil)
	rig.MakePrivate(t)
	unseen := rig.NamingTokenOf(apitest.UnlistedPerson)
	for _, path := range []string{"/api/v1/issues", "/api/v2/issues"} {
		create := func(token, project string) func() *httptest.ResponseRecorder {
			return func() *httptest.ResponseRecorder {
				return rig.Send(t, token, http.MethodPost, path, map[string]any{"project": project, "title": "Filed by a token at " + path, "force": true})
			}
		}
		rig.RefusedAsMissing(t, []string{held}, http.StatusNotFound, "NOT_FOUND", apitest.PrivateTestProject, apitest.MissingProject,
			create(unseen, apitest.PrivateTestProject), create(unseen, apitest.MissingProject))
		apitest.RequireTaken(t, "the create at "+path+" by the token of a person who sees the project", create(apitest.NamingToken, apitest.PrivateTestProject)(), http.StatusCreated)
	}
}
