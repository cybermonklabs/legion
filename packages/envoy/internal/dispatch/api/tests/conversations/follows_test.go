//go:build testhooks

package conversations_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type followsSubscription struct {
	Topics               []string
	Via                  *string
	Removable            *bool
	AgentState           *string `json:"agent_state"`
	LastSeen             *int64  `json:"last_seen"`
	UnsubscribeRequested bool    `json:"unsubscribe_requested"`
}

type followsRow struct {
	Agent, Title string
	Node         struct{ Kind, ID string }
	How          string
	Since        *time.Time
	Subscription *followsSubscription
}

type followsList struct {
	Items []followsRow
	Total int
	Next  *string
}

func (place unsubscribePlace) node() (kind, id string) {
	if place.own.IssueKey != nil {
		return "issue", *place.own.IssueKey
	}
	return "artifact", *place.own.ArtifactID
}

func v2Places(rig unsubscribeRig) []unsubscribePlace {
	return slices.DeleteFunc(slices.Clone(rig.places), func(place unsubscribePlace) bool { return !strings.HasPrefix(place.name, "v2") })
}

func (rig unsubscribeRig) put(t *testing.T, place unsubscribePlace, session, state, login string) *httptest.ResponseRecorder {
	t.Helper()
	kind, id := place.node()
	return apitest.DispatchRequest(t, rig.handler, http.MethodPut, "/api/v2/follows/"+session+"/"+id, map[string]any{"kind": kind, "state": state}, login)
}

func followsAs(t *testing.T, handler http.Handler, query, login string) followsList {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/follows?"+query, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("GET /follows?%s: status=%d body=%s", query, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[followsList](t, response)
}

// The list of an issue and of a document says of each session what the old list says, in its own words and order.
func TestFollowsOfAnIssueAndADocumentTellWhatTheOldListsTell(t *testing.T) {
	t.Parallel()
	rig := newUnsubscribeRig(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	rig.register("exact", "Planner", 1800000000000)
	rig.register("asked", "Writer", 1800000000001)
	for _, place := range v2Places(rig) {
		t.Run(place.name, func(t *testing.T) {
			rig.Follow("exact", place.topic)
			rig.Follow("wide", place.broader)
			rig.Follow("asked", place.topic)
			if pressed := rig.press(t, place, "asked"); pressed.Code != http.StatusAccepted {
				t.Fatalf("ask for an end: %d %s", pressed.Code, pressed.Body.String())
			}
			kind, id := place.node()
			whole := apitest.DispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/follows?node="+id, nil, "alice")
			fixed := fmt.Sprintf(`{"agent":"exact","title":"Planner","node":{"kind":%q,"id":%q},"how":"subscription","since":null,`+
				`"subscription":{"topics":[%q],"via":null,"removable":true,"agent_state":"live","last_seen":1800000000000,"unsubscribe_requested":false}}`,
				kind, id, place.topic)
			fixed = strings.ReplaceAll(fixed, ">", `\u003e`)
			if whole.Code != http.StatusOK || !strings.Contains(whole.Body.String(), fixed) {
				t.Fatalf("the list answers %d %s\nwant a row %s", whole.Code, whole.Body.String(), fixed)
			}
			list := apitest.DecodeBody[followsList](t, whole)
			old := rig.Rows(t, place)
			slices.SortFunc(old, func(a, b conversationkit.SubscriberForTest) int { return strings.Compare(a.SessionID, b.SessionID) })
			if len(list.Items) != 3 || list.Total != 3 || list.Next != nil || len(old) != 3 {
				t.Fatalf("the new list %+v and the old list %+v, want three rows each", list, old)
			}
			for index, row := range list.Items {
				was := old[index]
				via, state := "", ""
				if row.Subscription.Via != nil {
					via = *row.Subscription.Via
				}
				if row.Subscription.AgentState != nil {
					state = *row.Subscription.AgentState
				}
				if row.Agent != was.SessionID || row.Title != was.Title || !slices.Equal(row.Subscription.Topics, was.Topics) || via != was.Via || state != was.State ||
					*row.Subscription.Removable != was.Removable || *row.Subscription.LastSeen != was.LastSeen ||
					row.Subscription.UnsubscribeRequested != was.UnsubscribeRequested {
					t.Errorf("row %+v %+v tells otherwise than the old row %+v", row, *row.Subscription, was)
				}
			}
			if counted := followsAs(t, rig.handler, "limit=0&node="+id, "alice"); len(counted.Items) != 0 || counted.Total != 3 || counted.Next != nil {
				t.Errorf("limit=0 answers %+v, want the total alone", counted)
			}
			var walked []string
			for target := "/api/v2/follows?limit=1&node=" + id; target != ""; {
				page := apitest.DecodeBody[followsList](t, apitest.DispatchRequest(t, rig.handler, http.MethodGet, target, nil, "alice"))
				target = ""
				for _, row := range page.Items {
					walked = append(walked, row.Agent)
				}
				if page.Next != nil && len(walked) < 9 {
					target = *page.Next
				}
			}
			if fmt.Sprint(walked) != "[asked exact wide]" {
				t.Errorf("the pages by next list %v", walked)
			}
		})
	}
}

// The next of a page holds the filters of its list. It is refused with others, and so is a token that no page gave.
func TestANextPageOfFollowsIsOfTheSameList(t *testing.T) {
	t.Parallel()
	rig := newUnsubscribeRig(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	places := v2Places(rig)
	rig.Follow("exact", places[0].topic)
	rig.Follow("wide", places[0].broader)
	_, issue := places[0].node()
	_, document := places[1].node()
	first := followsAs(t, rig.handler, "limit=1&node="+issue, "alice")
	if first.Next == nil || len(first.Items) != 1 || first.Total != 2 {
		t.Fatalf("the first page = %+v, want one of two rows and a next", first)
	}
	for target, code := range map[string]string{
		strings.Replace(*first.Next, "node="+issue, "node="+document, 1): "PAGE_TOKEN_FILTERS",
		"/api/v2/follows?node=" + issue + "&page_token=token":            "PAGE_TOKEN_INVALID",
		"/api/v2/follows?node=" + issue + "&limit=201":                   "INVALID_INPUT",
	} {
		refused := apitest.DispatchRequest(t, rig.handler, http.MethodGet, target, nil, "alice")
		if said, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusBadRequest || said != code {
			t.Errorf("GET %s: %d %s, want 400 %s", target, refused.Code, refused.Body.String(), code)
		}
	}
}

// A limited member makes only an agent of the project a follower. Any other id reads as one that no agent has, and the member
// can stop it all the same.
func TestALimitedMemberMakesOnlyAnAgentOfTheProjectAFollower(t *testing.T) {
	t.Parallel()
	const guest, project = "bob@example.com", "TEST"
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	on := "/api/v1/issues/" + apitest.CreateInteractionIssue(t, rig.Handler, project, "Rebuild the quay", "before").Key
	nodes := map[string]string{
		"ask":     testserver.SeededID(t, rig, "ask", on+"/asks", map[string]any{"question": "Which day?"}),
		"comment": testserver.SeededID(t, rig, "comment", on+"/comments", map[string]any{"body": "Which day?"}),
	}
	testserver.SeedMember(t, rig.Database, rig.Deps, guest, "restricted", project)
	seedLogins(t, rig.Database, "of-the-project", "{OTHER,TEST}")
	seedLogins(t, rig.Database, "of-another", "{OTHER}")
	for kind, node := range nodes {
		put := func(agent, state string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, http.MethodPut, "/api/v2/follows/"+agent+"/"+node, map[string]any{"kind": kind, "state": state}, guest)
		}
		apitest.WantStatus(t, "a follow of a "+kind+" by an agent of the project", put("of-the-project", "following"), http.StatusOK)
		refused, unknown := put("of-another", "following"), put("of-nobody", "following")
		said, _ := testserver.RefusalOf(t, refused)
		if said != "INVALID_INPUT" || refused.Code != http.StatusBadRequest || strings.ReplaceAll(refused.Body.String(), "of-another", "of-nobody") != unknown.Body.String() {
			t.Errorf("a follow of a %s by an agent of another project: %d %s, want 400 INVALID_INPUT as for an id that no agent has: %d %s", kind, refused.Code, refused.Body, unknown.Code, unknown.Body)
		}
		if stored := apitest.CountRows(t, rig.Database, `select (select count(*) from ask_followers where session_id = 'of-another')
			+ (select count(*) from graph_tuples where kind = 'followed_by' and asserted and to_id = 'of-another')`); stored != 0 {
			t.Errorf("the refused follow of a %s stores %d rows", kind, stored)
		}
		apitest.WantStatus(t, "a stop of a "+kind+" by an agent of another project", put("of-another", "stopped"), http.StatusOK)
	}
}

// A stop asks the agent's own program, and is a success without a write where there is nothing to end.
func TestStoppingASubscriptionAsksItsProgram(t *testing.T) {
	t.Parallel()
	rig := newUnsubscribeRig(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	for _, place := range v2Places(rig) {
		t.Run(place.name, func(t *testing.T) {
			kind, id := place.node()
			rig.Follow("planner", place.topic)
			rig.Follow("wide", place.broader)
			asked := rig.put(t, place, "planner", "stopped", "alice")
			want := fmt.Sprintf(`"agent":"planner","node":{"kind":%q,"id":%q},"state":"end_requested","since":null`, kind, id)
			if asked.Code != http.StatusAccepted || !strings.Contains(asked.Body.String(), want) || !strings.Contains(asked.Body.String(), `"write_recipients"`) {
				t.Fatalf("a stop answers %d %s, want 202 with %s and the write's recipients", asked.Code, asked.Body.String(), want)
			}
			rig.requireRequests(t, place, "planner", []string{place.topic})
			if left := rig.follows("planner"); len(left) != 0 {
				t.Errorf("the listener still has the topics %v", left)
			}
			stranger := rig.put(t, place, "stranger", "stopped", "alice")
			if stranger.Code != http.StatusOK || !strings.Contains(stranger.Body.String(), `"state":"stopped","since":null`) || len(rig.Stored(t, place, "stranger")) != 0 {
				t.Errorf("a stop of what the agent does not follow: %d %s with %d events, want 200 stopped and none", stranger.Code, stranger.Body.String(), len(rig.Stored(t, place, "stranger")))
			}
			if wide := rig.put(t, place, "wide", "stopped", "alice"); wide.Code != http.StatusConflict || !strings.Contains(wide.Body.String(), "NOT_REMOVABLE") {
				t.Errorf("a stop through a broader topic: %d %s, want 409 NOT_REMOVABLE", wide.Code, wide.Body.String())
			}
			rig.Follow("keyed", place.topic)
			send, key := apitest.KeyedSend(t, rig.handler, http.MethodPut, "/api/v2/follows/keyed/"+id, map[string]any{"kind": kind, "state": "stopped"}), uuid.NewString()
			first, repeat := send(key), send(key)
			if first.Code != http.StatusAccepted || repeat.Code != first.Code || repeat.Body.String() != first.Body.String() || len(rig.Stored(t, place, "keyed")) != 1 {
				t.Errorf("a stop sent twice with one key: %d %s, then %d %s with %d events; want the first answer again and one event",
					first.Code, first.Body.String(), repeat.Code, repeat.Body.String(), len(rig.Stored(t, place, "keyed")))
			}
		})
	}
}

// A stop asks the agent's program for what the older address asks for, and takes the same topics out of the listener's
// record. Each request runs on a copy of the data of its own: on one copy the second would find what the first left. To
// stop what the agent does not follow is refused there and a success here, and stores nothing at either.
func TestAStopAsksWhatTheOlderAddressAsks(t *testing.T) {
	t.Parallel()
	for _, here := range []bool{false, true} {
		rig := newUnsubscribeRig(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
		rig.register("planner", "Planner", 1800000000000)
		stop := func(t *testing.T, place unsubscribePlace, session string) *httptest.ResponseRecorder {
			t.Helper()
			if here {
				return rig.put(t, place, session, "stopped", "alice")
			}
			return rig.press(t, place, session)
		}
		unfollowed, says := http.StatusNotFound, "SUBSCRIBER_NOT_FOUND"
		if here {
			unfollowed, says = http.StatusOK, `"state":"stopped"`
		}
		for _, place := range v2Places(rig) {
			t.Run(fmt.Sprintf("%s, here %t", place.name, here), func(t *testing.T) {
				rig.Follow("planner", place.topic)
				rig.Follow("wide", place.broader)
				if asked := stop(t, place, "planner"); asked.Code != http.StatusAccepted {
					t.Errorf("a stop answers %d %s, want 202", asked.Code, asked.Body.String())
				}
				if left := rig.follows("planner"); len(left) != 0 {
					t.Errorf("the listener still has the topics %v", left)
				}
				if rows := rig.rowsOf(t, place, "planner"); len(rows) != 1 || !rows[0].UnsubscribeRequested {
					t.Errorf("the list after the stop has the rows %+v, want one with an open request", rows)
				}
				rig.requireRequests(t, place, "planner", []string{place.topic})
				if wide := stop(t, place, "wide"); wide.Code != http.StatusConflict || !strings.Contains(wide.Body.String(), "NOT_REMOVABLE") || len(rig.Stored(t, place, "wide")) != 0 {
					t.Errorf("a stop through a broader topic: %d %s, want 409 NOT_REMOVABLE and nothing stored", wide.Code, wide.Body.String())
				}
				if none := stop(t, place, "stranger"); none.Code != unfollowed || !strings.Contains(none.Body.String(), says) || len(rig.Stored(t, place, "stranger")) != 0 {
					t.Errorf("a stop of what the agent does not follow: %d %s, want %d with %s and nothing stored", none.Code, none.Body.String(), unfollowed, says)
				}
			})
		}
	}
}

func TestFollowsRefuseWhatTheyCannotTake(t *testing.T) {
	t.Parallel()
	rig := newUnsubscribeRig(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	_, key := rig.places[0].node()
	put := func(node string, body map[string]any) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, rig.handler, http.MethodPut, "/api/v2/follows/planner/"+node, body, "alice")
	}
	get := func(query string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/follows"+query, nil, "alice")
	}
	missing := uuid.NewString()
	for name, refused := range map[string]struct {
		answer *httptest.ResponseRecorder
		status int
		code   string
	}{
		"neither node nor agent":       {get(""), http.StatusBadRequest, "INVALID_INPUT"},
		"both":                         {get("?node=" + key + "&agent=planner"), http.StatusBadRequest, "INVALID_INPUT"},
		"another parameter":            {get("?node=" + key + "&issue=" + key), http.StatusBadRequest, "QUERY_KEY_UNKNOWN"},
		"a past time":                  {get("?node=" + key + "&as_of=2026-12-01T00:00:00Z"), http.StatusBadRequest, "QUERY_KEY_UNKNOWN"},
		"a missing issue":              {get("?node=NOPE-1"), http.StatusNotFound, "ISSUE_NOT_FOUND"},
		"a missing id":                 {get("?node=" + missing), http.StatusNotFound, "NOT_FOUND"},
		"no kind":                      {put(key, map[string]any{"state": "stopped"}), http.StatusBadRequest, "INVALID_INPUT"},
		"an unknown kind":              {put(key, map[string]any{"kind": "word", "state": "stopped"}), http.StatusBadRequest, "INVALID_INPUT"},
		"an unknown state":             {put(key, map[string]any{"kind": "issue", "state": "left"}), http.StatusBadRequest, "INVALID_INPUT"},
		"to follow an issue":           {put(key, map[string]any{"kind": "issue", "state": "following"}), http.StatusBadRequest, "INVALID_INPUT"},
		"an end":                       {put(key, map[string]any{"kind": "issue", "state": "ended"}), http.StatusBadRequest, "INVALID_INPUT"},
		"a stop of a missing issue":    {put("NOPE-1", map[string]any{"kind": "issue", "state": "stopped"}), http.StatusNotFound, "ISSUE_NOT_FOUND"},
		"a stop of a missing document": {put(missing, map[string]any{"kind": "artifact", "state": "stopped"}), http.StatusNotFound, "ARTIFACT_NOT_FOUND"},
		"a stop of a missing question": {put(missing, map[string]any{"kind": "ask", "state": "stopped"}), http.StatusNotFound, "ASK_NOT_FOUND"},
		"a stop of a missing comment":  {put(missing, map[string]any{"kind": "comment", "state": "stopped"}), http.StatusNotFound, "COMMENT_NOT_FOUND"},
	} {
		if refused.answer.Code != refused.status || !strings.Contains(refused.answer.Body.String(), `"code":"`+refused.code+`"`) {
			t.Errorf("%s: %d %s, want %d %s", name, refused.answer.Code, refused.answer.Body.String(), refused.status, refused.code)
		}
	}
}

// A key of the query is sent once and with a value.
func TestFollowsRefuseAKeyThatIsSentTwiceOrEmpty(t *testing.T) {
	t.Parallel()
	rig := newUnsubscribeRig(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	_, key := rig.places[0].node()
	for _, query := range []string{
		"node=" + key + "&node=" + key, "agent=planner&agent=planner", "node=", "agent=", "node=" + key + "&limit=", "node=" + key + "&limit=1&limit=1",
	} {
		refused := apitest.DispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/follows?"+query, nil, "alice")
		if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusBadRequest || code == "" {
			t.Errorf("GET /follows?%s: %d %s, want 400", query, refused.Code, refused.Body.String())
		}
	}
}

// Every reader, the agent too, is told once that a request to end a subscription is open, on what they may see. An agent
// asks for an end of its own subscriptions alone, and a token that proves no agent for none.
func TestEveryReaderIsToldThatAnEndIsRequested(t *testing.T) {
	t.Parallel()
	url, _ := testserver.NewFakeListener(t, nil, []map[string]any{{"session_id": apitest.BrokerTestSession, "title": "Planner", "state": envoy.StateLive, "last_seen": 1800000000000}})
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{EnvoyURL: url, Register: apptest.RegisterModules})
	open, hidden := testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Open").Issue, testserver.SeedProject(t, rig, "HID", "Hidden").Issue
	caller := testserver.NewBrokerCaller(t)
	const token = "follows-agent-token"
	rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))
	user := model.Actor{Kind: "user", ID: "alice"}
	for _, issue := range []string{open, open, hidden} {
		testserver.SeedUnsubscribeEvent(t, rig.Database, core.IssueOwnerForTest(issue), "subscription.remove_requested", user, model.SubscriptionRemovedEventPayload{
			SessionID: apitest.BrokerTestSession, By: user, Topics: []string{contracts.LegacyDispatchIssueSubject(issue, ">")},
		}, time.Time{})
	}
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, "HID")

	read := func(query, as string) *httptest.ResponseRecorder {
		t.Helper()
		target := "/api/v2/follows?" + query
		switch as {
		case "proven":
			return rig.Serve(caller.Presenting(t, http.MethodGet, target, token, nil))
		case "token":
			return apitest.AgentRequest(t, rig.Handler, http.MethodGet, target, nil, "agent-token")
		}
		return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, as)
	}
	mine, itself := "agent="+apitest.BrokerTestSession, "&session="+apitest.BrokerTestSession
	for _, each := range []struct {
		query, as string
		want      []string
	}{
		{mine, "proven", []string{open}},
		{mine + itself, "proven", []string{open}},
		{mine, "token", []string{open}},
		{mine + itself, "token", []string{open}},
		{mine, "alice", []string{open, hidden}},
		{"node=" + open, "proven", []string{open}},
		{"node=" + open, "token", []string{open}},
		{"node=" + open, "alice", []string{open}},
		{"node=" + hidden, "alice", []string{hidden}},
	} {
		answer := read(each.query, each.as)
		if answer.Code != http.StatusOK {
			t.Fatalf("GET /follows?%s as %s: %d %s", each.query, each.as, answer.Code, answer.Body.String())
		}
		var told []string
		for _, row := range apitest.DecodeBody[followsList](t, answer).Items {
			if row.Agent == apitest.BrokerTestSession && row.Subscription.UnsubscribeRequested {
				told = append(told, row.Node.ID)
			}
		}
		slices.Sort(told)
		slices.Sort(each.want)
		if !slices.Equal(told, each.want) || strings.Contains(answer.Body.String(), "event_id") {
			t.Errorf("GET /follows?%s as %s tells of requests on %v, want %v and no request's id: %s", each.query, each.as, told, each.want, answer.Body.String())
		}
	}
	for _, query := range []string{mine, "node=" + open, "node=NOPE-1", "node=" + hidden, "node=" + uuid.NewString()} {
		if other := read(query+"&session=another", "proven"); other.Code != http.StatusForbidden || !strings.Contains(other.Body.String(), "ACTOR_SESSION_MISMATCH") {
			t.Errorf("GET /follows?%s with session= of another agent than the proven one: %d %s, want 403 ACTOR_SESSION_MISMATCH", query, other.Code, other.Body.String())
		}
	}
	stop := rig.Serve(caller.Presenting(t, http.MethodPut, "/api/v2/follows/another/"+open, token, map[string]any{"kind": "issue", "state": "stopped"}))
	if stop.Code != http.StatusForbidden || !strings.Contains(stop.Body.String(), "ACTOR_SESSION_MISMATCH") {
		t.Errorf("a stop for another agent: %d %s, want 403 ACTOR_SESSION_MISMATCH", stop.Code, stop.Body.String())
	}
	unproven := apitest.AgentRequest(t, rig.Handler, http.MethodPut, "/api/v2/follows/"+apitest.BrokerTestSession+"/"+open,
		map[string]any{"kind": "issue", "state": "stopped", "actor": map[string]any{"kind": "session", "id": apitest.BrokerTestSession}}, testserver.PersonalTokenHolding(t, rig.Database))
	if unproven.Code != http.StatusForbidden || !strings.Contains(unproven.Body.String(), "OAUTH_SCOPE_REQUIRED") {
		t.Errorf("a stop by a token that proves no agent: %d %s, want 403 OAUTH_SCOPE_REQUIRED", unproven.Code, unproven.Body.String())
	}
}
