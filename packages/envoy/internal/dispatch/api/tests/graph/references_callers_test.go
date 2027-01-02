//go:build testhooks

package graph_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type referencesReader struct {
	name                   string
	readsHidden, readsSome bool
	get                    func(target string) *httptest.ResponseRecorder
}

func referencesReaders(t *testing.T, rig *testserver.BrokerTokenRig, project string) []referencesReader {
	t.Helper()
	const restricted = "carol@example.com"
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.BrokerTestPerson, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, restricted, "restricted", project)
	person := func(login string) func(string) *httptest.ResponseRecorder {
		return func(target string) *httptest.ResponseRecorder {
			return rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, target, nil, "", ""), login))
		}
	}
	agent := func(person string, projects ...string) func(string) *httptest.ResponseRecorder {
		send := rig.AgentOf(t, person, projects...)
		return func(target string) *httptest.ResponseRecorder { return send(http.MethodGet, target, nil) }
	}
	service, token := testserver.NewBrokerCaller(t), "a-service-"+uuid.NewString()
	rig.Broker.Says(token, apitest.ServiceOnlyToken(service.Jkt))
	return []referencesReader{
		{name: "a person who sees both projects", readsHidden: true, get: person(apitest.BrokerTestPerson)},
		{name: "a person who sees one", get: person("bob")},
		{name: "a restricted member of one", readsSome: true, get: person(restricted)},
		{name: "a token of one project", get: agent(apitest.BrokerTestPerson, project)},
		{name: "a session", get: agent("bob")},
		{name: "a credential that names nobody", get: func(target string) *httptest.ResponseRecorder {
			return rig.Serve(service.Presenting(t, http.MethodGet, target, token, nil))
		}},
	}
}

func seedMention(t *testing.T, rig *testserver.BrokerTokenRig, fromKind, fromID, toKind, toID string) {
	t.Helper()
	apitest.SeedExec(t, rig.Database, "a link from "+fromKind+" to "+toKind,
		`insert into refs (from_kind, from_id, to_kind, to_id, kind, created_at) values ($1, $2, $3, $4, 'mentions', now())`, fromKind, fromID, toKind, toID)
}

func newLinkedProjects(t *testing.T) (rig *testserver.BrokerTokenRig, open, hidden apitest.ProjectFixture) {
	t.Helper()
	rig = testserver.NewBrokerTokenRig(t)
	open, hidden = testserver.SeedProject(t, rig, "OPEN", "Open"), testserver.SeedProject(t, rig, "HIDDEN", "Hidden")
	for _, link := range [][4]string{
		{"comment", open.Comment, "issue", open.Issue}, {"comment", hidden.Comment, "issue", open.Issue},
		{"message", open.Message, "artifact", open.Key + "/notes-md"}, {"message", hidden.Message, "artifact", open.Key + "/notes-md"},
		{"artifact", open.Document, "issue", open.Issue}, {"artifact", open.Document, "issue", hidden.Issue},
		{"comment", open.Comment, "ask", open.Ask}, {"comment", hidden.Comment, "ask", open.Ask},
	} {
		seedMention(t, rig, link[0], link[1], link[2], link[3])
	}
	return rig, open, hidden
}

// TestEachCallerReadsTheLinksOfWhatTheySee asks for the links of an issue, of a document, of an ask
// and between two documents, as each sort of caller: each gets the things that they see and a total
// of those, a thing that they do not see answers as one that there is none of, and a restricted
// member reads an issue and a document alone.
func TestEachCallerReadsTheLinksOfWhatTheySee(t *testing.T) {
	t.Parallel()
	rig, open, hidden := newLinkedProjects(t)
	readers := referencesReaders(t, rig, open.Key)
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, hidden.Key)

	const noIssue, noDocument, noAsk = "HIDDEN-404", "nothing-md", "00000000-0000-4000-8000-000000000404"
	document := func(project, slug string) string { return "dispatch://" + project + "/artifact/" + slug }
	ask := func(issue, id string) string { return "dispatch://" + issue + "/ask/" + id }
	for _, read := range []struct {
		name                  string
		fullMembersAlone      bool
		seen, hidden, missing url.Values
		items, hiddenItems    []string
		code                  string
	}{
		{
			name: "what links to an issue", code: "ISSUE_NOT_FOUND",
			seen: url.Values{"to": {"dispatch://" + open.Issue}}, hidden: url.Values{"to": {"dispatch://" + hidden.Issue}}, missing: url.Values{"to": {"dispatch://" + noIssue}},
			items: []string{"comment/" + open.Comment, "artifact/" + open.Document}, hiddenItems: []string{"comment/" + hidden.Comment},
		},
		{
			name: "what links to a document", code: "ARTIFACT_NOT_FOUND",
			seen: url.Values{"to": {document(open.Key, "notes-md")}}, hidden: url.Values{"to": {document(hidden.Key, "notes-md")}}, missing: url.Values{"to": {document(hidden.Key, noDocument)}},
			items: []string{"message/" + open.Message}, hiddenItems: []string{"message/" + hidden.Message},
		},
		{
			name: "what a document links to", code: "ARTIFACT_NOT_FOUND",
			seen: url.Values{"from": {document(open.Key, "notes-md")}}, hidden: url.Values{"from": {document(hidden.Key, "notes-md")}}, missing: url.Values{"from": {document(hidden.Key, noDocument)}},
			items: []string{"issue/" + open.Issue}, hiddenItems: []string{"issue/" + hidden.Issue},
		},
		{
			name: "what links to an ask", code: "ASK_NOT_FOUND", fullMembersAlone: true,
			seen: url.Values{"to": {ask(open.Issue, open.Ask)}}, hidden: url.Values{"to": {ask(hidden.Issue, hidden.Ask)}}, missing: url.Values{"to": {ask(hidden.Issue, noAsk)}},
			items: []string{"comment/" + open.Comment}, hiddenItems: []string{"comment/" + hidden.Comment},
		},
		{
			name: "the links from one document to another", code: "ARTIFACT_NOT_FOUND", fullMembersAlone: true,
			seen:    url.Values{"from": {document(open.Key, "notes-md")}, "to": {"dispatch://" + open.Issue + "/spec"}},
			hidden:  url.Values{"from": {document(hidden.Key, "notes-md")}, "to": {"dispatch://" + open.Issue + "/spec"}},
			missing: url.Values{"from": {document(hidden.Key, noDocument)}, "to": {"dispatch://" + open.Issue + "/spec"}},
		},
	} {
		at := func(query url.Values, limit string) string {
			asked := url.Values{"kind": {"mentions"}, "limit": {limit}}
			for key, values := range query {
				asked[key] = values
			}
			return "/api/v2/references?" + asked.Encode()
		}
		held := strings.NewReplacer(noIssue, hidden.Issue, noDocument, "notes-md", noAsk, hidden.Ask)
		for _, reader := range readers {
			what := reader.name + ", " + read.name
			if reader.readsSome && read.fullMembersAlone {
				for _, query := range []url.Values{read.seen, read.hidden, read.missing} {
					apitest.RequireRefused(t, reader.get(at(query, "50")), http.StatusForbidden, "RESTRICTED_MEMBER")
				}
				continue
			}
			want := slices.Clone(read.items)
			if reader.readsHidden {
				want = append(want, read.hiddenItems...)
			}
			slices.Sort(want)
			page := apitest.DecodeBody[linkedThings](t, apitest.WantStatus(t, what, reader.get(at(read.seen, "50")), http.StatusOK))
			got := page.things()
			if slices.Sort(got); !slices.Equal(got, want) {
				t.Errorf("%s: %v, want %v", what, got, want)
			}
			counted := apitest.DecodeBody[linkedThings](t, apitest.WantStatus(t, what+", counted", reader.get(at(read.seen, "0")), http.StatusOK))
			if counted.Total == nil || *counted.Total != len(want) || len(counted.Items) != 0 {
				t.Errorf("%s: limit=0 answers the total %v and %d things, want %d and none", what, counted.Total, len(counted.Items), len(want))
			}
			unseen, missing := reader.get(at(read.hidden, "50")), reader.get(at(read.missing, "50"))
			apitest.RequireRefused(t, missing, http.StatusNotFound, read.code)
			if reader.readsHidden {
				apitest.WantStatus(t, what+", in the private project", unseen, http.StatusOK)
				continue
			}
			requireAnsweredAsNobodys(t, what, unseen, missing, held)
		}
	}
}

// TestAMissingThingIsRefusedWithTheCodeOfItsKind: an address that names no thing of its kind is 404
// with the code of that kind, one that is no reference to a thing is 400 INVALID_INPUT, and the words
// name what was asked for. Every kind of the graph has a row here, or no reference can name it.
func TestAMissingThingIsRefusedWithTheCodeOfItsKind(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	spec := "dispatch://" + apitest.CreateReferenceAPIIssue(t, handler, "CORE").Key + "/spec"
	const id = "00000000-0000-4000-8000-000000000404"
	origins, rowed := text.Origins{}, map[string]bool{}
	targetKind := func(address string) string {
		if ref, parsed := text.ParseRef(address, origins); parsed {
			target, _ := refs.TargetOf(ref)
			return target.Kind
		}
		return ""
	}
	for address, code := range map[string]string{
		"dispatch://CORE-404":                       "ISSUE_NOT_FOUND",
		"dispatch://CORE/artifact/none-md":          "ARTIFACT_NOT_FOUND",
		"dispatch://CORE/artifact/none-md#b-b1":     "BLOCK_NOT_FOUND",
		spec + "#b-none":                            "BLOCK_NOT_FOUND",
		"dispatch://CORE-1/ask/" + id:               "ASK_NOT_FOUND",
		"dispatch://CORE-1/comment/" + id:           "COMMENT_NOT_FOUND",
		"dispatch://CORE-1/message/" + id:           "COMMENT_NOT_FOUND",
		"dispatch://CORE-1/ask/" + id + "#b-b1":     "BLOCK_NOT_FOUND",
		"dispatch://CORE-1/comment/" + id + "#b-b1": "BLOCK_NOT_FOUND",
		"dispatch://CORE-1/message/" + id + "#b-b1": "BLOCK_NOT_FOUND",
		"dispatch://CORE/component/none":            "COMPONENT_NOT_FOUND",
		"dispatch://interaction/" + id:              "GOING_REQUEST_NOT_FOUND",
		"dispatch://lens/" + id:                     "LENS_NOT_FOUND",
		"dispatch://lens/" + id + "#b-f1":           "BLOCK_NOT_FOUND",
		"dispatch://lens_kind/none":                 "LENS_KIND_NOT_FOUND",
		"dispatch://risk/" + id:                     "RISK_NOT_FOUND",
		"dispatch://constraint/" + id:               "CONSTRAINT_NOT_FOUND",
		"dispatch://result/" + id:                   "RESULT_NOT_FOUND",
	} {
		rowed[targetKind(address)] = true
		for _, key := range []string{"to", "from"} {
			refused := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/references?"+url.Values{key: {address}}.Encode(), nil, "alice")
			t.Run(key+"="+address, func(t *testing.T) { apitest.RequireRefused(t, refused, http.StatusNotFound, code) })
		}
	}
	for _, kind := range refs.VisibilityKinds() {
		for _, holder := range []string{"", "CORE/", "CORE-1/"} {
			for _, name := range []string{id, "none"} {
				for _, block := range []string{"", "#b-none"} {
					address := "dispatch://" + holder + kind + "/" + name + block
					if named := targetKind(address); named != "" && !rowed[named] {
						t.Errorf("%s names a %s, and no row here holds the code of a missing one", address, named)
					}
				}
			}
		}
	}
	for _, wrong := range []struct {
		query url.Values
		names string
	}{
		{url.Values{}, "to and from are both missing"},
		{url.Values{"to": {"CORE-1"}}, "to takes a dispatch:// reference"},
		{url.Values{"from": {"dispatch://person/alice"}}, "from takes a dispatch:// reference"},
		{url.Values{"from": {spec}, "to": {"dispatch://CORE-1"}}, "to must name a document"},
		{url.Values{"from": {"dispatch://CORE-1"}, "to": {spec}}, "from must name a document"},
	} {
		refused := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/references?"+wrong.query.Encode(), nil, "alice")
		apitest.RequireRefused(t, refused, http.StatusBadRequest, "INVALID_INPUT")
		if !strings.Contains(refused.Body.String(), wrong.names) {
			t.Errorf("%v is refused with %s, want %q", wrong.query, refused.Body.String(), wrong.names)
		}
	}
}

// TestTheReferencesCasesAdmitWhoTheirOldAddressesAdmit: each case of GET /references takes the same
// callers, and says the same of a restricted member, as the address whose answer it took over.
func TestTheReferencesCasesAdmitWhoTheirOldAddressesAdmit(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	rows := map[string]core.ApiRouteForTest{}
	for route := range core.AnsweringRoutes(testserver.ServedRoutes(rig.Served)) {
		rows[route.Method+" "+route.Pattern] = *route
	}
	for entry, old := range map[string]string{
		"GET /api/v2/references/into-issue":        "GET /api/v2/reference-rows",
		"GET /api/v2/references/of-thing":          "GET /api/v1/references",
		"GET /api/v2/references/between-documents": "GET /api/v2/block-links",
		"GET /api/v2/artifacts/{id}/linked-things": "GET /api/v2/artifacts/{id}/references",
	} {
		moved, served := rows[entry]
		before, stood := rows[old]
		if !served || !stood {
			t.Errorf("the table holds %s: %t, and %s: %t", entry, served, old, stood)
			continue
		}
		if moved.Caller.Kind != before.Caller.Kind || moved.Sight != before.Sight {
			t.Errorf("%s admits %v with %v, and %s %v with %v", entry, moved.Caller.Kind, moved.Sight, old, before.Caller.Kind, before.Sight)
		}
	}
}

// TestAProjectsDaemonReadsTheLinksOfItsHiddenProject: the daemon of a project that its person does
// not see reads the things of that project that link to an issue, a document or an ask of another,
// and of no second hidden project. An agent whose token only names the project reads neither. What
// each may ask about is what the old addresses let them ask about.
func TestAProjectsDaemonReadsTheLinksOfItsHiddenProject(t *testing.T) {
	t.Parallel()
	rig, open, hidden := newLinkedProjects(t)
	sealed := testserver.SeedProject(t, rig, "SEALED", "Sealed")
	for _, link := range [][4]string{
		{"comment", sealed.Comment, "issue", open.Issue}, {"message", sealed.Message, "artifact", open.Key + "/notes-md"}, {"comment", sealed.Comment, "ask", open.Ask},
	} {
		seedMention(t, rig, link[0], link[1], link[2], link[3])
	}
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.BrokerTestPerson, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "full", "")
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, hidden.Key)
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, sealed.Key)

	caller := testserver.NewBrokerCaller(t)
	daemon, agent := testserver.LiveDaemonTokenOf(caller.Jkt, hidden.Key), apitest.LiveNamedToken(caller.Jkt)
	daemon.Person, agent.Person, agent.Projects = "bob", "bob", []string{hidden.Key}
	const daemonToken, agentToken = "the-daemon-of-the-hidden-project", "an-agent-that-names-it"
	rig.Broker.Says(daemonToken, daemon)
	rig.Broker.Says(agentToken, agent)
	get := func(target, token string) *httptest.ResponseRecorder {
		return rig.Serve(caller.Presenting(t, http.MethodGet, target, token, nil))
	}
	references := func(version, key, ref string) string {
		return "/api/" + version + "/references?" + url.Values{key: {ref}, "kind": {"mentions"}}.Encode()
	}
	for _, read := range []struct{ name, ref, own, other string }{
		{"an issue", "dispatch://" + open.Issue, "comment/" + hidden.Comment, "comment/" + sealed.Comment},
		{"a document", "dispatch://" + open.Key + "/artifact/notes-md", "message/" + hidden.Message, "message/" + sealed.Message},
		{"an ask", "dispatch://" + open.Issue + "/ask/" + open.Ask, "comment/" + hidden.Comment, "comment/" + sealed.Comment},
	} {
		for token, sees := range map[string]bool{daemonToken: true, agentToken: false} {
			what := token + " reads what links to " + read.name
			things := apitest.DecodeBody[linkedThings](t, apitest.WantStatus(t, what, get(references("v2", "to", read.ref), token), http.StatusOK)).things()
			if slices.Contains(things, read.own) != sees || slices.Contains(things, read.other) || len(things) == 0 {
				t.Errorf("%s: %v, want %s there: %t, and %s never", what, things, read.own, sees, read.other)
			}
		}
	}
	document := "dispatch://" + hidden.Key + "/artifact/notes-md"
	for _, asked := range []struct{ now, before string }{
		{references("v2", "to", "dispatch://"+hidden.Issue), references("v1", "to", "dispatch://"+hidden.Issue)},
		{references("v2", "to", "dispatch://"+hidden.Issue+"/ask/"+hidden.Ask), references("v1", "to", "dispatch://"+hidden.Issue+"/ask/"+hidden.Ask)},
		{references("v2", "to", document), references("v1", "to", document)},
		{references("v2", "from", document), references("v1", "from", document)},
		{references("v2", "to", document), "/api/v2/artifacts/" + hidden.Document + "/references"},
		{references("v2", "from", document), "/api/v2/artifacts/" + hidden.Document + "/references?direction=out"},
	} {
		for _, token := range []string{daemonToken, agentToken} {
			if now, before := get(asked.now, token), get(asked.before, token); now.Code != before.Code {
				t.Errorf("%s asks %s: %d %s, and %s answers %d", token, asked.now, now.Code, now.Body.String(), asked.before, before.Code)
			}
		}
	}
}
