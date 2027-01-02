//go:build testhooks

package access_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/podview"
)

const (
	followsSeenAgent   = "ses-follows-seen"
	followsHiddenAgent = "ses-follows-hidden"
	followsNoAgent     = "ses-follows-nobody"
	followsPodAgent    = "ses-follows-pod"
)

type followsRig struct {
	*testserver.PrivateDocumentRig
	public, private, missing map[string]string
}

func newFollowsRig(t *testing.T, register testserver.RegisterServer) followsRig {
	t.Helper()
	listed := func(session string) map[string]any {
		return map[string]any{"session_id": session, "title": "Agent " + session, "state": envoy.StateLive, "last_seen": 1800000000000}
	}
	url, _ := testserver.NewFakeListener(t, nil, []map[string]any{listed(followsSeenAgent), listed(followsHiddenAgent)})
	rig := followsRig{PrivateDocumentRig: testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{
		Register: register, EnvoyURL: url, PodView: &apitest.FakePodReader{BindingsField: map[string]podview.Binding{followsPodAgent: {Owner: apitest.UnlistedPerson}}},
	})}
	nodes := func(place testserver.DocumentPlace) map[string]string {
		on := "/api/v1/issues/" + place.Issue
		return map[string]string{
			"issue": place.Issue, "artifact": place.Document,
			"ask":     testserver.SeededID(t, rig.BrokerTokenRig, "ask", on+"/asks", map[string]any{"question": "Who reads this?"}),
			"comment": testserver.SeededID(t, rig.BrokerTokenRig, "comment", on+"/comments", map[string]any{"body": "Who reads this?"}),
		}
	}
	rig.public, rig.private = nodes(rig.Public), nodes(rig.Private)
	rig.missing = map[string]string{"issue": "NOPE-404", "artifact": uuid.NewString(), "ask": uuid.NewString(), "comment": uuid.NewString()}
	apitest.SeedExec(t, rig.Database, "where the agents work", `insert into session_projects (session_id, project_key) values ($1, $2), ($3, $4)`,
		followsSeenAgent, rig.Public.Project, followsHiddenAgent, rig.Private.Project)
	apitest.SeedExec(t, rig.Database, "the session pairs are filled", `insert into session_projects_filled default values on conflict do nothing`)
	user := model.Actor{Kind: "user", ID: "alice"}
	for _, place := range []map[string]string{rig.public, rig.private} {
		for _, kind := range []string{"ask", "comment"} {
			apitest.RequireTaken(t, "follow the "+kind, rig.AsPerson(t, http.MethodPut, "/api/v2/follows/"+followsSeenAgent+"/"+place[kind],
				map[string]any{"kind": kind, "state": "following"}), http.StatusOK)
		}
		for _, own := range []core.OwnerForTest{core.IssueOwnerForTest(place["issue"]), core.DocumentOwnerForTest(place["artifact"])} {
			testserver.SeedUnsubscribeEvent(t, rig.Database, own, "subscription.remove_requested", user, model.SubscriptionRemovedEventPayload{
				SessionID: followsSeenAgent, By: user, Topics: []string{contracts.LegacyDispatchIssueSubject(place["issue"], ">")},
			}, time.Time{})
		}
	}
	return rig
}

func signedInAs(login string) func(*http.Request) {
	return func(r *http.Request) { r.Header.Set("X-Dispatch-User", login) }
}

func (rig followsRig) callers(t *testing.T) []apitest.DocumentCaller {
	t.Helper()
	const restricted = "restricted@example.com"
	testserver.SeedMember(t, rig.Database, rig.Deps, restricted, "restricted", rig.Public.Project)
	return append(append(rig.DeniedCallers(t), rig.CredentialCallers(t)...),
		apitest.DocumentCaller{Name: "by a restricted member of the other project", Present: signedInAs(restricted)})
}

// Each caller who may not read the private project gets for a node there what a node that does not exist gets, from
// both routes, and reads a node of the other project.
func TestFollowsOfAHiddenNodeAnswerAsThoseOfAMissingOne(t *testing.T) {
	t.Parallel()
	rig := newFollowsRig(t, apptest.RegisterModules)
	for _, caller := range rig.callers(t) {
		if strings.Contains(caller.Name, "names the private project") {
			continue
		}
		t.Run(caller.Name, func(t *testing.T) {
			for _, kind := range slices.Sorted(maps.Keys(rig.public)) {
				list := func(node string) *httptest.ResponseRecorder {
					return rig.Answer(caller, http.MethodGet, "/api/v2/follows?node="+node, "", "")
				}
				stop := func(node string) *httptest.ResponseRecorder {
					body := map[string]any{}
					if caller.Body != "" {
						if err := json.Unmarshal([]byte(caller.Body), &body); err != nil {
							t.Fatal(err)
						}
					}
					body["kind"], body["state"] = kind, "stopped"
					sent, err := json.Marshal(body)
					if err != nil {
						t.Fatal(err)
					}
					return rig.Answer(caller, http.MethodPut, "/api/v2/follows/"+followsNoAgent+"/"+node, string(sent), "")
				}
				if kind != "issue" {
					hidden, missing := list(rig.private[kind][:8]), list(rig.missing[kind][:8])
					as := strings.ReplaceAll(hidden.Body.String(), rig.private[kind][:8], rig.missing[kind][:8])
					if hidden.Code != missing.Code || as != missing.Body.String() {
						t.Errorf("GET of a hidden %s by its short id: %d %s\nof a missing one: %d %s", kind, hidden.Code, hidden.Body.String(), missing.Code, missing.Body.String())
					}
				}
				for name, send := range map[string]func(string) *httptest.ResponseRecorder{"GET": list, "PUT": stop} {
					hidden, missing := send(rig.private[kind]), send(rig.missing[kind])
					as := strings.ReplaceAll(hidden.Body.String(), rig.private[kind], rig.missing[kind])
					if hidden.Code != missing.Code || as != missing.Body.String() {
						t.Errorf("%s of a hidden %s: %d %s\nof a missing one: %d %s", name, kind, hidden.Code, hidden.Body.String(), missing.Code, missing.Body.String())
					}
					want := http.StatusNotFound
					switch {
					case caller.Anonymous:
						want = http.StatusUnauthorized
					case name == "PUT" && strings.Contains(caller.Name, "names another project"):
						want = http.StatusForbidden
					}
					if missing.Code != want && caller.Session == "" {
						t.Errorf("%s of a missing %s: %d %s, want %d", name, kind, missing.Code, missing.Body.String(), want)
					}
				}
				if seen := list(rig.public[kind]); !caller.Anonymous && caller.Session == "" && seen.Code != http.StatusOK {
					t.Errorf("GET of a %s that the caller reads: %d %s", kind, seen.Code, seen.Body.String())
				}
			}
		})
	}
}

// A short id names in the list what it names in the write. One that several things of any kind share is refused with each
// of them that the reader sees.
func TestFollowsTakeAShortID(t *testing.T) {
	t.Parallel()
	rig := newFollowsRig(t, apptest.RegisterModules)
	unlisted := rig.DeniedCallers(t)[0]
	list := func(caller apitest.DocumentCaller, node string) *httptest.ResponseRecorder {
		return rig.Answer(caller, http.MethodGet, "/api/v2/follows?node="+node, "", "")
	}
	for _, kind := range []string{"artifact", "ask", "comment"} {
		whole, short := list(apitest.ShortIDOwner, rig.public[kind]), list(apitest.ShortIDOwner, rig.public[kind][:8])
		if whole.Code != http.StatusOK || short.Code != whole.Code || short.Body.String() != whole.Body.String() {
			t.Errorf("GET of a %s by its short id: %d %s\nby its whole id: %d %s", kind, short.Code, short.Body.String(), whole.Code, whole.Body.String())
		}
	}
	remark := func(id, issue string) string {
		apitest.SeedExec(t, rig.Database, "a comment", `insert into comments (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)`,
			id, issue, apitest.IdPrefixAuthor, "Who reads this?")
		return id
	}
	const shared, apart = "e7000001", "e7000002"
	question, comment, hidden := apitest.ChosenID(shared, 1), remark(apitest.ChosenID(shared, 2), rig.Public.Issue), remark(apitest.ChosenID(shared, 3), rig.Private.Issue)
	apitest.SeedAsk(t, rig.Database, rig.Public.Issue, question, "Who reads this?")
	seen := remark(apitest.ChosenID(apart, 1), rig.Public.Issue)
	remark(apitest.ChosenID(apart, 2), rig.Private.Issue)
	for _, each := range []struct {
		caller apitest.DocumentCaller
		holds  bool
	}{{apitest.ShortIDOwner, true}, {unlisted, false}} {
		answer := list(each.caller, shared)
		body := answer.Body.String()
		if answer.Code != http.StatusConflict || !strings.Contains(body, `"ID_AMBIGUOUS"`) || !strings.Contains(body, question) || !strings.Contains(body, comment) || strings.Contains(body, hidden) != each.holds {
			t.Errorf("%s: the short id of a question and two comments answers %d %s, want 409 ID_AMBIGUOUS with those that the caller sees", each.caller.Name, answer.Code, body)
		}
	}
	if answer := list(unlisted, apart); answer.Code != http.StatusOK || answer.Body.String() != list(unlisted, seen).Body.String() {
		t.Errorf("the short id that a hidden comment shares answers %d %s, want the list of the comment that the caller sees", answer.Code, answer.Body.String())
	}
	write := rig.AsPerson(t, http.MethodPut, "/api/v2/follows/"+followsSeenAgent+"/"+shared, map[string]any{"kind": "ask", "state": "following"})
	if write.Code != http.StatusOK || !strings.Contains(write.Body.String(), `"id":"`+question+`"`) {
		t.Errorf("a follow of the question by its short id: %d %s, want 200 with its whole id", write.Code, write.Body.String())
	}
}

var instant = regexp.MustCompile(`"\d{4}-\d\d-\d\dT[^"]*Z"|"event_ids?":(\d+|\[[\d,]*\])`)

// A request in the name of an agent that its caller may not see is answered as for an id that nobody has, and the
// agent is in none of the caller's lists.
func TestAHiddenAgentsFollowsAnswerAsAnUnknownOnes(t *testing.T) {
	t.Parallel()
	rig := newFollowsRig(t, apptest.RegisterModules)
	send := func(method, target string, body any) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, rig.Handler, method, target, body, apitest.UnlistedPerson)
	}
	both := func(what string, of func(agent string) *httptest.ResponseRecorder) {
		t.Helper()
		hidden, unknown := of(followsHiddenAgent), of(followsNoAgent)
		plain := func(response *httptest.ResponseRecorder, agent string) string {
			return instant.ReplaceAllString(strings.ReplaceAll(response.Body.String(), agent, "AGENT"), "TIME")
		}
		if was, want := plain(hidden, followsHiddenAgent), plain(unknown, followsNoAgent); hidden.Code != unknown.Code || was != want || hidden.Code >= 300 {
			t.Errorf("%s in the name of a hidden agent: %d %s\nof an unknown one: %d %s", what, hidden.Code, was, unknown.Code, want)
		}
	}
	for _, kind := range []string{"ask", "comment", "issue", "artifact"} {
		states := []string{"stopped", "stopped"}
		if kind == "ask" || kind == "comment" {
			states = []string{"following", "following", "stopped", "following"}
		}
		for _, state := range states {
			both(kind+" "+state, func(agent string) *httptest.ResponseRecorder {
				return send(http.MethodPut, "/api/v2/follows/"+agent+"/"+rig.public[kind], map[string]any{"kind": kind, "state": state})
			})
		}
		both("the "+kind+"'s list", func(string) *httptest.ResponseRecorder {
			return send(http.MethodGet, "/api/v2/follows?node="+rig.public[kind], nil)
		})
		if list := send(http.MethodGet, "/api/v2/follows?node="+rig.public[kind], nil); strings.Contains(list.Body.String(), followsHiddenAgent) {
			t.Errorf("the %s's list names the hidden agent: %s", kind, list.Body.String())
		}
		if kind != "ask" && kind != "comment" {
			continue
		}
		if list := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/follows?node="+rig.public[kind], nil, apitest.ListedPerson); !strings.Contains(list.Body.String(), followsHiddenAgent) {
			t.Errorf("the %s's list names the agent to nobody: %s", kind, list.Body.String())
		}
	}
	both("the agent's list", func(agent string) *httptest.ResponseRecorder {
		return send(http.MethodGet, "/api/v2/follows?agent="+agent, nil)
	})
}

// The daemon of a project reads what an agent follows there and who follows it, also for a person who does not see the
// project, and nothing of another private project.
func TestAProjectsDaemonReadsWhatAnAgentFollowsInItsProject(t *testing.T) {
	t.Parallel()
	rig := newFollowsRig(t, apptest.RegisterModules)
	const other = "SEALED"
	sealed := testserver.SeedProject(t, rig.BrokerTokenRig, other, "A second private project").Issue
	question := testserver.SeededID(t, rig.BrokerTokenRig, "ask", "/api/v1/issues/"+sealed+"/asks", map[string]any{"question": "Who reads this?"})
	apitest.RequireTaken(t, "follow a question of the second project", rig.AsPerson(t, http.MethodPut, "/api/v2/follows/"+followsSeenAgent+"/"+question,
		map[string]any{"kind": "ask", "state": "following"}), http.StatusOK)
	user := model.Actor{Kind: "user", ID: "alice"}
	testserver.SeedUnsubscribeEvent(t, rig.Database, core.IssueOwnerForTest(sealed), "subscription.remove_requested", user, model.SubscriptionRemovedEventPayload{
		SessionID: followsSeenAgent, By: user, Topics: []string{contracts.LegacyDispatchIssueSubject(sealed, ">")},
	}, time.Time{})
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, other)

	daemon, agent := testserver.LiveDaemonTokenOf(rig.Caller.Jkt, rig.Private.Project), apitest.LiveNamedToken(rig.Caller.Jkt)
	daemon.Person, agent.Person, agent.Projects = apitest.UnlistedPerson, apitest.UnlistedPerson, []string{rig.Private.Project}
	const daemonToken, agentToken = "the-daemon-of-the-private-project", "an-agent-that-names-it"
	rig.Broker.Says(daemonToken, daemon)
	rig.Broker.Says(agentToken, agent)
	for token, sees := range map[string]bool{daemonToken: true, agentToken: false} {
		read := func(query string) *httptest.ResponseRecorder {
			return rig.Serve(rig.Caller.Presenting(t, http.MethodGet, "/api/v2/follows?"+query, token, nil))
		}
		answer := read("agent=" + followsSeenAgent)
		apitest.RequireTaken(t, "what the agent follows with "+token, answer, http.StatusOK)
		for kind := range rig.private {
			if body := answer.Body.String(); !strings.Contains(body, rig.public[kind]) || strings.Contains(body, rig.private[kind]) != sees {
				t.Errorf("the list names the private project's %s to %s: %t, want %t, and always the other project's: %s", kind, token, !sees, sees, body)
			}
			want := http.StatusNotFound
			if sees {
				want = http.StatusOK
			}
			if list := read("node=" + rig.private[kind]); list.Code != want || strings.Contains(list.Body.String(), followsSeenAgent) != sees {
				t.Errorf("who follows the private project's %s, to %s: %d %s, want %d and the agent: %t", kind, token, list.Code, list.Body.String(), want, sees)
			}
		}
		if list := read("node=" + question); list.Code != http.StatusNotFound {
			t.Errorf("who follows a question of %s, to %s: %d %s, want %d", other, token, list.Code, list.Body.String(), http.StatusNotFound)
		}
		if body := answer.Body.String(); strings.Contains(body, question) || strings.Contains(body, sealed) {
			t.Errorf("the list names what stands in %s to %s: %s", other, token, body)
		}
	}
}

// An agent always finds its own follows, also where its person may not see it, and finds there what its credential may
// read. To name the agent in session= adds nothing.
func TestAnAgentReadsItsOwnFollowsWithinItsSight(t *testing.T) {
	t.Parallel()
	rig := newFollowsRig(t, apptest.RegisterModules)
	apitest.RequireTaken(t, "a follow by the agent of the private project", rig.AsPerson(t, http.MethodPut, "/api/v2/follows/"+followsHiddenAgent+"/"+rig.public["ask"],
		map[string]any{"kind": "ask", "state": "following"}), http.StatusOK)
	proven := func(agent string) *httptest.ResponseRecorder {
		token := "the-own-token-of-" + agent
		says := apitest.LiveNamedToken(rig.Caller.Jkt)
		says.Person, says.Session = apitest.UnlistedPerson, agent
		rig.Broker.Says(token, says)
		return rig.Serve(rig.Caller.Presenting(t, http.MethodGet, "/api/v2/follows?agent="+agent, token, nil))
	}
	all := slices.Sorted(maps.Keys(rig.public))
	for name, read := range map[string]struct {
		answer *httptest.ResponseRecorder
		kinds  []string
	}{
		"proven": {proven(followsSeenAgent), all},
		"named": {apitest.AgentRequest(t, rig.Handler, http.MethodGet,
			"/api/v2/follows?agent="+followsSeenAgent+"&session="+followsSeenAgent, nil, "agent-token"), all},
		"proven, and hidden from its person": {proven(followsHiddenAgent), []string{"ask"}},
	} {
		apitest.RequireTaken(t, name, read.answer, http.StatusOK)
		body := read.answer.Body.String()
		for kind := range rig.private {
			if want := slices.Contains(read.kinds, kind); strings.Contains(body, rig.public[kind]) != want || strings.Contains(body, rig.private[kind]) {
				t.Errorf("%s: want the other project's %s: %t, and never the private project's: %s", name, kind, want, body)
			}
		}
	}
}

// An agent without a project is seen by the person whose pod it runs in, and by no other one.
func TestAPersonReadsTheFollowsOfTheAgentInTheirOwnPod(t *testing.T) {
	t.Parallel()
	rig := newFollowsRig(t, apptest.RegisterModules)
	for _, kind := range []string{"ask", "comment"} {
		apitest.RequireTaken(t, "a follow of the "+kind+" by the agent of the pod", rig.AsPerson(t, http.MethodPut, "/api/v2/follows/"+followsPodAgent+"/"+rig.public[kind],
			map[string]any{"kind": kind, "state": "following"}), http.StatusOK)
		for login, sees := range map[string]bool{apitest.UnlistedPerson: true, apitest.ListedPerson: false} {
			for query, want := range map[string]string{"node=" + rig.public[kind]: followsPodAgent, "agent=" + followsPodAgent: rig.public[kind]} {
				answer := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/follows?"+query, nil, login)
				apitest.RequireTaken(t, query+" as "+login, answer, http.StatusOK)
				if body := answer.Body.String(); strings.Contains(body, `"agent":"`+followsPodAgent) != sees || strings.Contains(body, want) != sees {
					t.Errorf("GET /follows?%s as %s tells of the agent: %t, want %t: %s", query, login, !sees, sees, body)
				}
			}
		}
	}
}

type followsSeenRow struct {
	Agent, Title string
	Node         struct{ Kind, ID string }
	Subscription *struct {
		UnsubscribeRequested bool `json:"unsubscribe_requested"`
	}
}

// What agent= shows a reader of a node is what node= shows the same reader of it, and no more.
func TestTheListOfAnAgentShowsNothingThatTheListOfTheNodeHides(t *testing.T) {
	t.Parallel()
	rig := newFollowsRig(t, apptest.RegisterModules)
	read := func(query, login string) []followsSeenRow {
		t.Helper()
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/follows?"+query, nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("GET /follows?%s as %s: %d %s", query, login, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[struct{ Items []followsSeenRow }](t, response).Items
	}
	shown := func(row followsSeenRow) string {
		requested := row.Subscription != nil && row.Subscription.UnsubscribeRequested
		return fmt.Sprintf("%s %q %s %s requested=%t", row.Agent, row.Title, row.Node.Kind, row.Node.ID, requested)
	}
	for login, want := range map[string]int{apitest.UnlistedPerson: 4, apitest.ListedPerson: 8} {
		rows := read("agent="+followsSeenAgent, login)
		if len(rows) != want {
			t.Errorf("%s reads %d rows of what the agent follows, want %d: %+v", login, len(rows), want, rows)
		}
		for _, row := range rows {
			if of := read("node="+row.Node.ID, login); !slices.ContainsFunc(of, func(other followsSeenRow) bool {
				if row.Title == "" {
					other.Title = ""
				}
				return shown(other) == shown(row)
			}) {
				t.Errorf("%s reads %s with agent=, and with node= only %+v", login, shown(row), of)
			}
		}
	}
}
