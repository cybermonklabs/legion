//go:build testhooks

package issues_test

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

func countRoleHolders(t *testing.T, database *store.Store) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from issue_role_holders`).Scan(&count); err != nil {
		t.Fatalf("count the role holders: %v", err)
	}
	return count
}

// The daemon publishes the issue's whole set each time. A session that a later set does not name
// holds no role of the issue, and the empty set leaves no session with a role.
func TestTheDaemonPublishesTheRoleHoldersOfAnIssue(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.RoleHolderIssue(t, handler)

	published := testserver.PublishRoleHolders(t, handler, issue, []issues.IssueRoleHolderForTest{{Role: "tester", Session: "ses-a"}})
	if published.Issue != issue || len(published.Holders) != 1 || published.Holders[0].Role != "tester" || published.Holders[0].Session != "ses-a" {
		t.Fatalf("the publish answered %#v, want %s with tester ses-a", published, issue)
	}
	testserver.RequireHeldRole(t, database, issue, "ses-a", "tester")
	testserver.RequireHeldRole(t, database, issue, "", "")

	testserver.PublishRoleHolders(t, handler, issue, []issues.IssueRoleHolderForTest{{Role: "tester", Session: "ses-b"}})
	testserver.RequireHeldRole(t, database, issue, "ses-a", "")
	testserver.RequireHeldRole(t, database, issue, "ses-b", "tester")

	testserver.PublishRoleHolders(t, handler, issue, []issues.IssueRoleHolderForTest{})
	testserver.RequireHeldRole(t, database, issue, "ses-a", "")
	testserver.RequireHeldRole(t, database, issue, "ses-b", "")
}

// Two sessions that change roles in one publication meet neither key of the table: the
// publication deletes each pair that it does not name before it inserts the new pairs.
func TestTwoSessionsThatChangeRolesInOnePublication(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.RoleHolderIssue(t, handler)

	testserver.PublishRoleHolders(t, handler, issue, []issues.IssueRoleHolderForTest{{Role: "tester", Session: "ses-a"}, {Role: "implementer", Session: "ses-b"}})
	testserver.PublishRoleHolders(t, handler, issue, []issues.IssueRoleHolderForTest{{Role: "tester", Session: "ses-b"}, {Role: "implementer", Session: "ses-a"}})
	testserver.RequireHeldRole(t, database, issue, "ses-a", "implementer")
	testserver.RequireHeldRole(t, database, issue, "ses-b", "tester")
}

// The daemon publishes again at each boot and at each start and end of a claim. A pair that did
// not change keeps the time that Dispatch first recorded it.
func TestAnUnchangedHolderKeepsItsTime(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.RoleHolderIssue(t, handler)

	first := testserver.PublishRoleHolders(t, handler, issue, []issues.IssueRoleHolderForTest{{Role: "tester", Session: "ses-a"}})
	if len(first.Holders) != 1 || first.Holders[0].RecordedAt.IsZero() {
		t.Fatalf("the first publish answered %#v, want tester ses-a with its time", first)
	}
	apitest.AwaitDatabasePast(t, database, first.Holders[0].RecordedAt)
	again := testserver.PublishRoleHolders(t, handler, issue, []issues.IssueRoleHolderForTest{{Role: "tester", Session: "ses-a"}})
	if len(again.Holders) != 1 || !again.Holders[0].RecordedAt.Equal(first.Holders[0].RecordedAt) {
		t.Fatalf("the second publish answered %#v, want the time %s of the first", again, first.Holders[0].RecordedAt)
	}
	if read := testserver.ReadRoleHolders(t, handler, issue); len(read.Holders) != 1 || !read.Holders[0].RecordedAt.Equal(first.Holders[0].RecordedAt) {
		t.Fatalf("the read answered %#v, want the time %s of the first publish", read, first.Holders[0].RecordedAt)
	}
}

type roleHolderEvent struct {
	Seq   int `json:"seq"`
	Actor struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	} `json:"actor"`
	Notify    bool                                      `json:"notify"`
	CreatedAt time.Time                                 `json:"created_at"`
	Payload   model.IssueRoleHoldersChangedEventPayload `json:"payload"`
}

func roleHolderEvents(t *testing.T, handler http.Handler, issueKey string) []roleHolderEvent {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issueKey+"/events", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the events of %s: status=%d body=%s", issueKey, response.Code, response.Body.String())
	}
	var changes []roleHolderEvent
	for _, raw := range apitest.DecodeBody[[]json.RawMessage](t, response) {
		var head struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(raw, &head); err != nil {
			t.Fatalf("decode an event of %s: %v", issueKey, err)
		}
		if head.Type != "issue.role_holders_changed" {
			continue
		}
		var change roleHolderEvent
		if err := json.Unmarshal(raw, &change); err != nil {
			t.Fatalf("decode a role-holder event of %s: %v (%s)", issueKey, err, raw)
		}
		changes = append(changes, change)
	}
	return changes
}

// Each publication that changes the set appends one issue event, issue.role_holders_changed, that
// names the set before it and the set it stored, as the daemon's session and at the time of the
// write, so a reader of the issue's events can tell who held each role at a past time. A
// publication of the set already stored, as each boot sends, appends none.
func TestEachChangeOfTheRoleHoldersIsOneIssueEvent(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.RoleHolderIssue(t, handler)

	first := testserver.PublishRoleHolders(t, handler, issue, []issues.IssueRoleHolderForTest{{Role: "architect", Session: "ses-a"}})
	testserver.PublishRoleHolders(t, handler, issue, []issues.IssueRoleHolderForTest{{Role: "architect", Session: "ses-a"}})
	second := testserver.PublishRoleHolders(t, handler, issue, []issues.IssueRoleHolderForTest{{Role: "implementer", Session: "ses-c"}, {Role: "architect", Session: "ses-b"}})
	third := testserver.PublishRoleHolders(t, handler, issue, []issues.IssueRoleHolderForTest{})
	testserver.PublishRoleHolders(t, handler, issue, []issues.IssueRoleHolderForTest{})

	changes := roleHolderEvents(t, handler, issue)
	want := []struct {
		previous, holders []model.IssueRoleHolderRecord
	}{
		{[]model.IssueRoleHolderRecord{}, first.Holders},
		{first.Holders, second.Holders},
		{second.Holders, third.Holders},
	}
	if len(changes) != len(want) {
		t.Fatalf("%s has %d role-holder events after five publications of three changes, want %d: %+v", issue, len(changes), len(want), changes)
	}
	for i, change := range changes {
		if change.Payload.Key != issue {
			t.Errorf("event %d names the issue %q, want %s", i, change.Payload.Key, issue)
		}
		if !reflect.DeepEqual(change.Payload.PreviousHolders, want[i].previous) || !reflect.DeepEqual(change.Payload.Holders, want[i].holders) {
			t.Errorf("event %d moved %+v to %+v, want %+v to %+v", i, change.Payload.PreviousHolders, change.Payload.Holders, want[i].previous, want[i].holders)
		}
		if change.Actor.Kind != "session" || change.Actor.ID != "legion-daemon:ACME" {
			t.Errorf("event %d was written by %s:%s, want session:legion-daemon:ACME", i, change.Actor.Kind, change.Actor.ID)
		}
		if change.Notify {
			t.Errorf("event %d notifies, want it to wake nobody", i)
		}
		if change.CreatedAt.IsZero() || (i > 0 && (change.CreatedAt.Before(changes[i-1].CreatedAt) || change.Seq <= changes[i-1].Seq)) {
			t.Errorf("event %d is seq %d at %s, after seq %d at %s", i, change.Seq, change.CreatedAt, changes[max(i-1, 0)].Seq, changes[max(i-1, 0)].CreatedAt)
		}
	}
}

// A refused publication stores nothing and so appends no event.
func TestARefusedRoleHoldersPublicationAppendsNoEvent(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.RoleHolderIssue(t, handler)
	holders := []issues.IssueRoleHolderForTest{{Role: "architect", Session: "ses-a"}}

	forbidden := apitest.PutRoleHoldersAs(t, handler, issue, map[string]any{"holders": holders, "actor": map[string]any{"kind": "session", "id": "ses-a"}})
	invalid := apitest.PutRoleHoldersAs(t, handler, issue, map[string]any{"holders": []issues.IssueRoleHolderForTest{{Role: "controller", Session: "ses-a"}}, "actor": apitest.DaemonSessionOf("ACME")})
	if forbidden.Code != http.StatusForbidden || invalid.Code != http.StatusBadRequest {
		t.Fatalf("the refusals answered %d and %d, want 403 and 400", forbidden.Code, invalid.Code)
	}
	if changes := roleHolderEvents(t, handler, issue); len(changes) != 0 {
		t.Fatalf("%s has %d role-holder events after two refused publications, want 0: %+v", issue, len(changes), changes)
	}
}

// Two roles outside Legion's six whose byte order and a libc collation's order disagree (a libc
// collation ignores the - in design-review, so it sorts designer first, while by bytes design-review
// sorts first) read back in one order, so a republication of the unchanged set appends no
// issue.role_holders_changed. The previous set the change check compares is read in byte order
// (collate "C"), and the stored set this write computes is sorted in Go to that same order.
func TestAnUnchangedSetOfRolesThatCollateApartAppendsNoEvent(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.RoleHolderIssue(t, handler)
	set := []issues.IssueRoleHolderForTest{{Role: "designer", Session: "ses-d"}, {Role: "design-review", Session: "ses-r"}}
	testserver.PublishRoleHolders(t, handler, issue, set)
	testserver.PublishRoleHolders(t, handler, issue, set)
	if changes := roleHolderEvents(t, handler, issue); len(changes) != 1 {
		t.Fatalf("%s has %d role-holder events after a set and its unchanged republication, want the one for the first write: %+v", issue, len(changes), changes)
	}
}

// recorded_at is keyed by (role, session), so a session that moves to another role takes the time of
// the move, not the time it first held its old role.
func TestASessionThatMovesRolesTakesTheTimeOfTheMove(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.RoleHolderIssue(t, handler)
	first := testserver.PublishRoleHolders(t, handler, issue, []issues.IssueRoleHolderForTest{{Role: "tester", Session: "ses-x"}})
	if len(first.Holders) != 1 {
		t.Fatalf("the first publish answered %#v, want ses-x as tester", first)
	}
	apitest.AwaitDatabasePast(t, database, first.Holders[0].RecordedAt)
	moved := testserver.PublishRoleHolders(t, handler, issue, []issues.IssueRoleHolderForTest{{Role: "reviewer", Session: "ses-x"}})
	if len(moved.Holders) != 1 || moved.Holders[0].Role != "reviewer" {
		t.Fatalf("the move answered %#v, want ses-x as reviewer", moved)
	}
	if !moved.Holders[0].RecordedAt.After(first.Holders[0].RecordedAt) {
		t.Fatalf("ses-x moved to reviewer at %s, want a time after its tester time %s", moved.Holders[0].RecordedAt, first.Holders[0].RecordedAt)
	}
}

// Under a credential that proves no session, only the daemon's own session for the issue's project
// writes the set. A role session, the daemon of another project and a person are each refused, and
// no row is written. The daemon's publication then stores the set on /api/v1, and the same set
// again on /api/v2, which changes nothing: neither marks the issue's project in
// project_role_holder_marks, and no pair it stores has daemon_proven true.
func TestUnderACredentialThatProvesNoSessionOnlyTheIssuesDaemonNamesTheRoleHolders(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.RoleHolderIssue(t, handler)
	holders := []issues.IssueRoleHolderForTest{{Role: "tester", Session: "ses-a"}}

	refusals := map[string]*httptest.ResponseRecorder{
		"a role session": apitest.PutRoleHoldersAs(t, handler, issue, map[string]any{
			"holders": holders, "actor": map[string]any{"kind": "session", "id": "ses-a"},
		}),
		"the daemon of another project": apitest.PutRoleHoldersAs(t, handler, issue, map[string]any{
			"holders": holders, "actor": apitest.DaemonSessionOf("OTHER"),
		}),
		"a person": apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/issues/"+issue+"/role-holders", map[string]any{
			"holders": holders, "actor": apitest.DaemonSessionOf("ACME"),
		}, "alice"),
	}
	for caller, response := range refusals {
		code, _ := testserver.RefusalOf(t, response)
		if response.Code != http.StatusForbidden || code != "ROLE_HOLDER_FORBIDDEN" {
			t.Errorf("%s: status=%d body=%s, want 403 ROLE_HOLDER_FORBIDDEN", caller, response.Code, response.Body.String())
		}
	}
	if count := countRoleHolders(t, database); count != 0 {
		t.Fatalf("issue_role_holders holds %d rows after the refusals, want 0", count)
	}

	testserver.PublishRoleHolders(t, handler, issue, holders)
	stored := apitest.ReadStoredRoleHolders(t, database, issue)
	testserver.RequireStoredRoleHolders(t, stored, holders)
	if len(stored) == 0 {
		t.Fatalf("the daemon's publication of %v stored no pair", holders)
	}
	requireNoRoleHolderMark(t, database, "ACME")
	apitest.AwaitDatabasePast(t, database, stored[0].RecordedAt)
	unchanged := apitest.BearerRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue+"/role-holder-set", map[string]any{
		"holders": holders, "actor": apitest.DaemonSessionOf("ACME"),
	})
	apitest.RequireTaken(t, "the daemon's /api/v2 publication of the stored set", unchanged, http.StatusOK)
	if after := apitest.ReadStoredRoleHolders(t, database, issue); !sameStoredRoleHolders(after, stored) {
		t.Errorf("the daemon's /api/v2 publication of the stored set left %+v, want every pair and its time kept: %+v", after, stored)
	}
	requireNoRoleHolderMark(t, database, "ACME")
}

func requireNoRoleHolderMark(t *testing.T, database *store.Store, project string) {
	t.Helper()
	if marks := apitest.CountRows(t, database, `select count(*) from project_role_holder_marks where project_key = $1`, project); marks != 0 {
		t.Errorf("project_role_holder_marks holds %d rows of %s, want none: no publication marks its project", marks, project)
	}
}

func sameStoredRoleHolders(a, b []apitest.StoredRoleHolder) bool {
	return slices.EqualFunc(a, b, func(x, y apitest.StoredRoleHolder) bool {
		return x.Role == y.Role && x.Session == y.Session && x.RecordedAt.Equal(y.RecordedAt) && x.DaemonProven == y.DaemonProven
	})
}

func requireStoredRoleHolderTimes(t *testing.T, stored []apitest.StoredRoleHolder, want map[string]time.Time, state string) {
	t.Helper()
	matches := len(stored) == len(want)
	for role, recordedAt := range want {
		index := slices.IndexFunc(stored, func(holder apitest.StoredRoleHolder) bool { return holder.Role == role })
		matches = matches && index >= 0 && stored[index].RecordedAt.Equal(recordedAt)
	}
	if !matches {
		t.Errorf("the stored legacy fold %s is %+v, want recorded_at by role %v", state, stored, want)
	}
}

// TestOnlyTheDaemonsSessionPublishesRoleHolders: only the issue's daemon publishes its role
// holders: the daemon's own broker token, which proves session legion-daemon:<PROJECT> and holds
// legion-status, and the shared token whose actor names that session. Another project's daemon
// publishes with its own broker token too (TestAnotherProjectsDaemonPublishesRoleHoldersOnItsOwnBrokerToken).
// Every other credential of the inventory (newLegionStatusRigOn) is refused 403
// ROLE_HOLDER_FORBIDDEN, naming the daemon's session and the legion-status scope, or by the check
// in front of the handler with its own code, and the stored set and its times stay as they were.
// The daemon's own token publishes the set the shared token published, which keeps every pair and
// its time. Neither publication marks the project or sets proof on the legacy fold.
func TestOnlyTheDaemonsSessionPublishesRoleHolders(t *testing.T) {
	t.Parallel()
	const sharedAsTheDaemon = "the shared token naming the daemon's session"
	rig := testserver.NewLegionStatusRig(t)
	issue := rig.Issue(t, nil, "", "")
	path := "/api/v1/issues/" + issue + "/role-holders"
	set := []issues.IssueRoleHolderForTest{{Role: "tester", Session: "ses-a"}, {Role: "implementer", Session: "ses-b"}}

	if taken := rig.Credential(t, sharedAsTheDaemon).Send(t, http.MethodPut, path, map[string]any{"holders": set}); taken.Code != http.StatusOK {
		t.Fatalf("%s publishes %v: status=%d body=%s", sharedAsTheDaemon, set, taken.Code, taken.Body.String())
	}
	first := apitest.ReadStoredRoleHolders(t, rig.Database, issue)
	testserver.RequireStoredRoleHolders(t, first, set)
	if len(first) == 0 {
		t.Fatalf("the shared token's publication of %v stored no pair", set)
	}
	apitest.AwaitDatabasePast(t, rig.Database, first[0].RecordedAt)
	rig.PublishRoles(t, issue, set...)
	kept := apitest.ReadStoredRoleHolders(t, rig.Database, issue)
	if !sameStoredRoleHolders(kept, first) {
		t.Errorf("the daemon's own token's publication of the same set left %+v, want every pair and its time kept: %+v", kept, first)
	}
	requireNoRoleHolderMark(t, rig.Database, apitest.BrokerTestProject)

	for _, credential := range rig.Credentials {
		if credential.Name == apitest.LegionDaemonToken || credential.Name == sharedAsTheDaemon {
			continue
		}
		t.Run(credential.Name, func(t *testing.T) {
			response := credential.Send(t, http.MethodPut, path, map[string]any{"holders": []issues.IssueRoleHolderForTest{{Role: "tester", Session: "ses-c"}}})
			if credential.Verdict == apitest.LegionRefusedFirst {
				apitest.RequireRefused(t, response, http.StatusForbidden, credential.Code)
			} else {
				apitest.RequireRefused(t, response, http.StatusForbidden, "ROLE_HOLDER_FORBIDDEN")
				if _, message := testserver.RefusalOf(t, response); !strings.Contains(message, core.LegionDaemonSessionOfForTest(issue)) || !strings.Contains(message, "legion-status") {
					t.Errorf("the refusal's message %q names not both the daemon's session %s and the legion-status scope",
						message, core.LegionDaemonSessionOfForTest(issue))
				}
			}
			if after := apitest.ReadStoredRoleHolders(t, rig.Database, issue); !sameStoredRoleHolders(after, kept) {
				t.Errorf("the stored set after the refused publication is %+v, want it as it was: %+v", after, kept)
			}
		})
	}
}

// TestAnotherProjectsDaemonPublishesRoleHoldersOnItsOwnBrokerToken: the daemon of project
// brokerTestProject publishes the role holders of another project's issue with its own broker
// token, which names its project, proves legion-daemon:<its project> and holds legion-status. A
// token that holds legion-status and proves a session that is no daemon's, and a token that
// proves the daemon's session and holds no legion-status, are each refused 403
// ROLE_HOLDER_FORBIDDEN, and the stored set stays as it was.
func TestAnotherProjectsDaemonPublishesRoleHoldersOnItsOwnBrokerToken(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{})
	caller := testserver.NewBrokerCaller(t)
	for _, project := range []string{apitest.BrokerTestProject, "OTH"} {
		if created := rig.AsPerson(t, http.MethodPost, "/api/v2/projects", map[string]any{"key": project, "name": project}); created.Code != http.StatusCreated {
			t.Fatalf("create project %s: status=%d body=%s", project, created.Code, created.Body.String())
		}
	}
	issue := apitest.CreatedIssue(t, "file another project's issue", rig.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "OTH", "title": "Another project's issue", "force": true,
	})).Key
	path := "/api/v1/issues/" + issue + "/role-holders"
	const daemonToken, roleToken, unscopedDaemonToken = "a-daemon-token", "a-role-token-holding-legion-status", "a-daemon-token-holding-no-legion-status"
	rig.Broker.Says(daemonToken, testserver.LiveDaemonToken(caller.Jkt))
	role := apitest.LiveNamedToken(caller.Jkt)
	role.Scope = ciphertoken.ScopeLegionStatus
	rig.Broker.Says(roleToken, role)
	unscoped := testserver.LiveDaemonToken(caller.Jkt)
	unscoped.Scope = "dispatch.write"
	rig.Broker.Says(unscopedDaemonToken, unscoped)

	set := []issues.IssueRoleHolderForTest{{Role: "tester", Session: "ses-a"}, {Role: "implementer", Session: "ses-b"}}
	published := rig.Serve(caller.Presenting(t, http.MethodPut, path, daemonToken, map[string]any{"holders": set}))
	apitest.RequireTaken(t, "the publication of another project's daemon", published, http.StatusOK)
	stored := apitest.ReadStoredRoleHolders(t, rig.Database, issue)
	testserver.RequireStoredRoleHolders(t, stored, set)

	for _, token := range []string{roleToken, unscopedDaemonToken} {
		t.Run(token, func(t *testing.T) {
			response := rig.Serve(caller.Presenting(t, http.MethodPut, path, token, map[string]any{
				"holders": []issues.IssueRoleHolderForTest{{Role: "tester", Session: "ses-c"}},
			}))
			if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusForbidden || code != "ROLE_HOLDER_FORBIDDEN" {
				t.Fatalf("status=%d body=%s, want 403 ROLE_HOLDER_FORBIDDEN", response.Code, response.Body.String())
			}
			if after := apitest.ReadStoredRoleHolders(t, rig.Database, issue); !sameStoredRoleHolders(after, stored) {
				t.Errorf("the refused publication left %+v, want %+v", after, stored)
			}
		})
	}
}

// TestRoleHolderPublicationOnAProvenProjectNeedsTheDaemonsProof: while a project's
// proven-sessions setting is on, a role-holder publication passes only on a credential that proves
// the session legion-daemon:<project>. The shared token's publication as the Legion daemon of the
// project is 403 ROLE_HOLDER_NOT_PROVEN naming the project and the daemon's session, and the stored
// set stays as it was; the daemon's own broker token, which proves its session, publishes; a broker
// token that proves a tester's session and names the daemon in its body is 403
// ACTOR_SESSION_MISMATCH. Once a person turns the setting off, the shared token publishes again.
func TestRoleHolderPublicationOnAProvenProjectNeedsTheDaemonsProof(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	apitest.CreateAdviceProject(t, rig.Handler, apitest.BrokerTestProject)
	issue := testserver.CreateAdviceIssue(t, rig.Handler, apitest.BrokerTestProject, "Role holders on a proven project", nil).Key
	daemon := core.LegionDaemonSessionOfForTest(issue)
	path := "/api/v1/issues/" + issue + "/role-holders"
	project := "/api/v2/projects/" + apitest.BrokerTestProject
	published := []issues.IssueRoleHolderForTest{{Role: "architect", Session: "ses-architect"}, {Role: "tester", Session: "ses-tester"}}
	next := []issues.IssueRoleHolderForTest{{Role: "architect", Session: "ses-architect"}, {Role: "reviewer", Session: "ses-reviewer"}}
	shared := func(holders []issues.IssueRoleHolderForTest) *httptest.ResponseRecorder {
		return apitest.PutRoleHoldersAs(t, rig.Handler, issue, map[string]any{"holders": holders, "actor": apitest.DaemonSessionOf(apitest.BrokerTestProject)})
	}
	requireHolders := func(what string, want []issues.IssueRoleHolderForTest) {
		t.Helper()
		if held := sortedPairs(testserver.ReadRoleHolders(t, rig.Handler, issue).Holders); !slices.Equal(held, want) {
			t.Errorf("%s: %s's role holders are %v, want %v", what, issue, held, want)
		}
	}
	apitest.RequireTaken(t, "the shared token's publication before the setting is on", shared(published), http.StatusOK)
	apitest.RequireTaken(t, "a person turns the proven-sessions setting on", rig.AsPerson(t, http.MethodPatch, project, map[string]any{"proven_sessions": true}), http.StatusOK)

	refused := shared(next)
	if code, message := testserver.RefusalOf(t, refused); refused.Code != http.StatusForbidden || code != "ROLE_HOLDER_NOT_PROVEN" {
		t.Errorf("the shared token's publication as %s: status=%d body=%s, want 403 ROLE_HOLDER_NOT_PROVEN", daemon, refused.Code, refused.Body.String())
	} else {
		for _, name := range []string{apitest.BrokerTestProject, daemon} {
			if !strings.Contains(message, name) {
				t.Errorf("the shared token's publication as %s: the refusal %q does not name %s", daemon, message, name)
			}
		}
	}
	requireHolders("after the shared token's refused publication", published)

	const daemonToken, testerToken = "a-daemon-token", "a-tester-token"
	rig.Broker.Says(daemonToken, testserver.LiveDaemonToken(caller.Jkt))
	tester := apitest.LiveNamedToken(caller.Jkt)
	tester.Session = "ses-tester"
	rig.Broker.Says(testerToken, tester)
	proven := rig.Serve(caller.Presenting(t, http.MethodPut, path, daemonToken, map[string]any{"holders": next}))
	apitest.RequireTaken(t, "the publication on the daemon's own broker token", proven, http.StatusOK)
	requireHolders("after the publication on the daemon's own broker token", next)
	mismatch := rig.Serve(caller.Presenting(t, http.MethodPut, path, testerToken, map[string]any{
		"holders": published, "actor": apitest.DaemonSessionOf(apitest.BrokerTestProject),
	}))
	if code, _ := testserver.RefusalOf(t, mismatch); mismatch.Code != http.StatusForbidden || code != "ACTOR_SESSION_MISMATCH" {
		t.Errorf("the publication on a broker token that proves ses-tester, naming %s: status=%d body=%s, want 403 ACTOR_SESSION_MISMATCH",
			daemon, mismatch.Code, mismatch.Body.String())
	}
	requireHolders("after the publication on a broker token that proves ses-tester", next)

	apitest.RequireTaken(t, "a person turns the proven-sessions setting off", rig.AsPerson(t, http.MethodPatch, project, map[string]any{"proven_sessions": false}), http.StatusOK)
	apitest.RequireTaken(t, "the shared token's publication with the setting off", shared(published), http.StatusOK)
	requireHolders("after the shared token's publication with the setting off", published)
}

// A body that is not the whole set of an issue is refused before the database sees it, and an
// issue that Dispatch does not know is refused with the code the daemon ends a publication on.
func TestARoleHoldersPublicationRefusesWhatIsNoSet(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.RoleHolderIssue(t, handler)

	refused := map[string]map[string]any{
		"no holders":              {"actor": apitest.DaemonSessionOf("ACME")},
		"the role controller":     {"holders": []issues.IssueRoleHolderForTest{{Role: "controller", Session: "ses-a"}}, "actor": apitest.DaemonSessionOf("ACME")},
		"a role with a capital":   {"holders": []issues.IssueRoleHolderForTest{{Role: "Checker", Session: "ses-a"}}, "actor": apitest.DaemonSessionOf("ACME")},
		"a role of 33 characters": {"holders": []issues.IssueRoleHolderForTest{{Role: "c" + strings.Repeat("h", 32), Session: "ses-a"}}, "actor": apitest.DaemonSessionOf("ACME")},
		"an empty session":        {"holders": []issues.IssueRoleHolderForTest{{Role: "tester", Session: "  "}}, "actor": apitest.DaemonSessionOf("ACME")},
		"a role named twice": {"holders": []issues.IssueRoleHolderForTest{
			{Role: "tester", Session: "ses-a"}, {Role: "tester", Session: "ses-b"},
		}, "actor": apitest.DaemonSessionOf("ACME")},
		"a session named twice": {"holders": []issues.IssueRoleHolderForTest{
			{Role: "tester", Session: "ses-a"}, {Role: "implementer", Session: "ses-a"},
		}, "actor": apitest.DaemonSessionOf("ACME")},
	}
	for name, body := range refused {
		response := apitest.PutRoleHoldersAs(t, handler, issue, body)
		code, _ := testserver.RefusalOf(t, response)
		if response.Code != http.StatusBadRequest || code != "INVALID_ROLE_HOLDER" {
			t.Errorf("%s: status=%d body=%s, want 400 INVALID_ROLE_HOLDER", name, response.Code, response.Body.String())
		}
	}
	if count := countRoleHolders(t, database); count != 0 {
		t.Fatalf("issue_role_holders holds %d rows after the refusals, want 0", count)
	}

	unknown := apitest.PutRoleHoldersAs(t, handler, "ACME-999", map[string]any{"holders": []issues.IssueRoleHolderForTest{}, "actor": apitest.DaemonSessionOf("ACME")})
	if code, _ := testserver.RefusalOf(t, unknown); unknown.Code != http.StatusNotFound || code != "ISSUE_NOT_FOUND" {
		t.Fatalf("an unknown issue: status=%d body=%s, want 404 ISSUE_NOT_FOUND", unknown.Code, unknown.Body.String())
	}
}

// The tester's production check comes after the close, so a closed issue takes its role holders.
func TestAClosedIssueTakesItsRoleHolders(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.RoleHolderIssue(t, handler)
	apitest.SetIssueStatus(t, handler, issue, "done")

	testserver.PublishRoleHolders(t, handler, issue, []issues.IssueRoleHolderForTest{{Role: "tester", Session: "ses-a"}})
	testserver.RequireHeldRole(t, database, issue, "ses-a", "tester")
}

// A role the issue's plan defines holds a role of an issue as Legion's six do (legionclaim.IsRole):
// a set naming checker and linter beside the tester is stored whole, and the read the results route
// makes finds the checker's session. A role is a name of the role grammar, so one of 32 characters
// is taken too. The set reads back with Legion's six in the order of the default steps, then
// every other role by name. The controller, a name with a capital and a name of 33 characters are
// each refused 400 INVALID_ROLE_HOLDER naming the grammar, and the stored set stays as it was.
func TestARoleThePlanDefinesHoldsARoleOfAnIssue(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.RoleHolderIssue(t, handler)
	longest := "a" + strings.Repeat("b", 31)

	published := testserver.PublishRoleHolders(t, handler, issue, []issues.IssueRoleHolderForTest{
		{Role: "linter", Session: "ses-l"}, {Role: "checker", Session: "ses-c"}, {Role: "tester", Session: "ses-t"}, {Role: longest, Session: "ses-32"},
	})
	want := []issues.IssueRoleHolderForTest{{Role: "tester", Session: "ses-t"}, {Role: longest, Session: "ses-32"},
		{Role: "checker", Session: "ses-c"}, {Role: "linter", Session: "ses-l"}}
	pairs := func(answer issues.IssueRoleHoldersForTest) []issues.IssueRoleHolderForTest {
		got := []issues.IssueRoleHolderForTest{}
		for _, holder := range answer.Holders {
			got = append(got, issues.IssueRoleHolderForTest{Role: holder.Role, Session: holder.Session})
		}
		return got
	}
	if got := pairs(published); !slices.Equal(got, want) {
		t.Fatalf("the publish answered %#v, want %#v", got, want)
	}
	if got := pairs(testserver.ReadRoleHolders(t, handler, issue)); !slices.Equal(got, want) {
		t.Fatalf("the read answered %#v, want %#v", got, want)
	}
	testserver.RequireHeldRole(t, database, issue, "ses-c", "checker")

	for name, role := range map[string]string{
		"the controller":          "controller",
		"a name with a capital":   "Checker",
		"a name of 33 characters": "c" + strings.Repeat("h", 32),
	} {
		response := apitest.PutRoleHoldersAs(t, handler, issue, map[string]any{
			"holders": []issues.IssueRoleHolderForTest{{Role: "tester", Session: "ses-t2"}, {Role: role, Session: "ses-x"}},
			"actor":   apitest.DaemonSessionOf("ACME"),
		})
		code, message := testserver.RefusalOf(t, response)
		if response.Code != http.StatusBadRequest || code != "INVALID_ROLE_HOLDER" || !strings.Contains(message, legionclaim.RolePattern) {
			t.Errorf("%s: status=%d body=%s, want 400 INVALID_ROLE_HOLDER naming the role grammar", name, response.Code, response.Body.String())
		}
	}
	if got := pairs(testserver.ReadRoleHolders(t, handler, issue)); !slices.Equal(got, want) {
		t.Fatalf("after the refusals the read answered %#v, want the stored set %#v", got, want)
	}
}

// The set reads back in the order of legionclaim.Roles, the order of the default steps (each
// task names its own), whatever order the publication named them in. The PUT answers in that
// order too. The publication names reviewer, implementer and tester, whose sort by name
// (implementer, reviewer, tester) is not their order (implementer, tester, reviewer).
func TestTheRoleHoldersOfAnIssueReadInWorkflowOrder(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.RoleHolderIssue(t, handler)
	if none := testserver.ReadRoleHolders(t, handler, issue); none.Issue != issue || none.Holders == nil || len(none.Holders) != 0 {
		t.Fatalf("the read of an issue with no holder answered %#v, want %s with []", none, issue)
	}

	published := testserver.PublishRoleHolders(t, handler, issue, []issues.IssueRoleHolderForTest{{Role: "reviewer", Session: "ses-r"}, {Role: "implementer", Session: "ses-i"},
		{Role: "tester", Session: "ses-t"}})
	want := []issues.IssueRoleHolderForTest{{Role: "implementer", Session: "ses-i"}, {Role: "tester", Session: "ses-t"}, {Role: "reviewer", Session: "ses-r"}}
	pairs := func(answer issues.IssueRoleHoldersForTest) []issues.IssueRoleHolderForTest {
		got := []issues.IssueRoleHolderForTest{}
		for _, holder := range answer.Holders {
			got = append(got, issues.IssueRoleHolderForTest{Role: holder.Role, Session: holder.Session})
		}
		return got
	}
	if got := pairs(published); !slices.Equal(got, want) {
		t.Fatalf("the publish answered %#v, want %#v", got, want)
	}
	if got := pairs(testserver.ReadRoleHolders(t, handler, issue)); !slices.Equal(got, want) {
		t.Fatalf("the read answered %#v, want %#v", got, want)
	}
	bearer := apitest.BearerRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/role-holders", nil)
	if bearer.Code != http.StatusOK {
		t.Fatalf("the bearer's read: status=%d body=%s", bearer.Code, bearer.Body.String())
	}
	if got := pairs(apitest.DecodeBody[issues.IssueRoleHoldersForTest](t, bearer)); !slices.Equal(got, want) {
		t.Fatalf("the bearer's read answered %#v, want %#v", got, want)
	}

	unknown := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/ACME-999/role-holders", nil, "alice")
	if code, _ := testserver.RefusalOf(t, unknown); unknown.Code != http.StatusNotFound || code != "ISSUE_NOT_FOUND" {
		t.Fatalf("the read of an unknown issue: status=%d body=%s, want 404 ISSUE_NOT_FOUND", unknown.Code, unknown.Body.String())
	}
}

func sortedPairs(holders []model.IssueRoleHolderRecord) []issues.IssueRoleHolderForTest {
	pairs := []issues.IssueRoleHolderForTest{}
	for _, holder := range holders {
		pairs = append(pairs, issues.IssueRoleHolderForTest{Role: holder.Role, Session: holder.Session})
	}
	slices.SortFunc(pairs, func(a, b issues.IssueRoleHolderForTest) int { return strings.Compare(a.Role, b.Role) })
	return pairs
}

// Two publications of one issue that run at the same time leave one of the two sets, whole, and
// never a mix of both: the route replaces the issue's whole set. Each publication that answers 200
// answers the set that it stored, so the one that finished first answers its own set, and the one
// that finished last leaves its set stored. Eighty rounds, the number the check v-set-whole of
// dispatch://INFRA-3994 names, the three shapes in turn, because one round can pass by the order
// the two happen to run in.
func TestTwoPublicationsOfOneIssueAtOnceLeaveOneWholeSet(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.RoleHolderIssue(t, handler)
	shapes := []struct {
		name string
		a, b []issues.IssueRoleHolderForTest
	}{
		{"disjoint roles", []issues.IssueRoleHolderForTest{{Role: "tester", Session: "a1"}}, []issues.IssueRoleHolderForTest{{Role: "implementer", Session: "b1"}}},
		{"the same roles, other sessions",
			[]issues.IssueRoleHolderForTest{{Role: "implementer", Session: "a2"}, {Role: "tester", Session: "a1"}},
			[]issues.IssueRoleHolderForTest{{Role: "implementer", Session: "b2"}, {Role: "tester", Session: "b1"}}},
		{"two sessions that swap roles",
			[]issues.IssueRoleHolderForTest{{Role: "implementer", Session: "s1"}, {Role: "tester", Session: "s2"}},
			[]issues.IssueRoleHolderForTest{{Role: "implementer", Session: "s2"}, {Role: "tester", Session: "s1"}}},
	}
	for round := range 80 {
		shape := shapes[round%len(shapes)]
		testserver.PublishRoleHolders(t, handler, issue, []issues.IssueRoleHolderForTest{{Role: "architect", Session: "z0"}})
		sets := [][]issues.IssueRoleHolderForTest{shape.a, shape.b}
		codes := make([]int, 2)
		answers := make([][]issues.IssueRoleHolderForTest, 2)
		var start, done sync.WaitGroup
		start.Add(1)
		for index, set := range sets {
			done.Add(1)
			go func() {
				defer done.Done()
				start.Wait()
				response := apitest.PutRoleHoldersAs(t, handler, issue, map[string]any{"holders": set, "actor": apitest.DaemonSessionOf("ACME")})
				codes[index] = response.Code
				if response.Code == http.StatusOK {
					answers[index] = sortedPairs(apitest.DecodeBody[issues.IssueRoleHoldersForTest](t, response).Holders)
				}
			}()
		}
		start.Done()
		done.Wait()
		stored := sortedPairs(testserver.ReadRoleHolders(t, handler, issue).Holders)
		if !slices.Equal(stored, shape.a) && !slices.Equal(stored, shape.b) {
			t.Errorf("%s, round %d: the issue stores %v, want exactly %v or %v", shape.name, round+1, stored, shape.a, shape.b)
		}
		for index, set := range sets {
			if codes[index] != http.StatusOK {
				t.Errorf("%s, round %d: publication %d answered %d, want 200", shape.name, round+1, index, codes[index])
			} else if !slices.Equal(answers[index], set) {
				t.Errorf("%s, round %d: publication %d of %v answered %v, want the set it stored", shape.name, round+1, index, set, answers[index])
			}
		}
	}
}

// A session that Dispatch's own rule does not take as a session id (text.IsSessionID) is refused
// with 400, and so is one so long that the table's unique index could not hold it: no body gives a
// 500, which the daemon would retry with no end. The stored set stays as it was.
func TestASessionThatIsNoSessionIDIsRefused(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.RoleHolderIssue(t, handler)
	before := []issues.IssueRoleHolderForTest{{Role: "tester", Session: "ses-t"}}
	random := rand.New(rand.NewPCG(7, 7))
	const letters = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	long := make([]byte, 3000)
	for index := range long {
		long[index] = letters[random.IntN(len(letters))]
	}
	for _, session := range []string{"ses\nx", " ses-t", "ses t", "ses\tx", "ses/x", "ses#x", string(long)} {
		testserver.PublishRoleHolders(t, handler, issue, before)
		response := apitest.PutRoleHoldersAs(t, handler, issue, map[string]any{
			"holders": []issues.IssueRoleHolderForTest{{Role: "reviewer", Session: session}}, "actor": apitest.DaemonSessionOf("ACME"),
		})
		label := session
		if len(label) > 20 {
			label = label[:20] + "…"
		}
		if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != "INVALID_ROLE_HOLDER" {
			t.Errorf("session %q: status=%d body=%.300s, want 400 INVALID_ROLE_HOLDER", label, response.Code, response.Body.String())
		}
		if stored := sortedPairs(testserver.ReadRoleHolders(t, handler, issue).Holders); !slices.Equal(stored, before) {
			t.Errorf("session %q: the issue stores %v after the refusal, want %v", label, stored, before)
		}
	}

	atBound := string(long[:issues.MaxRoleHolderSessionBytesForTest])
	testserver.PublishRoleHolders(t, handler, issue, []issues.IssueRoleHolderForTest{{Role: "reviewer", Session: atBound}})
	if stored := sortedPairs(testserver.ReadRoleHolders(t, handler, issue).Holders); len(stored) != 1 || stored[0].Session != atBound {
		t.Fatalf("a session of %d bytes: the issue stores %v, want it stored", len(atBound), stored)
	}
	over := apitest.PutRoleHoldersAs(t, handler, issue, map[string]any{
		"holders": []issues.IssueRoleHolderForTest{{Role: "reviewer", Session: atBound + "x"}}, "actor": apitest.DaemonSessionOf("ACME"),
	})
	if code, _ := testserver.RefusalOf(t, over); over.Code != http.StatusBadRequest || code != "INVALID_ROLE_HOLDER" {
		t.Fatalf("a session of %d bytes: status=%d body=%.300s, want 400 INVALID_ROLE_HOLDER", len(atBound)+1, over.Code, over.Body.String())
	}
}

// The table's own check on role holds the role grammar the route takes (legionclaim.IsRole), so a
// row the route writes is never refused by the table, a 500, and a row written past the route is
// held to the same rule: a role the issue's plan defines and a name of 32 characters are stored, and
// the controller, a name with a capital and a name of 33 characters are refused by the check.
func TestTheRoleHoldersTableChecksTheRoleGrammar(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.RoleHolderIssue(t, handler)
	insert := func(role, session string) error {
		_, err := database.Pool.Exec(context.Background(),
			`insert into issue_role_holders (issue_key, role, session) values ($1, $2, $3)`, issue, role, session)
		return err
	}
	for role, session := range map[string]string{"checker": "ses-c", "a" + strings.Repeat("b", 31): "ses-32"} {
		if err := insert(role, session); err != nil {
			t.Errorf("the table refused the role %q: %v", role, err)
		}
	}
	for _, role := range []string{"controller", "Checker", "c" + strings.Repeat("h", 32)} {
		if err := insert(role, "ses-x"); !store.ReadSQLState(err).Is(pgerrcode.CheckViolation) {
			t.Errorf("the table answered the role %q with %v, want its check refusing it (%s)", role, err, pgerrcode.CheckViolation)
		}
	}
}
