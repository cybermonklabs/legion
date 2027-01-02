//go:build testhooks

package writes_test

import (
	"net/http"
	"net/url"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func brokerIssuePath(issue string) string { return "/api/v2/issues/" + issue + "?exclude=artifacts" }

func brokerSpecPath(issue string) string {
	return "/api/v2/artifacts?issue=" + issue + "&slug=spec&include=text"
}

func brokerAskPath(ask string) string { return "/api/v2/asks/" + ask }

func (f judgeDispatchFixture) judgeExchange(t *testing.T, path string, reads readMembers) brokerExchange {
	t.Helper()
	response := f.rig.Serve(f.Class(judgeFixtureService).Request(t, http.MethodGet, path, nil))
	return brokerExchangeOf(t, "judge", path, response, reads)
}

func (f judgeDispatchFixture) issueExchange(t *testing.T, issue string) brokerExchange {
	t.Helper()
	return f.judgeExchange(t, brokerIssuePath(issue), readMembers{"key": nil, "title": nil, "status": nil, "assignee": nil})
}

func (f judgeDispatchFixture) specExchange(t *testing.T, issue string) brokerExchange {
	t.Helper()
	return f.judgeExchange(t, brokerSpecPath(issue), readMembers{"items": {"issue_key": nil, "slug": nil, "kind": nil, "markdown": nil}})
}

func (f judgeDispatchFixture) askExchange(t *testing.T, ask string) brokerExchange {
	t.Helper()
	return f.judgeExchange(t, brokerAskPath(ask), readMembers{
		"id": nil, "issue_key": nil, "state": nil, "question": nil,
		"options": {"label": nil}, "answer": {"user": nil, "selected": nil, "text": nil},
	})
}

func (f judgeDispatchFixture) accountExchange(t *testing.T, path, person string, reads readMembers) brokerExchange {
	t.Helper()
	if person != "" {
		path += "?" + url.Values{"person": {person}}.Encode()
	}
	response := apitest.AgentRequest(t, f.rig.Handler, http.MethodGet, path, nil, f.issuer.MintMethod(t, apitest.ServiceTokenAudience))
	return brokerExchangeOf(t, "project-access", path, response, reads)
}

func (f judgeDispatchFixture) personExchange(t *testing.T, person string) brokerExchange {
	t.Helper()
	return f.accountExchange(t, "/api/internal/access/person", person, readMembers{"member_kind": nil, "held": nil, "as_of": nil, "not_held_until": nil})
}

func (f judgeDispatchFixture) membershipExchange(t *testing.T, project, person string) brokerExchange {
	t.Helper()
	return f.accountExchange(t, "/api/internal/projects/"+project+"/membership", person, readMembers{
		"project": nil, "visibility": nil, "owner": nil, "person": nil, "member_kind": nil, "visible": nil, "slack_channels": nil,
	})
}

func (f judgeDispatchFixture) addMember(t *testing.T, person string) {
	t.Helper()
	apitest.SeedExec(t, f.rig.Database, "add a member", `insert into people (email, member_kind) values ($1, 'full') on conflict (email) do nothing`, person)
}

func TestDispatchAnswersTheJudgesReadsOfASpecAndAnAsk(t *testing.T) {
	t.Parallel()
	f := newJudgeDispatchFixture(t)
	const permission = "The release job may read SHARED_KEY."
	issue := func(title string, fields map[string]any) string {
		return f.rig.Issue(t, apitest.BrokerTestProject, title, fields)
	}
	permits := issue("A spec that permits", map[string]any{"spec": "# Release\n\n## Requirements\n\n" + permission})
	silent := issue("A spec that permits nothing", map[string]any{"spec": "# Release\n\n## Requirements\n\nShip it."})
	bare, unspecified := issue("An empty spec", nil), issue("No documents", nil)
	f.withoutSpec(t, unspecified)
	renamed := issue("Another document named spec", nil)
	uploaded := f.rig.AsPerson(t, http.MethodPost, "/api/v2/issues/"+renamed+"/artifacts", map[string]string{"name": "notes.md", "content": permission})
	apitest.RequireTaken(t, "a document", uploaded, http.StatusCreated)
	apitest.SeedExec(t, f.rig.Database, "name the document spec", `update artifacts set name = 'spec' where id = $1`,
		apitest.DecodeBody[struct{ Artifact struct{ ID string } }](t, uploaded).Artifact.ID)
	allowed := f.answeredAsk(t, bare, "May the release job read SHARED_KEY?")
	other := f.answeredAsk(t, bare, "May the release job ship?")

	var exchanges []brokerExchange
	for _, issue := range []string{permits, silent, bare, unspecified, renamed} {
		exchanges = append(exchanges, f.issueExchange(t, issue), f.specExchange(t, issue))
	}
	holdBrokerExchanges(t, "packages/envoy/internal/cipher/judge/testdata/spec-and-ask-answers.json",
		append(exchanges, f.askExchange(t, allowed), f.askExchange(t, other))...)
}

func (f judgeDispatchFixture) withoutSpec(t *testing.T, issue string) {
	t.Helper()
	apitest.SeedExec(t, f.rig.Database, "take the issue's spec from its slug",
		`update artifacts set slug = 'notes', name = 'notes' where slug = 'spec' and issue_key = $1`, issue)
	if page := judgeFixtureRead[struct{ Items []any }](t, f, f.judge, brokerSpecPath(issue)); len(page.Items) != 0 {
		t.Fatalf("the spec read of %s answers %v; want no document", issue, page.Items)
	}
}

func TestDispatchAnswersTheReadsOfTheBrokersJudgeCheck(t *testing.T) {
	t.Parallel()
	f := newJudgeDispatchFixture(t)
	decision := map[string]any{"spec": "# Decision\n\nShip it."}
	public := f.rig.Issue(t, apitest.BrokerTestProject, "A public decision", decision)
	private := f.rig.Issue(t, apitest.PrivateTestProject, "A private decision", decision)
	unspecified := f.rig.Issue(t, apitest.BrokerTestProject, "No documents", nil)
	f.withoutSpec(t, unspecified)
	publicAsk, privateAsk, unspecifiedAsk := f.answeredAsk(t, public, "Ship it?"), f.answeredAsk(t, private, "Ship it?"), f.answeredAsk(t, unspecified, "Ship it?")
	f.rig.MakePrivate(t)
	holdBrokerExchanges(t, "packages/envoy/cmd/cipherd/testdata/judge-dispatch-check-answers.json",
		f.issueExchange(t, public), f.specExchange(t, public), f.askExchange(t, publicAsk),
		f.issueExchange(t, private), f.askExchange(t, privateAsk),
		f.issueExchange(t, unspecified), f.specExchange(t, unspecified), f.askExchange(t, unspecifiedAsk),
	)
}

func TestDispatchAnswersTheBrokersProjectReadsAsTheOldRoutesDo(t *testing.T) {
	t.Parallel()
	f := newJudgeDispatchFixture(t)
	const member, restricted, stranger = "another-member@example.com", "restricted-reader@example.com", "nobody-here@example.com"
	f.rig.MakePrivate(t)
	apitest.SeedExec(t, f.rig.Database, "add a restricted member", `insert into people (email, member_kind) values ($1, 'restricted')`, restricted)
	account := f.issuer.MintMethod(t, apitest.ServiceTokenAudience)
	answer := func(path string) (int, map[string]any) {
		response := apitest.AgentRequest(t, f.rig.Handler, http.MethodGet, path, nil, account)
		body := apitest.DecodeBody[map[string]any](t, response)
		if response.Code != http.StatusOK {
			return response.Code, map[string]any{"code": body["code"]}
		}
		delete(body, "as_of")
		return response.Code, body
	}
	people := []string{apitest.BrokerTestPerson, restricted, stranger}
	var paths []string
	for _, person := range people {
		paths = append(paths, "/access/person?person="+person)
		for _, project := range []string{apitest.BrokerTestProject, apitest.PrivateTestProject, "NOSUCH"} {
			paths = append(paths, "/projects/"+project+"/membership?person="+person)
		}
	}
	for _, path := range append(paths, "/projects/"+apitest.PrivateTestProject+"/membership") {
		newStatus, now := answer("/api/internal" + path)
		for _, version := range []string{"/api/v1", "/api/v2"} {
			if oldStatus, old := answer(version + path); oldStatus != newStatus || !reflect.DeepEqual(old, now) {
				t.Errorf("GET %s answers %d %v on /api/internal, want %d %v as on %s", path, newStatus, now, oldStatus, old, version)
			}
		}
	}

	f.addMember(t, apitest.BrokerTestPerson)
	f.addMember(t, member)
	exchanges := []brokerExchange{f.membershipExchange(t, apitest.PrivateTestProject, "")}
	for _, person := range []string{apitest.BrokerTestPerson, member, restricted, stranger} {
		exchanges = append(exchanges, f.personExchange(t, person),
			f.membershipExchange(t, apitest.BrokerTestProject, person), f.membershipExchange(t, apitest.PrivateTestProject, person))
	}
	holdBrokerExchanges(t, "packages/envoy/internal/cipher/projectaccess/testdata/dispatch-answers.json",
		append(exchanges, f.membershipExchange(t, "NOSUCH", apitest.BrokerTestPerson))...)
}

func TestDispatchAnswersTheBrokersReadsOfAProjectsRepositories(t *testing.T) {
	t.Parallel()
	issuer := apitest.NewServiceTokenIssuer(t)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		Oidc: issuer.Verifier(t), ProjectRepositoryReaders: []core.ServiceSubject{{Subject: apitest.ProjectRepositoryReader}},
	})
	apitest.CreateTestProject(t, rig.Handler, "PRIV", "EMPTY")
	apitest.SeedExec(t, rig.Database, "the private project's owner, visibility and default repository",
		`update projects set owner = 'alice', visibility = 'private', default_repo = 'acme/widgets' where key = 'PRIV'`)
	apitest.SeedExec(t, rig.Database, "the private project's issues", `
		insert into issues (key, project_key, number, title, status, repo, created_by, rank) values
			('PRIV-1', 'PRIV', 1, 'Names a repository', 'todo', 'acme/gadgets', '{"kind":"user","id":"alice"}', 'U1'),
			('PRIV-2', 'PRIV', 2, 'Names another', 'todo', 'Other/Thing', '{"kind":"user","id":"alice"}', 'U2'),
			('PRIV-3', 'PRIV', 3, 'Takes the default', 'todo', null, '{"kind":"user","id":"alice"}', 'U3')`)
	exchange := func(project, token string) brokerExchange {
		path := "/api/internal/projects/" + project + "/repositories"
		return brokerExchangeOf(t, "project-access", path, apitest.AgentRequest(t, rig.Handler, http.MethodGet, path, nil, token), nil)
	}
	reader, unlisted := issuer.MintAs(t, apitest.ProjectRepositoryReader), issuer.MintMethod(t, apitest.ServiceTokenAudience)
	holdBrokerExchanges(t, "packages/envoy/internal/cipher/projectrepos/testdata/dispatch-answers.json",
		exchange("PRIV", reader), exchange("EMPTY", reader), exchange("GONE", reader))
	holdBrokerExchanges(t, "packages/envoy/internal/cipher/projectrepos/testdata/unlisted-service-answer.json", exchange("PRIV", unlisted))
}
