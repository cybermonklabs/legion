//go:build testhooks

package issues_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestChildReopenAuthorityUsesStoredAncestorProjects(t *testing.T) {
	for _, route := range []struct {
		name, method, path string
		cascade            bool
	}{
		{"v1 patch", http.MethodPatch, "/api/v1/issues/PUB-1", false},
		{"v2 patch", http.MethodPatch, "/api/v2/issues/PUB-1", false},
		{"v1 status change", http.MethodPost, "/api/v1/issues/PUB-1/status-change", false},
		{"v2 cascade", http.MethodPatch, "/api/v2/issues/PUB-1", true},
		{"v2 state", http.MethodPut, "/api/v2/issues/PUB-1/state", false},
	} {
		for _, governed := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/governed=%t", route.name, governed), func(t *testing.T) {
				database := storetest.Open(t)
				apitest.SeedIssueWriteProjects(t, database)
				parent, project := "PUB-10", "PRIV"
				if !governed {
					parent, project = "PRIV-10", "PUB"
				}
				apitest.SeedIssueWriteRowIn(t, database, project, parent, "", "done", "A", nil)
				apitest.SeedIssueWriteRow(t, database, "PUB-1", parent, "done", "B", nil)
				mounted := testserver.NewRLSServer(t, database, true, testserver.TestServerOptions{ParentStatusRuleProjects: []string{"PRIV"}})
				apitest.TakeProjectFromTheReader(t, database, api.ServerDepsForTest(mounted.Served).Events, "PRIV")
				token := testserver.PersonalTokenOwnedBy(t, database, "bob")
				field := "status"
				if route.name == "v2 state" {
					field = "state"
				}
				body := map[string]any{field: "todo", "actor": apitest.SessionActor()}
				if route.cascade {
					body["include_children"] = true
				}
				before := issueBoundaryRevisionOf(t, database, "PUB-1")
				response := mounted.Serve(t, apitest.BrokerRequest(t, route.method, route.path, body, "Bearer "+token, ""))
				if governed {
					requireChildStatusRefusal(t, response, "STATUS_WRITE_NOT_PERMITTED", "closed child")
					if after := issueBoundaryRevisionOf(t, database, "PUB-1"); after != before {
						t.Fatal("refused agent reopen changed the child or its events")
					}
					person := testserver.IssueWriteRequest(t, mounted, "alice", route.method, route.path, map[string]any{field: "todo"})
					apitest.RequireTaken(t, "person retains authority to reopen through hidden ancestors", person, http.StatusOK)
					if apitest.CountRows(t, database, `select count(*) from issues where key = $1 and status = 'in_progress' and closed_at is null`, parent) != 1 {
						t.Fatal("person's reopen failed to reopen the governed ancestor")
					}
				} else {
					apitest.RequireTaken(t, "a listed key prefix grants no rule authority", response, http.StatusOK)
				}
			})
		}
	}
}

func TestStatusChangeCommentsUseStoredIssueProjects(t *testing.T) {
	for _, operation := range []string{"cascade", "unlink", "state", "reopen", "repair"} {
		for _, sameProject := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/same-project=%t", operation, sameProject), func(t *testing.T) {
				database := storetest.Open(t)
				apitest.SeedIssueWriteProjects(t, database)
				parent, project := "PUB-20", "PRIV"
				if sameProject {
					parent, project = "PRIV-20", "PUB"
				}
				status := "triage"
				if operation == "reopen" || operation == "repair" {
					status = "done"
				}
				apitest.SeedIssueWriteRowIn(t, database, project, parent, "", status, "A", nil)
				apitest.SeedIssueWriteRow(t, database, "PUB-1", parent, status, "B", nil)
				mounted := testserver.NewRLSServer(t, database, true, testserver.TestServerOptions{ParentStatusRuleProjects: []string{"PUB", "PRIV"}})
				apitest.TakeProjectFromTheReader(t, database, api.ServerDepsForTest(mounted.Served).Events, "PRIV")
				switch operation {
				case "cascade", "unlink":
					body := map[string]any{"status": "todo"}
					if operation == "cascade" {
						body["include_children"] = true
					} else {
						body["unlink_children"] = true
					}
					response := testserver.IssueWriteRequest(t, mounted, "alice", http.MethodPost, "/api/v1/issues/"+parent+"/status-change", body)
					apitest.RequireTaken(t, "status change across a stored-project mismatch", response, http.StatusOK)
				case "state":
					response := testserver.IssueWriteRequest(t, mounted, "alice", http.MethodPut, "/api/v2/issues/"+parent+"/state", map[string]any{"state": "todo", "include_children": true, "reason": "Both start."})
					apitest.RequireTaken(t, "state written across a stored-project mismatch", response, http.StatusOK)
				case "reopen":
					response := testserver.IssueWriteRequest(t, mounted, "alice", http.MethodPatch, "/api/v2/issues/PUB-1", map[string]any{"status": "todo"})
					apitest.RequireTaken(t, "reopen the governed ancestor", response, http.StatusOK)
				case "repair":
					apitest.SeedExec(t, database, "leave an open child for the boot repair", `update issues set status = 'todo', closed_at = null where key = 'PUB-1'`)
					boot, err := api.RunParentStatusRepairAtBootForTest(t.Context(), (*api.ServerDepsForTest(mounted.Served)))
					if err != nil {
						t.Fatal(err)
					}
					if boot != nil {
						api.ServerDetachedForTest(boot).Wait()
					}
				}
				var parentComments, childComments string
				if err := database.Pool.QueryRow(t.Context(), `select coalesce(string_agg(body, E'\n' order by created_at), '') from comments where issue_key = $1`, parent).Scan(&parentComments); err != nil {
					t.Fatal(err)
				}
				if err := database.Pool.QueryRow(t.Context(), `select coalesce(string_agg(body, E'\n' order by created_at), '') from comments where issue_key = 'PUB-1'`).Scan(&childComments); err != nil {
					t.Fatal(err)
				}
				if parentComments == "" || strings.Contains(parentComments, "PUB-1") != sameProject {
					t.Fatalf("parent comment used the child's prefix: %s", parentComments)
				}
				if operation == "cascade" || operation == "unlink" || operation == "state" {
					if childComments == "" || strings.Contains(childComments, parent) != sameProject {
						t.Fatalf("child comment used the parent's prefix: %s", childComments)
					}
					response := testserver.IssueWriteRequest(t, mounted, "bob", http.MethodGet, "/api/v1/issues/PUB-1/comments", nil)
					apitest.RequireTaken(t, "read visible child comments", response, http.StatusOK)
					if !sameProject && strings.Contains(response.Body.String(), parent) {
						t.Fatalf("stored child comment disclosed the hidden parent: %s", response.Body)
					}
				}
				if operation == "reopen" {
					var payload model.IssueEventPayload
					if err := database.Pool.QueryRow(t.Context(), `select payload from events where issue_key = $1 and type = 'issue.updated'`, parent).Scan(&payload); err != nil || payload.Status != "in_progress" {
						t.Fatalf("reopened parent lost its status event: %+v, %v", payload, err)
					}
				}
			})
		}
	}
}

func TestUnprovenArchitectRefusalUsesStoredProjectVisibility(t *testing.T) {
	database := storetest.Open(t)
	apitest.SeedIssueWriteProjects(t, database)
	apitest.SeedIssueWriteRowIn(t, database, "PUB", "PRIV-10", "", "in_progress", "A", nil)
	apitest.SeedIssueWriteRow(t, database, "PUB-1", "PRIV-10", "triage", "B", nil)
	apitest.SeedExec(t, database, "label the visible managing ancestor", `update issues set labels = array['legion'] where key = 'PRIV-10'`)
	apitest.SeedExec(t, database, "require proven architects", `update projects set proven_sessions = true where key = 'PUB'`)
	apitest.SeedExec(t, database, "retain an unproven architect", `insert into issue_role_holders (issue_key, role, session) values ('PRIV-10', 'architect', $1)`, apitest.BrokerTestSession)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Store: database, ParentStatusRuleProjects: []string{"PUB"}})
	apitest.TakeProjectFromTheReader(t, database, rig.Deps.Events, "PRIV")
	caller := testserver.NewBrokerCaller(t)
	answer := apitest.LiveNamedToken(caller.Jkt)
	answer.Person, answer.Projects = "bob", []string{"PUB"}
	rig.Broker.Says("unproven-architect", answer)
	before := issueBoundaryRevisionOf(t, database, "PUB-1")
	response := rig.Serve(caller.Presenting(t, http.MethodPatch, "/api/v2/issues/PUB-1", "unproven-architect", map[string]any{"status": "todo"}))
	requireChildStatusRefusal(t, response, "STATUS_WRITE_NOT_PERMITTED", "daemon must republish priv-10")
	if after := issueBoundaryRevisionOf(t, database, "PUB-1"); after != before {
		t.Fatal("unproven architect refusal changed the child")
	}
}

func TestAStatusChangeKeepsItsRecoveryPointWhereItsCallersRoleReachesNone(t *testing.T) {
	t.Parallel()
	rig := newRepeatRig(t)
	named := rig.File(t, "A status change that its repeat takes over", "in_progress", "")
	child := rig.File(t, "The child that its first step unlinks", "todo", named)
	storetest.TurnRowSecurityOn(t, rig.Database)
	apitest.SeedExec(t, rig.Database, "keep the recovery point from the request role", `
		alter table public.request_key_steps enable row level security;
		create policy no_request_role on public.request_key_steps to dispatch_app using (false);
		create policy the_open_role on public.request_key_steps to dispatch_open using (true);
		create function public.refuse_recovery_by_the_request_role() returns trigger language plpgsql as $$
		begin raise exception 'the request role wrote a recovery point'; end $$;
		create trigger refuse_recovery_by_the_request_role before update of recovery on public.request_keys
			for each row when (current_user = 'dispatch_app') execute function public.refuse_recovery_by_the_request_role();`)
	const key = "recover-as-the-owner"
	write := apitest.StatusChangeOf(named, map[string]any{"status": "done", "unlink_children": true, "expected_sequence": apitest.IssueLastSeq(t, rig.Database, named)})
	resume := rig.stopAfterStep(t, write, key, 0)
	rig.lapse(t, key)
	repeated := rig.KeyedStatusChange(t, write, key)
	apitest.RequireTaken(t, "finish the recovered status change", repeated, http.StatusOK)
	changed := map[string]bool{}
	for _, entry := range apitest.DecodeBody[core.StatusChangeAnswerForTest](t, repeated).Changed {
		changed[entry.Key] = true
	}
	if len(changed) != 2 || !changed[named] || !changed[child] {
		t.Errorf("the repeat answers the changed issues %v, want %s and the child %s that the first run unlinked", changed, named, child)
	}
	apitest.RequireTaken(t, "refuse the superseded attempt", resume(), http.StatusConflict)
}

func TestRecoveredStatusCommentsUseCurrentStoredProjects(t *testing.T) {
	for _, test := range []struct {
		name, child, project string
		revoked              bool
	}{
		{"same project under another prefix", "OTHER-900", apitest.RuleProject, false},
		{"another project under the same prefix", apitest.RuleProject + "-900", "OTHER", false},
		{"another project hidden before recovery", apitest.RuleProject + "-900", "OTHER", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			rig := newRepeatRig(t)
			apitest.CreateTestProject(t, rig.Handler, "OTHER")
			named, child := rig.File(t, "A recovered status change", "in_progress", ""), test.child
			apitest.SeedIssueWriteRowIn(t, rig.Database, test.project, child, named, "todo", "zz", nil)
			const key = "recover-stored-project-comment"
			write := apitest.StatusChangeOf(named, map[string]any{"status": "done", "unlink_children": true, "expected_sequence": apitest.IssueLastSeq(t, rig.Database, named)})
			resume := rig.stopAfterStep(t, write, key, 0)
			if test.revoked {
				apitest.MakeProjectPrivateTo(t, rig.Database, api.ServerDepsForTest(rig.served).Events, "OTHER", "bob")
			}
			rig.lapse(t, key)
			repeated := rig.KeyedStatusChange(t, write, key)
			apitest.RequireTaken(t, "finish the recovered status change", repeated, http.StatusOK)
			if answered := repeated.Body.String(); strings.Contains(answered, child) == test.revoked {
				t.Fatalf("recovered answer names %s: %t; its caller has lost it: %t: %s", child, !test.revoked, test.revoked, answered)
			}
			apitest.RequireTaken(t, "refuse the superseded attempt", resume(), http.StatusConflict)
			var body string
			if err := rig.Database.Pool.QueryRow(t.Context(), `select body from comments where issue_key = $1 order by created_at desc limit 1`, named).Scan(&body); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(body, child) != (test.project == apitest.RuleProject) {
				t.Fatalf("recovered comment used the key's prefix: %s", body)
			}
		})
	}
}
