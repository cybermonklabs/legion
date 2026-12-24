//go:build !race && testhooks

package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/xidwindowtest"
)

var issueRouteXidWindows = []routeXidWindowCase{
	{
		name: "the issue reopen", route: "PATCH /api/v1/issues/{key} reopening a closed issue (patchIssue, prepareRestoration)",
		ready: readyIssueReopen, closedIssue: true, window: xidwindowtest.XidWindowOf(5,
			"the issue row's own update, the two reads that load the issue it answers with (its row "+
				"with its advances chain, then its external links), the batch restoring its asks, writing "+
				"their blocks, marking its owed documents, indexing the asks' parts and appending "+
				"ask.opened for each, and the COMMIT ending them"),
	},
	{
		name: "the design gates route", route: "PUT /api/v1/issues/{key}/design-gates (putIssueDesignGates)",
		ready: readyDesignGates, window: xidwindowtest.XidWindowOf(3,
			"the delete of the gates the publish no longer names, the upsert of the ones it names and the COMMIT ending them"),
	},
	{
		name: "the role holders route", route: "PUT /api/v1/issues/{key}/role-holders (putIssueRoleHolders)",
		ready: readyRoleHolders, window: xidwindowtest.XidWindowOf(4, roleHolderWriteWindow),
	},
	{
		name: "the role-holder-set route", route: "PUT /api/v2/issues/{key}/role-holder-set (putIssueRoleHoldersV2)",
		ready: readyRoleHolderSet, window: xidwindowtest.XidWindowOf(4, roleHolderWriteWindow),
	},
	{
		name: "the role-holder-session-set route", route: "PUT /api/v2/issues/{key}/role-holder-session-set (putIssueRoleHolderSessionSet)",
		ready: readyRoleHolderSessionSet, window: xidwindowtest.XidWindowOf(4, roleHolderWriteWindow),
	},
	{
		name: "the project default assignee route", route: "PUT /api/v1/projects/{key}/default-assignee (putProjectDefaultAssignee)",
		ready: readyProjectDefaultAssignee, window: xidwindowtest.XidWindowOf(3,
			"the project row's update, the batch appending settings.project_default_assignee.updated and the COMMIT ending them"),
	},
	{
		name: "the project gated steps route", route: "PUT /api/v1/projects/{key}/gated-steps (putProjectGatedSteps)",
		ready: readyProjectGatedSteps, window: xidwindowtest.XidWindowOf(3,
			"the project row's update, the batch appending project.updated and the COMMIT ending them"),
	},
	{
		name: "the project proven sessions on route", route: "PUT /api/v1/projects/{key}/proven-sessions (putProjectProvenSessions)",
		ready: readyProjectProvenSessionsOn, window: xidwindowtest.XidWindowOf(3,
			"the project row's update, the batch appending project.updated and the COMMIT ending them"),
	},
	{
		name: "the project proven sessions off route", route: "DELETE /api/v1/projects/{key}/proven-sessions (deleteProjectProvenSessions)",
		ready: readyProjectProvenSessionsOff, window: xidwindowtest.XidWindowOf(3,
			"the project row's update, the batch appending project.updated and the COMMIT ending them"),
	},
	{
		name: "the handoff route", route: "POST /api/v1/issues/{key}/handoffs/{phase} (recordHandoff)",
		ready: readyHandoff, window: xidwindowtest.XidWindowOf(3,
			"the handoff's insert, the batch appending handoff.recorded and the COMMIT ending them"),
	},
	{
		name: "the claim release route", route: "DELETE /api/v1/issues/{key}/claim (releaseIssueClaim, claimWrite)",
		ready: readyClaimRelease, window: xidwindowtest.XidBatchedWindow,
	},
	{
		name: "the issue patch setting its repository while closing it", route: "PATCH /api/v1/issues/{key} naming a repository (patchIssue, prepareWithdrawal)",
		ready: readyIssuePatchNamingRepository, window: xidwindowtest.XidWindowOf(5,
			"the issue row's own update, the two reads that load the issue it answers with, "+
				"the batch withdrawing its asks and its COMMIT"),
	},
	{
		name: "the issue create naming a repository", route: "POST /api/v1/issues naming a repository (createIssue)",
		ready: readyIssueCreateNamingRepository, window: xidwindowtest.XidWindowOf(10,
			"the create's inline steering writes - the project's next number, the rank lock, the rank read, the issue row, whose batch carries the issue's and the spec's node, its blocked_by links and its artifact row - "+
				"the two reads that load the issue it answers with, the queued batch and its COMMIT"),
	},
	{
		name: "the issue create of a near copy whose refusal was not recorded", route: "POST /api/v1/issues past an unrecorded refusal (createIssue, writeNearCopyCheck)",
		ready: readyIssueCreateUnrecordedNearCopy, window: xidwindowtest.XidWindowOf(11,
			"the create's inline steering writes - the project's next number, the rank lock, the rank read, the issue row, whose batch carries the issue's and the spec's node, its blocked_by links and its artifact row - "+
				"the two reads that load the issue it answers with, its near_copy_checks row, the queued batch and its COMMIT"),
	},
	// under its owner lock (refuseAdvancesRevision) and writes the relation after the row's own
	{
		name: "the issue patch stating an advances relation", route: "PATCH /api/v1/issues/{key} naming advances (patchIssue, writeIssueAdvances)",
		ready: readyIssuePatchStatingAdvances, window: xidwindowtest.XidWindowOf(8,
			"the issue row's own update, the reads of the issue and of the priority it advances, the relation's tuple, "+
				"the two reads that load the issue it answers with, the batch appending issue.updated and its COMMIT"),
	},
	{
		name: "the issue create naming a blocker in another project", route: "POST /api/v1/issues naming a blocked_by target in another project (createIssue, lockIssueDependencyWrite, writeBlockedBy)",
		ready: readyIssueCreateBlockedAcrossProjects, window: xidwindowtest.XidWindowOf(14,
			"the create's inline steering writes - the project's next number, the rank lock, the rank read, the issue row, whose batch carries the issue's and the spec's node, "+
				"the target's project read, the wait walk, the blocked_by delete and insert and its artifact row - "+
				"the two reads that load the issue it answers with, the read resolving the blocker its event names, "+
				"the queued batch and its COMMIT"),
	},
	{
		name: "the issue patch naming a blocker in another project", route: "PATCH /api/v1/issues/{key} naming a blocked_by target in another project (patchIssue, lockIssueDependencyWrite, writeBlockedBy)",
		ready: readyIssuePatchBlockedAcrossProjects, window: xidwindowtest.XidWindowOf(10,
			"the issue row's own update, the target's project read, the wait walk, the blocked_by delete and insert, "+
				"the two reads that load the issue it answers with, the read resolving the blocker its event names, "+
				"the batch appending issue.updated and its COMMIT"),
	},
	// (refuseTakenExternalLinks), and rewrites them in one batch (writeExternalLinks): the delete
	{
		name: "the issue patch setting twenty external links", route: "PATCH /api/v1/issues/{key} naming external_links (patchIssue, refuseTakenExternalLinks, writeExternalLinks)",
		ready: readyIssuePatchSettingExternalLinks, window: xidwindowtest.XidWindowOf(5,
			"the batch deleting the issue's links and inserting the twenty it names, "+
				"the two reads that load the issue it answers with, the batch appending issue.updated and its COMMIT"),
	},
	{
		name: "the issue patch moving it between equal neighbours", route: "PATCH /api/v1/issues/{key} naming rank between equal neighbours (patchIssue, boardrank.WriteRun)",
		ready: readyIssuePatchEqualMove(false), window: xidwindowtest.XidWindowOf(7, equalMoveWindow),
	},
	{
		name: "the issue patch moving it between equal neighbours while closing it", route: "PATCH /api/v1/issues/{key} naming rank between equal neighbours and done (patchIssue, prepareWithdrawal, boardrank.WriteRun)",
		ready: readyIssuePatchEqualMove(true), window: xidwindowtest.XidWindowOf(7, equalMoveWindow),
	},
}

func readyIssueReopen(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	base.spec += "\n" + transportAsk
	fixture := base.issue(t, "Reopen")
	awaitIndexedAskBlock(t, fixture.handler, fixture.artifactID, "decision", "Which transport?")
	_, quotes := xidSpec(1)
	if created := sessionRequest(t, fixture.handler, http.MethodPost, "/api/v1/issues/"+fixture.issueKey+"/asks", map[string]any{
		"question": "Who owns this requirement?",
		"options":  []map[string]string{{"label": "Platform"}, {"label": "Product"}},
		"anchor":   map[string]any{"artifact": "spec", "quote": quotes[0]}, "actor": sessionActor(),
	}); created.Code != http.StatusCreated {
		t.Fatalf("open the anchored ask: status=%d body=%s", created.Code, created.Body.String())
	}
	if closed := dispatchRequest(t, fixture.handler, http.MethodPatch, "/api/v1/issues/"+fixture.issueKey,
		map[string]any{"status": "done"}, "alice"); closed.Code != http.StatusOK {
		t.Fatalf("close the issue: status=%d body=%s", closed.Code, closed.Body.String())
	}
	return fixture.routeWrite(t, "the reopened issue",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+fixture.issueKey,
				map[string]any{"status": "todo"}, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("reopen the issue: status=%d body=%s", answer.Code, answer.Body.String())
			}
			if restored := fixture.rowCount(t, `select count(*) from asks where issue_key = $1 and state = 'open'`, fixture.issueKey); restored != 2 {
				t.Fatalf("the reopened issue holds %d open asks, want the two its close withdrew", restored)
			}
		})
}

func readyIssueCreateNamingRepository(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	fixture := base.issue(t, "Create naming a repository")
	spec, _ := xidSpec(2)
	return fixture.routeWrite(t, "the new issue naming its repository",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return sessionRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": "LOCK", "title": "A second spec naming its repository", "spec": spec,
				"repo": "owner/repo", "force": true, "actor": sessionActor(),
			})
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusCreated {
				t.Fatalf("create the issue: status=%d body=%s", answer.Code, answer.Body.String())
			}
			if created := decodeBody[model.Issue](t, answer); created.Repo == nil || *created.Repo != "owner/repo" {
				t.Fatalf("the created issue's repo = %v, want owner/repo", created.Repo)
			}
		})
}

func readyIssueCreateBlockedAcrossProjects(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	fixture := base.issue(t, "Create blocked across projects")
	target := createListedIssues(t, fixture.handler, "AWAY", 1)[0]
	spec, _ := xidSpec(2)
	return fixture.routeWrite(t, "the new issue blocked by another project's issue",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return sessionRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": "LOCK", "title": "A second spec waiting on another project", "spec": spec,
				"blocked_by": []string{target}, "force": true, "actor": sessionActor(),
			})
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusCreated {
				t.Fatalf("create the issue: status=%d body=%s", answer.Code, answer.Body.String())
			}
			if created := decodeBody[model.Issue](t, answer); len(created.BlockedBy) != 1 || created.BlockedBy[0] != target {
				t.Fatalf("the created issue's blocked_by = %v, want [%s]", created.BlockedBy, target)
			}
		})
}
