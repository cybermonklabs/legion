//go:build testhooks

package inbox_test

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	apiinbox "github.com/sjawhar/envoy/internal/dispatch/api/inbox"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const seenReader = "bob@example.com"

var seenSessions = map[string]string{countsPublicProject: "s1", countsPrivateProject: "s2"}

var seenWords = map[string]string{countsPublicProject: "paperlantern", countsPrivateProject: "cobaltlantern"}

type seenRig struct {
	handler  http.Handler
	broker   *testserver.BrokerTokenRig
	database *store.Store
	deps     core.Deps
	agentOf  func(t *testing.T, person string, projects ...string) func(method, path string, body any) *httptest.ResponseRecorder
	asAgent  func(method, path string, body any) *httptest.ResponseRecorder
}

func newSeenRig(t *testing.T) seenRig {
	t.Helper()
	live := true
	sent := []map[string]any{}
	listener := apitest.SessionListener(t, &live, &sent)
	testcleanup.Add(t, listener.Close)
	served := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{EnvoyURL: listener.URL}, apitest.ServeDelegationForTest)
	handler, database, deps := served.Handler, served.Database, served.Deps
	apitest.CreateTestProject(t, handler, countsPublicProject, countsPrivateProject)
	apitest.SeedExec(t, database, "the sessions' projects", `insert into session_projects (session_id, project_key) values ($1, $2), ($3, $4)`,
		seenSessions[countsPublicProject], countsPublicProject, seenSessions[countsPrivateProject], countsPrivateProject)
	apitest.SeedExec(t, database, "the sessions' people", `insert into session_owners (session_id, login) values ($1, 'carol'), ($2, 'alice')`,
		seenSessions[countsPublicProject], seenSessions[countsPrivateProject])
	apitest.SeedExec(t, database, "the filled session pairs", `insert into session_projects_filled default values on conflict do nothing`)
	return seenRig{handler: handler, database: database, deps: deps, broker: served, agentOf: served.AgentOf}
}

func (rig seenRig) makePrivate(t *testing.T) {
	t.Helper()
	makeInboxFixtureProjectPrivate(t, rig.database, rig.deps)
	testserver.SeedMember(t, rig.database, rig.deps, seenReader, "full", countsPrivateProject)
}

func (rig seenRig) revoke(t *testing.T) {
	t.Helper()
	apitest.AccessWrite(t, rig.database, "remove the reader from the private project's access list", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, rig.deps.Events, countsPrivateProject, access.PrincipalPerson,
			seenReader, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
}

func (rig seenRig) send(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	if rig.asAgent != nil {
		return rig.asAgent(method, path, body)
	}
	return apitest.DispatchRequest(t, rig.handler, method, path, body, seenReader)
}

func (rig seenRig) agent(t *testing.T) seenRig {
	t.Helper()
	rig.asAgent = rig.agentOf(t, seenReader, countsPublicProject)
	return rig
}

func (rig seenRig) personalToken(t *testing.T) seenRig {
	t.Helper()
	token := testserver.PersonalTokenOwnedBy(t, rig.database, seenReader, model.ScopePerson)
	apitest.SeedExec(t, rig.database, "list both projects on the reader's token", `update agent_tokens set projects = $1 where owner = $2`,
		[]string{countsPublicProject, countsPrivateProject}, seenReader)
	rig.asAgent = func(method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.BearerTokenRequest(t, rig.handler, method, path, token, body)
	}
	return rig
}

func (rig seenRig) sessionFile(t *testing.T, project string) string {
	t.Helper()
	var id string
	if err := rig.database.Pool.QueryRow(t.Context(), `
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ($1, $2::text || '-png', $2::text || '.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text))
		returning id::text`, seenSessions[project], seenWords[project]).Scan(&id); err != nil {
		t.Fatalf("store a file of %s: %v", seenSessions[project], err)
	}
	return id
}

func (rig seenRig) issue(t *testing.T, project string) string {
	t.Helper()
	return apitest.RequireCreatedIssue(t, apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": project, "title": "The " + seenWords[project] + " checklist", "force": true}, "alice")).Key
}

func (rig seenRig) answerIn(t *testing.T, project string) string {
	t.Helper()
	ask := apitest.CreateAnswerListAsk(t, rig.handler, rig.issue(t, project), "When do we light the "+seenWords[project]+"?")
	apitest.AnswerPartAsk(t, rig.handler, ask, "alice", nil, "At noon.")
	return strconv.FormatInt(apitest.AnswerEventIDsOf(t, rig.database, ask.ID)[0], 10)
}

func (rig seenRig) document(t *testing.T, project string) string {
	t.Helper()
	name := "The " + seenWords[project] + " runbook"
	if standing := apitest.ArtifactIDNamed(t, rig.handler, "/api/v1/projects/"+project+"/artifacts", name); standing != "" {
		return standing
	}
	return testserver.CreateProjectDocument(t, rig.handler, project, name, "# Runbook\n\nStep one.\n").ID
}

func (rig seenRig) comments(t *testing.T, path, word string, thread map[string]any) string {
	t.Helper()
	write := func(login, body string, fields map[string]any) string {
		input := maps.Clone(fields)
		input["body"] = body
		created := apitest.DispatchRequest(t, rig.handler, http.MethodPost, path, input, login)
		if created.Code != http.StatusCreated {
			t.Fatalf("%s's comment on %s: %d %s", login, path, created.Code, created.Body.String())
		}
		return apitest.DecodeBody[model.Comment](t, created).ID
	}
	root := write(seenReader, "Is the "+word+" lit?", thread)
	answer := maps.Clone(thread)
	if len(answer) == 0 {
		answer["reply_to"] = root
	}
	write("alice", "The "+word+" burns.", answer)
	return root
}

func (rig seenRig) issueMessage(t *testing.T, issue, word string) string {
	t.Helper()
	root := apitest.CreateIssueMessage(t, rig.handler, issue, map[string]any{"body": "Is the " + word + " lit?"}, seenReader).ID
	apitest.CreateIssueMessage(t, rig.handler, issue, map[string]any{"body": "The " + word + " burns.", "in_reply_to": root}, "alice")
	return root
}

func (rig seenRig) replyTo(t *testing.T, root string) string {
	t.Helper()
	var reply string
	if err := rig.database.Pool.QueryRow(t.Context(), `select id::text from comments where reply_to = $1`, root).Scan(&reply); err != nil {
		t.Fatalf("read the reply to %s: %v", root, err)
	}
	return reply
}

func (rig seenRig) direct(t *testing.T, project string) string {
	t.Helper()
	session, word := seenSessions[project], seenWords[project]
	created := apitest.PostAgentMessage(t, rig.handler, session, map[string]any{"body": "Is the " + word + " lit?", "delivery": "aside"}, seenReader)
	if created.Code != http.StatusCreated {
		t.Fatalf("the reader's direct message to %s: %d %s", session, created.Code, created.Body.String())
	}
	root := apitest.DecodeBody[model.Message](t, created).ID
	testserver.AwaitIntentsSettled(t, rig.database, root)
	replied := apitest.BearerRequest(t, rig.handler, http.MethodPost, "/api/v1/messages/"+root+"/reply?follow_up=true", map[string]any{
		"actor": map[string]any{"kind": "session", "id": session}, "attempt": 1, "body": "The " + word + " burns.",
	})
	if replied.Code != http.StatusCreated {
		t.Fatalf("%s's reply to the reader: %d %s", session, replied.Code, replied.Body.String())
	}
	return root
}

func (rig seenRig) threads(t *testing.T, project string) map[string]string {
	t.Helper()
	word, issue, document := seenWords[project], rig.issue(t, project), rig.document(t, project)
	ask := apitest.CreateAnswerListAsk(t, rig.handler, issue, "Who lights the "+word+"?").ID
	rig.comments(t, "/api/v1/issues/"+issue+"/comments", word, map[string]any{"ask_id": ask})
	return map[string]string{
		"an ask":                       ask,
		"a comment on an issue":        rig.comments(t, "/api/v1/issues/"+issue+"/comments", word, map[string]any{}),
		"a comment on a document":      rig.comments(t, "/api/v1/artifacts/"+document+"/comments", word, map[string]any{}),
		"a message on an issue":        rig.issueMessage(t, issue, word),
		"a direct message to an agent": rig.direct(t, project),
	}
}

func dismissedRowOf(kind, thread string) string {
	if kind == "a direct message to an agent" {
		return apiinbox.InboxDismissAgentPrefixForTest + thread
	}
	return apiinbox.InboxDismissReplyPrefixForTest + thread
}

func (rig seenRig) dismiss(t *testing.T, kind, thread string) {
	t.Helper()
	if dismissed := testserver.DismissRows(t, rig.handler, rig.database, seenReader, dismissedRowOf(kind, thread)); dismissed != 1 {
		t.Fatalf("dismissed %d threads of %s, want 1", dismissed, kind)
	}
}

// TestTheThreadListsLeaveOutEveryKindOfThreadTheirCallerCannotRead holds GET /api/v1/me/replies and
// GET /api/v2/me/threads to the threads their caller reads now, for every kind of thread in every
// state: while the reader is on the private project's list each kind is there with its text, and once
// the reader is off it no row, no text and no name of the project is.
func TestTheThreadListsLeaveOutEveryKindOfThreadTheirCallerCannotRead(t *testing.T) {
	t.Parallel()
	rig := newSeenRig(t)
	inbox, dismissed := map[string]map[string]string{}, map[string]map[string]string{}
	for project := range seenSessions {
		inbox[project], dismissed[project] = rig.threads(t, project), rig.threads(t, project)
		for kind, thread := range dismissed[project] {
			rig.dismiss(t, kind, thread)
		}
	}
	rig.makePrivate(t)
	require := func(rig seenRig, when string, projects ...string) {
		t.Helper()
		for _, state := range []string{"unread", "inbox", "dismissed"} {
			threads := inbox
			if state == "dismissed" {
				threads = dismissed
			}
			for _, path := range []string{"/api/v1/me/replies?kind=reply,agent&state=" + state, "/api/v2/me/threads?kind=reply,agent&state=" + state} {
				response := rig.send(t, http.MethodGet, path, nil)
				if response.Code != http.StatusOK {
					t.Fatalf("%s, GET %s: %d %s", when, path, response.Code, response.Body.String())
				}
				page := apitest.DecodeBody[struct {
					Rows  []json.RawMessage `json:"rows"`
					Items []json.RawMessage `json:"items"`
				}](t, response)
				rows := map[string]string{}
				for _, raw := range slices.Concat(page.Rows, page.Items) {
					var row displaymodel.MyReplyRow
					if err := json.Unmarshal(raw, &row); err != nil {
						t.Fatalf("%s, GET %s: decode a row: %v", when, path, err)
					}
					rows[row.ThreadID] = string(raw)
				}
				for project, kinds := range threads {
					for kind, thread := range kinds {
						row, listed := rows[thread]
						switch want := slices.Contains(projects, project); {
						case listed != want:
							t.Errorf("%s, GET %s lists %s of %s: %t, want %t", when, path, kind, project, listed, want)
						case listed && !strings.Contains(row, seenWords[project]):
							t.Errorf("%s, GET %s lists %s of %s without its text: %s", when, path, kind, project, row)
						}
						delete(rows, thread)
					}
				}
				if len(rows) != 0 {
					t.Errorf("%s, GET %s lists %v too", when, path, slices.Sorted(maps.Keys(rows)))
				}
				for _, named := range []string{seenWords[countsPrivateProject], countsPrivateProject} {
					if !slices.Contains(projects, countsPrivateProject) && strings.Contains(response.Body.String(), named) {
						t.Errorf("%s, GET %s names %q: %s", when, path, named, response.Body.String())
					}
				}
			}
		}
	}
	require(rig, "while the reader reads both projects", countsPublicProject, countsPrivateProject)
	require(rig.agent(t), "their agent for "+countsPublicProject, countsPublicProject)
	rig.revoke(t)
	require(rig, "after the reader lost "+countsPrivateProject, countsPublicProject)
}

// TestADismissedPagePassesOverAnAgentConversationItsCallerCannotRead reads the dismissed view of v2 one
// row at a time, forward and back, over a hidden conversation between two the caller reads: a page of
// one row names the next readable one, and the counts leave the hidden one out.
func TestADismissedPagePassesOverAnAgentConversationItsCallerCannotRead(t *testing.T) {
	t.Parallel()
	rig := newSeenRig(t)
	open := rig.direct(t, countsPublicProject)
	rig.direct(t, countsPrivateProject)
	var dismissed []string
	for _, project := range []string{countsPublicProject, countsPrivateProject, countsPublicProject} {
		thread := rig.direct(t, project)
		rig.dismiss(t, "a direct message to an agent", thread)
		dismissed = append(dismissed, thread)
	}
	oldest, hidden, newest := dismissed[0], dismissed[1], dismissed[2]
	rig.makePrivate(t)
	v1 := func(query string) displaymodel.MyRepliesResponse {
		t.Helper()
		return apitest.GetMyReplies(t, rig.handler, seenReader, "?kind=agent&"+query)
	}
	threadsOf := func(rows []displaymodel.MyReplyRow) []string {
		threads := make([]string, len(rows))
		for index, row := range rows {
			threads[index] = row.ThreadID
		}
		return threads
	}
	v2 := func(query string) (threads []string, total *int) {
		t.Helper()
		response := rig.send(t, http.MethodGet, "/api/v2/me/threads?kind=agent&"+query, nil)
		if response.Code != http.StatusOK {
			t.Fatalf("GET /api/v2/me/threads?kind=agent&%s: %d %s", query, response.Code, response.Body.String())
		}
		page := apitest.DecodeBody[apiinbox.MyThreadsV2ForTest](t, response)
		rows := make([]displaymodel.MyReplyRow, len(page.Items))
		for index, item := range page.Items {
			rows[index] = item.MyReplyRow
		}
		return threadsOf(rows), page.Total
	}
	position := func(thread string) string {
		t.Helper()
		row := apitest.ReplyRow(t, v1("state=dismissed"), thread)
		return url.QueryEscape(row.DismissedAt.Format(time.RFC3339Nano) + "," + thread)
	}
	if got := threadsOf(v1("state=dismissed").Rows); !slices.Equal(got, []string{newest, hidden, oldest}) {
		t.Fatalf("the reader of both projects dismissed %v, want %v", got, []string{newest, hidden, oldest})
	}
	fromNewest, fromOldest := position(newest), position(oldest)
	rig.revoke(t)

	for _, state := range []string{"unread", "inbox"} {
		for _, limit := range []string{"", "&limit=50"} {
			if page := v1("state=" + state + limit); !slices.Equal(threadsOf(page.Rows), []string{open}) || page.Total != 1 {
				t.Errorf("v1 state=%s%s: %v, total %d, want %s alone", state, limit, threadsOf(page.Rows), page.Total, open)
			}
		}
		if got, total := v2("state=" + state); !slices.Equal(got, []string{open}) || total == nil || *total != 1 {
			t.Errorf("v2 state=%s: %v, total %v, want %s alone", state, got, total, open)
		}
	}
	if got := threadsOf(v1("state=dismissed").Rows); !slices.Equal(got, []string{newest, oldest}) {
		t.Errorf("v1's dismissed threads: %v, want %v", got, []string{newest, oldest})
	}
	for query, want := range map[string]string{
		"before=" + fromNewest: oldest, "after=" + fromOldest: newest, "after=" + fromOldest + "&before=" + fromNewest: "",
	} {
		if got, _ := v2("state=dismissed&limit=1&" + query); strings.Join(got, ",") != want {
			t.Errorf("v2 state=dismissed&limit=1&%s: %v, want [%s]", query, got, want)
		}
	}
}

// TestADismissedPositionTellsNoHiddenDismissal asks for the dismissed threads after a time between a
// readable dismissal and a later one. The later one makes the position good for a reader who sees it.
// Once they do not, the answer is the refusal that a position above every dismissal gets.
func TestADismissedPositionTellsNoHiddenDismissal(t *testing.T) {
	t.Parallel()
	rig := newSeenRig(t)
	oldest, hidden := rig.direct(t, countsPublicProject), rig.direct(t, countsPrivateProject)
	rig.dismiss(t, "a direct message to an agent", oldest)
	between := testserver.DatabaseNow(t, rig.database.Pool).UTC().Format(time.RFC3339Nano)
	rig.dismiss(t, "a direct message to an agent", hidden)
	rig.makePrivate(t)
	after := func(at string) *httptest.ResponseRecorder {
		return rig.send(t, http.MethodGet, "/api/v2/me/threads?kind=agent&state=dismissed&after="+url.QueryEscape(at+","+hidden), nil)
	}
	if answer := after(between); answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), hidden) {
		t.Errorf("a member of the project, after a time below the dismissal: %d %s, want 200 with %s", answer.Code, answer.Body.String(), hidden)
	}
	above := testserver.DatabaseNow(t, rig.database.Pool).UTC().Format(time.RFC3339Nano)
	rig.revoke(t)
	refused := after(above)
	if refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), "POSITION_INVALID") {
		t.Fatalf("after a time above every dismissal: %d %s, want 400 POSITION_INVALID", refused.Code, refused.Body.String())
	}
	for _, difference := range apitest.AnswerDifferences(after(between), refused, strings.NewReplacer(above, between)) {
		t.Errorf("off the list, after a time below the hidden dismissal: %s", difference)
	}
}

// TestAnInboxWriteByFilterChangesNoConversationItsCallerCannotRead sends each write that PATCH /api/v2/me/marks takes with a
// filter or with type, twice. The two projects hold the same conversations, so off the list the caller changes as many as the
// second time, back on it, when the private project's are all that is left.
func TestAnInboxWriteByFilterChangesNoConversationItsCallerCannotRead(t *testing.T) {
	t.Parallel()
	rig := newSeenRig(t)
	var hidden []string
	for project := range seenSessions {
		open, dismissed := rig.threads(t, project), rig.threads(t, project)
		for kind, thread := range dismissed {
			rig.dismiss(t, kind, thread)
		}
		if project == countsPrivateProject {
			const direct = "a direct message to an agent"
			hidden = slices.Concat(slices.Collect(maps.Values(open)), slices.Collect(maps.Values(dismissed)),
				[]string{rig.replyTo(t, open[direct]), rig.replyTo(t, dismissed[direct])})
		}
	}
	hiddenRows := func() string {
		t.Helper()
		var rows string
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select coalesce(string_agg(mark, ' ' order by mark), '') from (
				select d::text as mark from user_agent_comment_thread_dismissed d where d.login = $1 and d.comment_id = any($2::uuid[])
				union all
				select r::text from user_agent_reply_read r where r.login = $1 and r.reply_id = any($2::uuid[])
				union all
				select u::text from user_threads u where u.login = $1 and u.thread_id = any($2::uuid[])
			) marks`, seenReader, hidden).Scan(&rows); err != nil {
			t.Fatalf("read the marks on the private project's conversations: %v", err)
		}
		return rows
	}
	rig.makePrivate(t)
	const byType = "?type=question,comment,message"
	for _, write := range []struct {
		name, query, through string
		fields               map[string]any
	}{
		{"read", "", "read_through", nil},
		{"dismiss", "", "dismissed_through", nil},
		{"restore", "", "dismissed_through", map[string]any{"dismissed": false}},
		{"read by type", byType, "read_through", nil},
		{"dismiss by type", byType, "dismissed_through", nil},
		{"restore by type", byType, "dismissed_through", map[string]any{"dismissed": false}},
	} {
		send := func(who string) int {
			t.Helper()
			set := map[string]any{write.through: testserver.DatabaseNow(t, rig.database.Pool).UTC().Format(time.RFC3339Nano)}
			maps.Copy(set, write.fields)
			body := map[string]any{"filter": map[string]any{"kind": []string{"agent"}}, "set": set}
			if write.query != "" {
				delete(body, "filter")
			}
			answer := rig.send(t, http.MethodPatch, "/api/v2/me/marks"+write.query, body)
			if answer.Code != http.StatusOK {
				t.Fatalf("%s, %s: %d %s", who, write.name, answer.Code, answer.Body.String())
			}
			return apitest.DecodeBody[struct{ Updated int }](t, answer).Updated
		}
		rig.revoke(t)
		before := hiddenRows()
		off := send("off the list")
		if after := hiddenRows(); after != before {
			t.Errorf("%s by a caller off the list changed the private project's marks from %q to %q", write.name, before, after)
		}
		testserver.SeedMember(t, rig.database, rig.deps, seenReader, "full", countsPrivateProject)
		on := send("back on the list")
		if off == 0 || on != off {
			t.Errorf("%s changed %d conversations for the caller off the list and %d once back on it, want the same count above 0", write.name, off, on)
		}
		if after := hiddenRows(); after == before {
			t.Errorf("%s by a member of the private project left its marks at %q", write.name, before)
		}
	}
}

func seenMark(kind, id string, fields map[string]any) map[string]any {
	item := maps.Clone(fields)
	item["kind"], item["id"] = kind, id
	return item
}

// TestTheMarksListHoldsEveryKindOfMarkOnWhatItsCallerReads holds GET /api/v2/me/marks to the
// marks on what the caller reads now, in its items and its total: of each kind, of all kinds, and by id, at once and
// in each page.
func TestTheMarksListHoldsEveryKindOfMarkOnWhatItsCallerReads(t *testing.T) {
	t.Parallel()
	rig, require := newMarksListRig(t)
	require(rig, "while the reader reads both projects", countsPublicProject, countsPrivateProject)
}

// TestTheMarksListLeavesOutEveryKindOfMarkOnWhatItsCallerCannotRead holds the same reads to the marks that are left
// where the caller reads one project.
// An agent mark names only the session the caller marked, so it stays for the person, and not for
// their agent.
func TestTheMarksListLeavesOutEveryKindOfMarkOnWhatItsCallerCannotRead(t *testing.T) {
	t.Parallel()
	rig, require := newMarksListRig(t)
	require(rig.agent(t), "their agent for "+countsPublicProject, countsPublicProject)
	rig.revoke(t)
	require(rig, "after the reader lost "+countsPrivateProject, countsPublicProject)
}

func newMarksListRig(t *testing.T) (seenRig, func(rig seenRig, when string, projects ...string)) {
	t.Helper()
	rig := newSeenRig(t)
	marked := map[string]map[string]string{"issue": {}, "artifact": {}, "thread": {}, "message": {}, "ask": {}, "agent": {}}
	for project, session := range seenSessions {
		issue, document := rig.issue(t, project), rig.document(t, project)
		thread := rig.comments(t, "/api/v1/issues/"+issue+"/comments", seenWords[project], map[string]any{})
		ask := apitest.CreateAnswerListAsk(t, rig.handler, issue, "Which day do we ship?").ID
		message := rig.direct(t, project)
		rig.dismiss(t, "a direct message to an agent", message)
		answer := rig.send(t, http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": []map[string]any{
			seenMark("issue", issue, map[string]any{"pinned": true}),
			seenMark("artifact", document, map[string]any{"read_version": 1}),
			seenMark("thread", thread, map[string]any{"read_through": time.Now().UTC().Format(time.RFC3339Nano)}),
			seenMark("ask", ask, map[string]any{"snoozed_until": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}),
			seenMark("agent", session, map[string]any{"pinned": true}),
		}})
		if answer.Code != http.StatusOK {
			t.Fatalf("mark %s's items: %d %s", project, answer.Code, answer.Body.String())
		}
		for kind, id := range map[string]string{"issue": issue, "artifact": document, "thread": thread, "message": message, "ask": ask, "agent": session} {
			marked[kind][project] = id
		}
	}
	marked["answer"] = map[string]string{}
	for project := range seenSessions {
		marked["answer"][project] = rig.answerIn(t, project)
		apitest.RequireTaken(t, "agree with the answer of "+project, rig.send(t, http.MethodPatch, "/api/v2/me/marks",
			map[string]any{"items": []map[string]any{seenMark("answer", marked["answer"][project], map[string]any{"agreed": true})}}), http.StatusOK)
	}
	rig.makePrivate(t)
	return rig, func(rig seenRig, when string, projects ...string) {
		t.Helper()
		list := func(query string) ([]string, int) {
			t.Helper()
			response := rig.send(t, http.MethodGet, "/api/v2/me/marks?"+query, nil)
			if response.Code != http.StatusOK {
				t.Fatalf("%s, GET /api/v2/me/marks?%s: %d %s", when, query, response.Code, response.Body.String())
			}
			page := apitest.DecodeBody[struct {
				Items []struct {
					ID string `json:"id"`
				} `json:"items"`
				Total int `json:"total"`
			}](t, response)
			ids := []string{}
			for _, item := range page.Items {
				ids = append(ids, item.ID)
			}
			return ids, page.Total
		}
		read := func(query string, want []string, sizes ...int) {
			t.Helper()
			got, total := list(query)
			for _, size := range sizes {
				for offset := range len(want) + 2 {
					page, of := list(fmt.Sprintf("%s&limit=%d&offset=%d", query, size, offset))
					from := min(offset, len(got))
					if cut := got[from:min(from+size, len(got))]; !slices.Equal(page, cut) || of != len(want) {
						t.Errorf("%s, GET /api/v2/me/marks?%s names %v of %d in a page of %d from %d on, want %v of %d", when, query, page, of, size, offset, cut, len(want))
					}
				}
			}
			slices.Sort(got)
			want = slices.Sorted(slices.Values(want))
			if !slices.Equal(got, want) || total != len(want) {
				t.Errorf("%s, GET /api/v2/me/marks?%s names %v, total %d, want %v", when, query, got, total, want)
			}
		}
		var all, everyID, pinned []string
		for kind, ids := range marked {
			var want, asked []string
			for project, id := range ids {
				asked = append(asked, id)
				if kind == "agent" && rig.asAgent == nil || slices.Contains(projects, project) {
					want = append(want, id)
				}
			}
			read(url.Values{"kind": {kind}}.Encode(), want, 1)
			read(url.Values{"kind": {kind}, "ids": {strings.Join(asked, ",")}}.Encode(), want, 1)
			all, everyID = append(all, want...), append(everyID, asked...)
			if kind != "issue" && kind != "agent" {
				want = nil
			}
			read(url.Values{"kind": {kind}, "has": {"pinned"}}.Encode(), want, 1)
			read(url.Values{"kind": {kind}, "ids": {strings.Join(asked, ",")}, "has": {"pinned"}}.Encode(), want, 1)
			pinned = append(pinned, want...)
		}
		read("", all, 1, 2, 3, 5)
		read(url.Values{"ids": {strings.Join(everyID, ",")}}.Encode(), all, 1, 2, 3, 5)
		read("has=pinned", pinned, 1, 2, 3, 5)
		read(url.Values{"ids": {strings.Join(everyID, ",")}, "has": {"pinned"}}.Encode(), pinned, 1, 2, 3, 5)
	}
}

func TestTheMarksListUnderHasLeavesOutAPrivateProject(t *testing.T) {
	t.Parallel()
	rig := newSeenRig(t)
	issues := map[string]string{}
	for project := range seenSessions {
		issues[project] = rig.issue(t, project)
		apitest.RequireTaken(t, "pin "+issues[project],
			rig.send(t, http.MethodPatch, "/api/v2/me/marks/issue/"+issues[project], map[string]any{"pinned": true}), http.StatusOK)
		rig.direct(t, project)
	}
	rig.makePrivate(t)
	require := func(rig seenRig, when string, pinned, unread []string) {
		t.Helper()
		for has, want := range map[string][]string{"pinned": pinned, "unread_replies": unread, "pinned,unread_replies": slices.Concat(pinned, unread)} {
			want = slices.Compact(slices.Sorted(slices.Values(want)))
			for limit, rows := range map[int]int{200: len(want), 1: 1} {
				target := fmt.Sprintf("/api/v2/me/marks?has=%s&limit=%d", has, limit)
				response := rig.send(t, http.MethodGet, target, nil)
				apitest.RequireTaken(t, when+", GET "+target, response, http.StatusOK)
				page := apitest.DecodeBody[core.PageForTest[apiinbox.MarkV2ForTest]](t, response)
				got := []string{}
				for _, mark := range page.Items {
					got = append(got, mark.ID)
				}
				slices.Sort(got)
				if len(got) != rows || limit > 1 && !slices.Equal(got, want) {
					t.Errorf("%s, GET %s names %v, want %d of %v", when, target, got, rows, want)
				}
				if page.Total != len(want) {
					t.Errorf("%s, GET %s: total %d, want %d", when, target, page.Total, len(want))
				}
			}
		}
	}
	publicIssue, publicSession := []string{issues[countsPublicProject]}, []string{seenSessions[countsPublicProject]}
	require(rig, "while the reader reads both projects", slices.Collect(maps.Values(issues)), slices.Collect(maps.Values(seenSessions)))
	require(rig.agent(t), "their agent for "+countsPublicProject, publicIssue, publicSession)
	rig.revoke(t)
	require(rig, "after the reader lost "+countsPrivateProject, publicIssue, publicSession)
	private := seenSessions[countsPrivateProject]
	apitest.RequireTaken(t, "pin "+private, rig.send(t, http.MethodPatch, "/api/v2/me/marks/agent/"+private, map[string]any{"pinned": true}), http.StatusOK)
	require(rig, "with the reader's own pin of "+private, append(publicIssue, private), publicSession)
}

// TestAnAgentMarkCountsNoReplyItsCallerCannotRead: the replies of a session whose conversation the
// caller cannot read are in no count of theirs. The person's own pin of such a session stays, and
// their agent for another project gets the session as one that nobody marked, and so does their
// personal token once they are off the list.
func TestAnAgentMarkCountsNoReplyItsCallerCannotRead(t *testing.T) {
	t.Parallel()
	rig := newSeenRig(t)
	for project := range seenSessions {
		rig.direct(t, project)
	}
	rig.makePrivate(t)
	public, private := seenSessions[countsPublicProject], seenSessions[countsPrivateProject]
	require := func(rig seenRig, when string, want map[string]int) {
		t.Helper()
		response := rig.send(t, http.MethodGet, "/api/v2/me/marks?kind=agent", nil)
		if response.Code != http.StatusOK {
			t.Fatalf("%s, the agent marks: %d %s", when, response.Code, response.Body.String())
		}
		got := map[string]int{}
		for _, mark := range apitest.DecodeBody[core.PageForTest[apiinbox.MarkV2ForTest]](t, response).Items {
			got[mark.ID] = *mark.UnreadReplies
		}
		if !maps.Equal(got, want) {
			t.Errorf("%s, the agent marks count the unread replies %v, want %v", when, got, want)
		}
		v1 := map[string]int{}
		for session, state := range apitest.DecodeBody[apiinbox.UserAgentStatesForTest](t, rig.send(t, http.MethodGet, "/api/v1/me/agents/state", nil)) {
			v1[session] = state.UnreadReplies
		}
		if !maps.Equal(v1, want) {
			t.Errorf("%s, v1's agent states count the unread replies %v, want %v", when, v1, want)
		}
		one := apitest.DecodeBody[apiinbox.MarkV2ForTest](t, rig.send(t, http.MethodGet, "/api/v2/me/marks/agent/"+private, nil))
		if one.UnreadReplies == nil || *one.UnreadReplies != want[private] {
			t.Errorf("%s, the mark on %s: %+v, want %d unread replies", when, private, one, want[private])
		}
	}
	require(rig, "while the reader reads both projects", map[string]int{public: 1, private: 1})
	require(rig.agent(t), "their agent for "+countsPublicProject, map[string]int{public: 1})
	token := rig.personalToken(t)
	require(token, "their personal token while the reader reads both projects", map[string]int{public: 1, private: 1})
	if pinned := rig.send(t, http.MethodPatch, "/api/v2/me/marks/agent/"+private, map[string]any{"pinned": true}); pinned.Code != http.StatusOK {
		t.Fatalf("pin %s: %d %s", private, pinned.Code, pinned.Body.String())
	}
	agent := rig.agent(t)
	require(agent, "their agent for "+countsPublicProject+", after the pin", map[string]int{public: 1})
	if one := apitest.DecodeBody[apiinbox.MarkV2ForTest](t, agent.send(t, http.MethodGet, "/api/v2/me/marks/agent/"+private, nil)); one.Pinned == nil || *one.Pinned {
		t.Errorf("their agent for %s reads the pin of %s: %+v", countsPublicProject, private, one)
	}
	rig.revoke(t)
	require(rig, "after the reader lost "+countsPrivateProject, map[string]int{public: 1, private: 0})
	require(token, "their personal token after the reader lost "+countsPrivateProject, map[string]int{public: 1})
	if one := apitest.DecodeBody[apiinbox.MarkV2ForTest](t, token.send(t, http.MethodGet, "/api/v2/me/marks/agent/"+private, nil)); one.Pinned == nil || *one.Pinned {
		t.Errorf("their personal token reads the pin of %s after the reader lost %s: %+v", private, countsPrivateProject, one)
	}
	written := rig.send(t, http.MethodPut, "/api/v1/me/agents/"+private+"/state", map[string]any{"pinned": true})
	if state := apitest.DecodeBody[apiinbox.UserAgentStateForTest](t, written); state.PinnedAt == nil || state.UnreadReplies != 0 {
		t.Errorf("after the reader lost %s, v1's write of the state of %s answers %d %+v, want its pin and no unread reply",
			countsPrivateProject, private, written.Code, state)
	}
	if cleared := rig.send(t, http.MethodPatch, "/api/v2/me/marks/agent/"+private, map[string]any{"pinned": false}); cleared.Code != http.StatusOK {
		t.Fatalf("unpin %s: %d %s", private, cleared.Code, cleared.Body.String())
	}
	require(rig, "with no mark of theirs on "+private, map[string]int{public: 1})
}

var seenMarkTables = []string{
	"user_threads", "user_agent_comment_thread_dismissed", "user_ask_snooze", "user_document_reads", "user_issue_state", "user_agent_state",
	"user_agent_read", "user_agent_reply_read", "user_agent_pin", "agreements",
}

func (rig seenRig) storedMarks(t *testing.T) map[string]string {
	t.Helper()
	rows := map[string]string{}
	for _, table := range seenMarkTables {
		var held string
		if err := rig.database.Pool.QueryRow(t.Context(),
			`select coalesce(string_agg(t::text, ' ' order by t::text), '') from `+table+` t where t.login = $1`, seenReader).Scan(&held); err != nil {
			t.Fatalf("read the reader's rows of %s: %v", table, err)
		}
		rows[table] = held
	}
	var events int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from events where actor->>'id' = $1`, seenReader).Scan(&events); err != nil {
		t.Fatalf("count the reader's events: %v", err)
	}
	rows["events"] = strconv.Itoa(events)
	return rows
}

type seenMarkTarget struct {
	kind, hidden, missing string
	mark                  map[string]any
}

func (rig seenRig) markTargets(t *testing.T) map[string]seenMarkTarget {
	t.Helper()
	word := seenWords[countsPrivateProject]
	private, document := rig.issue(t, countsPrivateProject), rig.document(t, countsPrivateProject)
	direct, file := rig.direct(t, countsPrivateProject), rig.sessionFile(t, countsPrivateProject)
	reply := rig.replyTo(t, direct)
	ask := apitest.CreateAnswerListAsk(t, rig.handler, private, "Who lights the "+word+"?").ID
	comment := rig.comments(t, "/api/v1/issues/"+private+"/comments", word, map[string]any{})
	remark := rig.comments(t, "/api/v1/artifacts/"+document+"/comments", word, map[string]any{})
	message := rig.issueMessage(t, private, word)
	read := map[string]any{"read_through": time.Now().UTC().Format(time.RFC3339Nano)}
	return map[string]seenMarkTarget{
		"document":              {"artifact", document, uuid.NewString(), map[string]any{"read_version": 1}},
		"file of an agent":      {"artifact", file, uuid.NewString(), map[string]any{"read_version": 1}},
		"issue":                 {"issue", private, countsPublicProject + "-9999", map[string]any{"pinned": true}},
		"question":              {"ask", ask, uuid.NewString(), map[string]any{"snoozed_until": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}},
		"direct message":        {"message", direct, uuid.NewString(), map[string]any{"dismissed": true, "newest_reply": reply, "unread_replies": []string{reply}}},
		"direct conversation":   {"thread", direct, uuid.NewString(), read},
		"thread of a question":  {"thread", ask, uuid.NewString(), read},
		"comment on an issue":   {"thread", comment, uuid.NewString(), read},
		"comment on a document": {"thread", remark, uuid.NewString(), read},
		"message on an issue":   {"thread", message, uuid.NewString(), read},
	}
}

// TestMarksAnswerAHiddenTargetAsAMissingOneAndWriteNothing sends each read and write of a mark on each
// kind of target twice. A member of the private project gets it done. Their agent for another project,
// and the same caller once off the list, get what a target nothing holds gets, and no row of theirs
// changes. The direct message is the caller's own.
func TestMarksAnswerAHiddenTargetAsAMissingOneAndWriteNothing(t *testing.T) {
	t.Parallel()
	rig := newSeenRig(t)
	public, targets := rig.issue(t, countsPublicProject), rig.markTargets(t)
	answer := rig.answerIn(t, countsPrivateProject)
	rig.makePrivate(t)
	reader, agent := rig, rig.agent(t)
	readable := seenMark("issue", public, map[string]any{"pinned": true})
	type request struct {
		target, name string
		send         func(id string) *httptest.ResponseRecorder
	}
	var requests []request
	for name, target := range targets {
		one := "/api/v2/me/marks/" + target.kind + "/"
		many := func(before ...map[string]any) func(id string) *httptest.ResponseRecorder {
			return func(id string) *httptest.ResponseRecorder {
				return rig.send(t, http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": append(slices.Clone(before), seenMark(target.kind, id, target.mark))})
			}
		}
		requests = append(requests,
			request{name, "PATCH one", func(id string) *httptest.ResponseRecorder {
				return rig.send(t, http.MethodPatch, one+id, target.mark)
			}},
			request{name, "GET one", func(id string) *httptest.ResponseRecorder { return rig.send(t, http.MethodGet, one+id, nil) }},
			request{name, "PATCH many", many()},
			request{name, "PATCH many after a readable one", many(readable)})
	}
	requests = append(requests, request{"issue", "PUT /api/v1/me/issues/{key}/state", func(id string) *httptest.ResponseRecorder {
		return rig.send(t, http.MethodPut, "/api/v1/me/issues/"+id+"/state", map[string]any{"pinned": true})
	}})
	targets["answer"] = seenMarkTarget{"answer", answer, "999999999", map[string]any{"agreed": true}}
	for name, before := range map[string][]map[string]any{"PATCH many": nil, "PATCH many after a readable one": {readable}} {
		requests = append(requests, request{"answer", name, func(id string) *httptest.ResponseRecorder {
			return rig.send(t, http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": append(slices.Clone(before), seenMark("answer", id, targets["answer"].mark))})
		}})
	}
	for _, asked := range requests {
		if answer := asked.send(targets[asked.target].hidden); answer.Code != http.StatusOK {
			t.Errorf("%s of the %s as a member of its project: %d %s, want 200", asked.name, asked.target, answer.Code, answer.Body.String())
		}
	}
	requireRefused := func(who string) {
		t.Helper()
		before := rig.storedMarks(t)
		for _, asked := range requests {
			target := targets[asked.target]
			refused, absent := asked.send(target.hidden), asked.send(target.missing)
			if absent.Code != http.StatusNotFound {
				t.Errorf("%s, %s of a missing %s: %d %s, want 404", who, asked.name, asked.target, absent.Code, absent.Body.String())
			}
			for _, difference := range apitest.AnswerDifferences(refused, absent, strings.NewReplacer(target.missing, target.hidden)) {
				t.Errorf("%s, %s of the hidden %s: %s", who, asked.name, asked.target, difference)
			}
			if after := rig.storedMarks(t); !maps.Equal(after, before) {
				t.Errorf("%s, %s of the hidden and the missing %s changed the reader's rows from %v to %v", who, asked.name, asked.target, before, after)
			}
		}
	}
	rig = agent
	requireRefused("the reader's agent for " + countsPublicProject)
	rig = reader
	rig.revoke(t)
	requireRefused("the reader off the list")
}

func TestAMarkIsFoundByEachFormOfItsTargetsID(t *testing.T) {
	t.Parallel()
	rig := newSeenRig(t)
	targets := rig.markTargets(t)
	for name, stored := range map[string]string{"document": `"read_version":1`, "question": `"snoozed_until":"`, "direct message": `"dismissed":true`, "comment on an issue": `"read_through":"`} {
		target, want := targets[name], ""
		one := "/api/v2/me/marks/" + target.kind + "/"
		if written := rig.send(t, http.MethodPatch, one+strings.ToUpper(target.hidden), target.mark); written.Code != http.StatusOK || !strings.Contains(written.Body.String(), stored) {
			t.Errorf("PATCH %s%s: %d %s, want the mark it stored, with %s", one, strings.ToUpper(target.hidden), written.Code, written.Body.String(), stored)
		}
		for _, id := range []string{target.hidden, strings.ToUpper(target.hidden), "urn:uuid:" + target.hidden} {
			read := rig.send(t, http.MethodGet, one+id, nil)
			if want = cmp.Or(want, read.Body.String()); read.Code != http.StatusOK || read.Body.String() != want || !strings.Contains(want, stored) {
				t.Errorf("GET %s%s: %d %s, want %s", one, id, read.Code, read.Body.String(), want)
			}
		}
	}
}

type repeatedMark struct {
	name            string
	target          seenMarkTarget
	send            func(path string, body map[string]any, key string) *httptest.ResponseRecorder
	many, reply     bool
	beside          map[string]any
	status, missing int
	key, missingKey string
	first           *httptest.ResponseRecorder
}

type repeatedMarks struct {
	seenRig
	public            string
	asPerson, asToken func(path string, body map[string]any, key string) *httptest.ResponseRecorder
	writes, own       []*repeatedMark
}

func (marks *repeatedMarks) sendTo(asked *repeatedMark, id, key string) *httptest.ResponseRecorder {
	mark := asked.target.mark
	if asked.reply {
		id, mark = seenSessions[countsPrivateProject], map[string]any{"read_replies": []string{id}}
	}
	if asked.many {
		items := []map[string]any{seenMark("issue", marks.public, map[string]any{"pinned": true}), seenMark(asked.target.kind, id, mark)}
		if asked.beside != nil {
			items = append(items, asked.beside)
		}
		return asked.send("/api/v2/me/marks", map[string]any{"items": items}, key)
	}
	return asked.send("/api/v2/me/marks/"+asked.target.kind+"/"+id, mark, key)
}

func newRepeatedMarks(t *testing.T) *repeatedMarks {
	t.Helper()
	rig := newSeenRig(t)
	targets, reply := rig.markTargets(t), rig.replyTo(t, rig.direct(t, countsPrivateProject))
	public, stale := rig.issue(t, countsPublicProject), rig.issue(t, countsPrivateProject)
	answer := seenMarkTarget{"answer", rig.answerIn(t, countsPrivateProject), "999999999", map[string]any{"agreed": true}}
	deleted := testserver.CreateIssueDocument(t, rig.handler, stale, "Plan", "# Plan\n\nStep one.\n").ID
	apitest.MarkDeleted(t, rig.database, deleted, 1)
	version, sequence := map[string]any{"read_version": 1}, map[string]any{"pinned": true, "seq": 1}
	if answer := rig.send(t, http.MethodPatch, "/api/v2/me/marks/issue/"+stale, sequence); answer.Code != http.StatusOK {
		t.Fatalf("the issue's first mark: %d %s, want 200", answer.Code, answer.Body.String())
	}
	rig.makePrivate(t)
	token := testserver.PersonalTokenOwnedBy(t, rig.database, seenReader, model.ScopePerson)
	apitest.SeedExec(t, rig.database, "list both projects on the reader's token", `update agent_tokens set projects = $1 where owner = $2`,
		[]string{countsPublicProject, countsPrivateProject}, seenReader)
	marks := &repeatedMarks{seenRig: rig, public: public}
	marks.asPerson = func(path string, body map[string]any, key string) *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, rig.handler, http.MethodPatch, path, body, seenReader, key)
	}
	marks.asToken = func(path string, body map[string]any, key string) *httptest.ResponseRecorder {
		request := apitest.NewDispatchRequest(t, http.MethodPatch, path, body, "")
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		answer := httptest.NewRecorder()
		rig.handler.ServeHTTP(answer, request)
		return answer
	}
	for _, many := range []bool{false, true} {
		for name, target := range targets {
			marks.writes = append(marks.writes, &repeatedMark{name: "the person's mark of a " + name, target: target, send: marks.asPerson, many: many, status: http.StatusOK, missing: http.StatusNotFound})
		}
		session := seenMarkTarget{"agent", seenSessions[countsPrivateProject], "no-such-session", map[string]any{"pinned": true}}
		marks.writes = append(marks.writes,
			&repeatedMark{name: "their token's mark of an agent", target: session, send: marks.asToken, many: many, status: http.StatusOK, missing: http.StatusForbidden},
			&repeatedMark{name: "the person's mark of an agent's reply", target: seenMarkTarget{kind: "agent", hidden: reply, missing: uuid.NewString()},
				send: marks.asPerson, many: many, reply: true, status: http.StatusOK, missing: http.StatusBadRequest},
			&repeatedMark{name: "the person's mark of a deleted document", target: seenMarkTarget{"artifact", deleted, uuid.NewString(), version},
				send: marks.asPerson, many: many, status: http.StatusGone, missing: http.StatusNotFound},
			&repeatedMark{name: "the person's mark that is behind the stored one", target: seenMarkTarget{"issue", stale, countsPublicProject + "-9999", sequence},
				send: marks.asPerson, many: many, status: http.StatusConflict, missing: http.StatusNotFound})
		marks.own = append(marks.own, &repeatedMark{name: "the person's mark of an agent", target: session, send: marks.asPerson, many: many, status: http.StatusOK, missing: http.StatusOK})
	}
	marks.writes = append(marks.writes, &repeatedMark{name: "the person's agreement with an answer", target: answer, send: marks.asPerson, many: true, status: http.StatusOK, missing: http.StatusNotFound})
	for name, target := range targets {
		marks.writes = append(marks.writes,
			&repeatedMark{name: "the person's mark of a " + name + " beside a missing issue", target: target, send: marks.asPerson, many: true,
				beside: seenMark("issue", countsPublicProject+"-9998", map[string]any{"pinned": true}), status: http.StatusNotFound, missing: http.StatusNotFound},
			&repeatedMark{name: "the person's mark of a " + name + " beside an unknown reply", target: target, send: marks.asPerson, many: true,
				beside: seenMark("agent", seenSessions[countsPublicProject], map[string]any{"read_replies": []string{uuid.NewString()}}), status: http.StatusBadRequest, missing: http.StatusNotFound})
	}
	for _, asked := range slices.Concat(marks.writes, marks.own) {
		if asked.many {
			asked.name += " in a list"
		}
		asked.key, asked.missingKey = uuid.NewString(), uuid.NewString()
		if asked.first = marks.sendTo(asked, asked.target.hidden, asked.key); asked.first.Code != asked.status || apitest.Replayed(asked.first) {
			t.Fatalf("%s as a member of its project: %d %s, want %d of a first write", asked.name, asked.first.Code, asked.first.Body.String(), asked.status)
		}
		if absent := marks.sendTo(asked, asked.target.missing, asked.missingKey); absent.Code != asked.missing {
			t.Fatalf("%s that is missing: %d %s, want %d", asked.name, absent.Code, absent.Body.String(), asked.missing)
		}
	}
	return marks
}

func requireKeptAnswer(t *testing.T, what string, again, first *httptest.ResponseRecorder) {
	t.Helper()
	if !apitest.Replayed(again) || again.Code != first.Code || again.Body.String() != first.Body.String() {
		t.Errorf("%s repeats: %d %s, want the first answer %d %s", what, again.Code, again.Body.String(), first.Code, first.Body.String())
	}
}

func (marks *repeatedMarks) requireAllKept(t *testing.T, who string, writes []*repeatedMark) {
	t.Helper()
	for _, asked := range writes {
		requireKeptAnswer(t, who+", "+asked.name, marks.sendTo(asked, asked.target.hidden, asked.key), asked.first)
	}
}

// TestARepeatedMarkGetsItsFirstAnswerFromItsWriterAlone repeats each mark of a member of the private project: they get
// the first answer, a refusal too, and their token never gets the answer to a mark that they wrote themselves.
func TestARepeatedMarkGetsItsFirstAnswerFromItsWriterAlone(t *testing.T) {
	t.Parallel()
	marks := newRepeatedMarks(t)
	marks.requireAllKept(t, "a member", marks.writes)
	for _, asked := range marks.writes {
		if asked.target.kind == "agent" {
			continue
		}
		other, want := *asked, "ANSWER_NOT_KEPT"
		other.send = marks.asToken
		if asked.first.Code != http.StatusOK && asked.first.Code != http.StatusConflict {
			want, _ = testserver.RefusalOf(t, asked.first)
		}
		again := marks.sendTo(&other, other.target.hidden, other.key)
		if code, _ := testserver.RefusalOf(t, again); code != want || again.Code != asked.first.Code {
			t.Errorf("their token repeats %s: %d %s, want %d %s", other.name, again.Code, again.Body.String(), asked.first.Code, want)
		}
	}
}

// TestARepeatedMarkOfAHiddenTargetAnswersAsOneOfAMissingTarget repeats each mark once its writer is off the private
// project's list: it gets what a repeated mark of a missing target gets, and no row of theirs changes. A mark that names
// no hidden target still gets its first answer, and so does every mark once they are on the list again.
func TestARepeatedMarkOfAHiddenTargetAnswersAsOneOfAMissingTarget(t *testing.T) {
	t.Parallel()
	marks := newRepeatedMarks(t)
	filter, filterKey := map[string]any{"filter": map[string]any{}, "set": map[string]any{"dismissed": false}}, uuid.NewString()
	narrowed := marks.asPerson("/api/v2/me/marks", filter, filterKey)
	if narrowed.Code != http.StatusOK {
		t.Fatalf("the person's mark by a filter: %d %s, want 200", narrowed.Code, narrowed.Body.String())
	}
	marks.requireAllKept(t, "a member", marks.writes)
	marks.revoke(t)
	before := marks.storedMarks(t)
	for _, asked := range marks.writes {
		again, absent := marks.sendTo(asked, asked.target.hidden, asked.key), marks.sendTo(asked, asked.target.missing, asked.missingKey)
		if absent.Code != asked.missing || !apitest.Replayed(absent) {
			t.Errorf("the repeat of %s that is missing: %d %s, want the kept %d", asked.name, absent.Code, absent.Body.String(), asked.missing)
		}
		for _, difference := range apitest.AnswerDifferences(again, absent, strings.NewReplacer(asked.target.missing, asked.target.hidden, asked.missingKey, asked.key)) {
			t.Errorf("off the list, the repeat of %s: %s", asked.name, difference)
		}
	}
	for _, asked := range slices.Concat(marks.writes, marks.own) {
		other := *asked
		other.send = marks.asToken
		again, absent := marks.sendTo(&other, other.target.hidden, other.key), marks.sendTo(&other, other.target.missing, other.missingKey)
		for _, difference := range apitest.AnswerDifferences(again, absent, strings.NewReplacer(other.target.missing, other.target.hidden, other.missingKey, other.key)) {
			t.Errorf("off the list, their token's repeat of %s: %s", other.name, difference)
		}
	}
	marks.requireAllKept(t, "off the list", marks.own)
	requireKeptAnswer(t, "off the list, the mark by a filter", marks.asPerson("/api/v2/me/marks", filter, filterKey), narrowed)
	if after := marks.storedMarks(t); !maps.Equal(after, before) {
		t.Errorf("the repeats changed the reader's rows from %v to %v", before, after)
	}
	testserver.SeedMember(t, marks.database, marks.deps, seenReader, "full", countsPrivateProject)
	marks.requireAllKept(t, "a member again", marks.writes)
}

// TestARepeatedMarkAsksWhoActsBeforeItsTarget repeats a token's marks of a hidden and of a missing document after the
// session that both name went to another person. That refusal comes first for both, so they get one answer.
func TestARepeatedMarkAsksWhoActsBeforeItsTarget(t *testing.T) {
	t.Parallel()
	rig := newSeenRig(t)
	const session = "s3"
	apitest.SeedExec(t, rig.database, "the session's person", `insert into session_owners (session_id, login) values ($1, $2)`, session, seenReader)
	hidden, missing := rig.document(t, countsPrivateProject), uuid.NewString()
	rig.makePrivate(t)
	token := testserver.PersonalTokenOwnedBy(t, rig.database, seenReader, model.ScopePerson)
	apitest.SeedExec(t, rig.database, "list the private project on the reader's token", `update agent_tokens set projects = $1 where owner = $2`,
		[]string{countsPrivateProject}, seenReader)
	mark := func(document, key string) *httptest.ResponseRecorder {
		t.Helper()
		request := apitest.NewDispatchRequest(t, http.MethodPatch, "/api/v2/me/marks/artifact/"+document+"?session="+session, map[string]any{"read_version": 1}, "")
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		answer := httptest.NewRecorder()
		rig.handler.ServeHTTP(answer, request)
		return answer
	}
	hiddenKey, missingKey := uuid.NewString(), uuid.NewString()
	if first, absent := mark(hidden, hiddenKey), mark(missing, missingKey); first.Code != http.StatusOK || absent.Code != http.StatusNotFound {
		t.Fatalf("the first marks: %d %s and %d %s, want 200 and 404", first.Code, first.Body.String(), absent.Code, absent.Body.String())
	}
	rig.revoke(t)
	apitest.SeedExec(t, rig.database, "the session goes to another person", `insert into session_owners (session_id, login) values ($1, 'carol')`, session)
	again, absent := mark(hidden, hiddenKey), mark(missing, missingKey)
	if code, _ := testserver.RefusalOf(t, absent); absent.Code != http.StatusForbidden || code != "ACTOR_SESSION_MISMATCH" {
		t.Errorf("the repeat of the missing one: %d %s, want 403 ACTOR_SESSION_MISMATCH", absent.Code, absent.Body.String())
	}
	for _, difference := range apitest.AnswerDifferences(again, absent, strings.NewReplacer(missing, hidden, missingKey, hiddenKey)) {
		t.Errorf("the repeat: %s", difference)
	}
}

// TestARepeatedMarkWhoseTargetTheServerCannotReadIsNoReplay repeats a mark while the read of its target fails. The
// answer is a failure of the server and no kept one, so it doesn't say that it was replayed.
func TestARepeatedMarkWhoseTargetTheServerCannotReadIsNoReplay(t *testing.T) {
	t.Parallel()
	rig := newSeenRig(t)
	direct := rig.markTargets(t)["direct message"]
	rig.makePrivate(t)
	writes := []struct {
		path, key string
		body      map[string]any
	}{
		{"/api/v2/me/marks/message/" + direct.hidden, uuid.NewString(), direct.mark},
		{"/api/v2/me/marks", uuid.NewString(), map[string]any{"items": []map[string]any{seenMark("message", direct.hidden, direct.mark)}}},
	}
	for _, write := range writes {
		if first := apitest.KeyedRequest(t, rig.handler, http.MethodPatch, write.path, write.body, seenReader, write.key); first.Code != http.StatusOK {
			t.Fatalf("the first PATCH %s: %d %s, want 200", write.path, first.Code, first.Body.String())
		}
	}
	apitest.SeedExec(t, rig.database, "make the messages unreadable", `alter table comments rename to unreadable_comments`)
	for _, write := range writes {
		if again := apitest.KeyedRequest(t, rig.handler, http.MethodPatch, write.path, write.body, seenReader, write.key); again.Code != http.StatusInternalServerError || apitest.Replayed(again) {
			t.Errorf("PATCH %s repeats: %d %s, replayed %t, want a 500 that is no replay", write.path, again.Code, again.Body.String(), apitest.Replayed(again))
		}
	}
}

// TestAnAgentMarkTakesNoReplyItsCallerCannotRead marks a reply of a session read by its id. A member of
// the private project reads the reply, so the mark is written. Once they are off the list it is refused
// in the words of a session nothing holds, and no row of theirs changes.
func TestAnAgentMarkTakesNoReplyItsCallerCannotRead(t *testing.T) {
	t.Parallel()
	rig := newSeenRig(t)
	const unknown = "no-such-session"
	session := seenSessions[countsPrivateProject]
	first, second := rig.replyTo(t, rig.direct(t, countsPrivateProject)), rig.replyTo(t, rig.direct(t, countsPrivateProject))
	rig.makePrivate(t)
	requests := map[string]func(session, reply string) *httptest.ResponseRecorder{
		"PATCH one": func(session, reply string) *httptest.ResponseRecorder {
			return rig.send(t, http.MethodPatch, "/api/v2/me/marks/agent/"+session, map[string]any{"read_replies": []string{reply}})
		},
		"PATCH many": func(session, reply string) *httptest.ResponseRecorder {
			return rig.send(t, http.MethodPatch, "/api/v2/me/marks", map[string]any{
				"items": []map[string]any{seenMark("agent", session, map[string]any{"read_replies": []string{reply}})}})
		},
		"PUT /api/v1/me/agents/{session_id}/state": func(session, reply string) *httptest.ResponseRecorder {
			return rig.send(t, http.MethodPut, "/api/v1/me/agents/"+session+"/state", map[string]any{"read_replies": []string{reply}})
		},
	}
	for name, send := range requests {
		if answer := send(session, first); answer.Code != http.StatusOK {
			t.Errorf("%s as a member of the session's project: %d %s, want 200", name, answer.Code, answer.Body.String())
		}
	}
	rig.revoke(t)
	before := rig.storedMarks(t)
	for name, send := range requests {
		refused, absent := send(session, second), send(unknown, second)
		if absent.Code != http.StatusBadRequest {
			t.Errorf("%s of a session nothing holds: %d %s, want 400", name, absent.Code, absent.Body.String())
		}
		for _, difference := range apitest.AnswerDifferences(refused, absent, strings.NewReplacer(unknown, session)) {
			t.Errorf("%s of the hidden session: %s", name, difference)
		}
		if after := rig.storedMarks(t); !maps.Equal(after, before) {
			t.Errorf("%s of the hidden and the unknown session changed the reader's rows from %v to %v", name, before, after)
		}
	}
}

// TestNoOtherCredentialMarksASessionItCannotRead: a mark names what the person marked, so their token and
// their agent write none on a session that they do not read, and learn nothing of it. The person's own
// sign-in still does, for the session that their list keeps a pin of.
func TestNoOtherCredentialMarksASessionItCannotRead(t *testing.T) {
	t.Parallel()
	rig := newSeenRig(t)
	const unknown = "no-such-session"
	public, private := seenSessions[countsPublicProject], seenSessions[countsPrivateProject]
	rig.direct(t, countsPrivateProject)
	pin := map[string]any{"pinned": true}
	requests := map[string]func(rig seenRig, session string) *httptest.ResponseRecorder{
		"PATCH one": func(rig seenRig, session string) *httptest.ResponseRecorder {
			return rig.send(t, http.MethodPatch, "/api/v2/me/marks/agent/"+session, pin)
		},
		"PATCH many": func(rig seenRig, session string) *httptest.ResponseRecorder {
			return rig.send(t, http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": []map[string]any{seenMark("agent", session, pin)}})
		},
		"PUT /api/v1/me/agents/{session_id}/state": func(rig seenRig, session string) *httptest.ResponseRecorder {
			return rig.send(t, http.MethodPut, "/api/v1/me/agents/"+session+"/state", pin)
		},
	}
	token := rig.personalToken(t)
	requireWritten := func(rig seenRig, who string, sessions ...string) {
		t.Helper()
		for name, send := range requests {
			for _, session := range sessions {
				if answer := send(rig, session); answer.Code != http.StatusOK {
					t.Errorf("%s, %s of %s: %d %s, want 200", who, name, session, answer.Code, answer.Body.String())
				}
			}
		}
	}
	requireWritten(token, "while no project is private", public, private, unknown)
	rig.makePrivate(t)
	requireWritten(token, "the token of a member of the private project", public, private)
	rig.revoke(t)
	requireWritten(token, "the token of the person off the list", public)
	for who, caller := range map[string]seenRig{"their token": token, "their agent": rig.agent(t)} {
		readable := seenMark("issue", rig.issue(t, countsPublicProject), pin)
		requests["PATCH many after a readable one"] = func(rig seenRig, session string) *httptest.ResponseRecorder {
			return rig.send(t, http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": []map[string]any{readable, seenMark("agent", session, pin)}})
		}
		before := rig.storedMarks(t)
		for name, send := range requests {
			refused, absent := send(caller, private), send(caller, unknown)
			if absent.Code != http.StatusForbidden || !strings.Contains(absent.Body.String(), "SESSION_SCOPE") {
				t.Errorf("%s, %s of a session nothing holds: %d %s, want 403 SESSION_SCOPE", who, name, absent.Code, absent.Body.String())
			}
			for _, difference := range apitest.AnswerDifferences(refused, absent, strings.NewReplacer(unknown, private)) {
				t.Errorf("%s, %s of the hidden session: %s", who, name, difference)
			}
			if after := rig.storedMarks(t); !maps.Equal(after, before) {
				t.Errorf("%s, %s of the hidden and the unknown session changed the person's rows from %v to %v", who, name, before, after)
			}
		}
		alone := caller.send(t, http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": []map[string]any{readable}})
		if alone.Code != http.StatusOK {
			t.Errorf("%s, PATCH many of the readable one alone: %d %s, want 200", who, alone.Code, alone.Body.String())
		}
	}
	requireWritten(rig, "the person off the list, at their own sign-in", private)
}
