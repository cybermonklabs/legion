//go:build testhooks

package rest_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	apiMoveInbox "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/inbox"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/platform"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestTheSenderAgreesWithTheInboxCount(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	clock := clocktest.New(time.Now().UTC().Truncate(time.Second))
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: clock})
	const project = "WAIT"
	const privateProject = "HUSH"
	apitest.CreateTestProject(t, handler, project, privateProject)
	people := []string{"alice", "bob"}

	personRequest := func(method, target string, body any, login string, want int) *httptest.ResponseRecorder {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, method, target, body, login)
		if response.Code != want {
			t.Fatalf("%s %s as %s: status=%d body=%s, want %d", method, target, login, response.Code, response.Body.String(), want)
		}
		return response
	}
	makeIssue := func(project, title, assignee string) model.Issue {
		t.Helper()
		return apitest.RequireCreatedIssue(t, personRequest(http.MethodPost, "/api/v1/issues", map[string]any{
			"project": project, "title": title, "spec": "A spec", "assignee": assignee,
		}, "alice", http.StatusCreated))
	}
	agentWrite := func(target string, body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		body["actor"] = apitest.SessionActor()
		response := apitest.SessionRequest(t, handler, http.MethodPost, target, body)
		if response.Code != http.StatusCreated {
			t.Fatalf("POST %s as the agent: status=%d body=%s, want 201", target, response.Code, response.Body.String())
		}
		return response
	}

	check := func(step, askID, wantLogin string) platform.WaitingPair {
		t.Helper()
		now := clock.Now()
		type key struct{ ask, login string }
		want := map[key]bool{}
		for _, login := range people {
			inbox := personRequest(http.MethodGet, "/api/v1/inbox", nil, login, http.StatusOK)
			rows := apitest.DecodeBody[[]struct {
				ID string `json:"id"`
				core.InboxCountRowForTest
			}](t, inbox)
			count := 0
			for _, row := range rows {
				if row.WaitingOn == "human" && row.WaitingOnPerson == login &&
					(row.SnoozedUntil == nil || !row.SnoozedUntil.After(now)) {
					want[key{row.ID, login}] = true
					count++
				}
			}
			countResponse := personRequest(http.MethodGet, "/api/v2/me/asks/waiting-count", nil, login, http.StatusOK)
			if got := apitest.DecodeBody[apiMoveInbox.AsksWaitingCountForTest](t, countResponse).Count; got != count {
				t.Errorf("%s: Inbox count for %s = %d, want %d from the Inbox rows", step, login, got, count)
			}
			whole := apitest.DecodeBody[struct {
				Items []struct {
					Ask *struct {
						ID string `json:"id"`
						core.InboxCountRowForTest
					} `json:"ask"`
				} `json:"items"`
				Counts apiMoveInbox.MeInboxCountsForTest `json:"counts"`
			}](t, personRequest(http.MethodGet, "/api/v2/me/inbox", nil, login, http.StatusOK))
			listed, awakeInTheDatabase := 0, 0
			for _, item := range whole.Items {
				if item.Ask == nil || item.Ask.WaitingOn != "human" {
					continue
				}
				if item.Ask.SnoozedUntil == nil || !item.Ask.SnoozedUntil.After(time.Now()) {
					awakeInTheDatabase++
				}
				if item.Ask.SnoozedUntil == nil || !item.Ask.SnoozedUntil.After(now) {
					listed++
					if !want[key{item.Ask.ID, login}] {
						t.Errorf("%s: the whole Inbox of %s lists ask %s, which GET /api/v1/inbox does not", step, login, item.Ask.ID)
					}
				}
			}
			if listed != count || whole.Counts.AsksWaiting != awakeInTheDatabase {
				t.Errorf("%s: the whole Inbox of %s lists %d asks and counts %d, want %d and %d", step, login, listed, whole.Counts.AsksWaiting, count, awakeInTheDatabase)
			}
			if waits := want[key{askID, login}]; waits != (login == wantLogin) {
				t.Errorf("%s: Inbox says ask %s waits on %s = %t, want %t", step, askID, login, waits, login == wantLogin)
			}
			waits, err := platform.AskWaitsOn(ctx, database.Pool, askID, login, now)
			if err != nil || waits != (login == wantLogin) {
				t.Errorf("%s: AskWaitsOn(%s, %s) = %t, %v; want %t, nil", step, askID, login, waits, err, login == wantLogin)
			}
		}
		pairs, err := platform.WaitingPairs(ctx, database.Pool, people, now)
		if err != nil {
			t.Fatalf("%s: WaitingPairs: %v", step, err)
		}
		got := make(map[key]bool, len(pairs))
		var moved platform.WaitingPair
		for _, pair := range pairs {
			k := key{pair.AskID, pair.Login}
			if got[k] {
				t.Errorf("%s: WaitingPairs returned %v twice", step, k)
			}
			got[k] = true
			if pair.AskID == askID && pair.Login == wantLogin {
				moved = pair
			}
		}
		if !maps.Equal(got, want) {
			t.Errorf("%s: WaitingPairs returned %v, want Inbox's %v", step, got, want)
		}
		return moved
	}

	issue := makeIssue(project, "Release plan", "alice")
	issuePath := "/api/v1/issues/" + issue.Key
	ask := apitest.CreateIssueAsk(t, handler, issue.Key, "Which checks go first?")
	pair := check("ask.opened from a new ask", ask, "alice")
	if pair.ProjectKey != project || pair.IssueKey == nil || *pair.IssueKey != issue.Key ||
		pair.IssueTitle == nil || *pair.IssueTitle != issue.Title || pair.Question != "Which checks go first?" ||
		pair.DocumentSlug != nil || pair.DocumentName != nil {
		t.Errorf("issue ask projection = %+v", pair)
	}

	approvalPath := "/api/v1/artifacts/" + issue.PrimaryArtifactID + "/approval-requests"
	approval := func(summary string) string {
		t.Helper()
		return apitest.DecodeBody[struct{ Ask model.Ask }](t, agentWrite(approvalPath, map[string]any{"summary": summary})).Ask.ID
	}
	approvalID := approval("Sets the order of the checks.")
	check("ask.opened from an approval request", approvalID, "alice")
	if _, err := apitest.ReplaceDocumentText(database, deps.Docs, issue.PrimaryArtifactID, "A revised spec",
		model.Actor{Kind: "session", ID: apitest.SessionActor()["id"].(string)}); err != nil {
		t.Fatalf("revise the document under review: %v", err)
	}
	personRequest(http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/versions",
		map[string]any{"summary": "Revised"}, "alice", http.StatusCreated)
	check("ask.edited from a new approval version", approvalID, "")
	if got := approval("Adds the rollback budget."); got != approvalID {
		t.Fatalf("hand-back opened %s, want the approval request %s", got, approvalID)
	}
	check("ask.handed_back", approvalID, "alice")

	agentWrite(issuePath+"/comments", map[string]any{"body": "Still working on it.", "ask_id": ask, "turn": "agent"})
	check("agent's turn", ask, "")
	agentWrite(issuePath+"/comments", map[string]any{"body": "Please choose the order.", "ask_id": ask, "turn": "human"})
	check("comment.created gives the human the turn", ask, "alice")
	apitest.HandAskOn(t, handler, ask, "bob", "alice")
	check("ask.asked_of", ask, "bob")
	for _, tc := range []struct {
		name   string
		logins []string
	}{
		{"only the requested person", []string{"alice"}},
		{"one person named repeatedly in mixed case", []string{" ALICE ", "Alice", "Alice"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pairs, err := platform.WaitingPairs(ctx, database.Pool, tc.logins, clock.Now())
			if err != nil {
				t.Fatal(err)
			}
			if len(pairs) != 1 || pairs[0].AskID != approvalID || pairs[0].Login != "alice" {
				t.Errorf("WaitingPairs(%q) = %+v, want only Alice's approval %s", tc.logins, pairs, approvalID)
			}
		})
	}
	for _, tc := range []struct {
		name   string
		logins []string
	}{
		{"blank logins", []string{"", " \t"}},
		{"empty login list", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pairs, err := platform.WaitingPairs(ctx, nil, tc.logins, clock.Now())
			if err != nil || len(pairs) != 0 {
				t.Errorf("WaitingPairs(%q) = %+v, %v; want no pairs and no error", tc.logins, pairs, err)
			}
		})
	}

	until := clock.Now().Add(time.Hour)
	personRequest(http.MethodPatch, "/api/v2/me/marks/ask/"+ask,
		map[string]string{"snoozed_until": until.Format(time.RFC3339)}, "bob", http.StatusOK)
	check("snoozed", ask, "")
	clock.Advance(time.Hour)
	check("snooze ends without a write", ask, "bob")

	reopened := makeIssue(project, "Reopen this release", "alice")
	reopenedAsk := apitest.CreateIssueAsk(t, handler, reopened.Key, "Can we release now?")
	apitest.CloseIssue(t, handler, reopened.Key)
	check("issue close withdraws the ask", reopenedAsk, "")
	personRequest(http.MethodPatch, "/api/v1/issues/"+reopened.Key, map[string]any{"status": "todo"}, "alice", http.StatusOK)
	if opened := apitest.AskEventCounts(t, handler, reopened.Key, reopenedAsk)["ask.opened"]; opened != 2 {
		t.Fatalf("reopened issue's ask has %d opening events, want one initial and one restored", opened)
	}
	check("issue.updated and ask.opened from reopening an issue", reopenedAsk, "alice")
	personRequest(http.MethodPatch, "/api/v1/issues/"+reopened.Key, map[string]any{"assignee": "bob"}, "alice", http.StatusOK)
	check("issue.updated from changing the assignee", reopenedAsk, "bob")

	apitest.SeedExec(t, database, "close the issue without withdrawing its ask",
		`update issues set status = 'done', closed_at = now() where key = $1`, reopened.Key)
	check("open ask on a closed issue", reopenedAsk, "")

	unassigned := makeIssue(project, "Use the default assignee", "alice")
	apitest.UnassignIssue(t, handler, unassigned.Key)
	defaultAsk := apitest.CreateIssueAsk(t, handler, unassigned.Key, "Who takes this one?")
	check("before changing the project default", defaultAsk, "alice")
	apitest.PutDefaultAssignee(t, handler, project, "bob")
	check("settings.project_default_assignee.updated", defaultAsk, "bob")

	document := testserver.CreateProjectDocument(t, handler, project, "Runbook", "# Runbook\n\nStep one.\n")
	docAsk := apitest.DecodeBody[model.Ask](t, agentWrite("/api/v1/artifacts/"+document.ID+"/asks", map[string]any{
		"question": "Does step one still hold?",
	})).ID
	if pair := check("ask on a project document", docAsk, "bob"); pair.ProjectKey != project ||
		pair.DocumentSlug == nil || *pair.DocumentSlug != document.Slug || pair.DocumentName == nil ||
		*pair.DocumentName != document.Name || pair.IssueKey != nil || pair.IssueTitle != nil ||
		pair.Question != "Does step one still hold?" {
		t.Errorf("project document ask projection = %+v", pair)
	}

	privateIssue := makeIssue(privateProject, "Restrict access to these notes", "bob")
	privateAsk := apitest.CreateIssueAsk(t, handler, privateIssue.Key, "Which notes can we publish?")
	check("before the project becomes private", privateAsk, "bob")
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	owner := model.Actor{Kind: "user", ID: "alice"}
	if _, _, err := access.SetOwner(ctx, tx, deps.Events, privateProject, owner.ID, owner); err != nil {
		t.Fatalf("give the project to alice: %v", err)
	}
	if _, _, err := access.SetVisibility(ctx, tx, deps.Events, privateProject, model.ProjectPrivate, owner); err != nil {
		t.Fatalf("make the project private: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	check("recipient cannot read the private project", privateAsk, "")
	asked := apitest.DecodeBody[model.Ask](t, personRequest(http.MethodPost, "/api/v1/issues/"+privateIssue.Key+"/asks", map[string]any{
		"question": "May the notes go out today?", "asked_of": "bob",
	}, "alice", http.StatusCreated)).ID
	check("asked of a person who cannot read the project", asked, "")
	apitest.SeedExec(t, database, "list bob on the private project",
		`insert into project_access (project_key, principal_kind, principal, added_by) values ($1, 'person', 'bob', '{"kind":"user","id":"alice"}')`, privateProject)
	check("the person asked is on the project's list", asked, "bob")
	check("the assignee is on the project's list", privateAsk, "bob")
}

func TestTheSenderChecksAccessToAConversationFile(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	ctx, now := testwait.Context(t), time.Now()

	var askID string
	if err := database.Pool.QueryRow(ctx, `
		with file as (
			insert into artifacts (session_id, slug, name, kind, created_by, last_seq)
			values ($1, 'notes-png', 'notes.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text), 1)
			returning id, created_by
		), opened as (
			insert into asks (artifact_id, author, question, asked_of)
			select id, created_by, 'Can you review the notes?', 'bob' from file
			returning id, artifact_id, author, question, asked_of, state, created_at
		)
		insert into events (artifact_id, seq, type, actor, payload, notify, created_at)
		select artifact_id, 1, 'ask.opened', author, to_jsonb(opened), false, created_at
		from opened returning payload->>'id'`, apitest.ConversationSession).Scan(&askID); err != nil {
		t.Fatalf("store the ask on a project-less conversation file: %v", err)
	}

	check := func() {
		t.Helper()
		pairs, err := platform.WaitingPairs(ctx, database.Pool, []string{"alice", "bob"}, now)
		if err != nil {
			t.Fatalf("read conversation pairs: %v", err)
		}
		pushed := make(map[string]bool)
		for _, pair := range pairs {
			if pair.Login != "bob" || pair.AskID != askID || pair.ProjectKey != "" ||
				pair.DocumentSlug == nil || *pair.DocumentSlug != "notes-png" {
				t.Errorf("unexpected waiting pair: %+v", pair)
			}
			pushed[pair.AskID] = true
		}
		inbox := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox", nil, "bob")
		apitest.RequirePushAnswer(t, inbox, http.StatusOK, "")
		listed := make(map[string]bool)
		for _, row := range apitest.DecodeBody[[]struct {
			ID string `json:"id"`
			core.InboxCountRowForTest
		}](t, inbox) {
			if core.InboxCountRowWaitsOnForTest(row.InboxCountRowForTest, "bob", now) {
				listed[row.ID] = true
			}
		}
		if !maps.Equal(listed, pushed) || len(pairs) != len(pushed) {
			t.Errorf("Bob's Inbox waits %v and sender pairs %+v disagree", listed, pairs)
		}
		if len(listed) != 1 || !listed[askID] {
			t.Errorf("Bob's Inbox waits %v, want only %s", listed, askID)
		}
		if got, err := platform.AskWaitsOn(ctx, database.Pool, askID, "bob", now); err != nil || got != listed[askID] {
			t.Errorf("AskWaitsOn(%s, bob) = %t, %v; want %t, nil", askID, got, err, listed[askID])
		}
		count := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/asks/waiting-count", nil, "bob")
		apitest.RequirePushAnswer(t, count, http.StatusOK, "")
		if got := apitest.DecodeBody[apiMoveInbox.AsksWaitingCountForTest](t, count).Count; got != len(listed) {
			t.Errorf("Bob's Inbox listed %v and counted %d", listed, got)
		}
		unified := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/inbox?shape=counts", nil, "bob")
		apitest.RequirePushAnswer(t, unified, http.StatusOK, "")
		if got := apitest.DecodeBody[apiMoveInbox.MeInboxForTest](t, unified).Counts.AsksWaiting; got != len(listed) {
			t.Errorf("Bob's Inbox listed %v and the unified Inbox counted %d", listed, got)
		}
	}
	check()
	apitest.SeedExec(t, database, "make bob a restricted member",
		`update people set member_kind = 'restricted' where email = 'bob'`)
	for _, path := range []string{"/api/v1/inbox", "/api/v2/me/asks/waiting-count", "/api/v2/me/inbox", "/api/v2/me/inbox?shape=counts"} {
		apitest.RequirePushAnswer(t, apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "bob"), http.StatusForbidden, "RESTRICTED_MEMBER")
	}
	if pairs, err := platform.WaitingPairs(ctx, database.Pool, []string{"alice", "bob"}, now); err != nil || len(pairs) != 0 {
		t.Errorf("waiting pairs after Bob became restricted = %+v, %v; want none", pairs, err)
	}
	if got, err := platform.AskWaitsOn(ctx, database.Pool, askID, "bob", now); err != nil || got {
		t.Errorf("pre-send recheck after Bob became restricted = %t, %v; want false, nil", got, err)
	}
}
