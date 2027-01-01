//go:build testhooks

package sight_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var askListReadAt = regexp.MustCompile(`"as_of":"[^"]*"`)

func sameAskList(a, b *httptest.ResponseRecorder) bool {
	headers := func(response *httptest.ResponseRecorder) http.Header {
		header := response.Header().Clone()
		header.Del("Date")
		header.Del(contracts.DispatchAsOfHeader)
		return header
	}
	return a.Code == b.Code && maps.EqualFunc(headers(a), headers(b), slices.Equal) &&
		askListReadAt.ReplaceAllString(a.Body.String(), "") == askListReadAt.ReplaceAllString(b.Body.String(), "")
}

func seedSessionAsk(t *testing.T, f *testserver.SightFixture, issue, file, session string) string {
	t.Helper()
	id := uuid.NewString()
	apitest.SeedExec(t, f.Rig.Database, "an ask of a session", `insert into asks (id, issue_key, artifact_id, author, question)
		values ($1, nullif($2, ''), nullif($3, '')::uuid, jsonb_build_object('kind', 'session', 'id', $4::text), 'Is it right?')`, id, issue, file, session)
	if issue != "" {
		apitest.SeedAskOpenedEvent(t, f.Rig.Database, issue, id)
		return id
	}
	apitest.SeedExec(t, f.Rig.Database, "the opening event of an ask on a file", `insert into events (artifact_id, seq, type, actor, payload, notify)
		values ($1::uuid, (select coalesce(max(seq), 0) + 1 from events where artifact_id = $1::uuid), 'ask.opened',
			jsonb_build_object('kind', 'session', 'id', $2::text), jsonb_build_object('id', $3::text), false)`, file, session, id)
	return id
}

// TestTheListOfAsksTellsOfNoAskThatItLeavesOut names in one list an ask that the reader sees, one of a private project
// that they do not see, one that is not there and one of another private project, which the reader sees and the token of
// their agent does not list. The answer is the one to the visible ids alone: no row, no count and no word tells that
// others were left out. An ask on a file of an agent's conversation is hidden as the conversation is. A restricted
// member is refused the list.
func TestTheListOfAsksTellsOfNoAskThatItLeavesOut(t *testing.T) {
	t.Parallel()
	const outsideProject = "OUTSIDE"
	var other apitest.ProjectFixture
	var onFile string
	f := testserver.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{}), func(f *testserver.SightFixture) {
		other = testserver.SeedProject(t, f.Rig, outsideProject, "Outside")
		onFile = seedSessionAsk(t, f, "", f.HiddenFile, f.HiddenSession)
	})
	testserver.MakeProjectPrivate(t, f.Rig.Database, f.Rig.Deps, outsideProject)
	testserver.SeedMember(t, f.Rig.Database, f.Rig.Deps, apitest.SightOutsider, "full", outsideProject)
	person := func(login string) func(string) *httptest.ResponseRecorder {
		return func(target string) *httptest.ResponseRecorder {
			t.Helper()
			return apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, target, nil, login)
		}
	}
	agent := f.Rig.AgentOf(t, apitest.SightOutsider, apitest.SightSeen)
	seen, hidden, missing, outside := f.Seen.Ask, f.Hidden.Ask, uuid.NewString(), other.Ask
	every := strings.Join([]string{hidden, missing, seen, outside, onFile}, ",")
	for name, reader := range map[string]struct {
		read func(string) *httptest.ResponseRecorder
		want []string
	}{
		"an agent whose token names one project": {func(target string) *httptest.ResponseRecorder {
			t.Helper()
			return agent(http.MethodGet, target, nil)
		}, []string{seen}},
		"a member of the other project":  {person(apitest.SightOutsider), []string{seen, outside}},
		"a member of the hidden project": {person(apitest.SightControl), []string{seen, hidden, onFile}},
	} {
		t.Run(name, func(t *testing.T) {
			all := reader.read("/api/v2/asks?ids=" + every)
			apitest.RequireTaken(t, "GET the five asks", all, http.StatusOK)
			page := apitest.DecodeBody[askroutes.AskListV2](t, all)
			var got []string
			for _, ask := range page.Items {
				got = append(got, ask.ID)
			}
			slices.Sort(got)
			if want := slices.Sorted(slices.Values(reader.want)); !slices.Equal(got, want) || page.Total != len(want) || page.WaitingOnHuman+page.WaitingOnAgent != len(want) {
				t.Errorf("the list holds %v, total %d and %d on a turn, want %v and as many of each", got, page.Total, page.WaitingOnHuman+page.WaitingOnAgent, want)
			}
			if alone := reader.read("/api/v2/asks?ids=" + strings.Join(reader.want, ",")); !sameAskList(all, alone) {
				t.Errorf("the five asks are answered %v %s, and the visible ones alone %v %s, want the same", all.Header(), all.Body, alone.Header(), alone.Body)
			}
			none := reader.read("/api/v2/asks?ids=" + missing)
			for what, id := range map[string]string{"the hidden ask": hidden, "the ask of another project": outside, "the ask on a hidden file": onFile} {
				if slices.Contains(reader.want, id) {
					continue
				}
				if answer := reader.read("/api/v2/asks?ids=" + id); !sameAskList(answer, none) {
					t.Errorf("%s alone is answered %v %s, and a missing one %v %s, want the same", what, answer.Header(), answer.Body, none.Header(), none.Body)
				}
			}
		})
	}
	restricted := person(apitest.SightRestricted)("/api/v2/asks?ids=" + every)
	if code := apitest.GateRefusalOf(restricted).Code; restricted.Code != http.StatusForbidden || code != "RESTRICTED_MEMBER" {
		t.Errorf("a restricted member is answered %d %s, want 403 RESTRICTED_MEMBER", restricted.Code, restricted.Body)
	}
}

// TestAFilterOfTheListOfAsksTellsHiddenFromUnknownToNobody: a project, an agent and a participant that the reader does
// not see give the empty page that an unknown one gives, and an issue and a document are refused as one that is not
// there. The file of an agent's conversation is a document only to a reader who sees the conversation.
func TestAFilterOfTheListOfAsksTellsHiddenFromUnknownToNobody(t *testing.T) {
	t.Parallel()
	f := testserver.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{}), func(f *testserver.SightFixture) {
		seedSessionAsk(t, f, f.Hidden.Issue, "", f.HiddenSession)
		seedSessionAsk(t, f, "", f.Hidden.Document, f.HiddenSession)
	})
	inSeen := "issue=" + f.Seen.Issue + "&participant="
	for _, filter := range []struct {
		name, hidden, unknown string
		refused, member       string
	}{
		{name: "project", hidden: "project=" + apitest.SightHidden, unknown: "project=NOSUCH", member: "taken"},
		{name: "agent", hidden: "agent=" + url.QueryEscape(f.HiddenSession), unknown: "agent=session-nobody", member: "taken"},
		{name: "a session that took part", hidden: inSeen + url.QueryEscape(f.HiddenSession), unknown: inSeen + "session-nobody", member: "none"},
		{name: "a person who took part", hidden: inSeen + url.QueryEscape(apitest.SightControl), unknown: inSeen + "nobody%40example.com", member: "none"},
		{name: "issue", hidden: "issue=" + f.Hidden.Issue, unknown: "issue=" + apitest.SightHidden + "-9999", refused: "ISSUE_NOT_FOUND", member: "taken"},
		{name: "artifact", hidden: "artifact=" + f.Hidden.Document, unknown: "artifact=" + uuid.NewString(), refused: "ARTIFACT_NOT_FOUND", member: "taken"},
		{name: "a file of a conversation", hidden: "artifact=" + f.HiddenFile, unknown: "artifact=" + uuid.NewString(), refused: "ARTIFACT_NOT_FOUND", member: "INVALID_INPUT"},
	} {
		read := func(login, query string) *httptest.ResponseRecorder {
			t.Helper()
			return apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, "/api/v2/asks?"+query, nil, login)
		}
		hidden, unknown := read(apitest.SightOutsider, filter.hidden), read(apitest.SightOutsider, filter.unknown)
		sent := strings.NewReplacer(f.Hidden.Issue, "{sent}", apitest.SightHidden+"-9999", "{sent}", f.Hidden.Document, "{sent}", f.HiddenFile, "{sent}",
			strings.TrimPrefix(filter.unknown, "artifact="), "{sent}")
		if hidden.Code != unknown.Code || askListReadAt.ReplaceAllString(sent.Replace(hidden.Body.String()), "") != askListReadAt.ReplaceAllString(sent.Replace(unknown.Body.String()), "") {
			t.Errorf("%s: the hidden one is answered %d %s, and the unknown one %d %s, want the same", filter.name, hidden.Code, hidden.Body, unknown.Code, unknown.Body)
		}
		if filter.refused != "" {
			if code := apitest.GateRefusalOf(hidden).Code; hidden.Code != http.StatusNotFound || code != filter.refused {
				t.Errorf("%s: the hidden one is answered %d %s, want 404 %s", filter.name, hidden.Code, hidden.Body, filter.refused)
			}
		} else if page := apitest.DecodeBody[askroutes.AskListV2](t, hidden); hidden.Code != http.StatusOK || page.Total != 0 || len(page.Items) != 0 {
			t.Errorf("%s: the hidden one is answered %d %s, want an empty page", filter.name, hidden.Code, hidden.Body)
		}
		member := read(apitest.SightControl, filter.hidden)
		switch filter.member {
		case "taken", "none":
			page := apitest.DecodeBody[askroutes.AskListV2](t, member)
			if member.Code != http.StatusOK || (len(page.Items) > 0) != (filter.member == "taken") {
				t.Errorf("%s: a member is answered %d %s, want asks: %s", filter.name, member.Code, member.Body, filter.member)
			}
		default:
			if code := apitest.GateRefusalOf(member).Code; member.Code != http.StatusBadRequest || code != filter.member || !strings.Contains(member.Body.String(), "artifact belongs to agent") {
				t.Errorf("%s: a member is answered %d %s, want 400 %s that says whose the artifact is", filter.name, member.Code, member.Body, filter.member)
			}
		}
	}
}

// TestEverySignedInPersonReadsTheAsksOfAPlaceWhereNoProjectIsPrivate reads the asks of an issue and of a document at both
// addresses.
func TestEverySignedInPersonReadsTheAsksOfAPlaceWhereNoProjectIsPrivate(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issue := rig.Issue(t, apitest.BrokerTestProject, "An issue with an ask", nil)
	onIssue := rig.OpenAsk(t, issue)
	document := testserver.CreateProjectDocument(t, rig.Handler, apitest.BrokerTestProject, "asked.md", "# Plan\n\nA passage.").ID
	asked := rig.AsPerson(t, http.MethodPost, "/api/v1/artifacts/"+document+"/asks", map[string]any{"question": "Is the plan right?"})
	apitest.RequireTaken(t, "ask on the document", asked, http.StatusCreated)
	onDocument := apitest.DecodeBody[model.Ask](t, asked).ID
	token := testserver.PersonalTokenOwnedBy(t, rig.Database, "stranger@example.com", model.ScopePerson)
	read := func(target string, want int) askroutes.AskListV2 {
		t.Helper()
		response := apitest.BearerTokenRequest(t, rig.Handler, http.MethodGet, target, token, nil)
		if response.Code != want {
			t.Errorf("GET %s answers %d %s, want %d", target, response.Code, response.Body, want)
		}
		return apitest.DecodeBody[askroutes.AskListV2](t, response)
	}
	noIssue, noDocument := apitest.BrokerTestProject+"-9999", uuid.NewString()
	for _, place := range []struct{ held, missing, ask string }{
		{"/api/v2/issues/" + issue + "/asks", "/api/v2/issues/" + noIssue + "/asks", onIssue},
		{"/api/v2/asks?issue=" + issue, "/api/v2/asks?issue=" + noIssue, onIssue},
		{"/api/v2/artifacts/" + document + "/asks", "/api/v2/artifacts/" + noDocument + "/asks", onDocument},
		{"/api/v2/asks?artifact=" + document, "/api/v2/asks?artifact=" + noDocument, onDocument},
	} {
		if rows := read(place.held, http.StatusOK).Items; len(rows) != 1 || rows[0].ID != place.ask {
			t.Errorf("GET %s holds %d asks, want %s alone", place.held, len(rows), place.ask)
		}
		read(place.missing, http.StatusNotFound)
	}
}

// TestAProjectsDaemonReadsTheAsksOfItsHiddenProject: the token of HIDDEN's daemon names a person who does not see HIDDEN,
// and the list of asks gives it HIDDEN's asks all the same. It gives them to a member too, and not to an agent's token that
// names the project for such a person. None of them gets an ask of a second private project.
func TestAProjectsDaemonReadsTheAsksOfItsHiddenProject(t *testing.T) {
	t.Parallel()
	const second, session = "SEALED", "session-that-asks-everywhere"
	reads := newHiddenIssueReads(t)
	sealed := testserver.SeedProject(t, reads.Rig, second, "A second hidden project")
	testserver.MakeProjectPrivate(t, reads.Rig.Database, reads.Rig.Deps, second)
	sealedToo := seedSessionAsk(t, reads.SightFixture, "", sealed.Document, session)
	onDocument := seedSessionAsk(t, reads.SightFixture, "", reads.Hidden.Document, session)
	past := "&as_of=" + url.QueryEscape(testserver.DatabaseNow(t, reads.Rig.Database.Pool).UTC().Format(time.RFC3339Nano))

	caller := testserver.NewBrokerCaller(t)
	daemon, agent := testserver.LiveDaemonTokenOf(caller.Jkt, apitest.SightHidden), apitest.LiveNamedToken(caller.Jkt)
	daemon.Person, agent.Person, agent.Projects = apitest.SightOutsider, apitest.SightOutsider, []string{apitest.SightHidden}
	const daemonToken, agentToken = "the-daemon-of-the-hidden-project", "an-outsiders-agent-that-names-it"
	reads.Rig.Broker.Says(daemonToken, daemon)
	reads.Rig.Broker.Says(agentToken, agent)
	with := func(token string) func(string) *httptest.ResponseRecorder {
		return func(target string) *httptest.ResponseRecorder {
			t.Helper()
			return reads.Rig.Serve(caller.Presenting(t, http.MethodGet, target, token, nil))
		}
	}
	for _, list := range []struct {
		query, names string
		unseen       int
	}{
		{"issue=" + reads.Hidden.Issue, reads.Hidden.Ask, http.StatusNotFound},
		{"artifact=" + reads.Hidden.Document, onDocument, http.StatusNotFound},
		{"project=" + apitest.SightHidden, reads.Hidden.Ask, http.StatusOK},
		{"project=" + apitest.SightHidden + past, reads.Hidden.Ask, http.StatusOK},
		{"agent=" + session, onDocument, http.StatusOK},
		{"ids=" + strings.Join([]string{onDocument, sealed.Ask, sealedToo}, ","), onDocument, http.StatusOK},
	} {
		for _, reader := range []struct {
			name string
			read func(string) *httptest.ResponseRecorder
			sees bool
		}{
			{daemonToken, with(daemonToken), true},
			{agentToken, with(agentToken), false},
			{apitest.SightControl, func(target string) *httptest.ResponseRecorder {
				t.Helper()
				return apitest.DispatchRequest(t, reads.Rig.Handler, http.MethodGet, target, nil, apitest.SightControl)
			}, true},
		} {
			answer, want := reader.read("/api/v2/asks?"+list.query), http.StatusOK
			if !reader.sees {
				want = list.unseen
			}
			body := answer.Body.String()
			if answer.Code != want || strings.Contains(body, list.names) != reader.sees {
				t.Errorf("GET /asks?%s as %s: %d %.600s, want %d and the ask %s: %t", list.query, reader.name, answer.Code, body, want, list.names, reader.sees)
			}
			if strings.Contains(body, sealed.Ask) || strings.Contains(body, sealedToo) {
				t.Errorf("GET /asks?%s as %s holds an ask of %s: %.600s", list.query, reader.name, second, body)
			}
		}
	}
}

// The tag of a list of asks gives nothing to a full member from whom its project was taken: a place is answered as one that
// is not there, and the list across projects as one without asks, under another tag.
func TestTheTagOfAListOfAsksEndsWithTheRightToReadThem(t *testing.T) {
	t.Parallel()
	const reader = "reader@example.com"
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, reader, "full", "")
	issue := rig.Issue(t, apitest.PrivateTestProject, "Asked in a project that closes", nil)
	ask := rig.OpenAsk(t, issue)
	document := testserver.CreateProjectDocument(t, rig.Handler, apitest.PrivateTestProject, "asked.md", "# Plan\n\nA passage.").ID
	testserver.AwaitSettledDocuments(t, rig.Database)
	read := func(query, tag string) *httptest.ResponseRecorder {
		t.Helper()
		return testserver.ListRead(t, rig.Handler, "/api/v2/asks?"+query, apitest.ListReadOptions{Login: reader, Etag: tag})
	}
	after := map[string]int{"issue=" + issue: http.StatusNotFound, "artifact=" + document: http.StatusNotFound, "ids=" + ask: http.StatusOK,
		"project=" + apitest.PrivateTestProject: http.StatusOK, "project=" + apitest.PrivateTestProject + "&limit=0": http.StatusOK}
	held := map[string]string{}
	for query := range after {
		held[query] = apitest.ListETagOf(t, read(query, ""), "GET /api/v2/asks?"+query)
		apitest.RequireNotModified(t, read(query, held[query]), held[query], "GET /api/v2/asks?"+query+" with its tag")
	}
	rig.MakePrivate(t)
	for query, want := range after {
		response := read(query, held[query])
		if response.Code != want || response.Header().Get("ETag") == held[query] {
			t.Errorf("GET /api/v2/asks?%s is answered %d with tag %q to the tag of before its project closed, want %d and no such tag",
				query, response.Code, response.Header().Get("ETag"), want)
		}
		if want == http.StatusOK && apitest.DecodeBody[askroutes.AskListV2](t, response).Total != 0 {
			t.Errorf("GET /api/v2/asks?%s still counts asks: %s", query, response.Body)
		}
	}
}

// A list of asks names its agents by the access that its own statements read, at the present and at a past time. So it
// leaves out the title of an agent that works in a project which closed after the request was admitted.
func TestAListOfAsksKeepsTheReadingThatJudgedIt(t *testing.T) {
	t.Parallel()
	const project, closing, session, title = "QUAY", "YARD", "session-of-harbour-0001", "harbour rebuild"
	for _, form := range []string{"project=" + project, "issue={issue}", "artifact={document}", "issue={issue}&as_of={then}", "artifact={document}&as_of={then}"} {
		t.Run(form, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			commits := storetest.NewCommitBetweenReads(access.Marker + "VisibleProjectsSQL")
			reader, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: storetest.TracedStore(t, database, commits)})
			writer, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
			apitest.CreateTestProject(t, writer, closing)
			issue := apitest.CreateInteractionIssue(t, writer, project, "Rebuild the quay", "A spec")
			document := testserver.CreateProjectDocument(t, writer, project, "quay.md", "# The quay\n\nIt is dry.").ID
			for _, owner := range []string{"issues/" + issue.Key, "artifacts/" + document} {
				apitest.RequireTaken(t, "ask on "+owner, apitest.DispatchRequest(t, writer, http.MethodPost, "/api/v1/"+owner+"/asks",
					map[string]any{"question": "Is it dry?"}, "alice"), http.StatusCreated)
			}
			testserver.AwaitSettledDocuments(t, database)
			apitest.SeedExec(t, database, "the agents' projects marked filled", `insert into session_projects_filled default values on conflict do nothing`)
			apitest.SeedExec(t, database, "the project that the agent works in", `insert into session_projects (session_id, project_key) values ($1, $2)`, session, closing)
			apitest.SeedExec(t, database, "the asks as the agent's", `update asks set author = jsonb_build_object('kind', 'session', 'id', $1::text,
				'origin', jsonb_build_object('session_title', $2::text, 'cwd', '/srv/harbour', 'machine', 'harbour-machine'))`, session, title)
			target := "/api/v2/asks?" + strings.NewReplacer("{issue}", issue.Key, "{document}", document,
				"{then}", url.QueryEscape(apitest.DatabaseClock(t, database).UTC().Format(time.RFC3339Nano))).Replace(form)
			read := func(when string, titled bool) {
				t.Helper()
				response := apitest.DispatchRequest(t, reader, http.MethodGet, target, nil, "bob")
				body := response.Body.String()
				if response.Code != http.StatusOK || !strings.Contains(body, session) || strings.Contains(body, title) != titled {
					t.Errorf("%s: GET %s answers %d and names the agent's title: %t, want %t beside its name: %s", when, target, response.Code, strings.Contains(body, title), titled, body)
				}
			}
			read("while every project is public", true)
			commits.Arm(func() { makePrivate(t, database, deps, closing) })
			read("while the agent's project closes", false)
			if !commits.Fired() {
				t.Fatal("the project did not close while the request read its access")
			}
		})
	}
}
