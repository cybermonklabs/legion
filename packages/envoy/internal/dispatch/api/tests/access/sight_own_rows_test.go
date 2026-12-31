//go:build testhooks

package access_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	read := func(login, path string) string {
		t.Helper()
		response := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, path, nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s as %s: %d %s", path, login, response.Code, response.Body.String())
		}
		return response.Body.String()
	}
	listed := func(login, path string) ownList {
		t.Helper()
		var list ownList
		if err := json.Unmarshal([]byte(read(login, path)), &list); err != nil {
			t.Fatalf("GET %s as %s: %v", path, login, err)
		}
		return list
	}
	both, seen := []string{apitest.SightHidden, apitest.SightSeen}, []string{apitest.SightSeen}
	for _, list := range []struct {
		path, field string
		each        int
		of          func(ownRows) map[string]string
	}{
		{"/api/v1/me/answers", "ask_id", 2, func(rows ownRows) map[string]string { return rows.answered }},
		{"/api/v2/me/answers", "ask_id", 2, func(rows ownRows) map[string]string { return rows.answered }},
		{"/api/v1/me/reviews", "id", 1, func(rows ownRows) map[string]string { return rows.reviewed }},
		{"/api/v1/me/agreements", "ask_id", 1, func(rows ownRows) map[string]string { return rows.agreed }},
	} {
		for login, projects := range map[string][]string{apitest.SightOutsider: seen, apitest.SightControl: both} {
			var want []string
			for _, project := range projects {
				want = append(want, slices.Repeat([]string{list.of(written[login])[project]}, list.each)...)
			}
			var got []string
			for offset := range len(want) + 1 {
				page := listed(login, fmt.Sprintf("%s?limit=1&offset=%d", list.path, offset))
				for _, row := range page.all() {
					id, _ := row[list.field].(string)
					got = append(got, id)
				}
				if past := offset == len(want); len(page.all()) > 1 || !past && page.Total != len(want) {
					t.Errorf("GET %s, row %d, as %s: %d rows of %d, want one of %d", list.path, offset, login, len(page.all()), page.Total, len(want))
				}
			}
			slices.Sort(want)
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Errorf("GET %s as %s, page by page: %v, want %v", list.path, login, got, want)
			}
		}
	}
	for _, path := range []string{"/api/v1/me/answers", "/api/v1/me/reviews"} {
		for login, root := range map[string]string{apitest.SightOutsider: "", apitest.SightControl: f.Hidden.Issue} {
			row := listed(login, path+"?project="+apitest.SightSeen).all()[0]
			if named, _ := row["root"].(string); named != root {
				t.Errorf("GET %s as %s: SEEN's row names the root %q, want %q", path, login, named, root)
			}
			if parent, _ := row["parent_issue_key"].(string); path == "/api/v1/me/reviews" && parent != root {
				t.Errorf("GET %s as %s: SEEN's row names the parent %q, want %q", path, login, parent, root)
			}
		}
		hidden, missing := read(apitest.SightOutsider, path+"?root="+f.Hidden.Issue), read(apitest.SightOutsider, path+"?root="+apitest.SightHidden+"-1999999999")
		if hidden != missing {
			t.Errorf("GET %s under HIDDEN's issue as %s: %s, and under one nobody holds: %s", path, apitest.SightOutsider, hidden, missing)
		}
		if control := listed(apitest.SightControl, path+"?root="+f.Hidden.Issue); control.Total == 0 {
			t.Errorf("GET %s under HIDDEN's issue as %s, who reads HIDDEN, lists nothing", path, apitest.SightControl)
		}
	}
	apitest.SeedExec(t, f.Rig.Database, "pin HIDDEN's session for a person who does not read it",
		`insert into user_agent_pin (login, session_id, pinned_at) values ($1, $2, now())`, apitest.SightOutsider, f.HiddenSession)
	for login, unread := range map[string]int{apitest.SightOutsider: 0, apitest.SightControl: 1} {
		var issues map[string]any
		if err := json.Unmarshal([]byte(read(login, "/api/v1/me/state")), &issues); err != nil {
			t.Fatal(err)
		}
		_, hidden := issues[f.Hidden.Issue]
		if _, child := issues[written[login].child]; !child || hidden != (unread == 1) || len(issues) != 1+unread {
			t.Errorf("GET /api/v1/me/state as %s: %v, want SEEN's issue and %d of HIDDEN", login, issues, unread)
		}
		var agents core.UserAgentStatesForTest
		if err := json.Unmarshal([]byte(read(login, "/api/v1/me/agents/state")), &agents); err != nil {
			t.Fatal(err)
		}
		if state := agents[f.HiddenSession]; len(agents) != 1 || state.PinnedAt == nil || state.UnreadReplies != unread {
			t.Errorf("GET /api/v1/me/agents/state as %s: %+v, want their own pin and %d unread replies", login, agents, unread)
		}
		var open struct {
			Asks []struct {
				Priority *int    `json:"resolved_priority"`
				From     *string `json:"priority_from"`
				Owner    struct {
					Issue struct {
						Key string `json:"key"`
					} `json:"issue"`
				} `json:"owner"`
			} `json:"asks"`
		}
		if err := json.Unmarshal([]byte(read(login, "/api/v1/asks/open?project="+apitest.SightSeen)), &open); err != nil {
			t.Fatal(err)
		}
		inherited := 0
		for _, ask := range open.Asks {
			if ask.Owner.Issue.Key != written[login].child {
				continue
			}
			inherited++
			if ask.Priority == nil || *ask.Priority != 1 || (ask.From != nil && *ask.From == f.Hidden.Issue) != (unread == 1) {
				t.Errorf("GET /api/v1/asks/open as %s: an ask of SEEN's child has the priority %v from %v", login, ask.Priority, ask.From)
			}
		}
		if inherited == 0 {
			t.Errorf("GET /api/v1/asks/open as %s lists no ask of SEEN's child", login)
		}
	}
	for login, conversations := range map[string]int{apitest.SightOutsider: 0, apitest.SightControl: 1} {
		for _, state := range []string{"inbox", "unread"} {
			var inbox struct {
				Items []struct {
					Kind   string         `json:"kind"`
					Ask    map[string]any `json:"ask"`
					Thread map[string]any `json:"thread"`
				} `json:"items"`
				Counts api.MeInboxCountsForTest `json:"counts"`
			}
			body := read(login, "/api/v2/me/inbox?state="+state)
			if err := json.Unmarshal([]byte(body), &inbox); err != nil {
				t.Fatal(err)
			}
			unread, agents, inherited := 0, 0, 0
			for _, item := range inbox.Items {
				row := item.Ask
				if item.Kind == "thread" {
					row, unread = item.Thread, unread+1
				}
				if session, _ := row["session"].(map[string]any); session["id"] == f.HiddenSession {
					agents++
				}
				issue, _ := row["issue"].(map[string]any)
				if issue["key"] != written[login].child {
					continue
				}
				inherited++
				from, _ := row["priority_from"].(string)
				if resolved, _ := row["resolved_priority"].(float64); resolved != 1 || (from == f.Hidden.Issue) != (conversations == 1) {
					t.Errorf("%s's %s Inbox: an entry of SEEN's child has the priority %v from %q", login, state, row["resolved_priority"], from)
				}
			}
			if agents != conversations || strings.Contains(body, ownReply) != (conversations == 1) {
				t.Errorf("%s's %s Inbox holds %d conversations with HIDDEN's session, want %d: %s", login, state, agents, conversations, body)
			}
			if inherited < 2 {
				t.Errorf("%s's %s Inbox holds %d entries of SEEN's child, want its ask and its thread", login, state, inherited)
			}
			if state == "unread" && inbox.Counts.ThreadsUnread != unread {
				t.Errorf("%s's Inbox counts %d unread threads and lists %d", login, inbox.Counts.ThreadsUnread, unread)
			}
			counted := struct {
				Counts api.MeInboxCountsForTest `json:"counts"`
			}{}
			if err := json.Unmarshal([]byte(read(login, "/api/v2/me/inbox?shape=counts")), &counted); err != nil {
				t.Fatal(err)
			}
			if fmt.Sprint(counted.Counts) != fmt.Sprint(inbox.Counts) {
				t.Errorf("%s's Inbox counts %+v alone and %+v beside its entries", login, counted.Counts, inbox.Counts)
			}
		}
	}
}
