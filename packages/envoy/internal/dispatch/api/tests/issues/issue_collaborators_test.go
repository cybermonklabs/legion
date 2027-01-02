//go:build testhooks

package issues_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/nodes"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/plans"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type collaboratorsAnswer struct {
	nodes.IssueCollaboratorsForTest
}

func (a collaboratorsAnswer) person(t *testing.T, login string) (reasons []string, lastAt *string) {
	t.Helper()
	found := 0
	for _, row := range a.People {
		if row.Login == login {
			found++
			reasons, lastAt = row.Reasons, row.LastAt
		}
	}
	if found != 1 {
		t.Fatalf("people hold %d rows for %s, want 1: %+v", found, login, a.People)
	}
	return reasons, lastAt
}

func (a collaboratorsAnswer) logins() []string {
	logins := make([]string, len(a.People))
	for index, row := range a.People {
		logins[index] = row.Login
	}
	return logins
}

func (a collaboratorsAnswer) sessionIDs() []string {
	ids := make([]string, len(a.Agents))
	for index, row := range a.Agents {
		ids[index] = row.SessionID
	}
	return ids
}

func roleRecordedAt(t *testing.T, stored plans.IssueRoleHoldersForTest, role string) time.Time {
	t.Helper()
	for _, holder := range stored.Holders {
		if holder.Role == role {
			return holder.RecordedAt
		}
	}
	t.Fatalf("the stored set %+v holds no %s", stored, role)
	return time.Time{}
}

func readCollaborators(t *testing.T, handler http.Handler, key string) collaboratorsAnswer {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+key+"/collaborators", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read collaborators: status=%d body=%s", response.Code, response.Body.String())
	}
	read := apitest.DecodeBody[struct {
		IssueKey       string `json:"issue_key"`
		LegionRegistry string `json:"legion_registry"`
		Items          []struct {
			nodes.CollaboratorAgent
			Login string `json:"login"`
		} `json:"items"`
	}](t, response)
	if read.IssueKey != key {
		t.Fatalf("collaborators issue_key = %q, want %q", read.IssueKey, key)
	}
	answer := collaboratorsAnswer{nodes.IssueCollaboratorsForTest{IssueKey: read.IssueKey, LegionRegistry: read.LegionRegistry}}
	for _, row := range read.Items {
		switch row.Kind {
		case "user":
			answer.People = append(answer.People, nodes.CollaboratorPerson{Kind: row.Kind, Login: row.Login, Reasons: row.Reasons, LastAt: row.LastAt})
		case "session":
			answer.Agents = append(answer.Agents, row.CollaboratorAgent)
		default:
			t.Fatalf("collaborator %+v has kind %q, want user or session", row, row.Kind)
		}
	}
	return answer
}

func insertIssueEvent(t *testing.T, database *store.Store, key, eventType, actor string, at time.Time) {
	t.Helper()
	apitest.InsertEventRow(t, database, key, eventType, actor, "{}", at)
}

// Every source names its collaborator through the real write routes: the assignee, a claim, an
// anchored comment on the issue's spec, a message, an ask and its answer, a document edit, and
// the role holders the issue's daemon published, the tester held by one session, the reviewer
// by one session and then by another, and a role of the plan's own by one session, which comes
// after the roles every plan has; a session that holds a role and also posted is one agent
// carrying both; the daemon's lifecycle writer is nobody. The list holds the people and then the
// agents.
func TestIssueCollaboratorsListsEverySourceOncePerPersonAndSession(t *testing.T) {
	t.Parallel()
	listener := &testserver.CollaboratorsListener{}
	handler, database, _ := testserver.NewTestServer(t, listener.Serve(t))
	apitest.SeedPeople(t, database, "carol")
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Collaborators", "The quick brown fox")
	key := issue.Key
	testerAt := roleRecordedAt(t, testserver.PublishRoleHolders(t, handler, key, []issues.IssueRoleHolderForTest{{Role: "tester", Session: "ses-tester"}}), "tester")
	apitest.AwaitDatabasePast(t, database, testerAt)
	oldReviewerAt := roleRecordedAt(t, testserver.PublishRoleHolders(t, handler, key, []issues.IssueRoleHolderForTest{
		{Role: "tester", Session: "ses-tester"}, {Role: "reviewer", Session: "ses-old-reviewer"},
	}), "reviewer")
	apitest.AwaitDatabasePast(t, database, oldReviewerAt)
	newReviewerAt := roleRecordedAt(t, testserver.PublishRoleHolders(t, handler, key, []issues.IssueRoleHolderForTest{
		{Role: "code-checker", Session: "ses-code-checker"}, {Role: "tester", Session: "ses-tester"}, {Role: "reviewer", Session: "ses-new-reviewer"},
	}), "reviewer")

	apitest.WantStatus(t, "claim", apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
		"actor": apitest.ClaimActorBody("ses-claimer", "Implementer worker"),
	}), http.StatusOK)
	apitest.WantStatus(t, "bob's anchored comment", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{
		"body": "Why brown?", "anchor": map[string]any{"artifact": "spec", "quote": "brown"},
	}, "bob"), http.StatusCreated)
	apitest.WantStatus(t, "carol's message", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/messages", map[string]any{
		"body": "A note from carol",
	}, "carol"), http.StatusCreated)
	apitest.WantStatus(t, "the tester's message", apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/messages", map[string]any{
		"body": "Tests pass", "actor": apitest.ClaimActorBody("ses-tester", "stamped tester title"),
	}), http.StatusCreated)
	apitest.WantStatus(t, "the daemon's message", apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/messages", map[string]any{
		"body": "Legion moved the issue", "actor": map[string]any{"kind": "session", "id": "legion-daemon:TEST"},
	}), http.StatusCreated)
	asked := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/asks", map[string]any{
		"question": "Ship it?", "actor": map[string]any{"kind": "session", "id": "ses-asker"},
	})
	apitest.WantStatus(t, "ask", asked, http.StatusCreated)
	askID := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, asked).ID
	apitest.WantStatus(t, "alice's answer", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{
		"text": "Yes",
	}, "alice"), http.StatusOK)
	apitest.WantStatus(t, "document edit", apitest.BearerRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "replace", "find": "quick", "with": "slow"}}, "actor": map[string]any{"kind": "session", "id": "ses-editor"},
	}), http.StatusOK)

	sentBefore := listener.RequestCount()
	answer := readCollaborators(t, handler, key)
	if answer.LegionRegistry != "ok" {
		t.Fatalf("legion_registry = %q, want ok", answer.LegionRegistry)
	}
	if got := listener.RequestCount() - sentBefore; got != 0 {
		t.Fatalf("the collaborators read sent the listener %d requests, want none", got)
	}
	if got, want := answer.logins(), []string{"alice", "carol", "bob"}; !slices.Equal(got, want) {
		t.Fatalf("people = %v, want %v (newest last_at first)", got, want)
	}
	for login, want := range map[string][]string{
		"alice": {"assignee", "answered"},
		"bob":   {"posted"},
		"carol": {"posted"},
	} {
		reasons, lastAt := answer.person(t, login)
		if !slices.Equal(reasons, want) {
			t.Fatalf("%s reasons = %v, want %v", login, reasons, want)
		}
		if lastAt == nil {
			t.Fatalf("%s has no last_at", login)
		}
	}

	if got, want := answer.sessionIDs(), []string{
		"ses-tester", "ses-new-reviewer", "ses-old-reviewer", "ses-code-checker", "ses-editor", "ses-asker", "ses-claimer",
	}; !slices.Equal(got, want) {
		t.Fatalf("agents = %v, want %v: the role holders by role, each role newest first, then the others newest first, no daemon", got, want)
	}
	tester, newReviewer, oldReviewer, editor, asker, claimer := answer.Agents[0], answer.Agents[1], answer.Agents[2], answer.Agents[4], answer.Agents[5], answer.Agents[6]
	token := func(role string) string { return "legion-test-" + strings.ToLower(key) + "-" + role }
	if tester.Legion == nil || tester.Legion.Role != "tester" || tester.Legion.RoleToken != token("tester") ||
		tester.Legion.StartedAt != apiform.Timestamp(testerAt) || tester.Legion.ReplacedBy != nil || tester.Legion.ReplacedAt != nil {
		t.Fatalf("tester legion = %+v, want tester %s since %s, replaced by none", tester.Legion, token("tester"), apiform.Timestamp(testerAt))
	}
	if tester.Title == nil || *tester.Title != "stamped tester title" {
		t.Fatalf("tester title = %v, want the title it stamped", tester.Title)
	}
	if !slices.Equal(tester.Reasons, []string{"posted"}) || tester.LastAt == nil {
		t.Fatalf("tester, who posted and holds a role: reasons=%v last_at=%v", tester.Reasons, tester.LastAt)
	}
	if newReviewer.Legion == nil || newReviewer.Legion.Role != "reviewer" || newReviewer.Legion.RoleToken != token("reviewer") ||
		newReviewer.Legion.StartedAt != apiform.Timestamp(newReviewerAt) || newReviewer.Legion.ReplacedBy != nil || newReviewer.Legion.ReplacedAt != nil ||
		newReviewer.Reasons == nil || len(newReviewer.Reasons) != 0 || newReviewer.LastAt != nil || newReviewer.Title != nil {
		t.Fatalf("the current reviewer = %+v legion %+v, want the reviewer since %s, replaced by none, with an empty list of reasons and no title",
			newReviewer, newReviewer.Legion, apiform.Timestamp(newReviewerAt))
	}
	if oldReviewer.Legion == nil || oldReviewer.Legion.Role != "reviewer" || oldReviewer.Legion.RoleToken != token("reviewer") ||
		oldReviewer.Legion.StartedAt != apiform.Timestamp(oldReviewerAt) ||
		oldReviewer.Legion.ReplacedBy == nil || *oldReviewer.Legion.ReplacedBy != "ses-new-reviewer" ||
		oldReviewer.Legion.ReplacedAt == nil || *oldReviewer.Legion.ReplacedAt != apiform.Timestamp(newReviewerAt) {
		t.Fatalf("the replaced reviewer's legion = %+v, want the reviewer since %s, replaced by ses-new-reviewer at its start %s",
			oldReviewer.Legion, apiform.Timestamp(oldReviewerAt), apiform.Timestamp(newReviewerAt))
	}
	if !slices.Equal(editor.Reasons, []string{"posted"}) || editor.Legion != nil {
		t.Fatalf("editor = %+v", editor)
	}
	if !slices.Equal(asker.Reasons, []string{"posted"}) || asker.Legion != nil {
		t.Fatalf("asker = %+v", asker)
	}
	if !slices.Equal(claimer.Reasons, []string{"claimed"}) || claimer.Legion != nil {
		t.Fatalf("claimer = %+v", claimer)
	}
	if claimer.Title == nil || *claimer.Title != "Implementer worker" {
		t.Fatalf("claimer title = %v, want the newest stamped title", claimer.Title)
	}

	read := apitest.SessionRequest(t, handler, http.MethodGet, "/api/v2/issues/"+key+"/collaborators", nil)
	if read.Code != http.StatusOK || apitest.DecodeBody[collaboratorsAnswer](t, read).LegionRegistry != "ok" {
		t.Fatalf("agent read: status=%d body=%s", read.Code, read.Body.String())
	}

	type collaboratorsPage struct {
		Items []map[string]any `json:"items"`
		Total int              `json:"total"`
	}
	whole := apitest.DecodeBody[collaboratorsPage](t, read)
	var kinds []string
	for _, row := range whole.Items {
		kinds = append(kinds, fmt.Sprint(row["kind"]))
		for _, member := range []string{"title", "legion"} {
			if value, held := row[member]; held && value == nil {
				t.Fatalf("the row %v holds a null %s, want none", row, member)
			}
		}
	}
	wantKinds := slices.Concat(slices.Repeat([]string{"user"}, len(answer.People)), slices.Repeat([]string{"session"}, len(answer.Agents)))
	if !slices.Equal(kinds, wantKinds) || whole.Total != len(wantKinds) {
		t.Fatalf("the list holds the kinds %v of a total of %d, want %v: the people and then the agents", kinds, whole.Total, wantKinds)
	}
	first := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+key+"/collaborators?limit=1", nil, "alice")
	apitest.WantStatus(t, "a page of one collaborator", first, http.StatusOK)
	if page := apitest.DecodeBody[collaboratorsPage](t, first); !reflect.DeepEqual(page.Items, whole.Items[:1]) || page.Total != whole.Total {
		t.Fatalf("a page of one collaborator is %s, want %v of a total of %d", first.Body.String(), whole.Items[:1], whole.Total)
	}
}

// A Legion agent in a free place of its issue's pod claims the place's name and not its role's, so
// the address the collaborators give for its role is the claim the daemon stored for the holder: a
// message to that address reaches the holder, and every session of the role carries the address.
func TestAMessageToARolesAddressReachesItsHolderInAFreePlace(t *testing.T) {
	t.Parallel()
	listener := apitest.NewRoleRouteListener(t)
	listener.Keeps = true
	handler, database := testserver.NewTargetedMessageHandler(t, listener.Server.URL)
	key := apitest.CreateInteractionIssue(t, handler, "TEST", "A retro in a free place", "spec").Key
	place := testserver.ClaimTokenOf(key, "place-1")
	listener.Claim(place, "ses-retro", true)
	before := testserver.PublishRoleHolderSessionSet(t, handler, key, []legionkit.IssueRoleHolderSetEntryForTest{
		{Role: "retro", Session: "ses-retro-before", Claim: testserver.ClaimTokenOf(key, "retro")},
	})
	apitest.AwaitDatabasePast(t, database, before.Holders[0].RecordedAt)
	testserver.PublishRoleHolderSessionSet(t, handler, key, []legionkit.IssueRoleHolderSetEntryForTest{
		{Role: "retro", Session: "ses-retro", Claim: place, WorksStep: true},
	})

	answer := readCollaborators(t, handler, key)
	index := slices.Index(answer.sessionIDs(), "ses-retro")
	if index < 0 || answer.Agents[index].Legion == nil {
		t.Fatalf("agents = %v, want ses-retro as retro", answer.sessionIDs())
	}
	address := answer.Agents[index].Legion.RoleToken
	message := apitest.CreateIssueMessage(t, handler, key, map[string]any{
		"body": "How did it go?", "target": "role:" + address, "delivery": "aside",
	}, "alice")
	if got := message.Deliveries; len(got) != 1 || got[0].State != model.DeliveryStateSent || got[0].SessionID != "ses-retro" {
		t.Fatalf("the message to %s, the address of retro: deliveries = %+v, want one sent to ses-retro", address, got)
	}
	for _, agent := range answer.Agents {
		if agent.Legion == nil || agent.Legion.RoleToken != place {
			t.Fatalf("%s legion = %+v, want the address %s on every session of retro", agent.SessionID, agent.Legion, place)
		}
	}
}

// Each event type that makes its actor a collaborator gives the reason it means, a person's and a
// session's alike; an event of any other type makes nobody one, the role holders' change, which
// the same read reads for its pairs, among them.
func TestIssueCollaboratorsTakesEachEventTypesReason(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	key := apitest.CreateInteractionIssue(t, handler, "TEST", "Event types", "spec").Key
	apitest.WantStatus(t, "unassign", apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"assignee": nil}, "alice"), http.StatusOK)
	at := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	want := map[string]string{
		"issue.claimed":    "claimed",
		"comment.created":  "posted",
		"message.created":  "posted",
		"ask.opened":       "posted",
		"artifact.version": "posted",
		"comment.answered": "posted",
		"message.answered": "posted",
		"ask.answered":     "answered",
	}
	for eventType := range want {
		id := strings.ReplaceAll(eventType, ".", "-")
		insertIssueEvent(t, database, key, eventType, `{"kind":"user","id":"`+id+`@example.com"}`, at)
		insertIssueEvent(t, database, key, eventType, `{"kind":"session","id":"ses-`+id+`"}`, at)
	}
	for _, eventType := range []string{"issue.created", "issue.updated", "issue.released", "comment.resolved", "ask.resolved", "ask.edited", "artifact.created", "message.delivery", "issue.role_holders_changed"} {
		insertIssueEvent(t, database, key, eventType, `{"kind":"user","id":"bystander@example.com"}`, at)
		insertIssueEvent(t, database, key, eventType, `{"kind":"session","id":"ses-bystander"}`, at)
	}
	insertIssueEvent(t, database, key, "comment.created", `{"kind":"system","id":"architecture-importer"}`, at)

	answer := readCollaborators(t, handler, key)
	if len(answer.People) != len(want) || len(answer.Agents) != len(want) {
		t.Fatalf("people %v and agents %v, want one of each per collaborator event type (%d)", answer.logins(), answer.sessionIDs(), len(want))
	}
	for eventType, reason := range want {
		id := strings.ReplaceAll(eventType, ".", "-")
		reasons, lastAt := answer.person(t, id+"@example.com")
		if !slices.Equal(reasons, []string{reason}) || lastAt == nil || *lastAt != "2026-10-26T12:00:00Z" {
			t.Fatalf("the %s person: reasons=%v last_at=%v, want [%s] at 2026-10-26T12:00:00Z", eventType, reasons, lastAt, reason)
		}
		index := slices.Index(answer.sessionIDs(), "ses-"+id)
		if index < 0 || !slices.Equal(answer.Agents[index].Reasons, []string{reason}) {
			t.Fatalf("the %s session: %v, want reasons [%s]", eventType, answer.sessionIDs(), reason)
		}
	}
}

// One login is one person whatever case and spacing its rows were stored in, its reasons and its
// newest time gathered from all of them; a session acting for a person's token is an agent, not
// that person; the daemon's lifecycle writer is left out under any project. A session that takes a
// role back is that role's current holder while keeping its first start time, a session that
// moves from one role to another is one row carrying its current role, and two sessions the stored
// set names for one role are both current holders of it, the one whose claim does not work the
// role's step among them.
func TestIssueCollaboratorsFoldsLoginsAndSortsSessions(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	key := apitest.CreateInteractionIssue(t, handler, "TEST", "Login case", "spec").Key
	apitest.WantStatus(t, "assign bob", apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"assignee": "bob"}, "alice"), http.StatusOK)
	early := time.Date(2026, 10, 26, 9, 0, 0, 0, time.UTC)
	late := early.Add(time.Hour)
	insertIssueEvent(t, database, key, "comment.created", `{"kind":"user","id":" Bob "}`, early)
	insertIssueEvent(t, database, key, "ask.answered", `{"kind":"user","id":"BOB"}`, late)
	insertIssueEvent(t, database, key, "issue.claimed", `{"kind":"user","id":"bob"}`, early)
	insertIssueEvent(t, database, key, "message.created", `{"kind":"session","id":"ses-owned","owner":"carol@example.com"}`, early)
	insertIssueEvent(t, database, key, "message.created", `{"kind":"session","id":"legion-daemon:TEST"}`, late)
	insertIssueEvent(t, database, key, "issue.claimed", `{"kind":"session","id":"legion-daemon:OTHER"}`, late)

	answer := readCollaborators(t, handler, key)
	if got := answer.logins(); !slices.Equal(got, []string{"bob"}) {
		t.Fatalf("people = %v, want bob alone: the assignee and his rows in any case, and no token owner", got)
	}
	reasons, lastAt := answer.person(t, "bob")
	if !slices.Equal(reasons, []string{"assignee", "claimed", "posted", "answered"}) {
		t.Fatalf("bob reasons = %v, want every reason in order", reasons)
	}
	if lastAt == nil || *lastAt != "2026-10-26T10:00:00Z" {
		t.Fatalf("bob last_at = %v, want his newest row's", lastAt)
	}
	if got := answer.sessionIDs(); !slices.Equal(got, []string{"ses-owned"}) {
		t.Fatalf("agents = %v, want the owned session and no daemon writer", got)
	}
	if answer.LegionRegistry != "ok" {
		t.Fatalf("legion_registry = %q with no listener configured, want ok", answer.LegionRegistry)
	}

	t.Run("a session that takes a role back is current", func(t *testing.T) {
		t.Parallel()
		key := apitest.CreateInteractionIssue(t, handler, "TAKE", "Role take-back", "spec").Key
		firstA := roleRecordedAt(t, testserver.PublishRoleHolders(t, handler, key, []issues.IssueRoleHolderForTest{{Role: "architect", Session: "ses-a"}}), "architect")
		apitest.AwaitDatabasePast(t, database, firstA)
		atB := roleRecordedAt(t, testserver.PublishRoleHolders(t, handler, key, []issues.IssueRoleHolderForTest{{Role: "architect", Session: "ses-b"}}), "architect")
		apitest.AwaitDatabasePast(t, database, atB)
		takeBackA := roleRecordedAt(t, testserver.PublishRoleHolders(t, handler, key, []issues.IssueRoleHolderForTest{{Role: "architect", Session: "ses-a"}}), "architect")

		answer := readCollaborators(t, handler, key)
		if got, want := answer.sessionIDs(), []string{"ses-a", "ses-b"}; !slices.Equal(got, want) {
			t.Fatalf("agents = %v, want %v (the session that took architect back is current)", got, want)
		}
		token := "legion-take-" + strings.ToLower(key) + "-architect"
		if a := answer.Agents[0].Legion; a == nil || a.Role != "architect" || a.RoleToken != token ||
			a.StartedAt != apiform.Timestamp(firstA) || a.ReplacedBy != nil || a.ReplacedAt != nil {
			t.Fatalf("ses-a legion = %+v, want architect %s started at %s and replaced by none", a, token, apiform.Timestamp(firstA))
		}
		if b := answer.Agents[1].Legion; b == nil || b.Role != "architect" || b.RoleToken != token ||
			b.StartedAt != apiform.Timestamp(atB) ||
			b.ReplacedBy == nil || *b.ReplacedBy != "ses-a" ||
			b.ReplacedAt == nil || *b.ReplacedAt != apiform.Timestamp(takeBackA) {
			t.Fatalf("ses-b legion = %+v, want architect %s started at %s, replaced by ses-a at %s",
				b, token, apiform.Timestamp(atB), apiform.Timestamp(takeBackA))
		}

		apitest.AwaitDatabasePast(t, database, takeBackA)
		atC := roleRecordedAt(t, testserver.PublishRoleHolders(t, handler, key, []issues.IssueRoleHolderForTest{{Role: "architect", Session: "ses-c"}}), "architect")
		later := readCollaborators(t, handler, key)
		if got, want := later.sessionIDs(), []string{"ses-c", "ses-a", "ses-b"}; !slices.Equal(got, want) {
			t.Fatalf("agents after ses-c took architect = %v, want %v (by when each last took the role)", got, want)
		}
		if c := later.Agents[0].Legion; c == nil || c.ReplacedBy != nil || c.ReplacedAt != nil {
			t.Fatalf("ses-c legion = %+v, want replaced by none", c)
		}
		if a := later.Agents[1].Legion; a == nil || a.ReplacedBy == nil || *a.ReplacedBy != "ses-c" ||
			a.ReplacedAt == nil || *a.ReplacedAt != apiform.Timestamp(atC) {
			t.Fatalf("ses-a legion = %+v, want replaced by ses-c at %s", a, apiform.Timestamp(atC))
		}
		if b := later.Agents[2].Legion; b == nil || b.ReplacedBy == nil || *b.ReplacedBy != "ses-a" ||
			b.ReplacedAt == nil || *b.ReplacedAt != apiform.Timestamp(takeBackA) {
			t.Fatalf("ses-b legion = %+v, want replaced by ses-a at %s", b, apiform.Timestamp(takeBackA))
		}
	})

	t.Run("a session that moves to another role carries its current role", func(t *testing.T) {
		t.Parallel()
		key := apitest.CreateInteractionIssue(t, handler, "MOVE", "Re-role", "spec").Key
		firstImpAt := roleRecordedAt(t, testserver.PublishRoleHolders(t, handler, key, []issues.IssueRoleHolderForTest{{Role: "implementer", Session: "ses-first-imp"}}), "implementer")
		apitest.AwaitDatabasePast(t, database, firstImpAt)
		impAt := roleRecordedAt(t, testserver.PublishRoleHolders(t, handler, key, []issues.IssueRoleHolderForTest{{Role: "implementer", Session: "ses-worker"}}), "implementer")
		apitest.AwaitDatabasePast(t, database, impAt)
		testerAt := roleRecordedAt(t, testserver.PublishRoleHolders(t, handler, key, []issues.IssueRoleHolderForTest{{Role: "tester", Session: "ses-worker"}}), "tester")

		answer := readCollaborators(t, handler, key)
		if got, want := answer.sessionIDs(), []string{"ses-first-imp", "ses-worker"}; !slices.Equal(got, want) {
			t.Fatalf("agents = %v, want %v (ses-worker stands at tester after implementer)", got, want)
		}
		impToken := "legion-move-" + strings.ToLower(key) + "-implementer"
		testerToken := "legion-move-" + strings.ToLower(key) + "-tester"
		if first := answer.Agents[0].Legion; first == nil || first.Role != "implementer" || first.RoleToken != impToken ||
			first.StartedAt != apiform.Timestamp(firstImpAt) ||
			first.ReplacedBy == nil || *first.ReplacedBy != "ses-worker" ||
			first.ReplacedAt == nil || *first.ReplacedAt != apiform.Timestamp(impAt) {
			t.Fatalf("ses-first-imp legion = %+v, want implementer %s started at %s, replaced by ses-worker at %s",
				first, impToken, apiform.Timestamp(firstImpAt), apiform.Timestamp(impAt))
		}
		if worker := answer.Agents[1].Legion; worker == nil || worker.Role != "tester" || worker.RoleToken != testerToken ||
			worker.StartedAt != apiform.Timestamp(testerAt) || worker.ReplacedBy != nil || worker.ReplacedAt != nil {
			t.Fatalf("ses-worker legion = %+v, want tester %s started at %s, replaced by none",
				worker, testerToken, apiform.Timestamp(testerAt))
		}

		apitest.AwaitDatabasePast(t, database, testerAt)
		testserver.PublishRoleHolders(t, handler, key, []issues.IssueRoleHolderForTest{})
		after := readCollaborators(t, handler, key)
		if got, want := after.sessionIDs(), []string{"ses-first-imp", "ses-worker"}; !slices.Equal(got, want) {
			t.Fatalf("agents after release = %v, want %v", got, want)
		}
		if worker := after.Agents[1].Legion; worker == nil || worker.Role != "tester" || worker.RoleToken != testerToken ||
			worker.StartedAt != apiform.Timestamp(testerAt) || worker.ReplacedBy != nil || worker.ReplacedAt != nil {
			t.Fatalf("ses-worker legion after release = %+v, want tester %s started at %s, replaced by none",
				worker, testerToken, apiform.Timestamp(testerAt))
		}
	})

	t.Run("two sessions of one role, one working its step and one not, are both current", func(t *testing.T) {
		t.Parallel()
		key := apitest.CreateInteractionIssue(t, handler, "ACME", "Two sessions of one role", "spec").Key
		stored := testserver.PublishRoleHolderSessionSet(t, handler, key, []legionkit.IssueRoleHolderSetEntryForTest{
			{Role: "implementer", Session: "ses-implementer", Claim: testserver.ClaimTokenOf(key, "implementer"), WorksStep: true},
			{Role: "implementer", Session: "ses-implementer-2", Claim: testserver.ClaimTokenOf(key, "implementer-2")},
		})
		startedAt := map[string]string{}
		for _, holder := range stored.Holders {
			startedAt[holder.Session] = apiform.Timestamp(holder.RecordedAt)
		}

		answer := readCollaborators(t, handler, key)
		if got, want := slices.Sorted(slices.Values(answer.sessionIDs())), []string{"ses-implementer", "ses-implementer-2"}; !slices.Equal(got, want) {
			t.Fatalf("agents = %v, want %v: every session the stored set names for implementer, the one whose claim does not work the step among them",
				answer.sessionIDs(), want)
		}
		token := "legion-acme-" + strings.ToLower(key) + "-implementer"
		for _, agent := range answer.Agents {
			if legion := agent.Legion; legion == nil || legion.Role != "implementer" || legion.RoleToken != token ||
				legion.StartedAt != startedAt[agent.SessionID] || legion.ReplacedBy != nil || legion.ReplacedAt != nil {
				t.Fatalf("%s legion = %+v, want implementer %s since %s, replaced by none: both sessions hold the role",
					agent.SessionID, legion, token, startedAt[agent.SessionID])
			}
		}
	})

	t.Run("a successor whose claim ends and comes back replaced its predecessor when it first took the role", func(t *testing.T) {
		t.Parallel()
		key := apitest.CreateInteractionIssue(t, handler, "BACK", "Successor retried", "spec").Key
		atA := roleRecordedAt(t, testserver.PublishRoleHolders(t, handler, key, []issues.IssueRoleHolderForTest{{Role: "architect", Session: "ses-a"}}), "architect")
		apitest.AwaitDatabasePast(t, database, atA)
		firstB := roleRecordedAt(t, testserver.PublishRoleHolders(t, handler, key, []issues.IssueRoleHolderForTest{{Role: "architect", Session: "ses-b"}}), "architect")
		apitest.AwaitDatabasePast(t, database, firstB)
		testserver.PublishRoleHolders(t, handler, key, []issues.IssueRoleHolderForTest{})
		againB := roleRecordedAt(t, testserver.PublishRoleHolders(t, handler, key, []issues.IssueRoleHolderForTest{{Role: "architect", Session: "ses-b"}}), "architect")
		if !againB.After(firstB) {
			t.Fatalf("the retried pair was recorded at %s, not after B's first take at %s", apiform.Timestamp(againB), apiform.Timestamp(firstB))
		}

		answer := readCollaborators(t, handler, key)
		if got, want := answer.sessionIDs(), []string{"ses-b", "ses-a"}; !slices.Equal(got, want) {
			t.Fatalf("agents = %v, want %v (ses-b holds architect)", got, want)
		}
		if b := answer.Agents[0].Legion; b == nil || b.StartedAt != apiform.Timestamp(firstB) || b.ReplacedBy != nil || b.ReplacedAt != nil {
			t.Fatalf("ses-b legion = %+v, want architect started at %s and replaced by none", b, apiform.Timestamp(firstB))
		}
		if a := answer.Agents[1].Legion; a == nil || a.StartedAt != apiform.Timestamp(atA) ||
			a.ReplacedBy == nil || *a.ReplacedBy != "ses-b" ||
			a.ReplacedAt == nil || *a.ReplacedAt != apiform.Timestamp(firstB) {
			t.Fatalf("ses-a legion = %+v, want replaced by ses-b at %s, when ses-b took architect from it, not at %s, when ses-b's retried claim came back",
				a, apiform.Timestamp(firstB), apiform.Timestamp(againB))
		}
	})

	t.Run("the stored holder is current when an overlapping write recorded it earlier", func(t *testing.T) {
		t.Parallel()
		key := apitest.CreateInteractionIssue(t, handler, "LAPS", "Overlapping writes", "spec").Key
		daemon := model.Actor{Kind: "session", ID: core.LegionDaemonSessionOfForTest(key)}
		t1 := time.Date(2026, 10, 26, 9, 0, 0, 0, time.UTC)
		t2 := t1.Add(50 * time.Millisecond)
		a := model.IssueRoleHolderRecord{Role: "implementer", Session: "ses-a", RecordedAt: t2}
		b := model.IssueRoleHolderRecord{Role: "implementer", Session: "ses-b", RecordedAt: t1}
		apitest.InsertEventAt(t, database, key, "issue.role_holders_changed", daemon,
			model.IssueRoleHoldersChangedEventPayload{Key: key, Holders: []model.IssueRoleHolderRecord{a}, PreviousHolders: []model.IssueRoleHolderRecord{}}, t2)
		apitest.InsertEventAt(t, database, key, "issue.role_holders_changed", daemon,
			model.IssueRoleHoldersChangedEventPayload{Key: key, Holders: []model.IssueRoleHolderRecord{b}, PreviousHolders: []model.IssueRoleHolderRecord{a}}, t2.Add(time.Millisecond))
		if _, err := database.Pool.Exec(context.Background(), `
			insert into issue_role_session_holders (issue_key, role, session, recorded_at) values ($1, $2, $3, $4)
		`, key, b.Role, b.Session, b.RecordedAt); err != nil {
			t.Fatalf("store %s's implementer ses-b: %v", key, err)
		}

		answer := readCollaborators(t, handler, key)
		if got, want := answer.sessionIDs(), []string{"ses-b", "ses-a"}; !slices.Equal(got, want) {
			t.Fatalf("agents = %v, want %v (the stored set names ses-b)", got, want)
		}
		if stored := answer.Agents[0].Legion; stored == nil || stored.ReplacedBy != nil || stored.ReplacedAt != nil {
			t.Fatalf("ses-b legion = %+v, want the current implementer, replaced by none", stored)
		}
		if replaced := answer.Agents[1].Legion; replaced == nil || replaced.ReplacedBy == nil || *replaced.ReplacedBy != "ses-b" {
			t.Fatalf("ses-a legion = %+v, want replaced by ses-b", replaced)
		}
	})

	t.Run("a write that waits for the issue's lock records its pairs after it takes the lock", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		key := apitest.CreateInteractionIssue(t, handler, "LOCK", "A write that waits", "spec").Key
		atA := roleRecordedAt(t, testserver.PublishRoleHolders(t, handler, key, []issues.IssueRoleHolderForTest{{Role: "architect", Session: "ses-a"}}), "architect")

		holder, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the lock's holder: %v", err)
		}
		defer func() { _ = holder.Rollback(ctx) }()
		if err := store.LockOwner(ctx, holder, store.IssueOwner(key)); err != nil {
			t.Fatalf("hold %s's owner lock: %v", key, err)
		}
		callHandler, callPID := testserver.OneConnectionHandler(t, deps)
		answers := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			answers <- apitest.PutRoleHoldersAs(t, callHandler, key, map[string]any{
				"holders": []issues.IssueRoleHolderForTest{{Role: "architect", Session: "ses-b"}}, "actor": apitest.DaemonSessionOf(core.LegionProjectOfForTest(key)),
			})
		}()
		if response, early := storetest.WaitForQueuedBehind(t, holder, callPID, answers); early {
			t.Fatalf("the write answered %d before it queued behind %s's owner lock: %s", response.Code, key, response.Body.String())
		}
		var released time.Time
		if err := holder.QueryRow(ctx, `select clock_timestamp()`).Scan(&released); err != nil {
			t.Fatalf("read the clock before the release: %v", err)
		}
		if err := holder.Rollback(ctx); err != nil {
			t.Fatalf("release %s's owner lock: %v", key, err)
		}
		response := testwait.Receive(t, "ses-b's write once the lock it waited for was released", answers)
		if response.Code != http.StatusOK {
			t.Fatalf("publish architect ses-b on %s: status=%d body=%s", key, response.Code, response.Body.String())
		}
		atB := roleRecordedAt(t, apitest.DecodeBody[plans.IssueRoleHoldersForTest](t, response), "architect")
		if atB.Before(released) {
			t.Fatalf("ses-b's pair is recorded at %s, before the lock it waited for was released at %s",
				apiform.Timestamp(atB), apiform.Timestamp(released))
		}
		apitest.AwaitDatabasePast(t, database, atB)
		atC := roleRecordedAt(t, testserver.PublishRoleHolders(t, handler, key, []issues.IssueRoleHolderForTest{{Role: "architect", Session: "ses-c"}}), "architect")

		answer := readCollaborators(t, handler, key)
		if got, want := answer.sessionIDs(), []string{"ses-c", "ses-b", "ses-a"}; !slices.Equal(got, want) {
			t.Fatalf("agents = %v, want %v (C replaced B, which replaced A)", got, want)
		}
		c, b, a := answer.Agents[0].Legion, answer.Agents[1].Legion, answer.Agents[2].Legion
		if c == nil || c.StartedAt != apiform.Timestamp(atC) || c.ReplacedBy != nil || c.ReplacedAt != nil {
			t.Fatalf("ses-c legion = %+v, want started at %s and replaced by none", c, apiform.Timestamp(atC))
		}
		if b == nil || b.StartedAt != apiform.Timestamp(atB) || b.ReplacedBy == nil || *b.ReplacedBy != "ses-c" ||
			b.ReplacedAt == nil || *b.ReplacedAt != apiform.Timestamp(atC) {
			t.Fatalf("ses-b legion = %+v, want started at %s, replaced by ses-c at %s", b, apiform.Timestamp(atB), apiform.Timestamp(atC))
		}
		if a == nil || a.StartedAt != apiform.Timestamp(atA) || a.ReplacedBy == nil || *a.ReplacedBy != "ses-b" ||
			a.ReplacedAt == nil || *a.ReplacedAt != apiform.Timestamp(atB) {
			t.Fatalf("ses-a legion = %+v, want started at %s, replaced by ses-b at %s", a, apiform.Timestamp(atA), apiform.Timestamp(atB))
		}
		if atB.Before(atA) || atC.Before(atB) {
			t.Fatalf("the pairs are recorded at %s (ses-a), %s (ses-b) and %s (ses-c): a replaced_at falls before the started_at it ends",
				apiform.Timestamp(atA), apiform.Timestamp(atB), apiform.Timestamp(atC))
		}
	})
}

// The view asks no listener: whether the configured listener errors, never answers, or none is
// configured, it answers legion_registry ok, the people and the sessions the events name, and the
// Legion entry of the tester the issue's daemon published, and the listener receives no request
// from the read.
func TestIssueCollaboratorsAskNoListener(t *testing.T) {
	t.Parallel()
	for name, listener := range map[string]*testserver.CollaboratorsListener{
		"listener errors":        {Kind: apitest.ListenerFailing},
		"listener times out":     {Kind: apitest.ListenerHolding},
		"no listener configured": nil,
	} {
		t.Run(name, func(t *testing.T) {
			options := testserver.TestServerOptions{}
			if listener != nil {
				options = listener.Serve(t)
			}
			handler, _, _ := testserver.NewTestServer(t, options)
			key := apitest.CreateInteractionIssue(t, handler, "TEST", "No listener", "spec").Key
			testerAt := roleRecordedAt(t, testserver.PublishRoleHolders(t, handler, key, []issues.IssueRoleHolderForTest{{Role: "tester", Session: "ses-tester"}}), "tester")
			apitest.WantStatus(t, "bob's comment", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{
				"body": "Still here",
			}, "bob"), http.StatusCreated)
			apitest.WantStatus(t, "the tester's comment", apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{
				"body": "Tests pass", "actor": apitest.ClaimActorBody("ses-tester", "Legion tester"),
			}), http.StatusCreated)

			sentBefore := listener.RequestCount()
			answer := readCollaborators(t, handler, key)
			if got := listener.RequestCount() - sentBefore; got != 0 {
				t.Fatalf("the collaborators read sent the listener %d requests, want none", got)
			}
			if answer.LegionRegistry != "ok" {
				t.Fatalf("legion_registry = %q, want ok", answer.LegionRegistry)
			}
			if got := answer.logins(); !slices.Equal(got, []string{"bob", "alice"}) {
				t.Fatalf("people = %v, want bob (posted) then alice (assignee)", got)
			}
			if got := answer.sessionIDs(); !slices.Equal(got, []string{"ses-tester"}) ||
				answer.Agents[0].Title == nil || *answer.Agents[0].Title != "Legion tester" {
				t.Fatalf("agents = %+v, want the tester by its stamped title", answer.Agents)
			}
			if legion := answer.Agents[0].Legion; legion == nil || legion.Role != "tester" ||
				legion.RoleToken != "legion-test-"+strings.ToLower(key)+"-tester" || legion.StartedAt != apiform.Timestamp(testerAt) ||
				legion.ReplacedBy != nil || legion.ReplacedAt != nil {
				t.Fatalf("the tester's legion = %+v, want the tester since %s, replaced by none", legion, apiform.Timestamp(testerAt))
			}
		})
	}
}

// An issue that does not exist is the ordinary 404, and the listener is asked nothing.
func TestIssueCollaboratorsOfAnUnknownIssueIs404(t *testing.T) {
	t.Parallel()
	listener := &testserver.CollaboratorsListener{}
	handler, _, _ := testserver.NewTestServer(t, listener.Serve(t))
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/TEST-404/collaborators", nil, "alice")
	refusal := apitest.DecodeBody[struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}](t, response)
	if response.Code != http.StatusNotFound || refusal.Code != "ISSUE_NOT_FOUND" || refusal.Error == "" {
		t.Fatalf("collaborators of an unknown issue = %d %s, want 404 ISSUE_NOT_FOUND", response.Code, response.Body.String())
	}
	if asked := listener.RequestCount(); asked != 0 {
		t.Fatalf("the listener was asked %d times for an unknown issue, want 0", asked)
	}
}
