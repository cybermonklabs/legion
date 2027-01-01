//go:build testhooks

package inbox_test

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiinbox "github.com/sjawhar/envoy/internal/dispatch/api/inbox"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type inboxCountsCase struct {
	Name         string                            `json:"name"`
	Viewer       string                            `json:"viewer"`
	Now          time.Time                         `json:"now"`
	Project      string                            `json:"project"`
	Asks         []inboxCountsTableAsk             `json:"asks"`
	WaitingCount int                               `json:"waiting_count"`
	Sessions     []apiinbox.SessionAskCountForTest `json:"sessions"`
}

type inboxCountsTableAsk struct {
	core.InboxCountRowForTest
	Document *displaymodel.InboxDocument `json:"document"`
}

func (ask inboxCountsTableAsk) Project() string {
	if ask.IssueKey != nil {
		project, _, _ := strings.Cut(*ask.IssueKey, "-")
		return project
	}
	if ask.Document != nil {
		return ask.Document.Project
	}
	return ""
}

// TestTheInboxCountRulesMatchTheSharedTable checks both count rules against the cases the browser
// also reads, including project filtering and the order of each session's issue keys.
func TestTheInboxCountRulesMatchTheSharedTable(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../testdata/inbox-counts.json")
	if err != nil {
		t.Fatalf("read the table: %v", err)
	}
	var cases []inboxCountsCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatalf("parse the table: %v", err)
	}
	if len(cases) == 0 {
		t.Fatal("UNKNOWN: the shared table of inbox counts holds no case")
	}
	for _, row := range cases {
		var asks []core.InboxCountRowForTest
		for _, ask := range row.Asks {
			if row.Project == "" || ask.Project() == row.Project {
				asks = append(asks, ask.InboxCountRowForTest)
			}
		}
		if got := apiinbox.AsksWaitingOnForTest(asks, row.Viewer, row.Now); got != row.WaitingCount {
			t.Errorf("%s: asksWaitingOn = %d, want %d", row.Name, got, row.WaitingCount)
		}
		got, err := json.Marshal(apiinbox.SessionAskCountsForTest(asks, row.Viewer, row.Now))
		if err != nil {
			t.Fatalf("%s: encode the sessions: %v", row.Name, err)
		}
		want, err := json.Marshal(row.Sessions)
		if err != nil {
			t.Fatalf("%s: encode the table's sessions: %v", row.Name, err)
		}
		if string(got) != string(want) {
			t.Errorf("%s: sessionAskCounts = %s, want %s", row.Name, got, want)
		}
	}
}

const (
	countsPublicProject  = "TALLY"
	countsPrivateProject = "HUSH"
)

func makeInboxFixtureProjectPrivate(t *testing.T, database *store.Store, deps core.Deps) {
	t.Helper()
	by := model.Actor{Kind: "user", ID: "alice"}
	apitest.AccessWrite(t, database, "make "+countsPrivateProject+" private", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(t.Context(), tx, deps.Events, countsPrivateProject, by.ID, by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, deps.Events, countsPrivateProject, model.ProjectPrivate, by)
		return err
	})
}

// TestTheCountReadsAgreeWithTheInbox checks that count reads agree with the Inbox for two people
// across public and private projects.
//
// Project access is set directly because no route writes a project's owner or visibility.
// Alice owns the private project; Bob is neither its owner nor a member.
//
// For alice and for bob: the waiting count's body is the bytes `{"count":N}` and a newline, N
// asksWaitingOn over their Inbox's rows; each project's count, at /api/v1 and at /api/v2, answers
// the status their read of that project's issues (GET /api/v2/projects/{key}/issues) answers, which
// for bob's read of the private project is 404, and where that is 200, the same bytes with N
// asksWaitingOn over their Inbox's rows of that project; the per-session read answers
// sessionAskCounts over their Inbox's rows; and the unread count of
// GET /api/v2/me/threads at limit 1, the read the Inbox number adds, is the total its whole read
// answers. The answered ask, the closed issue's ask and the dismissed thread are in no answer: no
// Inbox row, no session entry or issue key, and no thread of the replies.
func TestTheCountReadsAgreeWithTheInbox(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.CreateTestProject(t, handler, countsPublicProject, countsPrivateProject)
	bobsIssue := apitest.RequireCreatedIssue(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": countsPrivateProject, "title": "Bob's key rotation", "assignee": "bob"}, "bob")).Key
	nobodysIssue := apitest.RequireCreatedIssue(t, apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": countsPrivateProject, "title": "The vault's audit", "actor": apitest.SessionActor()}, "agent-token")).Key
	alicesIssue := apitest.RequireCreatedIssue(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": countsPublicProject, "title": "Alice's release"}, "alice")).Key
	closingIssue := apitest.RequireCreatedIssue(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": countsPublicProject, "title": "Alice's finished release"}, "alice")).Key
	const (
		asker         = "session-counts-asker"
		closedAsker   = "session-counts-closed"
		documentAsker = "session-counts-document"
		answeredAsker = "session-counts-answered"
		privateAsker  = "session-counts-private"
	)
	send := func(name, method, target string, body any, login string, want int) {
		t.Helper()
		if response := apitest.DispatchRequest(t, handler, method, target, body, login); response.Code != want {
			t.Fatalf("%s: status=%d body=%s, want %d", name, response.Code, response.Body.String(), want)
		}
	}

	testserver.OpenAskAs(t, handler, alicesIssue, asker, "Which way first?")
	handed := testserver.OpenAskAs(t, handler, alicesIssue, asker, "Who signs it off?")
	send("hand an ask to bob", http.MethodPatch, "/api/v2/asks/"+handed, map[string]any{"asked_of": "bob"}, "alice", http.StatusOK)
	agentTurn := testserver.OpenAskAs(t, handler, alicesIssue, asker, "Shall I go on?")
	if reply := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+alicesIssue+"/comments", map[string]any{
		"body": "Still working on it.", "ask_id": agentTurn, "turn": "agent", "actor": map[string]any{"kind": "session", "id": asker},
	}); reply.Code != http.StatusCreated {
		t.Fatalf("reply to the ask with turn agent: status=%d body=%s", reply.Code, reply.Body.String())
	}
	snoozed := testserver.OpenAskAs(t, handler, alicesIssue, asker, "Which day?")
	send("snooze an ask for an hour", http.MethodPatch, "/api/v2/me/marks/ask/"+snoozed,
		map[string]any{"snoozed_until": time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)}, "alice", http.StatusOK)
	closed := testserver.OpenAskAs(t, handler, closingIssue, closedAsker, "Is it out?")
	apitest.CloseIssue(t, handler, closingIssue)
	document := testserver.CreateProjectDocument(t, handler, countsPublicProject, "Runbook", "# Runbook\n\nStep one.\n")
	if asked := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+document.ID+"/asks", map[string]any{
		"question": "Does step one still hold?", "actor": map[string]any{"kind": "session", "id": documentAsker},
	}); asked.Code != http.StatusCreated {
		t.Fatalf("ask on the project document: status=%d body=%s", asked.Code, asked.Body.String())
	}
	answered := testserver.OpenAskAs(t, handler, alicesIssue, answeredAsker, "Ship it?")
	apitest.AnswerAskV2(t, handler, answered, "alice", map[string]any{"selected": []string{"Yes"}})
	send("an ask bob writes", http.MethodPost, "/api/v2/issues/"+alicesIssue+"/asks", map[string]any{"question": "Can I take the notes?"}, "bob", http.StatusCreated)
	dismissed := apitest.SeedUnreadThread(t, handler, "/api/v1/issues/"+alicesIssue+"/comments", "Are the release notes current?")
	if !slices.Contains(apitest.UnreadThreadsV2(t, handler, "alice"), dismissed) {
		t.Fatalf("UNKNOWN: alice's unread threads do not hold %s before she dismisses it, so its dismissal proves nothing", dismissed)
	}
	if count := testserver.DismissV2(t, handler, database, "alice", apitest.ThreadV2(dismissed)); count != 1 {
		t.Fatalf("alice's dismissal of %s changed %d threads, want 1", dismissed, count)
	}
	bobsPrivateAsk := testserver.OpenAskAs(t, handler, bobsIssue, privateAsker, "Which key goes first?")
	alicesPrivateAsk := testserver.OpenAskAs(t, handler, nobodysIssue, privateAsker, "Which vault first?")
	privateDocument := testserver.CreateProjectDocument(t, handler, countsPrivateProject, "Vault handbook", "# Vault handbook\n")
	asked := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+privateDocument.ID+"/asks", map[string]any{
		"question": "Does the handbook still apply?", "actor": map[string]any{"kind": "session", "id": privateAsker},
	})
	if asked.Code != http.StatusCreated {
		t.Fatalf("ask on the private project's document: status=%d body=%s", asked.Code, asked.Body.String())
	}
	privateAskIDs := []string{bobsPrivateAsk, alicesPrivateAsk, apitest.DecodeBody[model.Ask](t, asked).ID}
	testserver.AwaitSettledDocuments(t, database)

	makeInboxFixtureProjectPrivate(t, database, deps)

	seeded := map[string]map[string]int{
		"alice": {"": 5, countsPublicProject: 3, countsPrivateProject: 2},
		"bob":   {"": 1, countsPublicProject: 1, countsPrivateProject: 0},
	}

	leftOut := map[string]string{answered: "the answered ask", closed: "the closed issue's ask", dismissed: "the dismissed thread"}
	for _, login := range []string{"alice", "bob"} {
		t.Run(login, func(t *testing.T) {
			read := func(target string) []byte {
				t.Helper()
				response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, login)
				if response.Code != http.StatusOK {
					t.Fatalf("GET %s as %s: status=%d body=%s", target, login, response.Code, response.Body.String())
				}
				return response.Body.Bytes()
			}
			var wantIDs []string
			if login == "alice" {
				wantIDs = slices.Clone(privateAskIDs)
				slices.Sort(wantIDs)
			}
			for _, query := range []string{"?agent=" + privateAsker, "?project=" + countsPrivateProject} {
				privateAsks := readAsksV2(t, handler, login, query)
				var ids []string
				for _, item := range privateAsks.Items {
					ids = append(ids, item.ID)
				}
				slices.Sort(ids)
				if !slices.Equal(ids, wantIDs) || privateAsks.Total != len(wantIDs) || privateAsks.WaitingOnHuman != len(wantIDs) {
					t.Errorf("GET /api/v2/asks%s as %s lists %v, counts %d total and %d on a human; want %v and %d for both counts",
						query, login, ids, privateAsks.Total, privateAsks.WaitingOnHuman, wantIDs, len(wantIDs))
				}
			}

			inboxOf := func(target string) []core.InboxCountRowForTest {
				t.Helper()
				type inboxRow struct {
					core.InboxCountRowForTest
					ID string `json:"id"`
				}
				var decoded []inboxRow
				if err := json.Unmarshal(read(target), &decoded); err != nil {
					t.Fatalf("decode GET %s as %s: %v", target, login, err)
				}
				if target == "/api/v1/inbox" {
					for _, id := range privateAskIDs {
						listed := slices.ContainsFunc(decoded, func(row inboxRow) bool { return row.ID == id })
						if listed != (login == "alice") {
							t.Errorf("GET %s as %s lists private ask %s: %t, want %t", target, login, id, listed, login == "alice")
						}
					}
				}
				rows := make([]core.InboxCountRowForTest, len(decoded))
				for index, row := range decoded {
					if what, out := leftOut[row.ID]; out {
						t.Errorf("GET %s as %s lists %s %s", target, login, what, row.ID)
					}
					rows[index] = row.InboxCountRowForTest
				}
				return rows
			}
			holdCount := func(target string, body []byte, rows []core.InboxCountRowForTest, scope string, now time.Time) {
				t.Helper()
				want := apiinbox.AsksWaitingOnForTest(rows, login, now)
				if answer := fmt.Sprintf("{\"count\":%d}\n", want); string(body) != answer {
					t.Errorf("GET %s as %s answered %q, want %q: asksWaitingOn over the rows the Inbox lists %s", target, login, body, answer, login)
				}
				if pinned, held := seeded[login][scope]; held && want != pinned {
					t.Errorf("GET %s as %s answered %s; the Inbox counts %d, want both %d", target, login, body, want, pinned)
				}
			}

			inbox := inboxOf("/api/v1/inbox")
			waitingCount := read("/api/v2/me/asks/waiting-count")
			var bySession apiinbox.SessionAskCountsReadForTest
			if err := json.Unmarshal(read("/api/v2/me/asks/by-session"), &bySession); err != nil {
				t.Fatalf("decode the per-session read as %s: %v", login, err)
			}
			var unread, replies apitest.MyThreadsV2
			if err := json.Unmarshal(read("/api/v2/me/threads?kind=reply,agent&limit=1"), &unread); err != nil {
				t.Fatalf("decode the unread count as %s: %v", login, err)
			}
			if err := json.Unmarshal(read("/api/v2/me/threads?kind=reply,agent"), &replies); err != nil {
				t.Fatalf("decode the unread threads as %s: %v", login, err)
			}
			now := time.Now()

			holdCount("/api/v2/me/asks/waiting-count", waitingCount, inbox, "", now)
			got, err := json.Marshal(bySession.Sessions)
			if err != nil {
				t.Fatalf("encode the per-session read: %v", err)
			}
			want, err := json.Marshal(apiinbox.SessionAskCountsForTest(inbox, login, now))
			if err != nil {
				t.Fatalf("encode sessionAskCounts: %v", err)
			}
			if string(got) != string(want) {
				t.Errorf("GET /api/v2/me/asks/by-session as %s answered %s, want %s: sessionAskCounts over the rows the Inbox lists %s",
					login, got, want, login)
			}
			hasPrivateSession := slices.ContainsFunc(bySession.Sessions, func(entry apiinbox.SessionAskCountForTest) bool {
				return entry.SessionID == privateAsker
			})
			if hasPrivateSession != (login == "alice") {
				t.Errorf("GET /api/v2/me/asks/by-session as %s lists the private project's session: %t, want %t", login, hasPrivateSession, login == "alice")
			}
			for _, entry := range bySession.Sessions {
				if entry.SessionID == answeredAsker || entry.SessionID == closedAsker {
					t.Errorf("GET /api/v2/me/asks/by-session as %s holds an entry for %s, which wrote no ask the Inbox lists", login, entry.SessionID)
				}
				if slices.Contains(entry.IssueKeys, closingIssue) {
					t.Errorf("GET /api/v2/me/asks/by-session as %s names the closed issue %s for %s", login, closingIssue, entry.SessionID)
				}
			}
			if counted, whole := apitest.ThreadsTotalV2(t, unread), len(replies.Items); counted != whole || apitest.ThreadsTotalV2(t, replies) != whole {
				t.Errorf("GET /api/v2/me/threads?kind=reply,agent&limit=1 as %s counts %d unread threads, want the %d its whole read answers",
					login, counted, whole)
			}
			for _, row := range replies.Items {
				if what, out := leftOut[row.ThreadID]; out {
					t.Errorf("GET /api/v2/me/threads?kind=reply,agent as %s lists %s %s", login, what, row.ThreadID)
				}
			}

			for _, project := range []string{countsPublicProject, countsPrivateProject} {
				issues := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/"+project+"/issues", nil, login)
				var rows []core.InboxCountRowForTest
				if issues.Code == http.StatusOK {
					rows = inboxOf("/api/v1/inbox?project=" + project)
					if project == countsPrivateProject {
						t.Logf("%s's /api/v1/inbox lists %d asks of the private project %s, of which %d wait on %s",
							login, len(rows), project, apiinbox.AsksWaitingOnForTest(rows, login, now), login)
					}
				}
				for _, version := range []string{"v1", "v2"} {
					target := "/api/" + version + "/projects/" + project + "/asks/waiting-count"
					count := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, login)
					if count.Code != issues.Code {
						t.Errorf("GET %s as %s answered %d %s, want the %d GET /api/v2/projects/%s/issues answers %s",
							target, login, count.Code, count.Body.String(), issues.Code, project, login)
						continue
					}
					if login == "bob" && project == countsPrivateProject && count.Code != http.StatusNotFound {
						t.Errorf("GET %s as bob, who may not see %s, answered %d %s, want 404", target, project, count.Code, count.Body.String())
						continue
					}
					if issues.Code != http.StatusOK {
						if got, want := apitest.ResponseCode(t, count), apitest.ResponseCode(t, issues); got != want {
							t.Errorf("GET %s as %s refused %s, want the %s its read of the project's issues refuses", target, login, got, want)
						}
						t.Logf("%s's reads of GET %s and of %s's issues both answer %d", login, target, project, issues.Code)
						continue
					}
					holdCount(target, count.Body.Bytes(), rows, project, now)
				}
			}
		})
	}
}

// One rule says who may see an ask, so no list, count or recipient tells of an ask that its own
// route refuses to open. No route writes an ask on a file of an agent's conversation, so the test
// stores one. Everybody may open it until a project is private. From then on the readers of the
// agent's conversation are those who see the project that it worked in.
func TestNoListTellsOfAnAskThatItsOwnRouteRefuses(t *testing.T) {
	t.Parallel()
	handler, database, deps, server := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	apitest.CreateTestProject(t, handler, countsPrivateProject)
	const session = "session-counts-conversation"
	issue := apitest.RequireCreatedIssue(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": countsPrivateProject, "title": "Private rollout", "assignee": "bob"}, "bob")).Key
	privateAsk := testserver.OpenAskAs(t, handler, issue, session, "Which release is ready?")
	var askID string
	if err := database.Pool.QueryRow(t.Context(), `
		with file as (
			insert into artifacts (session_id, slug, name, kind, created_by, last_seq)
			values ($1, 'plan', 'plan.md', 'doc', jsonb_build_object('kind', 'session', 'id', $1::text), 1)
			returning id, created_by
		), opened as (
			insert into asks (artifact_id, author, question, asked_of)
			select id, created_by, 'Which date should I use?', $2 from file
			returning id, artifact_id, author, question, asked_of, state, created_at
		)
		insert into events (artifact_id, seq, type, actor, payload, notify, created_at)
		select artifact_id, 1, 'ask.opened', author, to_jsonb(opened), false, created_at
		from opened returning payload->>'id'`, session, "bob").Scan(&askID); err != nil {
		t.Fatalf("store the conversation ask: %v", err)
	}
	contract := testserver.NewTourContract(t)

	type seen struct {
		login     string
		opens     int
		ids       []string
		issueKeys []string
		waiting   int
	}
	check := func(when string, recipients []string, readers ...seen) {
		t.Helper()
		told := []string{}
		if err := api.ServerAddRecordedWriteRecipientsForTest(server, t.Context(), model.Event{
			Type: "ask.opened", Payload: model.AskEventPayload{Ask: model.Ask{ID: askID}},
		}, func(recipient model.WriteRecipient) {
			told = append(told, recipient.Kind+" "+recipient.ID+" "+recipient.State)
		}); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(told, recipients) {
			t.Errorf("%s, the conversation ask's recipients: %v, want %v", when, told, recipients)
		}
		for _, reader := range readers {
			t.Run(when+", "+reader.login, func(t *testing.T) {
				if got := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/asks/"+askID, nil, reader.login).Code; got != reader.opens {
					t.Errorf("the ask's own route: status %d, want %d", got, reader.opens)
				}
				checkOpenAsksOf(t, handler, contract, reader.login, session, reader.ids, reader.issueKeys, reader.waiting)
			})
		}
	}

	both := []string{askID, privateAsk}
	check("with no private project", []string{"person bob inbox"},
		seen{login: "bob", opens: http.StatusOK, ids: both, issueKeys: []string{issue}, waiting: 2},
		seen{login: "alice", opens: http.StatusOK, ids: both, issueKeys: []string{issue}})
	makeInboxFixtureProjectPrivate(t, database, deps)
	check("with a private project", []string{},
		seen{login: "bob", opens: http.StatusNotFound},
		seen{login: "alice", opens: http.StatusOK, ids: both, issueKeys: []string{issue}})
}

func checkOpenAsksOf(t *testing.T, handler http.Handler, contract *testserver.TourContract, login, session string, want, issueKeys []string, waiting int) {
	t.Helper()
	read := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", path, response.Code, response.Body.String())
		}
		return response
	}
	want = slices.Sorted(slices.Values(want))
	checkIDs := func(route string, ids []string) {
		t.Helper()
		slices.Sort(ids)
		if !slices.Equal(ids, want) {
			t.Errorf("%s lists %v, want %v", route, ids, want)
		}
	}
	var ids []string
	for _, row := range apitest.DecodeBody[[]apiinbox.InboxAskForTest](t, read("/api/v1/inbox")) {
		ids = append(ids, row.ID)
	}
	checkIDs("Inbox", ids)
	count := read("/api/v2/me/asks/waiting-count")
	contract.Hold(t, testserver.TableRoute(t, "GET /api/v2/me/asks/waiting-count"), count)
	if got := apitest.DecodeBody[apiinbox.AsksWaitingCountForTest](t, count).Count; got != waiting {
		t.Errorf("waiting count: %d, want %d", got, waiting)
	}
	var counted []apiinbox.SessionAskCountForTest
	if len(want) > 0 {
		counted = []apiinbox.SessionAskCountForTest{{SessionID: session, AskCounts: apiinbox.AskCounts{WaitingOnYou: waiting, IssueKeys: issueKeys}}}
	}
	bySession := read("/api/v2/me/asks/by-session")
	contract.Hold(t, testserver.TableRoute(t, "GET /api/v2/me/asks/by-session"), bySession)
	if got := apitest.DecodeBody[apiinbox.SessionAskCountsReadForTest](t, bySession).Sessions; !slices.EqualFunc(got, counted, func(a, b apiinbox.SessionAskCountForTest) bool {
		return a.SessionID == b.SessionID && a.WaitingOnYou == b.WaitingOnYou && slices.Equal(a.IssueKeys, b.IssueKeys)
	}) {
		t.Errorf("per-session counts: %+v, want %+v", got, counted)
	}
	open := apitest.DecodeBody[askroutes.OpenAsksResponse](t, read("/api/v1/asks/open?author_session="+session))
	ids = nil
	for _, row := range open.Asks {
		ids = append(ids, row.ID)
	}
	checkIDs("v1 open asks", ids)
	listed := read("/api/v2/asks?agent=" + session + "&include=thread")
	contract.Hold(t, testserver.TableRoute(t, "GET /api/v2/asks"), listed)
	page := apitest.DecodeBody[askroutes.AskListV2](t, listed)
	ids = nil
	for _, row := range page.Items {
		ids = append(ids, row.ID)
	}
	checkIDs("v2 asks", ids)
	if open.Count != len(want) || open.WaitingOnHuman != len(want) || page.Total != len(want) || page.WaitingOnHuman != len(want) {
		t.Errorf("open ask totals (v1 %d/%d, v2 %d/%d) want %d total and waiting on a human in both",
			open.Count, open.WaitingOnHuman, page.Total, page.WaitingOnHuman, len(want))
	}
	checkUnifiedInboxAsks(t, handler, contract, login, want, waiting)
}

func checkUnifiedInboxAsks(t *testing.T, handler http.Handler, contract *testserver.TourContract, login string, wantIDs []string, wantCount int) {
	t.Helper()
	inbox := testserver.TableRoute(t, "GET /api/v2/me/inbox")
	read := func(query string) apiinbox.MeInboxForTest {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/inbox"+query, nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("GET /api/v2/me/inbox%s as %s: status=%d body=%s", query, login, response.Code, response.Body.String())
		}
		contract.Hold(t, inbox, response)
		return apitest.DecodeBody[apiinbox.MeInboxForTest](t, response)
	}
	list := read("?waiting_on=anyone")
	var ids []string
	for _, entry := range list.Items {
		if entry.Ask != nil {
			ids = append(ids, entry.Ask.ID)
		}
	}
	want := slices.Clone(wantIDs)
	slices.Sort(want)
	slices.Sort(ids)
	if !slices.Equal(ids, want) || list.Counts.AsksWaiting != wantCount {
		t.Errorf("unified Inbox as %s: asks %v, waiting count %d; want asks %v and count %d",
			login, ids, list.Counts.AsksWaiting, want, wantCount)
	}
	counts := read("?shape=counts")
	if counts.Counts.AsksWaiting != wantCount {
		t.Errorf("unified Inbox counts as %s: %d waiting asks, want %d", login, counts.Counts.AsksWaiting, wantCount)
	}
}

func readUnifiedInboxAs(t *testing.T, handler http.Handler, login, query string) apiinbox.MeInboxForTest {
	t.Helper()
	target := "/api/v2/me/inbox" + query
	response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s as %s: status=%d body=%s", target, login, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[apiinbox.MeInboxForTest](t, response)
}

func readInboxAsks(t *testing.T, handler http.Handler, login, query string) []apiinbox.InboxAskForTest {
	t.Helper()
	asks := []apiinbox.InboxAskForTest{}
	for _, item := range readUnifiedInboxAs(t, handler, login, query).Items {
		if item.Ask != nil {
			asks = append(asks, item.Ask.InboxAsk)
		}
	}
	return asks
}

func TestTheInboxRepliesAndBulkReadOmitAHiddenProject(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.CreateTestProject(t, handler, countsPublicProject, countsPrivateProject)
	replyOn := func(project string) string {
		t.Helper()
		issue := apitest.RequireCreatedIssue(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": project, "title": "Release checklist"}, "bob"))
		root := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Is the checklist ready?"}, "bob")
		apitest.SessionComment(t, handler, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": "Yes.", "reply_to": root.ID})
		return root.ID
	}
	public, private := replyOn(countsPublicProject), replyOn(countsPrivateProject)
	checkUnread := func(thread string, want bool) {
		t.Helper()
		var got bool
		if err := database.Pool.QueryRow(t.Context(), `select unread from user_threads where login = 'bob' and thread_id = $1`, thread).Scan(&got); err != nil {
			t.Fatalf("read thread %s: %v", thread, err)
		}
		if got != want {
			t.Errorf("thread %s is unread: %t, want %t", thread, got, want)
		}
	}
	checkUnread(public, true)
	checkUnread(private, true)
	testserver.SeedMember(t, database, deps, "bob", "restricted", "")
	if response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/threads?limit=1", nil, "bob"); response.Code != http.StatusForbidden ||
		!strings.Contains(response.Body.String(), apicode.RestrictedMember.Name()) {
		t.Errorf("a restricted member's read of its replies answered %d %s, want the gate's 403 %s",
			response.Code, response.Body.String(), apicode.RestrictedMember.Name())
	}
	testserver.SeedMember(t, database, deps, "bob", "full", "")
	held := apitest.BeginGateHold(t, database, "Bob's Inbox marks")
	if err := core.LockPersonMarksForTest(t.Context(), held.Tx, "bob", core.MarksAloneForTest); err != nil {
		t.Fatal(err)
	}
	answer := apitest.ServeRequest(t, handler, http.MethodPost, "/api/v1/me/inbox/read-by-type", map[string]any{
		"type": []string{"comment"}, "read_through": testserver.DatabaseNow(t, database.Pool).UTC().Format(time.RFC3339Nano),
	}, "bob")
	storetest.WaitForStatementBehind(t, database, held.Tx, `select pg_advisory_xact_lock_shared($1, hashtext($2::text))`)
	makeInboxFixtureProjectPrivate(t, database, deps)
	for _, query := range []string{"?limit=1", "?state=inbox"} {
		page := apitest.GetMyThreadsV2(t, handler, "bob", query)
		if total := apitest.ThreadsTotalV2(t, page); total != 1 || len(page.Items) != 1 || page.Items[0].ThreadID != public {
			t.Errorf("GET /api/v2/me/threads%s returned rows %+v and total %d; want only %s and total 1", query, page.Items, total, public)
		}
	}
	unified := readUnifiedInboxAs(t, handler, "bob", "")
	if len(unified.Items) != 1 || unified.Items[0].Thread == nil || unified.Items[0].Thread.ThreadID != public ||
		unified.Counts.ThreadsUnread != 1 {
		t.Errorf("unified Inbox returned %d items and %d unread threads; want only the public thread", len(unified.Items), unified.Counts.ThreadsUnread)
	}
	if got := readUnifiedInboxAs(t, handler, "bob", "?shape=counts").Counts.ThreadsUnread; got != 1 {
		t.Errorf("unified Inbox counts returned %d unread threads; want one public thread", got)
	}
	held.Commit(t)
	marked := testwait.Receive(t, "the bulk mark to answer", answer)
	if marked.Code != http.StatusOK {
		t.Fatalf("mark comments read: status=%d body=%s", marked.Code, marked.Body.String())
	}
	if got := apitest.DecodeBody[apiinbox.InboxReadResponseForTest](t, marked).Marked; got != 1 {
		t.Errorf("mark comments read changed %d threads, want 1", got)
	}
	checkUnread(public, false)
	checkUnread(private, true)

	dismiss := func(restore bool) {
		t.Helper()
		write := apitest.DismissThroughV2
		if restore {
			write = apitest.RestoreThroughV2
		}
		if changed := write(t, handler, "bob", testserver.DatabaseNow(t, database.Pool), nil); changed != 1 {
			t.Fatalf("filtered dismissal (restore=%t) changed %d threads, want one", restore, changed)
		}
	}
	checkDismissed := func(thread string, want bool) {
		t.Helper()
		var dismissed bool
		if err := database.Pool.QueryRow(t.Context(), `select dismissed_at is not null from user_threads
			where login = 'bob' and thread_id = $1`, thread).Scan(&dismissed); err != nil || dismissed != want {
			t.Errorf("thread %s is dismissed: %t (error %v), want %t", thread, dismissed, err, want)
		}
	}
	dismiss(false)
	checkDismissed(public, true)
	checkDismissed(private, false)
	apitest.SeedExec(t, database, "a dismissal from when Bob could read the private thread", `
		update user_threads set dismissed_at = replied_at where login = 'bob' and thread_id = $1`, private)
	dismiss(true)
	checkDismissed(public, false)
	checkDismissed(private, true)
}

func TestTheAskReadDoesNotMixOldAccessWithNewAsks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		path        string
		empty       []byte
		gone        string
		ofBlock     bool
		commitAfter string
	}{
		{path: "/api/v1/inbox", empty: []byte("[]")},
		{path: "/api/v2/me/asks/waiting-count", empty: []byte(`{"count":0}`)},
		{path: "/api/v2/asks"},
		{path: "/api/v2/asks?agent=session-snapshot-ask"},
		{path: "/api/v2/asks?issue={issue}", gone: "ISSUE_NOT_FOUND"},
		{path: "/api/v2/asks?artifact={document}&include=issue_open", gone: "ARTIFACT_NOT_FOUND"},
		{path: "/api/v2/asks?artifact={document}&include=issue_open", commitAfter: "select d.issue_key, d.session_id, d.kind from artifacts d"},
		{path: "/api/v2/asks?ids={ask}", ofBlock: true},
		{path: "/api/v2/asks?source=artifact:{document}", ofBlock: true},
		{path: "/api/v2/asks?source=ask:{ask}", gone: "NOT_FOUND", ofBlock: true},
	} {
		t.Run(tc.path, func(t *testing.T) {
			database := storetest.Open(t)
			commits := storetest.NewCommitBetweenReads(cmp.Or(tc.commitAfter, access.Marker+"VisibleProjectsSQL"))
			handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: storetest.TracedStore(t, database, batchedCommitBetweenReads{commits})})
			writer, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
			apitest.CreateTestProject(t, writer, countsPrivateProject)
			issue := apitest.RequireCreatedIssue(t, apitest.DispatchRequest(t, writer, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": countsPrivateProject, "title": "Release checklist", "assignee": "bob", "spec": apitest.AskSpec}, "alice"))
			testserver.AwaitSettled(t, database, issue.PrimaryArtifactID)
			blockAsk := apitest.RequireBlockAsk(t, writer, issue.Key, issue.PrimaryArtifactID, "a1")
			target := strings.NewReplacer("{issue}", issue.Key, "{document}", issue.PrimaryArtifactID, "{ask}", blockAsk).Replace(tc.path)

			var askID string
			commits.Arm(func() {
				askID = testserver.OpenAskAs(t, writer, issue.Key, "session-snapshot-ask", "Is the checklist ready?")
				makeInboxFixtureProjectPrivate(t, database, deps)
			})
			response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "bob")
			if !commits.Fired() || askID == "" {
				t.Fatal("no new ask landed while the request read project access")
			}
			if strings.HasPrefix(tc.path, "/api/v2/asks") {
				listed := askID
				if tc.ofBlock {
					listed = blockAsk
				}
				if owned := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice"); owned.Code != http.StatusOK || !strings.Contains(owned.Body.String(), `"id":"`+listed+`"`) {
					t.Errorf("the owner is answered %d %s, want the ask %s", owned.Code, owned.Body.String(), listed)
				}
			}
			if tc.gone != "" {
				if code := apitest.GateRefusalOf(response).Code; response.Code != http.StatusNotFound || code != tc.gone {
					t.Errorf("read as Bob: %d %s, want 404 %s", response.Code, response.Body.String(), tc.gone)
				}
				return
			}
			if response.Code != http.StatusOK {
				t.Fatalf("read as Bob: status=%d body=%s", response.Code, response.Body.String())
			}
			if tc.commitAfter != "" {
				if page := apitest.DecodeBody[askroutes.AskListV2](t, response); page.Total != 1 || len(page.Items) != 1 || page.Items[0].ID != blockAsk {
					t.Errorf("read as Bob: %s, want the ask %s alone, as before the commit", response.Body.String(), blockAsk)
				}
				return
			}
			if tc.empty != nil {
				if got := strings.TrimSpace(response.Body.String()); got != string(tc.empty) {
					t.Errorf("read as Bob returned %s, want %s", got, tc.empty)
				}
			} else if page := apitest.DecodeBody[askroutes.AskListV2](t, response); page.Total != 0 || len(page.Items) != 0 {
				t.Errorf("read as Bob counted %d and returned %d asks, want none", page.Total, len(page.Items))
			}
			owner := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/inbox?waiting_on=anyone", nil, "alice")
			if owner.Code != http.StatusOK || !strings.Contains(owner.Body.String(), askID) {
				t.Errorf("the owner cannot read the new ask: status=%d body=%s", owner.Code, owner.Body.String())
			}
		})
	}
}

func TestAnAskThreadHydratesInItsListSnapshot(t *testing.T) {
	t.Parallel()
	listed := func(t *testing.T, handler http.Handler, login, query, ask string) displaymodel.AskThread {
		t.Helper()
		asks := readAsksV2(t, handler, login, query).Items
		if len(asks) != 1 || asks[0].ID != ask || asks[0].Thread == nil {
			t.Fatalf("read as %s did not return the seeded ask and thread", login)
		}
		return *asks[0].Thread
	}
	for path, read := range map[string]func(t *testing.T, handler http.Handler, login string, issue model.Issue, ask string) displaymodel.AskThread{
		"/api/v2/me/inbox": func(t *testing.T, handler http.Handler, login string, _ model.Issue, ask string) displaymodel.AskThread {
			t.Helper()
			asks := readInboxAsks(t, handler, login, "?waiting_on=anyone")
			if len(asks) != 1 || asks[0].ID != ask {
				t.Fatalf("read as %s did not return the seeded ask", login)
			}
			return asks[0].Thread
		},
		"/api/v2/asks": func(t *testing.T, handler http.Handler, login string, _ model.Issue, ask string) displaymodel.AskThread {
			t.Helper()
			return listed(t, handler, login, "?include=thread", ask)
		},
		"/api/v2/asks?issue=": func(t *testing.T, handler http.Handler, login string, issue model.Issue, ask string) displaymodel.AskThread {
			t.Helper()
			return listed(t, handler, login, "?include=thread&issue="+issue.Key, ask)
		},
		"/api/v2/asks?artifact=": func(t *testing.T, handler http.Handler, login string, issue model.Issue, ask string) displaymodel.AskThread {
			t.Helper()
			return listed(t, handler, login, "?include=thread,issue_open&artifact="+issue.PrimaryArtifactID, ask)
		},
	} {
		t.Run(path, func(t *testing.T) {
			database := storetest.Open(t)
			commits := storetest.NewCommitBetweenReads("a.last_reply_author")
			reader, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: storetest.TracedStore(t, database, batchedCommitBetweenReads{commits})})
			writer, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
			apitest.CreateTestProject(t, writer, countsPrivateProject)
			issue := apitest.RequireCreatedIssue(t, apitest.DispatchRequest(t, writer, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": countsPrivateProject, "title": "Release checklist", "spec": "# Spec"}, "alice"))
			ask := testserver.OpenAskAs(t, writer, issue.Key, "session-snapshot-thread", "Which checklist should we use?")
			first := apitest.CreateThreadComment(t, writer, issue.Key, map[string]any{"ask_id": ask, "body": "Use the public checklist."}, "alice")

			var newReply string
			commits.Arm(func() {
				makeInboxFixtureProjectPrivate(t, database, deps)
				newReply = apitest.CreateThreadComment(t, writer, issue.Key,
					map[string]any{"ask_id": ask, "body": "Here is the private gate."}, "alice").ID
			})
			replyIDs := func(login string) []string {
				t.Helper()
				thread := read(t, reader, login, issue, ask)
				ids := make([]string, 0, len(thread.Replies))
				for _, reply := range thread.Replies {
					ids = append(ids, reply.ID)
				}
				return ids
			}
			got := replyIDs("bob")
			if !commits.Fired() || newReply == "" {
				t.Fatal("no private reply landed between the root read and thread hydration")
			}
			if !slices.Equal(got, []string{first.ID}) {
				t.Errorf("Bob's thread contains %v, want only the public reply %s", got, first.ID)
			}
			if got := replyIDs("alice"); !slices.Equal(got, []string{first.ID, newReply}) {
				t.Errorf("the owner's thread contains %v, want both replies %s and %s", got, first.ID, newReply)
			}
		})
	}
}
