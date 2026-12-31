//go:build testhooks

package access_test

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var hiddenHolder = model.Actor{Kind: "system", ID: "dispatch"}

type heldRead struct {
	Key   string
	Claim model.IssueClaim
	State model.IssueClaimLiveness
}

// heldIn reads each issue of an answer that holds a claim, with the state of its holder where the
// answer tells it beside the issue, in its reach or in its claim_liveness.
func heldIn(t *testing.T, answer *httptest.ResponseRecorder) []heldRead {
	t.Helper()
	if answer.Code >= http.StatusBadRequest {
		t.Fatalf("an answer with claims: %d %s", answer.Code, answer.Body)
	}
	var found []heldRead
	var walk func(json.RawMessage)
	walk = func(encoded json.RawMessage) {
		var members map[string]json.RawMessage
		var items []json.RawMessage
		if json.Unmarshal(encoded, &members) == nil {
			var held struct {
				Key   string            `json:"key"`
				Claim *model.IssueClaim `json:"claim"`
				model.IssueClaimLiveness
				Reach  model.IssueClaimLiveness `json:"reach"`
				Listed model.IssueClaimLiveness `json:"claim_liveness"`
			}
			if json.Unmarshal(encoded, &held) == nil && held.Key != "" && held.Claim != nil {
				read := heldRead{Key: held.Key, Claim: *held.Claim}
				for _, state := range []model.IssueClaimLiveness{held.IssueClaimLiveness, held.Reach, held.Listed} {
					if state.HolderState != nil {
						read.State = state
					}
				}
				found = append(found, read)
			}
			for _, name := range slices.Sorted(maps.Keys(members)) {
				walk(members[name])
			}
		} else if json.Unmarshal(encoded, &items) == nil {
			for _, item := range items {
				walk(item)
			}
		}
	}
	walk(answer.Body.Bytes())
	return found
}

type claimWorld struct {
	*agentWorld
	parent  string
	holders map[string]string
}

func (w *claimWorld) patched(t *testing.T, issue string, change map[string]any) {
	t.Helper()
	if response := w.as(t, apitest.SightControl, http.MethodPatch, "/api/v1/issues/"+issue, change); response.Code != http.StatusOK {
		t.Fatalf("change %s to %v: %d %s", issue, change, response.Code, response.Body)
	}
}

// newClaimWorld holds an issue of SEEN with two children in progress and two in the backlog of a
// priority, one of each held by an agent of HIDDEN and one by an agent of SEEN, and a child that a
// person holds. liveness is what the listener says of both agents.
func newClaimWorld(t *testing.T, liveness map[string]any, whilePublic func(*claimWorld)) *claimWorld {
	t.Helper()
	world := &claimWorld{holders: map[string]string{}}
	newAgentWorld(t, func(w *agentWorld) {
		w.listener.set(func(l *agentListener) { l.liveness = liveness })
		world.agentWorld, world.parent = w, w.Seen.Issue
		const priority = "claims-of-agents"
		if response := w.as(t, apitest.SightControl, http.MethodPost, "/api/v1/priorities", map[string]any{"id": priority, "title": "Claims of agents"}); response.Code != http.StatusCreated {
			t.Fatalf("write a priority: %d %s", response.Code, response.Body)
		}
		world.holders[world.parent] = secretAgent
		for _, row := range []struct{ holder, status string }{
			{secretAgent, "in_progress"}, {seenAgent, "in_progress"}, {secretAgent, "backlog"}, {seenAgent, "backlog"}, {"", "in_progress"},
		} {
			input := map[string]any{"project": apitest.SightSeen, "title": "Work in " + row.status, "parent": world.parent, "force": true}
			if row.status == "backlog" {
				input["advances"] = []string{priority}
			}
			issue := apitest.CreatedIssue(t, "file a child", w.as(t, apitest.SightControl, http.MethodPost, "/api/v1/issues", input)).Key
			world.patched(t, issue, map[string]any{"status": row.status})
			world.holders[issue] = row.holder
		}
		for issue, holder := range world.holders {
			if holder != "" {
				w.claimedBy(t, issue, holder)
			} else if response := w.as(t, apitest.SightControl, http.MethodPost, "/api/v1/issues/"+issue+"/claim", map[string]any{}); response.Code != http.StatusOK {
				t.Fatalf("a person claims %s: %d %s", issue, response.Code, response.Body)
			}
		}
		if whilePublic != nil {
			whilePublic(world)
		}
	})
	return world
}

// shownTo is what login reads of an issue's holder where a public deployment reads openly.
func (w *claimWorld) shownTo(login string, openly heldRead) heldRead {
	shown, holder := openly, w.holders[openly.Key]
	if login == apitest.SightControl || holder == "" {
		return shown
	}
	if holder == seenAgent {
		shown.Claim.Actor.Origin = nil
		return shown
	}
	shown.Claim.Actor = hiddenHolder
	if state := openly.State; state.HolderState != nil {
		shown.State = model.IssueClaimLiveness{HolderState: new(model.ClaimHolderUnknown)}
		if state.TakeableAt != nil && !state.TakeableAt.After(time.Now()) {
			shown.State = model.IssueClaimLiveness{HolderState: new("gone"), TakeableAt: state.TakeableAt}
		}
	}
	return shown
}

func (w *claimWorld) requireHolders(t *testing.T, what, login string, read, openly []heldRead) {
	t.Helper()
	want := make([]heldRead, len(openly))
	for index := range openly {
		want[index] = w.shownTo(login, openly[index])
	}
	for _, list := range [][]heldRead{read, want} {
		for index := range list {
			if state := &list[index].State; state.HolderState != nil && *state.HolderState == "gone" {
				if state.TakeableAt == nil || state.TakeableAt.After(time.Now()) {
					t.Errorf("%s as %s: %s is held by an agent that is gone and can be taken at %v, want by now", what, login, list[index].Key, state.TakeableAt)
				}
				state.TakeableAt = nil
			}
		}
		slices.SortStableFunc(list, func(a, b heldRead) int { return strings.Compare(a.Key, b.Key) })
	}
	if got, expected := heldText(t, read), heldText(t, want); got != expected {
		t.Errorf("%s as %s reads the holders\n%s\nwant\n%s", what, login, got, expected)
	}
}

func heldText(t *testing.T, held []heldRead) string {
	t.Helper()
	encoded, err := json.MarshalIndent(held, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func (w *claimWorld) claimPaths() map[string]string {
	issue, project := "/issues/"+w.parent, "?project="+apitest.SightSeen
	return map[string]string{
		"an issue of version 1":            "/api/v1" + issue,
		"an issue of version 2":            "/api/v2" + issue + "?include=children,reach",
		"the streamed list":                "/api/v1/issues" + project,
		"a page of the list of version 1":  "/api/v1/issues" + project + "&limit=50",
		"the list of version 2":            "/api/v2/issues" + project,
		"the list of a project":            "/api/v2/projects/" + apitest.SightSeen + "/issues",
		"the list of what changed":         "/api/v2/issues" + project + "&changed_after=0",
		"the priorities of version 1":      "/api/v1/priorities",
		"the priorities of version 2":      "/api/v2/priorities?include=fault_issues",
		"the map of an issue in version 1": "/api/v1" + issue + "/map",
		"the map of an issue in version 2": "/api/v2" + issue + "/map",
	}
}

func TestAnIssuesHolderIsNamedOnlyToWhoMaySeeIt(t *testing.T) {
	t.Parallel()
	seenAt := func(ago time.Duration) int64 { return time.Now().Add(-ago).UnixMilli() }
	for state, liveness := range map[string]map[string]any{
		"live":                    {"state": "live", "last_seen": seenAt(time.Minute)},
		"unresponsive":            {"state": "unresponsive", "last_seen": seenAt(time.Minute)},
		"unresponsive for longer": {"state": "unresponsive", "last_seen": seenAt(2 * contracts.IssueClaimUnresponsiveGrace)},
		"gone":                    {"state": "gone", "last_seen": seenAt(time.Hour)},
	} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			openly := map[string][]heldRead{}
			w := newClaimWorld(t, liveness, func(w *claimWorld) {
				for name, path := range w.claimPaths() {
					var response *httptest.ResponseRecorder
					sights, _ := w.questionsOf(func() { response = w.as(t, apitest.SightOutsider, http.MethodGet, path, nil) })
					held := heldIn(t, response)
					holders := map[string]bool{}
					for _, read := range held {
						holders[w.holders[read.Key]] = true
					}
					if openly[name] = held; !holders[secretAgent] || !holders[seenAgent] {
						t.Fatalf("%s of a public deployment holds the claims %s, want one of each agent", name, heldText(t, held))
					}
					if sights != 0 {
						t.Errorf("%s of a public deployment asks %d times what its reader may be told of agents, want no question", name, sights)
					}
				}
			})
			for name, path := range w.claimPaths() {
				for _, login := range []string{apitest.SightControl, apitest.SightOutsider, apitest.SightRestricted} {
					if login == apitest.SightRestricted && (strings.HasPrefix(name, "the priorities") || strings.HasPrefix(path, "/api/v1/issues?")) {
						if response := w.as(t, login, http.MethodGet, path, nil); response.Code != http.StatusForbidden {
							t.Errorf("%s as %s: %d, want 403 for a limited member", name, login, response.Code)
						}
						continue
					}
					var response *httptest.ResponseRecorder
					sights, _ := w.questionsOf(func() { response = w.as(t, login, http.MethodGet, path, nil) })
					w.requireHolders(t, name, login, heldIn(t, response), openly[name])
					if login != apitest.SightControl {
						requireNamesNone(t, name+" as "+login, response.Body.String(), secretAgent, secretTitle, strings.Fields(secretTitle)[0])
					}
					if sights != 1 {
						t.Errorf("%s as %s asks %d times what its reader may be told of agents, want once for the answer", name, login, sights)
					}
				}
			}
		})
	}
}

func TestAnAnswerJudgesItsHoldersByTheNewestAccessThatItsRequestRead(t *testing.T) {
	t.Parallel()
	hook := &apitest.AfterTheViewerRead{}
	w := newTracedAgentWorld(t, hook, func(w *agentWorld) {
		w.claimedBy(t, w.Seen.Issue, secretAgent)
		testserver.SeededID(t, w.Rig, "ask", "/api/v1/issues/"+w.Seen.Issue+"/asks", map[string]any{"question": "Which way?", "asked_of": apitest.SightControl})
	})
	hook.Act = func() {
		apitest.AccessWrite(t, w.Rig.Database, "take "+apitest.SightHidden+" from the reader", func(tx pgx.Tx) error {
			_, _, err := access.RemovePrincipal(context.Background(), tx, w.Rig.Deps.Events, apitest.SightHidden, access.PrincipalPerson, apitest.SightControl, model.Actor{Kind: "user", ID: "alice"})
			return err
		})
	}
	for _, path := range []string{
		"/api/v2/issues/" + w.Seen.Issue + "?include=reach,legion", "/api/v2/issues?include=steps&project=" + apitest.SightSeen,
		"/api/v2/asks?include=thread", "/api/v2/me/inbox",
	} {
		testserver.SeedMember(t, w.Rig.Database, w.Rig.Deps, apitest.SightControl, "full", apitest.SightHidden)
		if told := w.read(t, apitest.SightControl, path); !strings.Contains(told, secretAgent) {
			t.Fatalf("GET %s as who sees the agent: %s, want the agent that claimed the issue", path, told)
		}
		hook.Ran.Store(false)
		hook.Armed.Store(true)
		told := w.read(t, apitest.SightControl, path)
		if !hook.Ran.Load() {
			t.Fatalf("GET %s read no access of its caller, so none ended", path)
		}
		requireNamesNone(t, "GET "+path+" whose caller lost the agent's project after the first read of its access", told, secretAgent, secretTitle)
	}
}

func (w *claimWorld) claimOf(t *testing.T, issue, holder string) {
	t.Helper()
	apitest.SeedExec(t, w.Rig.Database, "the claim on "+issue, `update issues set claimed_at = now(), claimed_by = $2::text::jsonb where key = $1`, issue, holder)
}

func TestTheActOfAPersonsClaimNamesItsAgentOnlyToWhoMaySeeIt(t *testing.T) {
	t.Parallel()
	w := newClaimWorld(t, nil, nil)
	for _, agent := range []string{secretAgent, seenAgent} {
		w.claimOf(t, w.parent, `{"kind":"user","id":"`+apitest.SightControl+`","proven":true,"origin":{"session_title":"`+agentTitles[agent]+`"},"act":{"session":"`+agent+`","session_proven":true}}`)
		for _, version := range []string{"v1", "v2"} {
			path := "/api/" + version + "/issues/" + w.parent
			held := func(login string) model.Actor {
				return heldIn(t, w.as(t, login, http.MethodGet, path, nil))[0].Claim.Actor
			}
			whole := held(apitest.SightControl)
			if whole.Act == nil || whole.Act.Session != agent || whole.Origin == nil {
				t.Fatalf("GET %s as who sees the agent: %+v, want the person's claim with its agent and place", path, whole)
			}
			want, act := whole, *whole.Act
			want.Origin, want.Act = nil, &act
			if agent == secretAgent {
				act.Session, act.SessionProven = "dispatch", false
			}
			if shown := held(apitest.SightOutsider); !reflect.DeepEqual(shown, want) {
				t.Errorf("GET %s as an outsider: %+v by %+v, want %+v by %+v", path, shown, shown.Act, want, want.Act)
			}
		}
	}
}

func TestAWriteAnswersWithTheHolderThatItsCallerMaySee(t *testing.T) {
	t.Parallel()
	w := newClaimWorld(t, nil, nil)
	parent := apitest.CreatedIssue(t, "file a parent", w.as(t, apitest.SightControl, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": apitest.SightSeen, "title": "Work with children", "force": true})).Key
	for _, holder := range []string{secretAgent, seenAgent} {
		issue := apitest.CreatedIssue(t, "file a child", w.as(t, apitest.SightControl, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": apitest.SightSeen, "title": "A part of the work", "parent": parent, "force": true})).Key
		w.claimedBy(t, issue, holder)
		w.holders[issue] = holder
	}
	w.claimedBy(t, parent, secretAgent)
	w.holders[parent] = secretAgent
	status := "backlog"
	next := func() string {
		if status == "backlog" {
			status = "in_progress"
		} else {
			status = "backlog"
		}
		return status
	}
	writes := map[string]func(login, key string) *httptest.ResponseRecorder{
		"a change of version 1": func(login, key string) *httptest.ResponseRecorder {
			return apitest.KeyedRequest(t, w.Rig.Handler, http.MethodPatch, "/api/v1/issues/"+parent, map[string]any{"title": "Retitled " + key}, login, key)
		},
		"a change of version 2": func(login, key string) *httptest.ResponseRecorder {
			return apitest.KeyedRequest(t, w.Rig.Handler, http.MethodPatch, "/api/v2/issues/"+parent, map[string]any{"title": "Retitled again " + key}, login, key)
		},
		"a change of status with the children": func(login, key string) *httptest.ResponseRecorder {
			return apitest.KeyedRequest(t, w.Rig.Handler, http.MethodPost, "/api/v1/issues/"+parent+"/status-change",
				map[string]any{"status": next(), "include_children": true}, login, key)
		},
		"a change of status with the children in version 2": func(login, key string) *httptest.ResponseRecorder {
			return apitest.KeyedRequest(t, w.Rig.Handler, http.MethodPatch, "/api/v2/issues/"+parent,
				map[string]any{"status": next(), "include_children": true}, login, key)
		},
	}
	for name, write := range writes {
		var openly []heldRead
		for _, login := range []string{apitest.SightControl, apitest.SightOutsider, apitest.SightRestricted} {
			response := write(login, uuid.NewString())
			held := heldIn(t, response)
			if login == apitest.SightControl {
				if openly = held; len(held) == 0 || held[0].Claim.Actor.Origin == nil {
					t.Fatalf("%s as who sees the agents: %s, want the holders with their places", name, response.Body)
				}
				if strings.Contains(name, "children") && len(held) < 3 {
					t.Fatalf("%s as who sees the agents: %s, want the claims of the parent and of both children", name, response.Body)
				}
				continue
			}
			requireNamesNoSecret(t, name+" as "+login, response.Body.String())
			w.requireHolders(t, name, login, held, openly)
		}
	}
}

func TestAClaimAnswersItsHolderWithItself(t *testing.T) {
	t.Parallel()
	w := newClaimWorld(t, nil, nil)
	free := apitest.CreatedIssue(t, "file a free issue", w.as(t, apitest.SightControl, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": apitest.SightSeen, "title": "Free work", "force": true})).Key
	caller := testserver.NewBrokerCaller(t)
	token := apitest.LiveNamedToken(caller.Jkt)
	token.Projects = []string{apitest.SightSeen}
	w.Rig.Broker.Says("agent-of-SEEN", token)
	path := "/api/v1/issues/" + free + "/claim"
	claimed := w.Rig.Serve(caller.Presenting(t, http.MethodPost, path, "agent-of-SEEN", map[string]any{}))
	if held := heldIn(t, claimed); len(held) != 1 || held[0].Claim.Actor.Kind != "session" || held[0].Claim.Actor.ID != apitest.BrokerTestSession {
		t.Errorf("an agent of SEEN that claims an issue reads %s, want itself as the holder", claimed.Body)
	}
	forced := w.as(t, apitest.SightOutsider, http.MethodPost, "/api/v1/issues/"+w.parent+"/claim", map[string]any{"force": true})
	requireNamesNoSecret(t, "a claim that a person forces", forced.Body.String())
	if held := heldIn(t, forced); len(held) != 1 || held[0].Claim.Actor.Kind != "user" || held[0].Claim.Actor.ID != apitest.SightOutsider {
		t.Errorf("a person that forces a claim reads %s, want that person as the holder", forced.Body)
	}
}

func TestARepeatedWriteNamesTheHolderThatItsCallerNowSees(t *testing.T) {
	t.Parallel()
	w := newClaimWorld(t, nil, nil)
	var issue string
	for held, holder := range w.holders {
		if holder == seenAgent {
			issue = held
		}
	}
	for name, write := range map[string]func(key string) *httptest.ResponseRecorder{
		"a change of version 1": func(key string) *httptest.ResponseRecorder {
			return apitest.KeyedRequest(t, w.Rig.Handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"title": "Kept"}, apitest.SightOutsider, key)
		},
		"a change of version 2": func(key string) *httptest.ResponseRecorder {
			return apitest.KeyedRequest(t, w.Rig.Handler, http.MethodPatch, "/api/v2/issues/"+issue, map[string]any{"title": "Kept too"}, apitest.SightOutsider, key)
		},
		"a change of status": func(key string) *httptest.ResponseRecorder {
			return apitest.KeyedRequest(t, w.Rig.Handler, http.MethodPost, "/api/v1/issues/"+issue+"/status-change", map[string]any{"status": "testing", "include_children": true}, apitest.SightOutsider, key)
		},
	} {
		key := uuid.NewString()
		if first := write(key); !strings.Contains(first.Body.String(), seenAgent) {
			t.Fatalf("%s: %d %s, want the holder that its caller sees", name, first.Code, first.Body)
		}
		if again := write(key); !apitest.Replayed(again) || !strings.Contains(again.Body.String(), seenAgent) {
			t.Fatalf("%s, sent again: %v %s, want the kept answer with the holder", name, again.Header(), again.Body)
		}
		apitest.SeedExec(t, w.Rig.Database, "put the holder in HIDDEN too", `insert into session_projects (session_id, project_key) values ($1, $2)`, seenAgent, apitest.SightHidden)
		again := write(key)
		if held := heldIn(t, again); !apitest.Replayed(again) || strings.Contains(again.Body.String(), seenAgent) || len(held) == 0 || held[0].Claim.Actor != hiddenHolder {
			t.Errorf("%s, sent again once its holder is hidden: %v %s, want the kept answer without the holder", name, again.Header(), again.Body)
		}
		apitest.SeedExec(t, w.Rig.Database, "take the holder out of HIDDEN", `delete from session_projects where session_id = $1 and project_key = $2`, seenAgent, apitest.SightHidden)
	}
}

func TestTheCommandBarNamesAnIssuesHolderOnlyToWhoMaySeeIt(t *testing.T) {
	t.Parallel()
	w := newClaimWorld(t, nil, nil)
	owned := func(owner string) string {
		return `{"kind":"session","id":"` + unplaced + `","owner":"` + owner + `","proven":true}`
	}
	ctx, pool := t.Context(), w.Rig.Database.Pool
	for _, row := range []struct {
		name, holder, login, want string
	}{
		{"an agent of HIDDEN, as who sees it", `{"kind":"session","id":"` + secretAgent + `"}`, apitest.SightControl, "session " + secretAgent},
		{"an agent of HIDDEN, as an outsider", `{"kind":"session","id":"` + secretAgent + `"}`, apitest.SightOutsider, "system dispatch"},
		{"an agent of SEEN, as an outsider", `{"kind":"session","id":"` + seenAgent + `"}`, apitest.SightOutsider, "session " + seenAgent},
		{"an agent of nobody else, as its person", owned(apitest.SightOutsider), apitest.SightOutsider, "session " + unplaced},
		{"an agent of somebody else, as an outsider", owned(apitest.SightControl), apitest.SightOutsider, "system dispatch"},
		{"a person, as an outsider", `{"kind":"user","id":"` + apitest.SightControl + `"}`, apitest.SightOutsider, "user " + apitest.SightControl},
	} {
		w.claimOf(t, w.parent, row.holder)
		actor := model.Actor{Kind: "user", ID: row.login, Credential: core.PersonCredentialForTest, Proven: true}
		viewer, err := api.ServerViewerOfForTest(w.Rig.Served, ctx, actor)
		if err != nil {
			t.Fatal(err)
		}
		hit := going.Hit{Kind: "issue", ID: w.parent}
		texts, _, err := api.GoingItemTextForTest(ctx, pool, viewer, []going.Hit{hit}, 600)
		if err != nil {
			t.Fatal(err)
		}
		if fields := texts[hit.Key()].Fields; !strings.Contains(fields, row.want) || !strings.HasPrefix(row.want, "session") && strings.Contains(fields, "session-of-") {
			t.Errorf("the text of an issue held by %s: %q, want the holder %s", row.name, fields, row.want)
		}

		reader, err := api.ServerGoingPlanReaderForTest(w.Rig.Served, ctx, pool, actor)
		if err != nil {
			t.Fatal(err)
		}
		plan := goingplan.Plan{Number: 1}
		for index, change := range []agentwire.PlanChange{
			apitest.E4Rename(t, w.parent, "Another title"),
			{Tool: "dispatch_claim", Arguments: json.RawMessage(`{"issue":"` + w.parent + `"}`)},
		} {
			observed, err := reader.Observe(ctx, change)
			if err != nil {
				t.Fatalf("observe %s on an issue held by %s: %v", change.Tool, row.name, err)
			}
			plan.Rows = append(plan.Rows, goingplan.Row{Number: index, Tool: change.Tool, Arguments: change.Arguments, Observation: observed})
		}
		holderOf := func(holder *goingplan.Holder) string {
			if holder == nil {
				return "nobody"
			}
			return holder.Kind + " " + holder.ID
		}
		requirePlan := func(when string) {
			t.Helper()
			var before *goingplan.Holder
			if err := json.Unmarshal(plan.Rows[1].Before, &before); err != nil {
				t.Fatal(err)
			}
			for what, holder := range map[string]*goingplan.Holder{"a change": plan.Rows[0].Claim, "a claim": plan.Rows[1].Claim, "the state before a claim": before} {
				if got := holderOf(holder); got != row.want {
					t.Errorf("a plan %s shows %s on an issue held by %s with the holder %s, want %s", when, what, row.name, got, row.want)
				}
			}
		}
		requirePlan("as it is proposed")
		stored, _ := json.Marshal(plan.Rows)
		if err := reader.ReleaseForAPI(ctx, &plan); err != nil {
			t.Fatal(err)
		}
		requirePlan("as it is read again")
		if released, _ := json.Marshal(plan.Rows); !bytes.Equal(released, stored) {
			t.Errorf("a plan about an issue held by %s changes between its proposal and its reading from %s to %s", row.name, stored, released)
		}

		holder := &goingplan.Holder{}
		if err := json.Unmarshal([]byte(row.holder), holder); err != nil {
			t.Fatal(err)
		}
		encoded, _ := json.Marshal(holder)
		plan.Rows[0].Claim, plan.Rows[1].Claim, plan.Rows[1].Before = holder, holder, encoded
		if err := reader.ReleaseForAPI(ctx, &plan); err != nil {
			t.Fatal(err)
		}
		requirePlan("that was kept with the whole holder")
	}
}
