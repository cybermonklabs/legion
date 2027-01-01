//go:build testhooks

package access_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"

	apiinbox "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/inbox"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apptest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type ownRows struct {
	child                      string
	answered, agreed, reviewed map[string]string
	conversation               string
}

const (
	ownQuestion = "Which quay does the plum ship take?"
	ownMessage  = "Does the plum ship sail tonight?"
	ownReply    = "The plum ship sails at nine."
)

func writtenAs(t *testing.T, handler http.Handler, want int, method, path string, body any, as string) map[string]any {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, method, path, body, as)
	if response.Code != want {
		t.Fatalf("%s %s as %s: %d %s, want %d", method, path, as, response.Code, response.Body.String(), want)
	}
	return apitest.DecodeBody[map[string]any](t, response)
}

func writtenID(t *testing.T, written map[string]any) string {
	t.Helper()
	value, _ := written["id"].(string)
	if value == "" {
		t.Fatalf("a write answered no id: %v", written)
	}
	return value
}

func seedConversation(t *testing.T, f *testserver.SightFixture, login string) string {
	t.Helper()
	apitest.SeedExec(t, f.Rig.Database, "tie HIDDEN's session to a person who reads HIDDEN",
		`insert into session_owners (session_id, login) values ($1, $2) on conflict do nothing`, f.HiddenSession, apitest.SightControl)
	posted := apitest.PostAgentMessage(t, f.Rig.Handler, f.HiddenSession, map[string]any{"body": ownMessage, "delivery": "aside"}, login)
	if posted.Code != http.StatusCreated {
		t.Fatalf("%s writes to HIDDEN's session: %d %s", login, posted.Code, posted.Body.String())
	}
	root := apitest.DecodeBody[model.Message](t, posted).ID
	replied := apitest.BearerRequest(t, f.Rig.Handler, http.MethodPost, "/api/v1/messages/"+root+"/reply?follow_up=true", map[string]any{
		"actor": map[string]any{"kind": "session", "id": f.HiddenSession}, "attempt": 1, "body": ownReply,
	})
	if replied.Code != http.StatusCreated {
		t.Fatalf("HIDDEN's session answers %s: %d %s", login, replied.Code, replied.Body.String())
	}
	return root
}

func seedOwnRows(t *testing.T, f *testserver.SightFixture, login string) ownRows {
	t.Helper()
	handler, database := f.Rig.Handler, f.Rig.Database
	testserver.SeedMember(t, database, f.Rig.Deps, login, "full", "")
	send := func(want int, method, path string, body any, as string) map[string]any {
		t.Helper()
		return writtenAs(t, handler, want, method, path, body, as)
	}
	id := func(written map[string]any) string {
		t.Helper()
		return writtenID(t, written)
	}
	send(http.StatusOK, http.MethodPatch, "/api/v1/issues/"+f.Hidden.Issue, map[string]any{"priority": 1}, "alice")
	rows := ownRows{answered: map[string]string{}, agreed: map[string]string{}, reviewed: map[string]string{}}
	rows.child = apitest.CreatedIssue(t, "file SEEN's issue under HIDDEN's for "+login, f.Rig.AsPerson(t, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": apitest.SightSeen, "title": "Under another", "spec": "# Spec\n\nA passage.", "parent": f.Hidden.Issue, "force": true})).Key
	documents := map[string]string{
		apitest.SightSeen:   f.Lookup(`select id::text from artifacts where issue_key = $1 order by created_at limit 1`, rows.child),
		apitest.SightHidden: f.Hidden.Document,
	}
	for project, issue := range map[string]string{apitest.SightSeen: rows.child, apitest.SightHidden: f.Hidden.Issue} {
		question := "Which way for the child?"
		if project == apitest.SightHidden {
			question = ownQuestion
		}
		asks := "/api/v1/issues/" + issue + "/asks"
		ask := func(of string) string {
			return id(send(http.StatusCreated, http.MethodPost, asks, map[string]any{"question": question, "asked_of": of}, "alice"))
		}
		answer := func(ask, by string) {
			send(http.StatusOK, http.MethodPost, "/api/v1/asks/"+ask+"/answer", map[string]any{"text": "This way.", "expected_edited_at": nil}, by)
		}
		ask(login)
		rows.answered[project] = ask(login)
		answer(rows.answered[project], login)
		send(http.StatusCreated, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
			map[string]any{"body": "And back again.", "ask_id": rows.answered[project]}, login)
		rows.agreed[project] = ask("alice")
		answer(rows.agreed[project], "alice")
		var event int64
		if err := database.Pool.QueryRow(t.Context(), `select max(id) from events where type = 'ask.answered' and payload->>'id' = $1`,
			rows.agreed[project]).Scan(&event); err != nil {
			t.Fatalf("find the answer to mark: %v", err)
		}
		send(http.StatusOK, http.MethodPut, "/api/v1/asks/"+rows.agreed[project]+"/agreement",
			map[string]any{"answer_event_id": event, "agreed": true}, login)
		rows.reviewed[project] = id(send(http.StatusCreated, http.MethodPost, "/api/v1/artifacts/"+documents[project]+"/reviews",
			map[string]any{"state": "approved"}, login))
		thread := id(send(http.StatusCreated, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A thread."}, login))
		send(http.StatusCreated, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "An answer.", "reply_to": thread}, "alice")
	}
	for _, issue := range []string{rows.child, f.Hidden.Issue} {
		send(http.StatusOK, http.MethodPut, "/api/v1/me/issues/"+issue+"/state", map[string]any{"pinned": true}, login)
	}
	send(http.StatusOK, http.MethodPut, "/api/v1/me/documents/"+f.Hidden.Document+"/read", map[string]any{"version": 1}, login)
	apitest.SeedExec(t, database, "hang the review of SEEN's document on HIDDEN's issue",
		`update artifact_reviews set parent_issue_key = $2 where id::text = $1`, rows.reviewed[apitest.SightSeen], f.Hidden.Issue)
	rows.conversation = seedConversation(t, f, login)
	if login == apitest.SightControl {
		send(http.StatusOK, http.MethodPut, "/api/v1/me/agents/"+f.HiddenSession+"/state", map[string]any{"pinned": true}, login)
	}
	f.WalkMarkers = append(f.WalkMarkers, rows.answered[apitest.SightHidden], rows.agreed[apitest.SightHidden], rows.reviewed[apitest.SightHidden],
		rows.conversation, ownQuestion, ownMessage, ownReply)
	return rows
}

type sightReader struct {
	name, login string
	hidden, own bool
	send        func(method, path string, body any) *httptest.ResponseRecorder
}

func sightReaders(t *testing.T, f *testserver.SightFixture) []sightReader {
	t.Helper()
	var readers []sightReader
	for _, login := range []string{apitest.SightOutsider, apitest.SightControl} {
		readers = append(readers, sightReader{login, login, login == apitest.SightControl, true, func(method, path string, body any) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, f.Rig.Handler, method, path, body, login)
		}})
	}
	return append(readers, sightAgents(t, f, apitest.SightControl)...)
}

func sightAgents(t *testing.T, f *testserver.SightFixture, login string) []sightReader {
	t.Helper()
	var readers []sightReader
	for name, projects := range map[string][]string{"that names SEEN": {apitest.SightSeen}, "that names no project": nil} {
		name = "an agent of " + login + " " + name
		caller := testserver.NewBrokerCaller(t)
		answer := apitest.LiveNamedToken(caller.Jkt)
		answer.Session, answer.Person, answer.Scope = strings.ReplaceAll(name, " ", "-"), login, oauthwire.ScopePerson
		answer.Projects, answer.ProjectScope = projects, ciphertoken.ProjectScopePerson
		f.Rig.Broker.Says(name, answer)
		readers = append(readers, sightReader{name, login, false, false, func(method, path string, body any) *httptest.ResponseRecorder {
			response := httptest.NewRecorder()
			f.Rig.Handler.ServeHTTP(response, caller.Presenting(t, method, path, name, body))
			return response
		}})
	}
	token := apitest.MintPersonalToken(t, f.Rig.Handler, login, "a reader", nil).Token
	return append(readers, sightReader{"a personal token of " + login, login, false, false, func(method, path string, body any) *httptest.ResponseRecorder {
		return apitest.AgentRequest(t, f.Rig.Handler, method, path, body, token)
	}})
}

type ownList struct {
	Rows, Items []map[string]any
	Total       int
}

func (list ownList) all() []map[string]any { return append(list.Rows, list.Items...) }

// TestAPersonsOwnListsLeaveOutAProjectTheyDoNotRead holds what the sight walk cannot tell of the lists
// of a person's own acts: that a page and its total count the rows that are left, that a filter by a
// hidden issue answers as one by an issue nobody holds, and that a row of SEEN stays whole but for the
// keys of HIDDEN's issues.
func TestAPersonsOwnListsLeaveOutAProjectTheyDoNotRead(t *testing.T) {
	t.Parallel()
	written := map[string]ownRows{}
	f := testserver.SightFixtureOn(t, sightTourRig(testserver.NewRouteTourServing(t, apptest.RegisterModules)), func(f *testserver.SightFixture) {
		for _, login := range []string{apitest.SightOutsider, apitest.SightControl} {
			written[login] = seedOwnRows(t, f, login)
		}
	})
	readers := sightReaders(t, f)
	read := func(reader sightReader, path string, into any) string {
		t.Helper()
		response := reader.send(http.MethodGet, path, nil)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s as %s: %d %s", path, reader.name, response.Code, response.Body.String())
		}
		if err := json.Unmarshal(response.Body.Bytes(), into); err != nil {
			t.Fatalf("GET %s as %s: %v", path, reader.name, err)
		}
		return response.Body.String()
	}
	listed := func(reader sightReader, path string) (list ownList) {
		t.Helper()
		read(reader, path, &list)
		return list
	}
	for _, list := range []struct {
		path, field string
		each        int
		of          func(ownRows) map[string]string
	}{
		{"/api/v1/me/answers", "ask_id", 2, func(rows ownRows) map[string]string { return rows.answered }},
		{"/api/v2/me/answers", "ask_id", 2, func(rows ownRows) map[string]string { return rows.answered }},
		{"/api/v1/me/reviews", "id", 1, func(rows ownRows) map[string]string { return rows.reviewed }},
		{"/api/v2/me/reviews", "id", 1, func(rows ownRows) map[string]string { return rows.reviewed }},
		{"/api/v1/me/agreements", "ask_id", 1, func(rows ownRows) map[string]string { return rows.agreed }},
	} {
		for _, reader := range readers {
			projects := []string{apitest.SightSeen}
			if reader.hidden {
				projects = append(projects, apitest.SightHidden)
			}
			var want []string
			for _, project := range projects {
				want = append(want, slices.Repeat([]string{list.of(written[reader.login])[project]}, list.each)...)
			}
			var got []string
			for offset := range len(want) + 1 {
				page := listed(reader, fmt.Sprintf("%s?limit=1&offset=%d", list.path, offset))
				for _, row := range page.all() {
					id, _ := row[list.field].(string)
					got = append(got, id)
				}
				rows := 1
				if offset == len(want) {
					rows = 0
				}
				if len(page.all()) != rows || rows == 1 && page.Total != len(want) {
					t.Errorf("GET %s, row %d, as %s: %d rows of %d, want %d of %d", list.path, offset, reader.name, len(page.all()), page.Total, rows, len(want))
				}
			}
			slices.Sort(want)
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Errorf("GET %s as %s, page by page: %v, want %v", list.path, reader.name, got, want)
			}
		}
	}
	for _, reader := range readers {
		apitest.SeedExec(t, f.Rig.Database, "give HIDDEN's issue to "+reader.login, `update issues set assignee = $2 where key = $1`, f.Hidden.Issue, reader.login)
		var parents string
		if err := f.Rig.Database.Pool.QueryRow(t.Context(), `
			insert into artifact_reviews (artifact_id, version, state, kind, actor)
			values ($1, 1, 'approved', 'parent_owner', '{"kind":"session","id":"ses_parent"}') returning id::text`,
			f.Lookup(`select id::text from artifacts where issue_key = $1 order by created_at limit 1`, f.Hidden.Issue)).Scan(&parents); err != nil {
			t.Fatalf("store the review of the document of HIDDEN's issue by its parent's architect: %v", err)
		}
		page := listed(reader, "/api/v1/me/reviews?project="+apitest.SightHidden)
		got := slices.ContainsFunc(page.all(), func(row map[string]any) bool { return row["id"] == parents })
		if want := map[bool]int{true: 2}[reader.hidden]; got != reader.hidden || len(page.all()) != want || page.Total != want {
			t.Errorf("GET /api/v1/me/reviews of HIDDEN as %s, who it is assigned to: %d rows of %d, the parent's review among them %t, want %d", reader.name, len(page.all()), page.Total, got, want)
		}
		apitest.SeedExec(t, f.Rig.Database, "take the parent's review back", `delete from artifact_reviews where id::text = $1`, parents)
	}
	for _, path := range []string{"/api/v1/me/answers", "/api/v2/me/answers", "/api/v1/me/reviews", "/api/v2/me/reviews"} {
		for _, reader := range readers {
			var above, root any = nil, written[reader.login].child
			if reader.hidden {
				above, root = f.Hidden.Issue, f.Hidden.Issue
			}
			row := listed(reader, path+"?project="+apitest.SightSeen).all()[0]
			if row["root"] != root {
				t.Errorf("GET %s as %s: SEEN's row names the root %v, want %v", path, reader.name, row["root"], root)
			}
			if strings.HasSuffix(path, "/me/reviews") && row["parent_issue_key"] != above {
				t.Errorf("GET %s as %s: SEEN's row names the parent %v, want %v", path, reader.name, row["parent_issue_key"], above)
			}
			if total := listed(reader, path+"?project="+apitest.SightHidden).Total; (total > 0) != reader.hidden {
				t.Errorf("GET %s of HIDDEN as %s: %d rows", path, reader.name, total)
			}
			var ignored ownList
			under, missing := read(reader, path+"?root="+f.Hidden.Issue, &ignored), read(reader, path+"?root="+apitest.SightHidden+"-1999999999", &ignored)
			if same := under == missing; same == reader.hidden {
				t.Errorf("GET %s under HIDDEN's issue as %s: %s, and under one nobody holds: %s", path, reader.name, under, missing)
			}
		}
	}
	apitest.SeedExec(t, f.Rig.Database, "pin HIDDEN's session for a person who does not read it",
		`insert into user_agent_pin (login, session_id, pinned_at) values ($1, $2, now())`, apitest.SightOutsider, f.HiddenSession)
	for _, reader := range append(slices.Clip(readers), sightAgents(t, f, apitest.SightOutsider)...) {
		child, unread := written[reader.login].child, 0
		var above any
		if reader.hidden {
			unread, above = 1, f.Hidden.Issue
		}
		var issues map[string]any
		read(reader, "/api/v1/me/state", &issues)
		_, hidden := issues[f.Hidden.Issue]
		if _, seen := issues[child]; !seen || hidden != reader.hidden || len(issues) != 1+unread {
			t.Errorf("GET /api/v1/me/state as %s: %v, want SEEN's issue and %d of HIDDEN", reader.name, issues, unread)
		}
		var agents apiinbox.UserAgentStatesForTest
		read(reader, "/api/v1/me/agents/state", &agents)
		if !reader.own {
			if len(agents) != 0 {
				t.Errorf("GET /api/v1/me/agents/state as %s: %+v, want none", reader.name, agents)
			}
		} else if state := agents[f.HiddenSession]; len(agents) != 1 || state.PinnedAt == nil || state.UnreadReplies != unread {
			t.Errorf("GET /api/v1/me/agents/state as %s: %+v, want their own pin and %d unread replies", reader.name, agents, unread)
		}
		var open struct {
			Asks []map[string]any `json:"asks"`
		}
		read(reader, "/api/v1/asks/open?project="+apitest.SightSeen, &open)
		inherited := 0
		for _, ask := range open.Asks {
			owner, _ := ask["owner"].(map[string]any)
			if issue, _ := owner["issue"].(map[string]any); issue["key"] != child {
				continue
			}
			inherited++
			if ask["resolved_priority"] != 1.0 || ask["priority_from"] != above {
				t.Errorf("GET /api/v1/asks/open as %s: an ask of SEEN's child has the priority %v from %v, want 1 from %v",
					reader.name, ask["resolved_priority"], ask["priority_from"], above)
			}
		}
		if inherited == 0 {
			t.Errorf("GET /api/v1/asks/open as %s lists no ask of SEEN's child", reader.name)
		}
		for _, state := range []string{"inbox", "unread"} {
			var inbox struct {
				Items []struct {
					Kind   string         `json:"kind"`
					Ask    map[string]any `json:"ask"`
					Thread map[string]any `json:"thread"`
				} `json:"items"`
				Counts apiinbox.MeInboxCountsForTest `json:"counts"`
			}
			body := read(reader, "/api/v2/me/inbox?state="+state, &inbox)
			threads, conversations, inherited := 0, 0, 0
			for _, item := range inbox.Items {
				row := item.Ask
				if item.Kind == "thread" {
					row, threads = item.Thread, threads+1
				}
				if session, _ := row["session"].(map[string]any); session["id"] == f.HiddenSession {
					conversations++
				}
				if issue, _ := row["issue"].(map[string]any); issue["key"] != child {
					continue
				}
				inherited++
				if row["resolved_priority"] != 1.0 || row["priority_from"] != above {
					t.Errorf("%s's %s Inbox: an entry of SEEN's child has the priority %v from %v, want 1 from %v",
						reader.name, state, row["resolved_priority"], row["priority_from"], above)
				}
			}
			if conversations != unread || strings.Contains(body, ownReply) != reader.hidden {
				t.Errorf("%s's %s Inbox holds %d conversations with HIDDEN's session, want %d: %s", reader.name, state, conversations, unread, body)
			}
			if inherited < 2 {
				t.Errorf("%s's %s Inbox holds %d entries of SEEN's child, want its ask and its thread", reader.name, state, inherited)
			}
			if state == "unread" && inbox.Counts.ThreadsUnread != threads {
				t.Errorf("%s's Inbox counts %d unread threads and lists %d", reader.name, inbox.Counts.ThreadsUnread, threads)
			}
			var counted struct {
				Counts apiinbox.MeInboxCountsForTest `json:"counts"`
			}
			read(reader, "/api/v2/me/inbox?shape=counts", &counted)
			if fmt.Sprint(counted.Counts) != fmt.Sprint(inbox.Counts) {
				t.Errorf("%s's Inbox counts %+v alone and %+v beside its entries", reader.name, counted.Counts, inbox.Counts)
			}
			var waiting struct{ Count int }
			read(reader, "/api/v2/me/asks/waiting-count", &waiting)
			if waiting.Count != inbox.Counts.AsksWaiting || waiting.Count == 0 {
				t.Errorf("GET /api/v2/me/asks/waiting-count as %s: %d, and their Inbox counts %d", reader.name, waiting.Count, inbox.Counts.AsksWaiting)
			}
		}
	}
}
