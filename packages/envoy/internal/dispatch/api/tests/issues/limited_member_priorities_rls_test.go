//go:build testhooks

package issues_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestALimitedMembersWriteKeepsThePrioritiesItDoesNotRead(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	const goal = "goal-of-the-issue"
	apitest.CreateTestPriority(t, rig.Handler, map[string]any{"id": goal, "title": "The goal"}, apitest.BrokerTestPerson)
	issue := rig.Issue(t, apitest.BrokerTestProject, "Work under a goal", map[string]any{"advances": []string{goal}})
	testserver.SeedMember(t, rig.Database, rig.Deps, limitedPriorityMember, "restricted", apitest.BrokerTestProject)
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/issues/" + issue
		full := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, apitest.BrokerTestPerson)
		apitest.RequireTaken(t, "read the issue as a full member", full, http.StatusOK)
		before := apitest.DecodeBody[model.Issue](t, full)
		if !slices.Equal(apitest.AdvanceEntries(before.Advances), []string{goal + " own"}) || before.AdvancesRevision == 0 {
			t.Fatalf("the full member reads the priorities %v at revision %d, want %s", before.Advances, before.AdvancesRevision, goal)
		}
		read := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, limitedPriorityMember)
		apitest.RequireTaken(t, "read the issue as a limited member", read, http.StatusOK)
		shown := apitest.DecodeBody[model.Issue](t, read)
		for held, revision := range map[string]int64{"that they read": shown.AdvancesRevision, "that a full member reads": before.AdvancesRevision} {
			written := apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, path, map[string]any{
				"title": "Renamed by a limited member through " + version, "advances": []string{}, "advances_revision": revision,
			}, limitedPriorityMember)
			apitest.RequireTaken(t, "write back the priorities as they were read, at the revision "+held, written, http.StatusOK)
			answered := apitest.DecodeBody[model.Issue](t, written)
			if strings.Contains(written.Body.String(), goal) || answered.Advances == nil || len(answered.Advances) != 0 || answered.AdvancesRevision != 0 {
				t.Errorf("the limited member's write answers priorities or their revision: %s", written.Body)
			}
			after := apitest.ReadTestIssue(t, rig.Handler, issue)
			if !slices.Equal(after.Advances, before.Advances) || after.AdvancesRevision != before.AdvancesRevision {
				t.Errorf("the limited member's write left the priorities %v at revision %d, want %v at %d",
					after.Advances, after.AdvancesRevision, before.Advances, before.AdvancesRevision)
			}
		}
	}
}

func TestAWriterIsHeldToThePriorityRevisionItReads(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	const seen, hidden, added = "goal-of-everybody", "goal-of-the-private-project", "goal-that-is-added"
	for _, goal := range []string{seen, hidden, added} {
		apitest.CreateTestPriority(t, rig.Handler, map[string]any{"id": goal, "title": "Title of " + goal}, apitest.BrokerTestPerson)
	}
	issue := rig.Issue(t, apitest.BrokerTestProject, "Work under two goals", map[string]any{"advances": []string{seen}})
	first := apitest.ReadTestIssue(t, rig.Handler, issue)
	apitest.RequireTaken(t, "add the second goal", rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+issue,
		map[string]any{"advances": []string{seen, hidden}, "advances_revision": first.AdvancesRevision}), http.StatusOK)
	rig.MakePrivate(t)
	apitest.SeedExec(t, rig.Database, "stop the triggers that keep the keys", `do $$ begin
		if exists (select from pg_trigger where tgrelid = 'priority_nodes'::regclass and tgname = 'zz_row_security_stamp') then
			alter table priority_nodes disable trigger user;
			alter table priority_tuples disable trigger user;
		end if; end $$`)
	apitest.SeedExec(t, rig.Database, "give the second goal to the private project",
		`update priority_nodes set project_key = $2, owner = null, parties = null where kind = 'priority' and id = $1`, hidden, apitest.PrivateTestProject)
	apitest.SeedExec(t, rig.Database, "give its edge to the private project",
		`update priority_tuples set project_key = $2, owner = null, parties = null where to_kind = 'priority' and to_id = $1`, hidden, apitest.PrivateTestProject)

	path := "/api/v1/issues/" + issue
	read := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, apitest.UnlistedPerson)
	apitest.RequireTaken(t, "read the issue without the private goal", read, http.StatusOK)
	shown := apitest.DecodeBody[model.Issue](t, read)
	if !slices.Equal(apitest.AdvanceEntries(shown.Advances), []string{seen + " own"}) {
		t.Fatalf("the reader outside the private project reads %v, want %s alone", shown.Advances, seen)
	}
	written := apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, path,
		map[string]any{"advances": []string{seen}, "advances_revision": shown.AdvancesRevision}, apitest.UnlistedPerson)
	apitest.RequireTaken(t, "write back the priorities as they were read", written, http.StatusOK)
	if strings.Contains(written.Body.String(), hidden) {
		t.Errorf("the write names the hidden goal: %s", written.Body)
	}
	stale := apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, path,
		map[string]any{"advances": []string{added}, "advances_revision": shown.AdvancesRevision - 1}, apitest.UnlistedPerson)
	if stale.Code != http.StatusConflict || strings.Contains(stale.Body.String(), hidden) {
		t.Errorf("a write at a revision that the reader did not read answers %d %s, want 409 without the hidden goal", stale.Code, stale.Body)
	}
	var held int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from priority_members where issue_key = $1 and own and priority_id = any($2)`,
		issue, []string{seen, hidden}).Scan(&held); err != nil {
		t.Fatal(err)
	}
	if held != 2 {
		t.Errorf("the issue is under %d of its 2 goals after the write", held)
	}
}

func TestALimitedMembersStatusChangeAnswersNoPriority(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	const goal = "goal-of-the-changed-issues"
	apitest.CreateTestPriority(t, rig.Handler, map[string]any{"id": goal, "title": "The goal"}, apitest.BrokerTestPerson)
	parent := rig.Issue(t, apitest.BrokerTestProject, "Work under a goal", map[string]any{"advances": []string{goal}})
	rig.Issue(t, apitest.BrokerTestProject, "A child of the work", map[string]any{"parent": parent})
	testserver.SeedMember(t, rig.Database, rig.Deps, limitedPriorityMember, "restricted", apitest.BrokerTestProject)
	path := "/api/v1/issues/" + parent + "/status-change"
	change := map[string]any{"status": "in_progress", "include_children": true, "dry_run": true}
	full := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, path, change, apitest.BrokerTestPerson)
	apitest.RequireTaken(t, "try the change as a full member", full, http.StatusOK)
	if !strings.Contains(full.Body.String(), goal) {
		t.Fatalf("the full member's change does not name %s: %s", goal, full.Body)
	}
	key := uuid.NewString()
	for _, call := range []struct {
		name, key string
		dry       bool
	}{{"a dry run", "", true}, {"the change", key, false}, {"its repeat", key, false}} {
		change["dry_run"] = call.dry
		request := apitest.NewDispatchRequest(t, http.MethodPost, path, change, limitedPriorityMember)
		if call.key != "" {
			request.Header.Set(contracts.IdempotencyKeyHeader, call.key)
		}
		response := rig.Serve(request)
		apitest.RequireTaken(t, call.name+" of a limited member", response, http.StatusOK)
		answer := apitest.DecodeBody[core.StatusChangeAnswerForTest](t, response)
		if strings.Contains(response.Body.String(), goal) || answer.Issue.Key != parent || answer.Issue.Advances == nil || answer.Issue.AdvancesRevision != 0 {
			t.Errorf("%s of a limited member answers %s, want %s without priorities", call.name, response.Body, parent)
		}
		for _, entry := range answer.Changed {
			if entry.Issue != nil && (len(entry.Issue.Advances) != 0 || entry.Issue.AdvancesRevision != 0) {
				t.Errorf("%s of a limited member gives %s the priorities %v at revision %d", call.name, entry.Key, entry.Issue.Advances, entry.Issue.AdvancesRevision)
			}
		}
	}
}

func TestALimitedMembersKeptAnswerAndEventsNameNoPriority(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
			const goal, login = "goal-of-the-kept-answer", "becomes-limited@example.com"
			testserver.SeedMember(t, rig.Database, rig.Deps, login, "full", apitest.BrokerTestProject)
			apitest.CreateTestPriority(t, rig.Handler, map[string]any{"id": goal, "title": "The goal"}, apitest.BrokerTestPerson)
			issue := rig.Issue(t, apitest.BrokerTestProject, "Work under a goal", map[string]any{"advances": []string{goal}})
			path, key := "/api/"+version+"/issues/"+issue, uuid.NewString()
			write := func() (string, model.Issue) {
				t.Helper()
				request := apitest.NewDispatchRequest(t, http.MethodPatch, path, map[string]any{"title": "Work with a kept answer"}, login)
				request.Header.Set(contracts.IdempotencyKeyHeader, key)
				response := rig.Serve(request)
				apitest.RequireTaken(t, "write with a request key", response, http.StatusOK)
				return response.Body.String(), apitest.DecodeBody[model.Issue](t, response)
			}
			events := func() string {
				t.Helper()
				response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path+"/events", nil, login)
				apitest.RequireTaken(t, "read the issue's events", response, http.StatusOK)
				return response.Body.String()
			}
			if body, answered := write(); !slices.Equal(apitest.AdvanceEntries(answered.Advances), []string{goal + " own"}) {
				t.Fatalf("the full member's write answers %s, want %s", body, goal)
			}
			if body := events(); !strings.Contains(body, goal) {
				t.Fatalf("the full member's events do not name %s: %s", goal, body)
			}
			testserver.SeedMember(t, rig.Database, rig.Deps, login, "restricted", "")
			body, answered := write()
			if strings.Contains(body, goal) || answered.Advances == nil || len(answered.Advances) != 0 || answered.AdvancesRevision != 0 || answered.Key != issue {
				t.Errorf("the kept answer of a member who is limited now: %s, want %s without priorities", body, issue)
			}
			if body := events(); strings.Contains(body, goal) || !strings.Contains(body, "Work with a kept answer") {
				t.Errorf("the limited member's events name %s or lack the write: %s", goal, body)
			}
		})
	}
}
