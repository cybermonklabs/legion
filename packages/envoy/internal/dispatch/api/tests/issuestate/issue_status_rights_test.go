//go:build testhooks

package issuestate_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func childStatusRig(t *testing.T) *testserver.LegionStatusRig {
	t.Helper()
	return childStatusRigOn(t, testserver.TestServerOptions{})
}

func childStatusRigOn(t *testing.T, serving testserver.TestServerOptions) *testserver.LegionStatusRig {
	t.Helper()
	serving.ParentStatusRuleProjects = []string{apitest.BrokerTestProject}
	return testserver.ProvenSessionsRigOn(t, serving)
}

type childStatusRoute struct {
	name, method, version, suffix string
	cascade, marked, state        bool
}

var childStatusRoutes = []childStatusRoute{
	{name: "v1 patch", method: http.MethodPatch, version: "v1"},
	{name: "v2 patch", method: http.MethodPatch, version: "v2"},
	{name: "v1 cascade", method: http.MethodPost, version: "v1", suffix: "/status-change", cascade: true},
	{name: "v2 cascade", method: http.MethodPatch, version: "v2", cascade: true},
	{name: "v1 marked write", method: http.MethodPost, version: "v1", suffix: "/status-writes", marked: true},
	{name: "v2 marked write", method: http.MethodPost, version: "v2", suffix: "/status-writes", marked: true},
	{name: "v2 state", method: http.MethodPut, version: "v2", suffix: "/state", state: true},
	{name: "v2 state cascade", method: http.MethodPut, version: "v2", suffix: "/state", state: true, cascade: true},
}

func cascadingStatusRoutes() []childStatusRoute {
	return slices.DeleteFunc(slices.Clone(childStatusRoutes), func(route childStatusRoute) bool { return !route.cascade })
}

func (route childStatusRoute) Write(t *testing.T, rig *testserver.LegionStatusRig, as apitest.LegionCredential, key, status string, dryRun bool) *httptest.ResponseRecorder {
	t.Helper()
	body := map[string]any{"status": status}
	if route.state {
		body = map[string]any{"state": status}
	}
	if route.cascade {
		body["include_children"] = true
		if dryRun {
			body["dry_run"] = true
		}
	}
	if route.marked {
		body["expected_sequence"] = apitest.IssueLastSeq(t, rig.Database, key)
		body["write_id"] = uuid.NewString()
	}
	return as.Send(t, route.method, "/api/"+route.version+"/issues/"+key+route.suffix, body)
}

type childStatusSnapshot struct {
	row    string
	events int
}

func childStatusSnapshotOf(t *testing.T, rig *testserver.LegionStatusRig, keys ...string) []childStatusSnapshot {
	t.Helper()
	var snapshots []childStatusSnapshot
	for _, key := range keys {
		var snap childStatusSnapshot
		if err := rig.Database.Pool.QueryRow(t.Context(), `select to_jsonb(i)::text,
			(select count(*) from events e where e.issue_key = i.key) from issues i where i.key = $1`, key).Scan(&snap.row, &snap.events); err != nil {
			t.Fatalf("read issue and event count for %s: %v", key, err)
		}
		snapshots = append(snapshots, snap)
	}
	return snapshots
}

func requireChildStatusUnchanged(t *testing.T, rig *testserver.LegionStatusRig, before []childStatusSnapshot, keys ...string) {
	t.Helper()
	if after := childStatusSnapshotOf(t, rig, keys...); !reflect.DeepEqual(before, after) {
		t.Fatalf("the status request changed issues or events on %v: before %+v, after %+v", keys, before, after)
	}
}

func requireChildStatusRefusal(t *testing.T, response *httptest.ResponseRecorder, code, reason string) {
	t.Helper()
	refusal := apitest.DecodeBody[core.ErrorBodyForTest](t, response)
	if response.Code != http.StatusForbidden || refusal.Code != code || !strings.Contains(strings.ToLower(refusal.Error), reason) {
		t.Errorf("status=%d body=%s; want 403 %s naming %q", response.Code, response.Body.String(), code, reason)
	}
	if challenge := response.Header().Get("WWW-Authenticate"); challenge != "" {
		t.Errorf("%s is not a scope refusal; got WWW-Authenticate: %s", code, challenge)
	}
}

func TestTurningOnProvenSessionsRequiresDaemonPublishedArchitectsForChildTodo(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRigOn(t, testserver.TestServerOptions{ParentStatusRuleProjects: []string{apitest.BrokerTestProject}, Settle: time.Hour})
	architect := rig.ProvenSession(t, apitest.ChildStatusArchitect)
	daemon := rig.Credential(t, apitest.LegionDaemonToken)
	shared := rig.Credential(t, apitest.LegionSharedToken)
	legacyRoot := rig.Issue(t, []string{"legion"}, "", "in_progress")
	provenRoot := rig.Issue(t, []string{"legion"}, "", "in_progress")
	holder := legionkit.IssueRoleHolderSetEntryForTest{Role: "architect", Session: apitest.ChildStatusArchitect}
	legacyPath := "/api/v2/issues/" + legacyRoot + "/role-holder-session-set"
	apitest.RequireTaken(t, "shared token publishes while proven sessions are off", shared.Send(t, http.MethodPut, legacyPath, map[string]any{
		"actor": apitest.DaemonSessionOf(apitest.BrokerTestProject), "holders": []legionkit.IssueRoleHolderSetEntryForTest{holder},
	}), http.StatusOK)
	apitest.RequireTaken(t, "daemon proves both architects before the switch", daemon.Send(t, http.MethodPut,
		"/api/v2/issues/"+provenRoot+"/role-holder-session-set", map[string]any{
			"holders": []legionkit.IssueRoleHolderSetEntryForTest{holder, {Role: "architect", Session: "ses-z-other-architect"}},
		}), http.StatusOK)

	patch := childStatusRoutes[1]
	child := rig.Issue(t, nil, legacyRoot, "triage")
	apitest.RequireTaken(t, "shared-token row still qualifies while proven sessions are off",
		patch.Write(t, rig, architect, child, "todo", false), http.StatusOK)
	switchResponse := rig.AsPerson(t, http.MethodPatch, "/api/v2/projects/"+apitest.BrokerTestProject, map[string]any{"proven_sessions": true})
	if !apitest.AnsweredProvenSessions(t, "turn proven sessions on", http.StatusOK, switchResponse) {
		t.Fatal("proven sessions stayed off")
	}

	t.Run("daemon-published architect still qualifies", func(t *testing.T) {
		child := rig.Issue(t, nil, provenRoot, "triage")
		apitest.RequireTaken(t, "daemon-published architect sets child to todo", patch.Write(t, rig, architect, child, "todo", false), http.StatusOK)
		(testserver.RuleRig{Database: rig.Database}).RequireIssue(t, child, "todo", provenRoot)
	})
	t.Run("shared-token row no longer grants authority", func(t *testing.T) {
		child := rig.Issue(t, nil, legacyRoot, "triage")
		before := childStatusSnapshotOf(t, rig, child)
		requireChildStatusRefusal(t, patch.Write(t, rig, architect, child, "todo", false), "STATUS_WRITE_NOT_PERMITTED", "daemon must republish "+strings.ToLower(legacyRoot))
		requireChildStatusUnchanged(t, rig, before, child)
	})
	t.Run("identical daemon republication grants authority", func(t *testing.T) {
		before := childStatusSnapshotOf(t, rig, legacyRoot)
		apitest.RequireTaken(t, "daemon proves the unchanged holder set", daemon.Send(t, http.MethodPut, legacyPath, map[string]any{
			"holders": []legionkit.IssueRoleHolderSetEntryForTest{holder},
		}), http.StatusOK)
		requireChildStatusUnchanged(t, rig, before, legacyRoot)
		child := rig.Issue(t, nil, legacyRoot, "triage")
		apitest.RequireTaken(t, "newly proven architect sets child to todo", patch.Write(t, rig, architect, child, "todo", false), http.StatusOK)
		(testserver.RuleRig{Database: rig.Database}).RequireIssue(t, child, "todo", legacyRoot)
	})
}

func TestTheLegacyRoleHolderMirrorDoesNotProveAChangedRole(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	root := rig.Issue(t, []string{"legion"}, "", "in_progress")
	rig.PublishRoles(t, root, issues.IssueRoleHolderForTest{Role: "reviewer", Session: apitest.ChildStatusArchitect})
	tag, err := rig.Database.Pool.Exec(t.Context(), `update issue_role_holders set role = 'architect', daemon_proven = true
		where issue_key = $1 and session = $2 and role = 'reviewer'`, root, apitest.ChildStatusArchitect)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("change the legacy holder's role: rows=%d err=%v", tag.RowsAffected(), err)
	}
	mirrored := testserver.ReadRoleHolderSessionSet(t, rig.Handler, root).Holders
	if len(mirrored) != 1 || mirrored[0].Session != apitest.ChildStatusArchitect || mirrored[0].Role != "architect" {
		t.Fatalf("the legacy update mirrored %+v; want the same session as architect", mirrored)
	}
	child := rig.Issue(t, nil, root, "triage")
	architect := rig.ProvenSession(t, apitest.ChildStatusArchitect)
	requireChildStatusRefusal(t, childStatusRoutes[1].Write(t, rig, architect, child, "todo", false), "STATUS_WRITE_NOT_PERMITTED", "daemon must republish "+strings.ToLower(root))
}

func TestAnArchitectCanRequestBlockedWorkBeforeAPersonStopsTheChild(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	parent := rig.Issue(t, []string{"legion"}, "", "in_progress")
	rig.PublishRoles(t, parent, testserver.ArchitectOf(apitest.ChildStatusArchitect))
	architect := rig.ProvenSession(t, apitest.ChildStatusArchitect)
	person := rig.Credential(t, apitest.LegionBrowserSignIn)
	blocker := rig.Issue(t, nil, "", "todo")
	child := rig.Issue(t, []string{"legion"}, parent, "triage")
	path := "/api/v2/issues/" + child
	patch := childStatusRoutes[1]
	apitest.RequireTaken(t, "the person places the child with an open dependency in backlog", person.Send(t, http.MethodPatch, path,
		map[string]any{"status": "backlog", "blocked_by": []string{blocker}}), http.StatusOK)

	requireHeld := func(status string) {
		t.Helper()
		response := person.Send(t, http.MethodGet, path+"/workflow", nil)
		apitest.RequireTaken(t, "read the child's admission hold", response, http.StatusOK)
		got := apitest.DecodeBody[apitest.Rule7Snapshot](t, response)
		if got.Status != status || got.Labeled == nil || !*got.Labeled || got.Admission == nil ||
			got.Admission.Eligible || !reflect.DeepEqual(got.Admission.BlockedBy, []string{blocker}) {
			t.Fatalf("%s in %s reads status %q, labeled %v and admission %+v, want the open blocker %s",
				child, status, got.Status, got.Labeled, got.Admission, blocker)
		}
	}
	requireHeld("backlog")
	apitest.RequireTaken(t, "the managing architect first requests work on the blocked child",
		patch.Write(t, rig, architect, child, "todo", false), http.StatusOK)
	requireHeld("todo")

	sequence := apitest.IssueLastSeq(t, rig.Database, child)
	blocked := rig.Credential(t, apitest.LegionDaemonToken).Send(t, http.MethodPatch, path, map[string]any{
		"status": "in_progress", "expected_sequence": sequence, "check_admission": true,
	})
	refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, blocked)
	if blocked.Code != http.StatusConflict || refusal.Code != "ISSUE_CHANGED" || !strings.Contains(refusal.Error, "no longer qualifies for admission") {
		t.Fatalf("the daemon's checked admission of %s answered %d %s, want a conflict naming the admission check",
			child, blocked.Code, blocked.Body.String())
	}
	var attempts, launches int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select
		(select count(*) from workflow_task_attempts where issue_key = $1),
		(select count(*) from workflow_run_launches where issue_key = $1)`, child).Scan(&attempts, &launches); err != nil {
		t.Fatalf("read the attempts and launches for %s: %v", child, err)
	}
	if attempts != 0 || launches != 0 {
		t.Fatalf("the blocked child %s has %d attempts and %d launches, want none", child, attempts, launches)
	}

	apitest.RequireTaken(t, "the person later stops the same child", patch.Write(t, rig, person, child, "backlog", false), http.StatusOK)
	(testserver.RuleRig{Database: rig.Database}).RequireIssue(t, child, "backlog", parent)
	var stopRecorded bool
	if err := rig.Database.Pool.QueryRow(t.Context(), `select exists (
		select from events where issue_key = $1 and seq > $2 and type = 'issue.updated'
			and actor->>'kind' = 'user' and actor->>'id' = $3 and payload->>'status' = 'backlog'
			and payload->'changed' ? 'status' and payload->>'status_role' = 'person'
	)`, child, sequence, apitest.BrokerTestPerson).Scan(&stopRecorded); err != nil || !stopRecorded {
		t.Fatalf("read the person's backlog stop for %s after sequence %d: recorded=%t err=%v", child, sequence, stopRecorded, err)
	}
	before := childStatusSnapshotOf(t, rig, child, parent, blocker)
	requireChildStatusRefusal(t, patch.Write(t, rig, architect, child, "todo", false),
		"STATUS_WRITE_NOT_PERMITTED", "a person stopped this child")
	requireChildStatusUnchanged(t, rig, before, child, parent, blocker)
}

func TestChildTodoRequiresTheCurrentManagingArchitectAndAnUnstartedUnpausedChild(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	architect := rig.ProvenSession(t, apitest.ChildStatusArchitect)
	root := rig.Issue(t, []string{"Legion"}, "", "in_progress")
	rig.PublishRoles(t, root, testserver.ArchitectOf(apitest.ChildStatusArchitect))
	unrelated := rig.ProvenSession(t, "ses-architect-of-other-tree")
	other := rig.Issue(t, []string{"legion"}, "", "in_progress")
	rig.PublishRoles(t, other, testserver.ArchitectOf("ses-architect-of-other-tree"))
	for _, route := range childStatusRoutes {
		t.Run(route.name, func(t *testing.T) {
			child := rig.Issue(t, nil, root, "triage")
			before := childStatusSnapshotOf(t, rig, root, child)
			if route.cascade {
				requireChildStatusRefusal(t, route.Write(t, rig, unrelated, child, "todo", true), "STATUS_WRITE_NOT_PERMITTED", "architect")
			}
			requireChildStatusRefusal(t, route.Write(t, rig, unrelated, child, "todo", false), "STATUS_WRITE_NOT_PERMITTED", "architect")
			requireChildStatusUnchanged(t, rig, before, root, child)
			apitest.RequireTaken(t, "the managing architect sets todo", route.Write(t, rig, architect, child, "todo", false), http.StatusOK)
			(testserver.RuleRig{Database: rig.Database}).RequireIssue(t, child, "todo", root)
			(testserver.RuleRig{Database: rig.Database}).RequireIssue(t, root, "in_progress", "")
			var authorized bool
			if err := rig.Database.Pool.QueryRow(t.Context(), `select coalesce(payload->'status_rights' = 'true'::jsonb, false) from events
				where issue_key = $1 and type = 'issue.updated' order by seq desc limit 1`, child).Scan(&authorized); err != nil || !authorized {
				t.Errorf("%s todo lacks the status_rights event fact: %v", child, err)
			}
			if !route.marked {
				after := childStatusSnapshotOf(t, rig, root, child)
				apitest.RequireTaken(t, "the same todo is a no-op", route.Write(t, rig, architect, child, "todo", false), http.StatusOK)
				requireChildStatusUnchanged(t, rig, after, root, child)
			}
		})
	}

	patch := childStatusRoutes[0]
	for _, row := range []struct{ prior, current, reason string }{
		{"", "icebox", "paused"}, {"", "in_progress", "started"},
		{"in_progress", "triage", "started"}, {"todo", "triage", "paused"}, {"todo", "backlog", "paused"},
	} {
		t.Run(row.prior+" to "+row.current, func(t *testing.T) {
			child := rig.Issue(t, nil, root, row.prior)
			testserver.SetChildStatusAsPerson(t, rig, child, row.current)
			before := childStatusSnapshotOf(t, rig, root, child)
			requireChildStatusRefusal(t, patch.Write(t, rig, architect, child, "todo", false), "STATUS_WRITE_NOT_PERMITTED", row.reason)
			requireChildStatusUnchanged(t, rig, before, root, child)
		})
	}

	t.Run("a child a person put in backlog before anyone asked for its work", func(t *testing.T) {
		for _, route := range childStatusRoutes {
			child := rig.Issue(t, nil, root, "backlog")
			(testserver.RuleRig{Database: rig.Database}).RequireIssue(t, child, "backlog", root)
			apitest.RequireTaken(t, route.name+": the managing architect sets a never-run child in initial backlog to todo",
				route.Write(t, rig, architect, child, "todo", false), http.StatusOK)
			(testserver.RuleRig{Database: rig.Database}).RequireIssue(t, child, "todo", root)
		}
		child := rig.Issue(t, nil, root, "backlog")
		testserver.SetChildStatusAsPerson(t, rig, child, "triage")
		apitest.RequireTaken(t, "the managing architect sets a never-run child a person moved back to triage to todo",
			patch.Write(t, rig, architect, child, "todo", false), http.StatusOK)
		(testserver.RuleRig{Database: rig.Database}).RequireIssue(t, child, "todo", root)
	})

	t.Run("a child the controller put in backlog before anyone asked for its work", func(t *testing.T) {
		controller := rig.ProvenSession(t, apitest.ChildStatusController)
		child := rig.Issue(t, nil, root, "triage")
		apitest.RequireTaken(t, "the controller puts the never-run child in backlog",
			patch.Write(t, rig, controller, child, "backlog", false), http.StatusOK)
		apitest.RequireTaken(t, "the managing architect sets it to todo",
			patch.Write(t, rig, architect, child, "todo", false), http.StatusOK)
		(testserver.RuleRig{Database: rig.Database}).RequireIssue(t, child, "todo", root)
	})

	for _, editor := range []struct {
		name string
		as   apitest.LegionCredential
	}{
		{"person", rig.Credential(t, apitest.LegionBrowserSignIn)},
		{"controller", rig.ProvenSession(t, apitest.ChildStatusController)},
	} {
		t.Run("first admission after a title edit by the "+editor.name, func(t *testing.T) {
			child := rig.Issue(t, nil, root, "backlog")
			const title = "Renamed before first admission"
			edited := editor.as.Send(t, http.MethodPatch, "/api/v2/issues/"+child, map[string]any{"title": title})
			apitest.RequireTaken(t, "edit the title of the backlogged child", edited, http.StatusOK)
			if got := apitest.DecodeBody[model.Issue](t, edited).Title; got != title {
				t.Fatalf("edited title = %q, want %q", got, title)
			}
			stored := testserver.RuleRig{Database: rig.Database}
			stored.RequireIssue(t, child, "backlog", root)
			apitest.RequireTaken(t, "the managing architect sets the edited child to todo",
				childStatusRoutes[1].Write(t, rig, architect, child, "todo", false), http.StatusOK)
			stored.RequireIssue(t, child, "todo", root)
		})
	}

	for _, remover := range managingStopWriters(t, rig) {
		t.Run("a never-run child loses its Legion label to the "+remover.Name, func(t *testing.T) {
			child := rig.Issue(t, []string{"legion", "keep"}, root, "backlog")
			edited := remover.Send(t, http.MethodPatch, "/api/v2/issues/"+child, map[string]any{"labels": []string{"keep"}})
			apitest.RequireTaken(t, "remove the child's own Legion label", edited, http.StatusOK)
			if got := apitest.DecodeBody[model.Issue](t, edited).Labels; len(got) != 1 || got[0] != "keep" {
				t.Fatalf("edited labels = %v, want [keep]", got)
			}
			stored := testserver.RuleRig{Database: rig.Database}
			stored.RequireIssue(t, child, "backlog", root)
			before := childStatusSnapshotOf(t, rig, child, root)
			v2 := childStatusRoutes[1]
			requireChildStatusRefusal(t, v2.Write(t, rig, architect, child, "todo", false),
				"STATUS_WRITE_NOT_PERMITTED", "legion label was removed")
			requireChildStatusUnchanged(t, rig, before, child, root)
			apitest.RequireTaken(t, "the "+remover.Name+" follows the refusal's remedy",
				v2.Write(t, rig, remover, child, "todo", false), http.StatusOK)
			stored.RequireIssue(t, child, "todo", root)
		})
	}

	t.Run("a child the controller stopped in backlog stays stopped", func(t *testing.T) {
		controller := rig.ProvenSession(t, apitest.ChildStatusController)
		for _, prior := range []string{"todo", "in_progress"} {
			child := rig.Issue(t, nil, root, prior)
			apitest.RequireTaken(t, "the controller stops the child", patch.Write(t, rig, controller, child, "backlog", false), http.StatusOK)
			before := childStatusSnapshotOf(t, rig, root, child)
			requireChildStatusRefusal(t, patch.Write(t, rig, architect, child, "todo", false), "STATUS_WRITE_NOT_PERMITTED",
				"only a person or the project's controller")
			requireChildStatusUnchanged(t, rig, before, root, child)
		}
	})

	t.Run("a denied child leaves even an allowed earlier cascade step untouched", func(t *testing.T) {
		target := rig.Issue(t, []string{"legion"}, "", "triage")
		descendant := rig.Issue(t, nil, target, "triage")
		for _, route := range cascadingStatusRoutes() {
			before := childStatusSnapshotOf(t, rig, target, descendant)
			requireChildStatusRefusal(t, route.Write(t, rig, unrelated, target, "todo", false), "STATUS_WRITE_NOT_PERMITTED", "architect")
			requireChildStatusUnchanged(t, rig, before, target, descendant)
		}
	})

	t.Run("a refused direct close settles no pending document edit", func(t *testing.T) {
		child := rig.PersonIssue(t, map[string]any{"parent": root, "spec": "Context\n"})
		if _, err := apitest.ReplaceDocumentText(rig.Database, api.ServerDepsForTest(rig.Served).Docs, child.PrimaryArtifactID,
			"Context\n\n:::ask{#child-close urgency=\"high\" multiple=\"false\"}\nShip it now?\n:::\n",
			model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}); err != nil {
			t.Fatal(err)
		}
		before := childStatusSnapshotOf(t, rig, root, child.Key)
		versions := apitest.UploadedVersionCount(t, rig.Database, child.PrimaryArtifactID)
		requireChildStatusRefusal(t, patch.Write(t, rig, architect, child.Key, "done", false), "STATUS_WRITE_NOT_PERMITTED", "done")
		requireChildStatusUnchanged(t, rig, before, root, child.Key)
		if after := apitest.UploadedVersionCount(t, rig.Database, child.PrimaryArtifactID); after != versions {
			t.Errorf("the refused close left %d document versions, want %d", after, versions)
		}
	})

	t.Run("unbound grandchild under the Legion root", func(t *testing.T) {
		middle := rig.Issue(t, nil, root, "todo")
		child := rig.Issue(t, nil, middle, "triage")
		apitest.RequireTaken(t, "the root's architect sets its grandchild todo", patch.Write(t, rig, architect, child, "todo", false), http.StatusOK)
		(testserver.RuleRig{Database: rig.Database}).RequireIssue(t, child, "todo", middle)
	})

	sibling := rig.Issue(t, nil, root, "todo")
	rig.PublishRoles(t, sibling, testserver.ArchitectOf("ses-sibling-architect"))
	child := rig.Issue(t, nil, root, "triage")
	forged := apitest.LegionCredential{Send: rig.Bearer("agent-token", map[string]any{"kind": "session", "id": apitest.ChildStatusArchitect, "proven": true})}
	otherProject := rig.BrokerCredential(t, "another project with a matching session", func(answer *ciphertoken.Introspection) {
		answer.Session = apitest.ChildStatusArchitect
		answer.Projects = []string{apitest.LegionOtherProject}
	})
	for _, as := range []apitest.LegionCredential{rig.ProvenSession(t, "ses-sibling-architect"), forged, otherProject} {
		before := childStatusSnapshotOf(t, rig, root, child)
		requireChildStatusRefusal(t, patch.Write(t, rig, as, child, "todo", false), "STATUS_WRITE_NOT_PERMITTED", "architect")
		requireChildStatusUnchanged(t, rig, before, root, child)
	}

	t.Run("the credential of another project's controller proves no authority here", func(t *testing.T) {
		foreignController := rig.BrokerCredential(t, "controller of a different project", func(answer *ciphertoken.Introspection) {
			answer.Session = apitest.ChildStatusController
			answer.Projects = []string{apitest.LegionOtherProject}
		})
		before := childStatusSnapshotOf(t, rig, root, child)
		requireChildStatusRefusal(t, patch.Write(t, rig, foreignController, child, "backlog", false), "STATUS_WRITE_NOT_PERMITTED", "backlog")
		requireChildStatusUnchanged(t, rig, before, root, child)
	})

	t.Run("a mixed patch cannot leave the tree and change status", func(t *testing.T) {
		destination := rig.Issue(t, nil, "", "in_progress")
		before := childStatusSnapshotOf(t, rig, root, child, destination)
		response := architect.Send(t, http.MethodPatch, "/api/v2/issues/"+child,
			map[string]any{"status": "backlog", "parent": destination})
		requireChildStatusRefusal(t, response, "STATUS_WRITE_NOT_PERMITTED", "backlog")
		requireChildStatusUnchanged(t, rig, before, root, child, destination)
	})

	t.Run("a cascade cannot use a root write to defer its children", func(t *testing.T) {
		for _, route := range cascadingStatusRoutes() {
			for _, status := range []string{"backlog", "icebox", "triage", "done"} {
				target := rig.Issue(t, []string{"legion"}, "", "in_progress")
				rig.PublishRoles(t, target, testserver.ArchitectOf(apitest.ChildStatusArchitect))
				descendant := rig.Issue(t, nil, target, "todo")
				before := childStatusSnapshotOf(t, rig, target, descendant)
				requireChildStatusRefusal(t, route.Write(t, rig, architect, target, status, false), "STATUS_WRITE_NOT_PERMITTED", status)
				requireChildStatusUnchanged(t, rig, before, target, descendant)
			}
		}
	})

	t.Run("only the controller or a person moves a paused child back to todo", func(t *testing.T) {
		controller := rig.ProvenSession(t, apitest.ChildStatusController)
		person := rig.Credential(t, "a personal token holding person")
		for _, as := range []apitest.LegionCredential{controller, person} {
			child := rig.Issue(t, nil, root, "todo")
			for _, status := range []string{"backlog", "todo", "icebox", "triage", "done"} {
				apitest.RequireTaken(t, "an authorized writer moves the child to "+status, patch.Write(t, rig, as, child, status, false), http.StatusOK)
				(testserver.RuleRig{Database: rig.Database}).RequireIssue(t, child, status, root)
			}
		}
	})

	t.Run("controller attribution and the protected root backlog marker", func(t *testing.T) {
		target := rig.Issue(t, []string{"legion"}, "", "in_progress")
		controller := rig.ProvenSession(t, apitest.ChildStatusController)
		expectEvent := func(key, status, role, rights string) {
			t.Helper()
			var gotStatus, gotRole, gotRights string
			if err := rig.Database.Pool.QueryRow(t.Context(), `select payload->>'status',
				coalesce(payload->>'status_role', ''), coalesce((payload->'status_rights')::text, '')
				from events where issue_key = $1 and type in ('issue.updated', 'issue.closed')
				order by seq desc limit 1`, key).Scan(&gotStatus, &gotRole, &gotRights); err != nil {
				t.Fatalf("read %s's status event: %v", key, err)
			}
			if gotStatus != status || gotRole != role || gotRights != rights {
				t.Errorf("%s status, role, rights = %q, %q, %q; want %q, %q, %q", key, gotStatus, gotRole, gotRights, status, role, rights)
			}
		}
		for _, move := range []struct{ status, rights string }{
			{"backlog", "true"}, {"todo", ""}, {"icebox", "true"},
		} {
			apitest.RequireTaken(t, "controller sets root to "+move.status, patch.Write(t, rig, controller, target, move.status, false), http.StatusOK)
			expectEvent(target, move.status, "controller", move.rights)
		}

		child := rig.Issue(t, nil, target, "triage")
		apitest.RequireTaken(t, "controller sets child to todo", childStatusRoutes[1].Write(t, rig, controller, child, "todo", false), http.StatusOK)
		expectEvent(child, "todo", "controller", "true")

		person := apitest.LegionCredential{Send: rig.Bearer(testserver.PersonalTokenHolding(t, rig.Database, model.ScopePerson),
			map[string]any{"kind": "session", "id": apitest.ChildStatusController})}
		apitest.RequireTaken(t, "person names the controller session without taking its role", patch.Write(t, rig, person, target, "todo", false), http.StatusOK)
		expectEvent(target, "todo", "", "")
		apitest.RequireTaken(t, "person parks the root", patch.Write(t, rig, person, target, "backlog", false), http.StatusOK)
		expectEvent(target, "backlog", "", "true")
		apitest.RequireTaken(t, "person starts the root again", patch.Write(t, rig, person, target, "todo", false), http.StatusOK)
		apitest.RequireTaken(t, "publish priority authority without status authority", rig.Credential(t, apitest.LegionDaemonToken).Send(t, http.MethodPut,
			apitest.ControllerAPIPath(apitest.BrokerTestProject), map[string]any{"session": apitest.ChildStatusArchitect, "status_session": nil, "revision": 2}), http.StatusOK)
		before := childStatusSnapshotOf(t, rig, target)
		for _, status := range []string{"backlog", "icebox"} {
			requireChildStatusRefusal(t, patch.Write(t, rig, architect, target, status, false), "STATUS_WRITE_NOT_PERMITTED", status)
			requireChildStatusUnchanged(t, rig, before, target)
		}
		apitest.RequireTaken(t, "ordinary session writes a root status outside the rule", architect.Send(t, http.MethodPatch,
			"/api/v1/issues/"+target, map[string]any{"status": "in_progress", "status_role": "controller", "status_rights": true}), http.StatusOK)
		expectEvent(target, "in_progress", "", "")
	})

	t.Run("the daemon's completion is not a pause", func(t *testing.T) {
		child := rig.Issue(t, nil, root, "in_progress")
		daemon := rig.Credential(t, apitest.LegionDaemonToken)
		before := childStatusSnapshotOf(t, rig, root, child)
		requireChildStatusRefusal(t, patch.Write(t, rig, daemon, child, "backlog", false), "STATUS_WRITE_NOT_PERMITTED", "backlog")
		requireChildStatusUnchanged(t, rig, before, root, child)
		apitest.RequireTaken(t, "daemon completion", patch.Write(t, rig, daemon, child, "done", false), http.StatusOK)
		(testserver.RuleRig{Database: rig.Database}).RequireIssue(t, child, "done", root)
		for _, status := range []string{"backlog", "icebox", "triage"} {
			waiting := rig.Issue(t, nil, root, status)
			before := childStatusSnapshotOf(t, rig, root, waiting)
			requireChildStatusRefusal(t, patch.Write(t, rig, daemon, waiting, "todo", false), "STATUS_WRITE_NOT_PERMITTED", "architect")
			requireChildStatusUnchanged(t, rig, before, root, waiting)
		}
	})

	t.Run("the issue read explains why the child has no start record", func(t *testing.T) {
		child := rig.Issue(t, nil, root, "triage")
		apitest.RequireTaken(t, "set todo", patch.Write(t, rig, architect, child, "todo", false), http.StatusOK)
		expectStartWait := func(want, reason string) {
			t.Helper()
			response := rig.AsPerson(t, http.MethodGet, "/api/v2/issues/"+child+"?include=legion", nil)
			apitest.RequireTaken(t, "read the issue", response, http.StatusOK)
			got := apitest.DecodeBody[struct {
				Status          string `json:"status"`
				StartWait       string `json:"start_wait"`
				StartHoldReason string `json:"start_hold_reason"`
			}](t, response)
			if got.Status != "todo" || got.StartWait != want || got.StartHoldReason != reason {
				t.Errorf("read of %s: %s, want todo with start_wait %q and start_hold_reason %q", child, response.Body, want, reason)
			}
		}
		expectStartWait("daemon_not_configured", "")
		apitest.NameLegionDaemon(t, rig.Handler, apitest.BrokerTestProject, "http://legion.example.invalid")
		expectStartWait("awaiting_daemon", "")
		now := time.Now()
		apitest.SeedLegionObservation(t, rig.Database, apitest.BrokerTestProject, legion.AdmissionKey, legion.FieldAdmission,
			fmt.Sprintf(`{"cap":1,"active":[%q],"waiting":[%q]}`, root, child), now)
		expectStartWait("capacity", "")
		apitest.SeedLegionObservation(t, rig.Database, apitest.BrokerTestProject, legion.AdmissionKey, legion.FieldAdmission,
			fmt.Sprintf(`{"blocked":[{"issue":%q,"blockedBy":[%q]}]}`, child, other), now.Add(time.Second))
		expectStartWait("dependency", "")
		recordAdmission := func(value string, at time.Time) {
			t.Helper()
			var state legion.State
			if err := json.Unmarshal([]byte(`{"admission":`+value+`}`), &state); err != nil {
				t.Fatal(err)
			}
			for _, observed := range state.Observations() {
				if observed.Field == legion.FieldAdmission {
					apitest.SeedLegionObservation(t, rig.Database, apitest.BrokerTestProject, observed.IssueKey, observed.Field, string(observed.Value), at)
					return
				}
			}
			t.Fatal("the daemon's admission block made no observation")
		}
		recordAdmission(fmt.Sprintf(`{"held":[{"issue":%q,"reason":"design_gate","heldBy":[%q]}]}`, child, root), now.Add(2*time.Second))
		expectStartWait("approval", "design_gate")
		apitest.SeedLegionObservation(t, rig.Database, apitest.BrokerTestProject, child, legion.FieldPhase, `"held"`, now)
		expectStartWait("approval", "design_gate")
		recordAdmission(fmt.Sprintf(`{"held":[{"issue":%q,"reason":"tree_parked"}]}`, child), now.Add(3*time.Second))
		expectStartWait("held", "tree_parked")
		apitest.SeedLegionObservation(t, rig.Database, apitest.BrokerTestProject, child, legion.FieldPhase, `"planning"`, now.Add(time.Second))
		expectStartWait("", "")
	})
}

func TestOnlyAPersonOrTheControllerRemovesTheLegionLabel(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	architect := rig.ProvenSession(t, apitest.ChildStatusArchitect)
	controller := rig.ProvenSession(t, apitest.ChildStatusController)
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			issue := rig.Issue(t, []string{"Legion", "keep"}, "", "in_progress")
			rig.PublishRoles(t, issue, testserver.ArchitectOf(apitest.ChildStatusArchitect))
			path := "/api/" + version + "/issues/" + issue
			replace := map[string]any{"labels": []string{"keep"}, "title": "Also change this"}
			before := childStatusSnapshotOf(t, rig, issue)
			for _, as := range []apitest.LegionCredential{
				architect, rig.Credential(t, apitest.LegionDaemonToken),
				{Send: rig.Bearer("agent-token", map[string]any{"kind": "session", "id": apitest.ChildStatusController})},
			} {
				requireChildStatusRefusal(t, as.Send(t, http.MethodPatch, path, replace), "LEGION_LABEL_NOT_PERMITTED", "legion")
				requireChildStatusUnchanged(t, rig, before, issue)
			}
			apitest.RequireTaken(t, "an architect can add a label", architect.Send(t, http.MethodPatch, path,
				map[string]any{"labels_add": []string{"more"}}), http.StatusOK)
			for _, tc := range []struct {
				as         apitest.LegionCredential
				controller bool
			}{
				{as: controller, controller: true},
				{as: rig.Credential(t, "a personal token holding person")},
			} {
				apitest.RequireTaken(t, "an authorized writer removes Legion", tc.as.Send(t, http.MethodPatch, path, replace), http.StatusOK)
				if labels := apitest.IssueLabels(t, rig.Database, issue); !reflect.DeepEqual(labels, []string{"keep"}) {
					t.Errorf("labels = %v, want [keep]", labels)
				}
				var actor, role string
				var statusChanged bool
				if err := rig.Database.Pool.QueryRow(t.Context(), `select actor->>'id', coalesce(payload->>'status_role', ''),
					coalesce(payload->'changed' ? 'status', false)
					from events where issue_key = $1 and type = 'issue.updated' order by seq desc limit 1`, issue).
					Scan(&actor, &role, &statusChanged); err != nil {
					t.Fatal(err)
				}
				wantRole := ""
				if tc.controller {
					wantRole = "controller"
				}
				if role != wantRole || statusChanged || (actor == apitest.ChildStatusController) != tc.controller {
					t.Errorf("label-only PATCH event: actor=%q role=%q changed status=%t; want role=%q and no status change",
						actor, role, statusChanged, wantRole)
				}
				apitest.RequireTaken(t, "restore Legion", rig.AsPerson(t, http.MethodPatch, path, map[string]any{"labels_add": []string{"LEGION"}}), http.StatusOK)
			}
			openChild := rig.Issue(t, nil, issue, "todo")
			before = childStatusSnapshotOf(t, rig, issue, openChild)
			apitest.RequireParentStatusConflict(t, "controller label removal plus parent close",
				controller.Send(t, http.MethodPatch, path, map[string]any{"labels": []string{"keep"}, "status": "done"}), openChild)
			requireChildStatusUnchanged(t, rig, before, issue, openChild)
		})
	}
}

func TestAReplacedManagersStatusWriteCommitsNothing(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	child := rig.Issue(t, nil, "", "triage")
	parent := rig.Issue(t, nil, "", "triage")
	var order int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select sign(hashtext($1)::bigint - hashtext($2)::bigint)::integer`,
		store.IssueOwner(child).LockKey(), store.IssueOwner(parent).LockKey()).Scan(&order); err != nil {
		t.Fatal(err)
	}
	if order == 0 {
		t.Fatal("the fixture's two issue owners share one lock")
	}
	if order > 0 {
		child, parent = parent, child
	}
	apitest.RequireTaken(t, "label the managing issue", rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+parent,
		map[string]any{"labels": []string{"legion"}, "status": "in_progress"}), http.StatusOK)
	path := "/api/v2/issues/" + child
	apitest.RequireTaken(t, "attach the unstarted child", rig.AsPerson(t, http.MethodPatch, path, map[string]any{"parent": parent}), http.StatusOK)
	rig.PublishRoles(t, parent, testserver.ArchitectOf(apitest.ChildStatusArchitect))
	caller := testserver.NewBrokerCaller(t)
	token := apitest.LiveNamedToken(caller.Jkt)
	token.Session = apitest.ChildStatusArchitect
	rig.Broker.Says("old-manager", token)
	proposal := caller.Presenting(t, http.MethodPatch, path, "old-manager", map[string]any{"status": "todo"})
	requestHandler, pid := testserver.OneConnectionHandler(t, rig.Deps)
	ctx := context.Background()
	holder, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if err := store.LockOwner(ctx, holder, store.IssueOwner(child)); err != nil {
		t.Fatal(err)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		requestHandler.ServeHTTP(response, proposal)
		answered <- response
	}()
	if early, replied := storetest.WaitForQueuedBehind(t, holder, pid, answered); replied {
		t.Fatalf("old manager answered without waiting for the child lock: %s", early.Body.String())
	}
	const successor = "ses-new-managing-architect"
	rig.PublishRoles(t, parent, testserver.ArchitectOf(successor))
	before := childStatusSnapshotOf(t, rig, parent, child)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	requireChildStatusRefusal(t, testwait.Receive(t, "the replaced manager's status response", answered), "STATUS_WRITE_NOT_PERMITTED", "architect")
	requireChildStatusUnchanged(t, rig, before, parent, child)
	fresh := rig.ProvenSession(t, successor)
	apitest.RequireTaken(t, "the new manager moves the same child", childStatusRoutes[1].Write(t, rig, fresh, child, "todo", false), http.StatusOK)
	(testserver.RuleRig{Database: rig.Database}).RequireIssue(t, child, "todo", parent)
}

// TestAMovedControllerBindingRefusesOnlyTheMovesItGranted: a controller's status write reads the
// status binding before its write phase and again under its row lock there. When the binding moves
// in between, a move only the binding allowed (a Legion root's backlog or icebox) is refused and
// changes nothing, and a move any agent may make (the root's todo) commits and names no controller.
func TestAMovedControllerBindingRefusesOnlyTheMovesItGranted(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	caller := testserver.NewBrokerCaller(t)
	token := apitest.LiveNamedToken(caller.Jkt)
	token.Session = apitest.ChildStatusController
	rig.Broker.Says("moving-controller", token)
	for _, move := range []struct {
		status  string
		granted bool
	}{{"todo", false}, {"icebox", true}, {"backlog", true}} {
		t.Run(move.status, func(t *testing.T) {
			root := rig.Issue(t, []string{"legion"}, "", "in_progress")
			if _, err := rig.Database.Pool.Exec(t.Context(), `update project_controllers set status_session = $1 where project_key = $2`,
				apitest.ChildStatusController, apitest.BrokerTestProject); err != nil {
				t.Fatal(err)
			}
			hold, err := rig.Database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = hold.Rollback(context.Background()) }()
			if _, err := hold.Exec(t.Context(), `update project_controllers set status_session = $1 where project_key = $2`,
				"replacement-controller", apitest.BrokerTestProject); err != nil {
				t.Fatal(err)
			}
			handler, pid := testserver.OneConnectionHandler(t, rig.Deps)
			request := caller.Presenting(t, http.MethodPatch, "/api/v2/issues/"+root, "moving-controller", map[string]any{"status": move.status})
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				answered <- response
			}()
			if early, replied := storetest.WaitForQueuedBehind(t, hold, pid, answered); replied {
				t.Fatalf("the controller's %s answered %d before it rechecked the binding: %s", move.status, early.Code, early.Body.String())
			}
			before := childStatusSnapshotOf(t, rig, root)
			if err := hold.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			response := testwait.Receive(t, "the controller's "+move.status, answered)
			if move.granted {
				requireChildStatusRefusal(t, response, "STATUS_WRITE_NOT_PERMITTED", "controller role")
				requireChildStatusUnchanged(t, rig, before, root)
				return
			}
			apitest.RequireTaken(t, "the controller's unprotected "+move.status, response, http.StatusOK)
			var status, role string
			if err := rig.Database.Pool.QueryRow(t.Context(), `select payload->>'status', coalesce(payload->>'status_role', '')
				from events where issue_key = $1 and type = 'issue.updated' order by seq desc limit 1`, root).Scan(&status, &role); err != nil {
				t.Fatal(err)
			}
			if status != move.status || role != "" {
				t.Errorf("%s's event: status %q, status_role %q; want %s with no status_role", root, status, role, move.status)
			}
		})
	}
}

// TestAChildsStatusAuthorityLocksNoAncestorOfAnotherProject: a Legion child's authority rests on
// its chain within its own project, so the architect's todo, alone or naming the same parent, waits
// on no owner lock of an issue above that chain in another project.
func TestAChildsStatusAuthorityLocksNoAncestorOfAnotherProject(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	if created := rig.AsPerson(t, http.MethodPost, "/api/v2/projects", map[string]any{"key": apitest.LegionOtherProject, "name": "Other"}); created.Code != http.StatusCreated {
		t.Fatalf("create project %s: status=%d body=%s", apitest.LegionOtherProject, created.Code, created.Body.String())
	}
	made := rig.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{"project": apitest.LegionOtherProject, "title": rig.Title(), "force": true})
	if made.Code != http.StatusCreated {
		t.Fatalf("make the foreign ancestor: status=%d body=%s", made.Code, made.Body.String())
	}
	foreign := apitest.DecodeBody[model.Issue](t, made).Key
	root := rig.Issue(t, []string{"legion"}, foreign, "in_progress")
	rig.PublishRoles(t, root, testserver.ArchitectOf(apitest.ChildStatusArchitect))
	caller := testserver.NewBrokerCaller(t)
	token := apitest.LiveNamedToken(caller.Jkt)
	token.Session = apitest.ChildStatusArchitect
	rig.Broker.Says("architect", token)
	for name, body := range map[string]map[string]any{
		"status alone":           {"status": "todo"},
		"status beside a parent": {"status": "todo", "parent": root},
	} {
		t.Run(name, func(t *testing.T) {
			child := rig.Issue(t, nil, root, "triage")
			holder, err := rig.Database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(context.Background()) }()
			if err := store.LockOwner(t.Context(), holder, store.IssueOwner(foreign)); err != nil {
				t.Fatal(err)
			}
			handler, pid := testserver.OneConnectionHandler(t, rig.Deps)
			request := caller.Presenting(t, http.MethodPatch, "/api/v2/issues/"+child, "architect", body)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				answered <- response
			}()
			response, replied := storetest.WaitForQueuedBehind(t, holder, pid, answered)
			if !replied {
				_ = holder.Rollback(t.Context())
				response = testwait.Receive(t, "the architect's todo", answered)
				t.Errorf("the architect's todo of %s waited on the owner lock of %s, an ancestor in another project", child, foreign)
			}
			apitest.RequireTaken(t, "the architect's todo", response, http.StatusOK)
		})
	}
}

// TestAControllersReopenReadsItsBindingOnceAndRechecksIt: the controller's reopen of a closed Legion
// child is named status_role controller from the reopen gate's decision.
func TestAControllersReopenReadsItsBindingOnceAndRechecksIt(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	root := rig.Issue(t, []string{"legion"}, "", "in_progress")
	child := rig.Issue(t, nil, root, "done")
	caller := testserver.NewBrokerCaller(t)
	token := apitest.LiveNamedToken(caller.Jkt)
	token.Session = apitest.ChildStatusController
	rig.Broker.Says("reopening-controller", token)
	reopen := caller.Presenting(t, http.MethodPatch, "/api/v2/issues/"+child, "reopening-controller", map[string]any{"status": "todo"})
	response := httptest.NewRecorder()
	rig.Handler.ServeHTTP(response, reopen)
	apitest.RequireTaken(t, "the controller reopens the child", response, http.StatusOK)
	var status, role string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select payload->>'status', coalesce(payload->>'status_role', '')
		from events where issue_key = $1 and type = 'issue.updated' order by seq desc limit 1`, child).Scan(&status, &role); err != nil {
		t.Fatal(err)
	}
	if status != "todo" || role != "controller" {
		t.Errorf("%s's reopen event: status %q, status_role %q; want todo by the controller", child, status, role)
	}
}

// TestAPersonsPodTokenHasNoPersonsStatusRights: a person's pod token holds the person scope but is
// never the person (model.Credential.IsPerson), so its move of a Legion child to backlog and its removal of
// the legion label are refused as any agent's are and change nothing; the same person's own token
// takes the move.
func TestAPersonsPodTokenHasNoPersonsStatusRights(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	root := rig.Issue(t, []string{"legion"}, "", "in_progress")
	child := rig.Issue(t, nil, root, "in_progress")
	caller := testserver.NewBrokerCaller(t)
	own := apitest.PersonScopedTokenAnswer(caller.Jkt)
	pod := own
	pod.PersonPod = true
	rig.Broker.Says("pod-token", pod)
	rig.Broker.Says("person-token", own)
	before := childStatusSnapshotOf(t, rig, root, child)
	requireChildStatusRefusal(t, rig.Serve(caller.Presenting(t, http.MethodPatch, "/api/v2/issues/"+child, "pod-token",
		map[string]any{"status": "backlog"})), "STATUS_WRITE_NOT_PERMITTED", "backlog")
	requireChildStatusRefusal(t, rig.Serve(caller.Presenting(t, http.MethodPatch, "/api/v2/issues/"+root, "pod-token",
		map[string]any{"labels": []string{}})), "LEGION_LABEL_NOT_PERMITTED", "legion label")
	requireChildStatusUnchanged(t, rig, before, root, child)
	apitest.RequireTaken(t, "the person's own token parks the child", rig.Serve(caller.Presenting(t, http.MethodPatch, "/api/v2/issues/"+child, "person-token",
		map[string]any{"status": "backlog"})), http.StatusOK)
}

func TestStatusChangeRecordsThePersonalBearersUnprovedSession(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	root := rig.Issue(t, []string{"legion"}, "", "in_progress")
	child := rig.Issue(t, nil, root, "in_progress")
	path := "/api/v1/issues/" + child + "/status-change"
	scoped := testserver.PersonalTokenHolding(t, rig.Database, model.ScopePerson)
	unscoped := testserver.PersonalTokenHolding(t, rig.Database)
	change := func(t *testing.T, token, body string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("Content-Type", "application/json")
		return rig.Serve(request)
	}
	before := childStatusSnapshotOf(t, rig, root, child)
	for _, tc := range []struct{ name, body string }{
		{"omitted actor", `{"status":"done"}`},
		{"blank session", `{"status":"done","actor":{"kind":"session","id":" "}}`},
		{"user actor", fmt.Sprintf(`{"status":"done","actor":{"kind":"user","id":%q}}`, apitest.BrokerTestPerson)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireStatusChangeRefusal(t, change(t, scoped, tc.body), http.StatusBadRequest, "ACTOR_KIND")
			requireChildStatusUnchanged(t, rig, before, root, child)
		})
	}

	const session = "ses-personal-status"
	body := fmt.Sprintf(`{"status":"done","actor":{"kind":"session","id":%q,"owner":"forged-owner","proven":true,"act":{"session":"forged-session","session_proven":true}}}`, session)
	requireChildStatusRefusal(t, change(t, unscoped, body), "STATUS_WRITE_NOT_PERMITTED", "done")
	requireChildStatusUnchanged(t, rig, before, root, child)

	apitest.RequireTaken(t, "the personal bearer closes the issue", change(t, scoped, body), http.StatusOK)
	(testserver.RuleRig{Database: rig.Database}).RequireIssue(t, child, "done", root)
	requireStatusCloseActor(t, rig, child, session, false)
}

func TestStatusChangeRecordsTheCredentialProvenSession(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	root := rig.Issue(t, []string{"legion"}, "", "in_progress")
	child := rig.Issue(t, nil, root, "in_progress")
	path := "/api/v1/issues/" + child + "/status-change"
	caller := testserver.NewBrokerCaller(t)
	credential := apitest.PersonScopedTokenAnswer(caller.Jkt)
	const token = "proven-status-writer"
	rig.Broker.Says(token, credential)
	before := childStatusSnapshotOf(t, rig, root, child)
	for _, actor := range []map[string]any{
		{"kind": "session", "id": "another-session"},
		{"kind": "user", "id": apitest.BrokerTestPerson},
	} {
		response := rig.Serve(caller.Presenting(t, http.MethodPost, path, token, map[string]any{"status": "done", "actor": actor}))
		requireStatusChangeRefusal(t, response, http.StatusForbidden, "ACTOR_SESSION_MISMATCH")
		requireChildStatusUnchanged(t, rig, before, root, child)
	}
	response := rig.Serve(caller.Presenting(t, http.MethodPost, path, token, map[string]any{"status": "done"}))
	apitest.RequireTaken(t, "the credential's own session closes the issue", response, http.StatusOK)
	(testserver.RuleRig{Database: rig.Database}).RequireIssue(t, child, "done", root)
	requireStatusCloseActor(t, rig, child, credential.Session, true)
}

func TestStatusChangeRefusesAControllerCredentialFromAnotherProject(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	apitest.RequireTaken(t, "create the other project", rig.AsPerson(t, http.MethodPost, "/api/v2/projects",
		map[string]any{"key": apitest.LegionOtherProject, "name": "Other"}), http.StatusCreated)
	root := rig.Issue(t, []string{"legion"}, "", "in_progress")
	child := rig.Issue(t, nil, root, "in_progress")
	tag, err := rig.Database.Pool.Exec(t.Context(), `update projects set visibility = 'private', owner = $2 where key = $1`,
		apitest.BrokerTestProject, apitest.BrokerTestPerson)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("make the fixture project private: rows=%d err=%v", tag.RowsAffected(), err)
	}
	path := "/api/v1/issues/" + child + "/status-change"
	caller := testserver.NewBrokerCaller(t)
	own := apitest.LiveNamedToken(caller.Jkt)
	own.Session = apitest.ChildStatusController
	foreign := own
	foreign.Projects = []string{apitest.LegionOtherProject}
	rig.Broker.Says("own-project-controller", own)
	rig.Broker.Says("other-project-controller", foreign)

	before := childStatusSnapshotOf(t, rig, root, child)
	body := map[string]any{"status": "backlog"}
	response := rig.Serve(caller.Presenting(t, http.MethodPost, path, "other-project-controller", body))
	requireStatusChangeRefusal(t, response, http.StatusForbidden, "PROJECT_SCOPE")
	requireChildStatusUnchanged(t, rig, before, root, child)

	response = rig.Serve(caller.Presenting(t, http.MethodPost, path, "own-project-controller", body))
	apitest.RequireTaken(t, "the controller of the target project parks the same issue", response, http.StatusOK)
	(testserver.RuleRig{Database: rig.Database}).RequireIssue(t, child, "backlog", root)
}

func TestIssueUpdateClosesAsThePersonalTokenOwnersSession(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	server := httptest.NewServer(rig.Handler)
	t.Cleanup(server.Close)
	token := testserver.PersonalTokenHolding(t, rig.Database, model.ScopePerson)
	const session = "ses-cli-status"
	root := rig.Issue(t, []string{"legion"}, "", "in_progress")
	ordinary := rig.Issue(t, nil, root, "in_progress")
	parent := rig.Issue(t, nil, root, "in_progress")
	child := rig.Issue(t, nil, parent, "in_progress")
	rows := testserver.RuleRig{Database: rig.Database}

	closeIssue := func(t *testing.T, issue string, options ...string) {
		t.Helper()
		args := []string{"issue-update", "--issue", issue, "--status", "done", "--reason", "Work completed."}
		result := apitest.RunDispatchCLIWithCredential(t, server.URL, session, t.TempDir(),
			[]string{"DISPATCH_TOKEN=" + token}, append(args, options...)...)
		if result.Code != 0 {
			t.Fatalf("issue-update %s %v: %s", issue, options, result)
		}
	}
	t.Run("ordinary close", func(t *testing.T) {
		closeIssue(t, ordinary)
		rows.RequireIssue(t, ordinary, "done", root)
		requireStatusCloseActor(t, rig, ordinary, session, false)
	})
	t.Run("cascade close", func(t *testing.T) {
		closeIssue(t, parent, "--include-children")
		rows.RequireIssue(t, parent, "done", root)
		rows.RequireIssue(t, child, "done", parent)
		requireStatusCloseActor(t, rig, parent, session, false)
		requireStatusCloseActor(t, rig, child, session, false)
	})
}

func requireStatusChangeRefusal(t *testing.T, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
	if response.Code != status || refusal.Code != code {
		t.Errorf("status=%d body=%s; want %d %s", response.Code, response.Body, status, code)
	}
}

func requireStatusCloseActor(t *testing.T, rig *testserver.LegionStatusRig, issue, session string, proven bool) {
	t.Helper()
	var actor model.Actor
	if err := rig.Database.Pool.QueryRow(t.Context(), `select actor from events
		where issue_key = $1 and type = 'issue.closed' order by seq desc limit 1`, issue).Scan(&actor); err != nil {
		t.Fatalf("read %s's close event actor: %v", issue, err)
	}
	if actor.Kind != "session" || actor.ID != session || actor.Owner == nil ||
		*actor.Owner != apitest.BrokerTestPerson || actor.Proven != proven ||
		(proven && (actor.Act == nil || actor.Act.Session != session || !actor.Act.SessionProven)) ||
		(!proven && actor.Act != nil) {
		t.Errorf("%s's close event actor = %+v, want session %q owned by %s with proven=%t", issue, actor, session, apitest.BrokerTestPerson, proven)
	}
}

func TestIssueLabelWriteRecordsOnlyAnActualLegionTransition(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	issue := rig.Issue(t, []string{"legion"}, "", "in_progress")
	caller := testserver.NewBrokerCaller(t)
	person := apitest.PersonScopedTokenAnswer(caller.Jkt)
	rig.Broker.Says("person-token", person)

	for _, tc := range []struct {
		labels []string
		change string
	}{
		{labels: []string{"legion", "docs"}},
		{labels: []string{"docs"}, change: "removed"},
		{labels: []string{"docs", "testing"}},
		{labels: []string{"docs", "Legion"}, change: "added"},
		{labels: []string{"legion"}},
	} {
		request := caller.Presenting(t, http.MethodPatch, "/api/v2/issues/"+issue, "person-token",
			map[string]any{"labels": tc.labels})
		apitest.RequireTaken(t, "the person changes labels", rig.Serve(request), http.StatusOK)
		var change, actor string
		if err := rig.Database.Pool.QueryRow(t.Context(), `
			select coalesce(payload->>'legion_label_change', ''), actor->>'id'
			from events where issue_key = $1 and type = 'issue.updated' and payload->'changed' ? 'labels'
			order by seq desc limit 1`, issue).Scan(&change, &actor); err != nil {
			t.Fatal(err)
		}
		if change != tc.change || actor != person.Session {
			t.Errorf("labels %v produced %q by actor %q, want %q by %s", tc.labels, change, actor, tc.change, person.Session)
		}
	}
}
