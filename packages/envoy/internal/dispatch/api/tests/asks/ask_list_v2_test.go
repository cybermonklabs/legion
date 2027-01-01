//go:build testhooks

package asks_test

import (
	"cmp"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func readAskList(t *testing.T, handler http.Handler, login, query string) askroutes.AskListV2 {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/asks?"+query, nil, login)
	apitest.RequireTaken(t, "GET /api/v2/asks?"+query+" as "+login, response, http.StatusOK)
	return apitest.DecodeBody[askroutes.AskListV2](t, response)
}

func seedAskList(t *testing.T, database *store.Store, issue, document, session string, count int) {
	t.Helper()
	apitest.SeedExec(t, database, fmt.Sprintf("%d asks of %s", count, session), `
		with opened as (
			insert into asks (issue_key, artifact_id, author, question, created_at)
			select nullif($1, ''), nullif($2, '')::uuid, jsonb_build_object('kind', 'session', 'id', $3::text), 'Question ' || n,
				'2026-01-01T00:00:00Z'::timestamptz + n * interval '1 second'
			from generate_series(1, $4::int) n
			returning id, issue_key, artifact_id, author, created_at
		)
		insert into events (issue_key, artifact_id, seq, type, actor, payload, notify, created_at)
		select issue_key, artifact_id, row_number() over (order by created_at) + 1000, 'ask.opened', author, jsonb_build_object('id', id), false, created_at
		from opened`, issue, document, session, count)
}

// Each open ask of a project, of an agent and of an issue stands on one page and no other, also when the priority of
// an issue changes between two pages, and total counts them all on each page.
func TestEveryOpenAskOfAProjectAnAgentAndAnIssueIsOnOnePage(t *testing.T) {
	t.Parallel()
	const many = 201
	database := storetest.Open(t)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
	full := apitest.CreateInteractionIssue(t, handler, "MANY", "Many questions", "A spec").Key
	few := apitest.RequireCreatedIssue(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "MANY", "title": "Few questions"}, "alice")).Key
	seedAskList(t, database, full, "", "session-of-many", many)
	seedAskList(t, database, few, "", "session-of-few", 3)

	prioritize := func(key string, priority int) {
		t.Helper()
		changed := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"priority": priority}, "alice")
		apitest.RequireTaken(t, "change a priority", changed, http.StatusOK)
	}
	prioritize(full, 2)
	prioritize(few, 3)
	changes := 0
	for query, total := range map[string]int{"project=MANY": many + 3, "agent=session-of-many": many, "issue=" + full: many} {
		read := map[string]bool{}
		for offset := 0; offset < total; offset += 200 {
			page := readAskList(t, handler, "alice", fmt.Sprintf("%s&limit=200&offset=%d", query, offset))
			if page.Total != total || page.WaitingOnHuman != total || len(page.Items) != min(200, total-offset) {
				t.Errorf("GET /asks?%s from %d holds %d asks of %d, %d on a human, want %d of %d", query, offset, len(page.Items), page.Total, page.WaitingOnHuman, min(200, total-offset), total)
			}
			for _, ask := range page.Items {
				if read[ask.ID] {
					t.Errorf("GET /asks?%s holds ask %s on two pages", query, ask.ID)
				}
				read[ask.ID] = true
			}
			prioritize(few, []int{1, 3}[changes%2])
			changes++
		}
		if len(read) != total {
			t.Errorf("the pages of GET /asks?%s hold %d asks, want %d", query, len(read), total)
		}
	}
}

// The asks on an issue and about a document have the priority of the issue, its own or that of one above it, or none. So
// sort=priority over all pages is the order of that priority and then of age, by what the rows say of both, and total is
// the number of the rows, whatever became of an ask.
func TestTheAsksOfAPlaceComeByItsPriorityAndThenByAge(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	asker, alice := apitest.OutsideSession("session-of-places"), apitest.OutsidePerson("alice")
	open := func(on, question string, anchor any) string {
		t.Helper()
		body := map[string]any{"question": question}
		if anchor != nil {
			body["anchor"] = anchor
		}
		return apitest.DecodeBody[apitest.OutsideAsk](t, asker.Must(t, handler, http.MethodPost, "/api/v2/"+on+"/asks", body, http.StatusCreated)).ID
	}
	type place struct {
		query    string
		priority *int
		asks     []string
	}
	places, issues := []*place{}, map[string]string{}
	for _, held := range []struct {
		title    string
		priority *int
		under    string
		own      map[string]any
	}{
		{"Its own", new(1), "", map[string]any{"priority": 1}},
		{"Inherited", new(1), "Its own", nil},
		{"None", nil, "", nil},
	} {
		issue := apitest.CreateOutsideIssue(t, handler, "PLACED", held.title, "The quick brown fox jumps.\n")
		issues[held.title] = issue.Key
		if held.own != nil {
			alice.Must(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, held.own, http.StatusOK)
		}
		if held.under != "" {
			alice.Must(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"parent": issues[held.under]}, http.StatusOK)
		}
		onIssue := &place{query: "issue=" + issue.Key, priority: held.priority}
		about := &place{query: "artifact=" + issue.Spec, priority: held.priority}
		withOpen := &place{query: "artifact=" + issue.Spec + "&include=issue_open", priority: held.priority}
		for index, quote := range []string{"quick", "brown", "fox", "jumps", "", ""} {
			var anchor any
			if quote != "" {
				anchor = map[string]any{"artifact": "spec", "quote": quote}
			}
			ask := open("issues/"+issue.Key, fmt.Sprintf("Question %d?", index), anchor)
			onIssue.asks = append(onIssue.asks, ask)
			withOpen.asks = append(withOpen.asks, ask)
			if quote != "" {
				about.asks = append(about.asks, ask)
			}
		}
		places = append(places, onIssue, about, withOpen)
	}
	document := testserver.CreateProjectDocument(t, handler, "PLACED", "placed.md", "# Placed").ID
	onDocument := &place{query: "artifact=" + document}
	for index := range 5 {
		onDocument.asks = append(onDocument.asks, open("artifacts/"+document, fmt.Sprintf("Question %d?", index), nil))
	}
	places = append(places, onDocument)

	read := func(query string) []displaymodel.AskV2 {
		t.Helper()
		var rows []displaymodel.AskV2
		for {
			page := readAskList(t, handler, "alice", fmt.Sprintf("%s&limit=2&offset=%d", query, len(rows)))
			rows = append(rows, page.Items...)
			if len(page.Items) == 0 || len(rows) >= page.Total {
				if page.Total != len(rows) {
					t.Errorf("the pages of GET /asks?%s hold %d asks of a total of %d", query, len(rows), page.Total)
				}
				return rows
			}
		}
	}
	urgency := func(ask displaymodel.AskV2) int {
		if ask.ResolvedPriority == nil {
			return math.MaxInt
		}
		return *ask.ResolvedPriority
	}
	require := func(when string) {
		t.Helper()
		for _, place := range places {
			for _, sort := range []string{"priority", "-priority"} {
				rows := read(place.query + "&sort=" + sort)
				want := slices.Clone(rows)
				slices.SortFunc(want, func(one, other displaymodel.AskV2) int {
					return cmp.Or(cmp.Compare(urgency(one), urgency(other)), one.CreatedAt.Compare(other.CreatedAt), cmp.Compare(one.ID, other.ID))
				})
				if sort == "-priority" {
					slices.Reverse(want)
				}
				ids := func(rows []displaymodel.AskV2) []string {
					named := make([]string, len(rows))
					for index, ask := range rows {
						named[index] = ask.ID
						if !reflect.DeepEqual(ask.ResolvedPriority, place.priority) {
							t.Errorf("%s, GET /asks?%s gives ask %s the priority %s, want %s", when, place.query, ask.ID, apitest.AsJSON(t, ask.ResolvedPriority), apitest.AsJSON(t, place.priority))
						}
					}
					return named
				}
				if got := ids(rows); !slices.Equal(got, ids(want)) {
					t.Errorf("%s, GET /asks?%s&sort=%s holds %v, want them by priority and age: %v", when, place.query, sort, got, ids(want))
				} else if slices.Sort(got); !slices.Equal(got, slices.Sorted(slices.Values(place.asks))) {
					t.Errorf("%s, GET /asks?%s&sort=%s holds %v, want each of %v once", when, place.query, sort, got, place.asks)
				}
			}
		}
	}
	require("once they are filed")
	for _, place := range places {
		if strings.Contains(place.query, "issue_open") || strings.HasPrefix(place.query, "issue=") {
			continue
		}
		for index, ended := range []map[string]any{
			{"state": "answered", "text": "Yes.", "expected_edited_at": nil},
			{"state": "resolved", "reason": "Found out."},
			{"state": "retracted", "reason": "Asked in the wrong place."},
		} {
			alice.Must(t, handler, http.MethodPut, "/api/v2/asks/"+place.asks[index]+"/state", ended, http.StatusOK)
		}
	}
	require("once one is answered, one resolved and one retracted")
}

// The asks about a document of an issue are asks on that issue. One that the database holds on the document itself is in
// no list of the two, and no count tells of it.
func TestAnAskHeldByAnIssuesDocumentIsInNoList(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
	issue := apitest.CreateInteractionIssue(t, handler, "STRAY", "A document with an ask", "A spec")
	seedAskList(t, database, "", issue.PrimaryArtifactID, "session-stray", 1)
	for _, query := range []string{
		"issue=" + issue.Key, "artifact=" + issue.PrimaryArtifactID, "state=open&artifact=" + issue.PrimaryArtifactID,
		"include=issue_open&artifact=" + issue.PrimaryArtifactID,
	} {
		if page := readAskList(t, handler, "alice", query); page.Total != 0 || len(page.Items) != 0 || page.WaitingOnHuman+page.WaitingOnAgent != 0 {
			t.Errorf("GET /asks?%s holds %d asks of %d, %d on a human and %d on an agent, want none", query, len(page.Items), page.Total, page.WaitingOnHuman, page.WaitingOnAgent)
		}
	}
}

// A page of asks with their threads holds up to 100 in every case, and 20 where the request names no limit.
func TestAPageOfAsksWithTheirThreadsHoldsAsManyAsItsCaseAllows(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
	issue := apitest.CreateInteractionIssue(t, handler, "SIZE", "Sized", "A spec")
	document := testserver.CreateProjectDocument(t, handler, "SIZE", "sized.md", "# Sized").ID
	seedAskList(t, database, issue.Key, "", "session-sized", 101)
	seedAskList(t, database, "", document, "session-sized", 101)
	for _, query := range []string{"project=SIZE", "issue=" + issue.Key, "artifact=" + document, "include=issue_open&artifact=" + issue.PrimaryArtifactID} {
		if page := readAskList(t, handler, "alice", query+"&include=thread"); len(page.Items) != 20 {
			t.Errorf("GET /asks?%s&include=thread holds %d asks, want 20", query, len(page.Items))
		}
		for include, most := range map[string]int{"": 200, "&include=thread": 100} {
			if page := readAskList(t, handler, "alice", fmt.Sprintf("%s%s&limit=%d", query, include, most)); len(page.Items) != min(most, page.Total) || page.Total < 101 {
				t.Errorf("GET /asks?%s%s&limit=%d holds %d of %d asks, want %d", query, include, most, len(page.Items), page.Total, min(most, page.Total))
			}
			over := apitest.DispatchRequest(t, handler, http.MethodGet, fmt.Sprintf("/api/v2/asks?%s%s&limit=%d", query, include, most+1), nil, "alice")
			if code := apitest.GateRefusalOf(over).Code; over.Code != http.StatusBadRequest || code != "INVALID_LIMIT" {
				t.Errorf("GET /asks?%s%s&limit=%d answers %d %s, want 400 INVALID_LIMIT", query, include, most+1, over.Code, over.Body)
			}
		}
	}
}

// An ask can stand on the text of an issue's document, and a picture has none. So no ask is about the picture, also not with
// the other open asks of the issue, which the document lists.
func TestNoAskIsAboutThePictureOfAnIssue(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
	issue := apitest.CreateInteractionIssue(t, handler, "SHOT", "With a picture", "A spec")
	seedAskList(t, database, issue.Key, "", "session-shot", 2)
	picture := uuid.NewString()
	apitest.SeedExec(t, database, "a picture of an issue", `
		insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
		values ($1::uuid, $2, 'SHOT', 'shot-png', 'shot.png', 'image', '{"kind": "user", "id": "alice"}')`, picture, issue.Key)
	for artifact, want := range map[string]int{issue.PrimaryArtifactID: 2, picture: 0} {
		if page := readAskList(t, handler, "alice", "include=issue_open&artifact="+artifact); page.Total != want || len(page.Items) != want || page.WaitingOnHuman != want {
			t.Errorf("GET /asks?include=issue_open&artifact=%s holds %d asks of %d, %d on a human, want %d of each", artifact, len(page.Items), page.Total, page.WaitingOnHuman, want)
		}
	}
}

// waiting_on_human leaves out an ask that waits for its agent, one that the caller put off and one that is closed, which
// total counts where the list holds it. Nobody learns what another person put off.
func TestTheAsksThatWaitOnAPersonAreCountedWithoutWhatTheyPutOff(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
	issue := apitest.CreateInteractionIssue(t, handler, "WAIT", "Waiting", "A spec").Key
	apitest.RequireTaken(t, "assign the issue", apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"assignee": "alice"}, "alice"), http.StatusOK)
	testserver.OpenTurnAsk(t, handler, issue, "Fresh")
	later, returned, replied := testserver.OpenTurnAsk(t, handler, issue, "Put off"), testserver.OpenTurnAsk(t, handler, issue, "Put off until now"), testserver.OpenTurnAsk(t, handler, issue, "Replied")
	for _, ask := range []string{later, returned} {
		apitest.RequireTaken(t, "put an ask off", apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/me/marks/ask/"+ask,
			map[string]any{"snoozed_until": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}, "alice"), http.StatusOK)
	}
	apitest.SeedExec(t, database, "let the time of an ask that was put off pass", `update user_ask_snooze set snoozed_until = now() - interval '1 minute' where ask_id = $1::uuid`, returned)
	apitest.CreateThreadComment(t, handler, issue, map[string]any{"ask_id": replied, "body": "What does it cost?"}, "alice")
	ended := testserver.OpenTurnAsk(t, handler, issue, "Ended")
	apitest.RequireTaken(t, "resolve an ask", apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+ended+"/state",
		map[string]any{"state": "resolved", "reason": "Found out."}, "alice"), http.StatusOK)
	for _, test := range []struct {
		login, query        string
		total, human, agent int
	}{
		{"alice", "waiting_on=me", 4, 2, 1},
		{"alice", "waiting_on=me&limit=0", 4, 2, 1},
		{"alice", "waiting_on=me&project=WAIT&limit=0", 4, 2, 1},
		{"alice", "waiting_on=alice", 4, 3, 1},
		{"bob", "waiting_on=alice", 4, 3, 1},
		{"bob", "waiting_on=me&limit=0", 0, 0, 0},
		{"alice", "issue=" + issue, 5, 3, 1},
		{"alice", "issue=" + issue + "&state=open", 4, 3, 1},
		{"alice", "state=all&project=WAIT", 5, 3, 1},
	} {
		page := readAskList(t, handler, test.login, test.query)
		if page.Total != test.total || page.WaitingOnHuman != test.human || page.WaitingOnAgent != test.agent {
			t.Errorf("GET /asks?%s as %s counts %d, %d on a human and %d on an agent, want %d, %d and %d",
				test.query, test.login, page.Total, page.WaitingOnHuman, page.WaitingOnAgent, test.total, test.human, test.agent)
		}
		if strings.Contains(test.query, "limit=0") != (len(page.Items) == 0) && test.total > 0 {
			t.Errorf("GET /asks?%s holds %d asks", test.query, len(page.Items))
		}
	}
}

// kind keeps the questions or the requests for an approval, in the rows and in each count.
func TestTheListOfAsksKeepsTheAsksOfOneKind(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "KIND", "Both kinds", "A spec")
	apitest.RequireTaken(t, "assign the issue", apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"assignee": "alice"}, "alice"), http.StatusOK)
	question, request := testserver.OpenTurnAsk(t, handler, issue.Key, "Which one?"), apitest.RequestApproval(t, handler, issue.PrimaryArtifactID).ID
	for kind, want := range map[string][]string{"": {question, request}, "&kind=question": {question}, "&kind=approval": {request}} {
		for _, query := range []string{"waiting_on=me&state=open", "project=KIND", "ids=" + question + "," + request} {
			page, counted := readAskList(t, handler, "alice", query+kind), readAskList(t, handler, "alice", query+kind+"&limit=0")
			listed := make([]string, 0, len(page.Items))
			for _, ask := range page.Items {
				listed = append(listed, ask.ID)
			}
			if !slices.Equal(listed, want) || page.Total != len(want) || page.WaitingOnHuman != len(want) || counted.Total != len(want) || counted.WaitingOnHuman != len(want) {
				t.Errorf("GET /asks?%s holds %v of %d, %d on a human, and %d and %d with limit=0, want %v and its number",
					query+kind, listed, page.Total, page.WaitingOnHuman, counted.Total, counted.WaitingOnHuman, want)
			}
		}
	}
}

// A list of ids of which none can be an ask's is answered without a read of asks.
func TestAListOfNoIDsReadsNoAsk(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReadWireRig(t, storetest.Open(t), 2, testserver.TestServerOptions{})
	apitest.CreateInteractionIssue(t, rig.Handler, "NOID", "No ids", "A spec")
	for query, reads := range map[string]bool{"ids=": false, "ids=,": false, "ids=no-id": false, "ids=" + uuid.NewString(): true} {
		response, read := rig.Request(t, "/api/v2/asks?"+query, false)
		apitest.RequireTaken(t, "GET /asks?"+query, response, http.StatusOK)
		if page := apitest.DecodeBody[askroutes.AskListV2](t, response); page.Items == nil || len(page.Items) != 0 || page.Total != 0 || page.AsOf == "" {
			t.Errorf("GET /asks?%s answers %s, want no ask and the time of the read", query, response.Body)
		}
		asked := 0
		for _, trip := range read.Trips {
			for _, statement := range trip.Statements {
				if strings.Contains(statement.SQL, "from asks") {
					asked++
				}
			}
		}
		if (asked > 0) != reads {
			t.Errorf("GET /asks?%s sent %d reads of asks, want any: %t", query, asked, reads)
		}
	}
}

// A parameter that belongs to another case of the list is refused by its name, and so is one that the list does not have.
func TestTheListOfAsksRefusesAParameterOfAnotherCase(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "CASE", "Cases", "A spec")
	for _, test := range []struct{ query, code, named string }{
		{"participant=alice", "INVALID_QUERY", "participant"},
		{"participant=alice&project=CASE", "INVALID_QUERY", "participant"},
		{"participant=alice&artifact=" + issue.PrimaryArtifactID, "INVALID_QUERY", "participant"},
		{"participant=&issue=" + issue.Key, "INVALID_INPUT", "participant"},
		{"issue=" + issue.Key + "&artifact=" + issue.PrimaryArtifactID, "INVALID_QUERY", "artifact"},
		{"issue=" + issue.Key + "&project=CASE", "INVALID_QUERY", "project"},
		{"issue=" + issue.Key + "&ids=" + uuid.NewString(), "INVALID_QUERY", "ids"},
		{"issue=" + issue.Key + "&include=issue_open", "INVALID_QUERY", "include"},
		{"include=issue_open", "INVALID_QUERY", "include"},
		{"kind=question&issue=" + issue.Key, "INVALID_QUERY", "kind"},
		{"kind=question&artifact=" + issue.PrimaryArtifactID, "INVALID_QUERY", "kind"},
		{"kind=decision", "INVALID_QUERY", "kind"},
		{"sort=last_activity_at", "INVALID_QUERY", "send issue or artifact"},
		{"project=CASE&sort=-last_activity_at", "INVALID_QUERY", "send issue or artifact"},
		{"artifact=" + issue.PrimaryArtifactID + "&waiting_on=me", "INVALID_QUERY", "waiting_on"},
		{"ids=" + uuid.NewString() + "&source=artifact:" + issue.PrimaryArtifactID, "INVALID_QUERY", "source"},
		{"author=alice", "QUERY_KEY_UNKNOWN", "author"},
		{"author=alice&issue=" + issue.Key, "QUERY_KEY_UNKNOWN", "author"},
		{"author_session=session", "QUERY_KEY_UNKNOWN", "author_session"},
		{"document=" + issue.PrimaryArtifactID, "QUERY_KEY_UNKNOWN", "document"},
	} {
		answer := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/asks?"+test.query, nil, "alice")
		if code := apitest.GateRefusalOf(answer).Code; answer.Code != http.StatusBadRequest || code != test.code || !strings.Contains(answer.Body.String(), test.named) {
			t.Errorf("GET /asks?%s answers %d %s, want 400 %s that names %s", test.query, answer.Code, answer.Body, test.code, test.named)
		}
	}
}

// A caller who holds the answer of a list of asks is answered 304 while its rows and its counts stand, whatever page it is
// of: as_of, which each read has of its own, is no part of the tag. An answer changes the tag, also where the counts alone
// tell of it. At a past time the tag is that of the whole body, so the answers of two times have two.
func TestAListOfAsksAnswers304WhileItsRowsAndCountsStand(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
	issue := apitest.CreateInteractionIssue(t, handler, "TAGS", "Asked twice", "A spec")
	document := testserver.CreateProjectDocument(t, handler, "TAGS", "asked.md", "# Plan\n\nA passage.").ID
	first, second := testserver.OpenTurnAsk(t, handler, issue.Key, "Which region?"), testserver.OpenTurnAsk(t, handler, issue.Key, "Which day?")
	asked := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document+"/asks", map[string]any{"question": "Is the plan right?"}, "alice")
	apitest.RequireTaken(t, "ask on the document", asked, http.StatusCreated)
	onDocument := apitest.DecodeBody[apitest.OutsideAsk](t, asked).ID
	testserver.AwaitSettledDocuments(t, database)
	read := func(target, tag string) (*httptest.ResponseRecorder, string) {
		t.Helper()
		response := testserver.ListRead(t, handler, target, apitest.ListReadOptions{Etag: tag})
		return response, response.Header().Get("ETag")
	}
	held := map[string]string{}
	for _, query := range []string{"issue=" + issue.Key, "issue=" + issue.Key + "&limit=1", "issue=" + issue.Key + "&limit=0", "artifact=" + document,
		"ids=" + second + "," + onDocument, "project=TAGS&limit=1", "project=TAGS&limit=0"} {
		target := "/api/v2/asks?" + query
		once, tag := read(target, "")
		again, same := read(target, "")
		if tag == "" || same != tag || once.Header().Get(contracts.DispatchAsOfHeader) == again.Header().Get(contracts.DispatchAsOfHeader) {
			t.Errorf("GET %s is answered with tag %q as of %s and then with %q as of %s, want one tag at two times", target,
				tag, once.Header().Get(contracts.DispatchAsOfHeader), same, again.Header().Get(contracts.DispatchAsOfHeader))
		}
		unchanged, _ := read(target, tag)
		apitest.RequireNotModified(t, unchanged, tag, "GET "+target+" with its tag")
		held[target] = tag
	}

	past := map[string]bool{}
	for range 2 {
		target := "/api/v2/asks?issue=" + issue.Key + "&as_of=" + url.QueryEscape(apitest.DatabaseClock(t, database).UTC().Format(time.RFC3339Nano))
		then, tag := read(target, "")
		if then.Code != http.StatusOK || tag != apitest.BodyETag(then.Body.Bytes()) || past[tag] {
			t.Errorf("GET %s is answered %d with tag %q, want the tag of its whole body and of no other time", target, then.Code, tag)
		}
		past[tag] = true
		unchanged, _ := read(target, tag)
		apitest.RequireNotModified(t, unchanged, tag, "GET "+target+" with its tag")
	}

	for _, ask := range []string{first, second, onDocument} {
		apitest.AnswerAskV2(t, handler, ask, "alice", map[string]any{"text": "That one."})
	}
	for target, tag := range held {
		if changed, moved := read(target, tag); changed.Code != http.StatusOK || moved == tag {
			t.Errorf("GET %s is answered %d with tag %q to the tag %q of before its asks were answered, want 200 with another", target, changed.Code, moved, tag)
		}
	}
}

// Each case of the asks can be read with the priority that its issue resolves to, also one that no address resolves today,
// and holds the same asks then.
func TestEachCaseOfAsksReadsThePriorityThatItsIssueResolvesTo(t *testing.T) {
	t.Parallel()
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	apitest.CreateTestProject(t, handler, "CASE")
	issue := apitest.AsOfIssue(t, handler, map[string]any{"project": "CASE", "title": "Each case", "priority": 2}).Key
	document := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "plan.md", "Context\n\n"+apitest.WaveAsk).Artifact.ID
	ask := apitest.IndexedDecisionBlocks(t, handler, issue, document, map[string]string{"wave": "How many regions take the first wave?"})["wave"]
	reads, alice := api.ServerAskReadsForTest(served), model.Actor{Kind: "user", ID: "alice"}
	about, err := reads.AboutDocument(t.Context(), issue, document, asks.StateAll, true)
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]asks.Case{
		"One": asks.One(ask), "Picked": asks.Picked([]string{ask}), "OfIssue": asks.OfIssue(issue, asks.StateOpen, nil),
		"OfIssue on a page": asks.OfIssue(issue, asks.StateAll, &asks.Page{Limit: 1}), "OpenInDocument": asks.OpenInDocument(issue, document),
		"AboutDocument": about, "OpenQuestions": asks.OpenQuestions(issue, document), "Waiting": asks.Waiting(askCredential(t, alice), "CASE", nil, false),
		"Across": asks.Across(askCredential(t, alice), asks.Filter{State: asks.StateAll, Projects: []string{"CASE"}}, nil),
	} {
		for what, c := range map[string]asks.Case{"as it is": c, "resolved": c.Resolved()} {
			answer, err := reads.Read(t.Context(), asks.Reader{Who: alice}, c)
			if err != nil || len(answer.Asks) != 1 || answer.Asks[0].ID != ask {
				t.Errorf("%s, %s, holds %d asks (%v), want the one ask %s", name, what, len(answer.Asks), err, ask)
				continue
			}
			if on := answer.Asks[0].Issue; what == "resolved" && (on == nil || on.ResolvedPriority == nil || *on.ResolvedPriority != 2) {
				t.Errorf("%s, resolved, gives its ask the issue %+v, want the priority 2", name, on)
			}
		}
	}
}

func askCredential(t *testing.T, who model.Actor) []byte {
	t.Helper()
	credential, err := access.CredentialArgument(who)
	if err != nil {
		t.Fatal(err)
	}
	return credential
}

// The open asks at a past time are those of every project that the filter names, and of its session: none that is named is
// left out, and a filter that names nothing leaves nothing out.
func TestTheOpenAsksAtACutAreOfAllThatTheirFilterNames(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	opened, projects := map[string]string{}, []string{"CUTA", "CUTB", "CUTC"}
	apitest.CreateTestProject(t, handler, projects...)
	for index, project := range projects {
		issue := apitest.AsOfIssue(t, handler, map[string]any{"project": project, "title": "Asks of " + project}).Key
		seedAskList(t, database, issue, "", fmt.Sprintf("session-of-cut-%d", index%2), 1)
		opened[project] = apitest.DecodeBody[askroutes.AskListV2](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/asks?issue="+issue, nil, "alice")).Items[0].ID
	}
	cut := apitest.DatabaseCut(t, database)
	apitest.AwaitDatabasePast(t, database, cut.Time().Add(time.Millisecond))
	for _, ask := range opened {
		apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/asks/"+ask+"/answer", map[string]any{"text": "Yes."}, "alice")
	}
	alice := model.Actor{Kind: "user", ID: "alice"}
	for name, one := range map[string]struct {
		filter asks.Filter
		want   []string
	}{
		"two projects":               {asks.Filter{Projects: []string{"CUTA", "CUTB"}}, []string{"CUTA", "CUTB"}},
		"a session":                  {asks.Filter{Session: "session-of-cut-0"}, []string{"CUTA", "CUTC"}},
		"two projects and a session": {asks.Filter{Projects: []string{"CUTB", "CUTC"}, Session: "session-of-cut-0"}, []string{"CUTC"}},
		"nothing":                    {asks.Filter{}, []string{"CUTA", "CUTB", "CUTC"}},
	} {
		one.filter.State = asks.StateOpen
		answer, err := api.ServerAskReadsForTest(served).Read(asof.WithCut(t.Context(), cut), asks.Reader{Who: alice},
			asks.Across(askCredential(t, alice), one.filter, &asks.Page{Limit: 10}))
		var held []string
		for _, ask := range answer.Asks {
			held = append(held, ask.ID)
		}
		want := make([]string, len(one.want))
		for index, project := range one.want {
			want[index] = opened[project]
		}
		slices.Sort(held)
		slices.Sort(want)
		if err != nil || !slices.Equal(held, want) || answer.Total != len(want) {
			t.Errorf("a filter of %s holds %v of %d at the cut (%v), want %v", name, held, answer.Total, err, want)
		}
	}
}
