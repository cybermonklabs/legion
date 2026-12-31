//go:build testhooks

package inbox_test

import (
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

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	apiMoveInbox "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/inbox"
	askroutes "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type inboxCountsCase struct {
	Name         string                                `json:"name"`
	Viewer       string                                `json:"viewer"`
	Now          time.Time                             `json:"now"`
	Project      string                                `json:"project"`
	Asks         []inboxCountsTableAsk                 `json:"asks"`
	WaitingCount int                                   `json:"waiting_count"`
	Sessions     []apiMoveInbox.SessionAskCountForTest `json:"sessions"`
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
		if got := core.AsksWaitingOnForTest(asks, row.Viewer, row.Now); got != row.WaitingCount {
			t.Errorf("%s: asksWaitingOn = %d, want %d", row.Name, got, row.WaitingCount)
		}
		got, err := json.Marshal(apiMoveInbox.SessionAskCountsForTest(asks, row.Viewer, row.Now))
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
// GET /api/v1/me/replies at limit 1, the read the Inbox number adds, is the total its whole read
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
	send("hand an ask to bob", http.MethodPut, "/api/v1/asks/"+handed+"/asked-of", map[string]any{"asked_of": "bob"}, "alice", http.StatusOK)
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
	if asked := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/asks", map[string]any{
		"question": "Does step one still hold?", "actor": map[string]any{"kind": "session", "id": documentAsker},
	}); asked.Code != http.StatusCreated {
		t.Fatalf("ask on the project document: status=%d body=%s", asked.Code, asked.Body.String())
	}
	answered := testserver.OpenAskAs(t, handler, alicesIssue, answeredAsker, "Ship it?")
	send("answer an ask", http.MethodPost, "/api/v1/asks/"+answered+"/answer", map[string]any{"selected": []string{"Yes"}}, "alice", http.StatusOK)
	send("an ask bob writes", http.MethodPost, "/api/v1/issues/"+alicesIssue+"/asks", map[string]any{"question": "Can I take the notes?"}, "bob", http.StatusCreated)
	dismissed := apitest.SeedUnreadThread(t, handler, "/api/v1/issues/"+alicesIssue+"/comments", "Are the release notes current?")
	if !slices.Contains(apitest.UnreadThreads(t, handler, "alice"), dismissed) {
		t.Fatalf("UNKNOWN: alice's unread threads do not hold %s before she dismisses it, so its dismissal proves nothing", dismissed)
	}
	if count := testserver.DismissRows(t, handler, database, "alice", apiMoveInbox.InboxDismissReplyPrefixForTest+dismissed); count != 1 {
		t.Fatalf("alice's dismissal of %s changed %d threads, want 1", dismissed, count)
	}
	bobsPrivateAsk := testserver.OpenAskAs(t, handler, bobsIssue, privateAsker, "Which key goes first?")
	alicesPrivateAsk := testserver.OpenAskAs(t, handler, nobodysIssue, privateAsker, "Which vault first?")
	privateDocument := testserver.CreateProjectDocument(t, handler, countsPrivateProject, "Vault handbook", "# Vault handbook\n")
	asked := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+privateDocument.ID+"/asks", map[string]any{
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
			var privateAsks askroutes.AskListV2
			if err := json.Unmarshal(read("/api/v2/asks?author_session="+privateAsker), &privateAsks); err != nil {
				t.Fatal(err)
			}
			var wantIDs []string
			if login == "alice" {
				wantIDs = slices.Clone(privateAskIDs)
				slices.Sort(wantIDs)
			}
			var ids []string
			for _, item := range privateAsks.Items {
				ids = append(ids, item.ID)
			}
			slices.Sort(ids)
			if !slices.Equal(ids, wantIDs) || privateAsks.Count != len(wantIDs) || privateAsks.WaitingOnHuman != len(wantIDs) {
				t.Errorf("GET /api/v2/asks as %s lists %v, counts %d total and %d on a human; want %v and %d for both counts",
					login, ids, privateAsks.Count, privateAsks.WaitingOnHuman, wantIDs, len(wantIDs))
			}
			for _, target := range []string{
				"/api/v1/asks/open?author_session=" + privateAsker,
				"/api/v1/asks/open?project=" + countsPrivateProject,
			} {
				var page askroutes.OpenAsksResponse
				if err := json.Unmarshal(read(target), &page); err != nil {
					t.Fatal(err)
				}
				ids := make([]string, len(page.Asks))
				for i, ask := range page.Asks {
					ids[i] = ask.ID
				}
				slices.Sort(ids)
				if !slices.Equal(ids, wantIDs) || page.Count != len(wantIDs) || page.WaitingOnHuman != len(wantIDs) {
					t.Errorf("GET %s as %s lists %v, counts %d total and %d on a human; want %v and %d for both counts",
						target, login, ids, page.Count, page.WaitingOnHuman, wantIDs, len(wantIDs))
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
				want := core.AsksWaitingOnForTest(rows, login, now)
				if answer := fmt.Sprintf("{\"count\":%d}\n", want); string(body) != answer {
					t.Errorf("GET %s as %s answered %q, want %q: asksWaitingOn over the rows the Inbox lists %s", target, login, body, answer, login)
				}
				if pinned, held := seeded[login][scope]; held && want != pinned {
					t.Errorf("GET %s as %s answered %s; the Inbox counts %d, want both %d", target, login, body, want, pinned)
				}
			}

			inbox := inboxOf("/api/v1/inbox")
			waitingCount := read("/api/v2/me/asks/waiting-count")
			var bySession apiMoveInbox.SessionAskCountsReadForTest
			if err := json.Unmarshal(read("/api/v1/me/asks/by-session"), &bySession); err != nil {
				t.Fatalf("decode the per-session read as %s: %v", login, err)
			}
			var unread, replies displaymodel.MyRepliesResponse
			if err := json.Unmarshal(read("/api/v1/me/replies?kind=reply,agent&limit=1"), &unread); err != nil {
				t.Fatalf("decode the unread count as %s: %v", login, err)
			}
			if err := json.Unmarshal(read("/api/v1/me/replies?kind=reply,agent"), &replies); err != nil {
				t.Fatalf("decode the unread threads as %s: %v", login, err)
			}
			now := time.Now()

			holdCount("/api/v2/me/asks/waiting-count", waitingCount, inbox, "", now)
			got, err := json.Marshal(bySession.Sessions)
			if err != nil {
				t.Fatalf("encode the per-session read: %v", err)
			}
			want, err := json.Marshal(apiMoveInbox.SessionAskCountsForTest(inbox, login, now))
			if err != nil {
				t.Fatalf("encode sessionAskCounts: %v", err)
			}
			if string(got) != string(want) {
				t.Errorf("GET /api/v1/me/asks/by-session as %s answered %s, want %s: sessionAskCounts over the rows the Inbox lists %s",
					login, got, want, login)
			}
			hasPrivateSession := slices.ContainsFunc(bySession.Sessions, func(entry apiMoveInbox.SessionAskCountForTest) bool {
				return entry.SessionID == privateAsker
			})
			if hasPrivateSession != (login == "alice") {
				t.Errorf("GET /api/v1/me/asks/by-session as %s lists the private project's session: %t, want %t", login, hasPrivateSession, login == "alice")
			}
			for _, entry := range bySession.Sessions {
				if entry.SessionID == answeredAsker || entry.SessionID == closedAsker {
					t.Errorf("GET /api/v1/me/asks/by-session as %s holds an entry for %s, which wrote no ask the Inbox lists", login, entry.SessionID)
				}
				if slices.Contains(entry.IssueKeys, closingIssue) {
					t.Errorf("GET /api/v1/me/asks/by-session as %s names the closed issue %s for %s", login, closingIssue, entry.SessionID)
				}
			}
			if unread.Total != replies.Total {
				t.Errorf("GET /api/v1/me/replies?kind=reply,agent&limit=1 as %s counts %d unread threads, want the %d its whole read answers",
					login, unread.Total, replies.Total)
			}
			for _, row := range replies.Rows {
				if what, out := leftOut[row.ThreadID]; out {
					t.Errorf("GET /api/v1/me/replies?kind=reply,agent as %s lists %s %s", login, what, row.ThreadID)
				}
			}

			for _, project := range []string{countsPublicProject, countsPrivateProject} {
				issues := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/"+project+"/issues", nil, login)
				var rows []core.InboxCountRowForTest
				if issues.Code == http.StatusOK {
					rows = inboxOf("/api/v1/inbox?project=" + project)
					if project == countsPrivateProject {
						t.Logf("%s's /api/v1/inbox lists %d asks of the private project %s, of which %d wait on %s",
							login, len(rows), project, core.AsksWaitingOnForTest(rows, login, now), login)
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
				if got := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+askID, nil, reader.login).Code; got != reader.opens {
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
	for _, row := range apitest.DecodeBody[[]core.InboxAskForTest](t, read("/api/v1/inbox")) {
		ids = append(ids, row.ID)
	}
	checkIDs("Inbox", ids)
	if got := apitest.DecodeBody[core.AsksWaitingCountForTest](t, read("/api/v2/me/asks/waiting-count")).Count; got != waiting {
		t.Errorf("waiting count: %d, want %d", got, waiting)
	}
	var counted []apiMoveInbox.SessionAskCountForTest
	if len(want) > 0 {
		counted = []apiMoveInbox.SessionAskCountForTest{{SessionID: session, WaitingOnYou: waiting, IssueKeys: issueKeys}}
	}
	if got := apitest.DecodeBody[apiMoveInbox.SessionAskCountsReadForTest](t, read("/api/v1/me/asks/by-session")).Sessions; !slices.EqualFunc(got, counted, func(a, b apiMoveInbox.SessionAskCountForTest) bool {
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
	listed := read("/api/v2/asks?author_session=" + session + "&include=thread")
	contract.Hold(t, testserver.TableRoute(t, "GET /api/v2/asks"), listed)
	page := apitest.DecodeBody[askroutes.AskListV2](t, listed)
	ids = nil
	for _, row := range page.Items {
		ids = append(ids, row.ID)
	}
	checkIDs("v2 asks", ids)
	if open.Count != len(want) || open.WaitingOnHuman != len(want) || page.Count != len(want) || page.WaitingOnHuman != len(want) {
		t.Errorf("open ask totals (v1 %d/%d, v2 %d/%d) want %d total and waiting on a human in both",
			open.Count, open.WaitingOnHuman, page.Count, page.WaitingOnHuman, len(want))
	}
	checkUnifiedInboxAsks(t, handler, contract, login, want, waiting)
}

func checkUnifiedInboxAsks(t *testing.T, handler http.Handler, contract *testserver.TourContract, login string, wantIDs []string, wantCount int) {
	t.Helper()
	inbox := testserver.TableRoute(t, "GET /api/v2/me/inbox")
	read := func(query string) apiMoveInbox.MeInboxForTest {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/inbox"+query, nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("GET /api/v2/me/inbox%s as %s: status=%d body=%s", query, login, response.Code, response.Body.String())
		}
		contract.Hold(t, inbox, response)
		return apitest.DecodeBody[apiMoveInbox.MeInboxForTest](t, response)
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

func readUnifiedInboxAs(t *testing.T, handler http.Handler, login, query string) apiMoveInbox.MeInboxForTest {
	t.Helper()
	target := "/api/v2/me/inbox" + query
	response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s as %s: status=%d body=%s", target, login, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[apiMoveInbox.MeInboxForTest](t, response)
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
	if response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/me/replies?limit=1", nil, "bob"); response.Code != http.StatusForbidden ||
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
		page := apitest.GetMyReplies(t, handler, "bob", query)
		if page.Total != 1 || len(page.Rows) != 1 || page.Rows[0].ThreadID != public {
			t.Errorf("GET /api/v1/me/replies%s returned rows %+v and total %d; want only %s and total 1", query, page.Rows, page.Total, public)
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
	if got := apitest.DecodeBody[apiMoveInbox.InboxReadResponseForTest](t, marked).Marked; got != 1 {
		t.Errorf("mark comments read changed %d threads, want 1", got)
	}
	checkUnread(public, false)
	checkUnread(private, true)

	dismiss := func(restore bool) {
		t.Helper()
		response := apitest.PostInboxDismiss(t, handler, "bob", map[string]any{
			"dismiss_through": testserver.DatabaseNow(t, database.Pool).UTC().Format(time.RFC3339Nano), "restore": restore,
		})
		if response.Code != http.StatusOK || apitest.DecodeBody[apiMoveInbox.InboxDismissResponseForTest](t, response).Dismissed != 1 {
			t.Fatalf("filtered dismissal (restore=%t): status=%d body=%s, want one changed thread", restore, response.Code, response.Body.String())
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
		path  string
		empty []byte
	}{
		{"/api/v1/inbox", []byte("[]")},
		{"/api/v2/me/asks/waiting-count", []byte(`{"count":0}`)},
		{"/api/v2/asks", nil},
		{"/api/v1/asks/open?author_session=session-snapshot-ask", nil},
	} {
		t.Run(tc.path, func(t *testing.T) {
			database := storetest.Open(t)
			commits := storetest.NewCommitBetweenReads(access.Marker + "VisibleProjectsSQL")
			handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: storetest.TracedStore(t, database, batchedCommitBetweenReads{commits})})
			writer, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
			apitest.CreateTestProject(t, writer, countsPrivateProject)
			issue := apitest.RequireCreatedIssue(t, apitest.DispatchRequest(t, writer, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": countsPrivateProject, "title": "Release checklist", "assignee": "bob"}, "alice"))

			var askID string
			commits.Arm(func() {
				askID = testserver.OpenAskAs(t, writer, issue.Key, "session-snapshot-ask", "Is the checklist ready?")
				makeInboxFixtureProjectPrivate(t, database, deps)
			})
			response := apitest.DispatchRequest(t, handler, http.MethodGet, tc.path, nil, "bob")
			if !commits.Fired() || askID == "" {
				t.Fatal("no new ask landed while the request read project access")
			}
			if response.Code != http.StatusOK {
				t.Fatalf("read as Bob: status=%d body=%s", response.Code, response.Body.String())
			}
			if tc.empty != nil {
				if got := strings.TrimSpace(response.Body.String()); got != string(tc.empty) {
					t.Errorf("read as Bob returned %s, want %s", got, tc.empty)
				}
			} else if strings.HasPrefix(tc.path, "/api/v1/asks/") {
				if page := apitest.DecodeBody[askroutes.OpenAsksResponse](t, response); page.Count != 0 || len(page.Asks) != 0 {
					t.Errorf("open asks as Bob counted %d and returned %d asks, want none", page.Count, len(page.Asks))
				}
			} else if page := apitest.DecodeBody[askroutes.AskListV2](t, response); page.Count != 0 || len(page.Items) != 0 {
				t.Errorf("read as Bob counted %d and returned %d asks, want none", page.Count, len(page.Items))
			}
			owner := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox", nil, "alice")
			if owner.Code != http.StatusOK || !strings.Contains(owner.Body.String(), askID) {
				t.Errorf("the owner cannot read the new ask: status=%d body=%s", owner.Code, owner.Body.String())
			}
		})
	}
}

func TestAnAskThreadHydratesInItsListSnapshot(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/api/v1/inbox", "/api/v2/asks?include=thread"} {
		t.Run(path, func(t *testing.T) {
			database := storetest.Open(t)
			commits := storetest.NewCommitBetweenReads("a.last_reply_author")
			reader, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: storetest.TracedStore(t, database, batchedCommitBetweenReads{commits})})
			writer, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
			apitest.CreateTestProject(t, writer, countsPrivateProject)
			issue := apitest.RequireCreatedIssue(t, apitest.DispatchRequest(t, writer, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": countsPrivateProject, "title": "Release checklist"}, "alice"))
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
				response := apitest.DispatchRequest(t, reader, http.MethodGet, path, nil, login)
				if response.Code != http.StatusOK {
					t.Fatalf("read %s as %s: status=%d body=%s", path, login, response.Code, response.Body.String())
				}
				var thread displaymodel.AskThread
				if path == "/api/v1/inbox" {
					rows := apitest.DecodeBody[[]core.InboxAskForTest](t, response)
					if len(rows) != 1 || rows[0].ID != ask {
						t.Fatalf("read as %s did not return the seeded ask", login)
					}
					thread = rows[0].Thread
				} else {
					page := apitest.DecodeBody[askroutes.AskListV2](t, response)
					if len(page.Items) != 1 || page.Items[0].ID != ask || page.Items[0].Thread == nil {
						t.Fatalf("read as %s did not return the seeded ask and thread", login)
					}
					thread = *page.Items[0].Thread
				}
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
