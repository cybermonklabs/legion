//go:build !race && testhooks

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const equalMoveWindow = "the run's rank write, the issue row's own update, the two reads that load the issue it answers with, " +
	"the one read of the run's payloads, the batch appending the events (and, with a close, withdrawing its asks) and its COMMIT"

// issueRouteXidWindows is the rows of the route window table (route_xid_window_test.go) for the
// routes that write an issue or a project: the reopen, the design gates, the role holders, the
// project's settings, the handoff, the claim's release, the creates and patches that name a
// repository, an advances relation or a blocker in another project, the create of a near copy
// the gate's refusal of which could not be recorded, and a session's move between equal
// neighbours, alone and with a close.
var issueRouteXidWindows = []routeXidWindowCase{
	// The reopen's document work - the withdrawn asks read back, their blocks and copies written
	// open into the spec (prepareRestoration, docs.WriteIssueAskStates), the mark of the documents
	// whose ask blocks wait for the reopen (docs.MarkReopenOwedAskDocuments), the restored asks'
	// parts (recordRestoredAsksTx, queueAskParts) and the follow of the versions a settlement wrote
	// while the issue was closed (docs.FollowClosedIssueVersions) - runs before the issue's update
	// and queues its writes, so none of its reads is inside the window, however many asks the
	// reopen restores; this fixture restores two.
	{
		name: "the issue reopen", route: "PATCH /api/v1/issues/{key} reopening a closed issue (patchIssue, prepareRestoration)",
		ready: readyIssueReopen, closedIssue: true, window: storetest.XidWindowOf(5,
			"the issue row's own update, the two reads that load the issue it answers with (its row "+
				"with its advances chain, then its external links), the batch restoring its asks, writing "+
				"their blocks, marking its owed documents, indexing the asks' parts and appending "+
				"ask.opened for each, and the COMMIT ending them"),
	},
	// The delete of the gates a publish no longer names writes nothing on this fixture's first
	// publish, so the window opens at the upsert; a publish that drops a gate opens it at the
	// delete, and the shape counts it.
	{
		name: "the design gates route", route: "PUT /api/v1/issues/{key}/design-gates (putIssueDesignGates)",
		ready: readyDesignGates, window: storetest.XidWindowOf(3,
			"the delete of the gates the publish no longer names, the upsert of the ones it names and the COMMIT ending them"),
	},
	// The issue holds the tester ses-a and the publication moves it to ses-b (readyRoleHolders), a
	// change, so the write reaches both tables and appends issue.role_holders_changed. The route does
	// every read — the issue, the by-session set it replaces and the v1 fold the event names — before
	// its first write, so the window opens at the clear of the two tables and holds no read
	// (roleHolderWriteWindow).
	{
		name: "the role holders route", route: "PUT /api/v1/issues/{key}/role-holders (putIssueRoleHolders)",
		ready: readyRoleHolders, window: storetest.XidWindowOf(4, roleHolderWriteWindow),
	},
	// The role-holder-set and role-holder-session-set routes write as the /api/v1 route does, through
	// putIssueRoleHoldersFrom, so each holds its writes and the COMMIT to the window and no read.
	{
		name: "the role-holder-set route", route: "PUT /api/v2/issues/{key}/role-holder-set (putIssueRoleHoldersV2)",
		ready: readyRoleHolderSet, window: storetest.XidWindowOf(4, roleHolderWriteWindow),
	},
	{
		name: "the role-holder-session-set route", route: "PUT /api/v2/issues/{key}/role-holder-session-set (putIssueRoleHolderSessionSet)",
		ready: readyRoleHolderSessionSet, window: storetest.XidWindowOf(4, roleHolderWriteWindow),
	},
	{
		name: "the project default assignee route", route: "PUT /api/v1/projects/{key}/default-assignee (putProjectDefaultAssignee)",
		ready: readyProjectDefaultAssignee, window: storetest.XidWindowOf(3,
			"the project row's update, the batch appending settings.project_default_assignee.updated and the COMMIT ending them"),
	},
	{
		name: "the project gated steps route", route: "PUT /api/v1/projects/{key}/gated-steps (putProjectGatedSteps)",
		ready: readyProjectGatedSteps, window: storetest.XidWindowOf(3,
			"the project row's update, the batch appending project.updated and the COMMIT ending them"),
	},
	// The read of the project the two proven-sessions routes answer with runs after their
	// transaction has ended, so it is outside the window.
	{
		name: "the project proven sessions on route", route: "PUT /api/v1/projects/{key}/proven-sessions (putProjectProvenSessions)",
		ready: readyProjectProvenSessionsOn, window: storetest.XidWindowOf(3,
			"the project row's update, the batch appending project.updated and the COMMIT ending them"),
	},
	{
		name: "the project proven sessions off route", route: "DELETE /api/v1/projects/{key}/proven-sessions (deleteProjectProvenSessions)",
		ready: readyProjectProvenSessionsOff, window: storetest.XidWindowOf(3,
			"the project row's update, the batch appending project.updated and the COMMIT ending them"),
	},
	{
		name: "the handoff route", route: "POST /api/v1/issues/{key}/handoffs/{phase} (recordHandoff)",
		ready: readyHandoff, window: storetest.XidWindowOf(3,
			"the handoff's insert, the batch appending handoff.recorded and the COMMIT ending them"),
	},
	{
		name: "the claim release route", route: "DELETE /api/v1/issues/{key}/claim (releaseIssueClaim, claimWrite)",
		ready: readyClaimRelease, window: storetest.XidBatchedWindow,
	},
	// A patch naming a repository writes it in the issue row's own update and reads or locks no
	// other row for it: an issue's own repository is any owner/name GitHub could hold
	// (parseIssueRepo), so this one names a repository no project names as its default. It
	// closes the issue too, so its read phase holds the close's document work - the block ask
	// withdrawn and its block written resolved into the spec (prepareWithdrawal) - and a session's
	// write advice, none of it inside the window.
	{
		name: "the issue patch setting its repository while closing it", route: "PATCH /api/v1/issues/{key} naming a repository (patchIssue, prepareWithdrawal)",
		ready: readyIssuePatchNamingRepository, window: storetest.XidWindowOf(5,
			"the issue row's own update, the two reads that load the issue it answers with, "+
				"the batch withdrawing its asks and its COMMIT"),
	},
	// A create naming a repository writes it in the issue row's insert and reads or locks no other
	// row for it. Its read phase, under the project's owner lock, holds its spec's seed, task count
	// and reference index, all of the harness's size, and its write advice.
	{
		name: "the issue create naming a repository", route: "POST /api/v1/issues naming a repository (createIssue)",
		ready: readyIssueCreateNamingRepository, window: storetest.XidWindowOf(10,
			"the create's inline steering writes - the project's next number, the rank lock, the rank read, the issue row, whose batch carries the issue's and the spec's node, its blocked_by links and its artifact row - "+
				"the two reads that load the issue it answers with, the queued batch and its COMMIT"),
	},
	// A near copy whose refusal's near_copy_checks row could not be written goes in unchecked
	// (nearCopyOutcome.unrecorded) and writes its own row in its transaction (recordInTx,
	// writeNearCopyCheck): one inline write more, after its first write and so after the owner
	// lock it takes in its read phase, where its spec's seed, task count and reference index, all
	// of the harness's size, and its write advice run. The refusal's own write, which errs, is a
	// transaction of its own before the create's opens (recordNearCopyRefusal,
	// writeNearCopyCheckApart), and holds no transaction id of the create's.
	{
		name: "the issue create of a near copy whose refusal was not recorded", route: "POST /api/v1/issues past an unrecorded refusal (createIssue, writeNearCopyCheck)",
		ready: readyIssueCreateUnrecordedNearCopy, window: storetest.XidWindowOf(11,
			"the create's inline steering writes - the project's next number, the rank lock, the rank read, the issue row, whose batch carries the issue's and the spec's node, its blocked_by links and its artifact row - "+
				"the two reads that load the issue it answers with, its near_copy_checks row, the queued batch and its COMMIT"),
	},
	// A patch stating a relation to a priority decides the revision rule on the issue it read
	// under its owner lock (refuseAdvancesRevision) and writes the relation after the row's own
	// update (writeIssueAdvances), whose reads of the issue and of the priority's state are its
	// write phase's.
	{
		name: "the issue patch stating an advances relation", route: "PATCH /api/v1/issues/{key} naming advances (patchIssue, writeIssueAdvances)",
		ready: readyIssuePatchStatingAdvances, window: storetest.XidWindowOf(8,
			"the issue row's own update, the reads of the issue and of the priority it advances, the relation's tuple, "+
				"the two reads that load the issue it answers with, the batch appending issue.updated and its COMMIT"),
	},
	// A create naming a blocker in another project takes the dependency locks of both
	// projects and the deployment's own before its project's owner lock, by plain reads and
	// advisory locks (lockIssueDependencyWrite), so its read phase - the spec's seed, task count,
	// reference index and the write advice - still holds no transaction id; writeBlockedBy reads
	// the target's project and walks the wait graph inside the write phase, under those locks,
	// and the event it appends names the blocker among its changed references, which one more read
	// resolves (refs.resolveIssueTargets). A window with one blocker and a wait graph one link deep.
	{
		name: "the issue create naming a blocker in another project", route: "POST /api/v1/issues naming a blocked_by target in another project (createIssue, lockIssueDependencyWrite, writeBlockedBy)",
		ready: readyIssueCreateBlockedAcrossProjects, window: storetest.XidWindowOf(14,
			"the create's inline steering writes - the project's next number, the rank lock, the rank read, the issue row, whose batch carries the issue's and the spec's node, "+
				"the target's project read, the wait walk, the blocked_by delete and insert and its artifact row - "+
				"the two reads that load the issue it answers with, the read resolving the blocker its event names, "+
				"the queued batch and its COMMIT"),
	},
	// A patch naming a blocker in another project takes the same locks before the issue's owner
	// lock, and its write phase is the row's update and writeBlockedBy's reads and writes.
	{
		name: "the issue patch naming a blocker in another project", route: "PATCH /api/v1/issues/{key} naming a blocked_by target in another project (patchIssue, lockIssueDependencyWrite, writeBlockedBy)",
		ready: readyIssuePatchBlockedAcrossProjects, window: storetest.XidWindowOf(10,
			"the issue row's own update, the target's project read, the wait walk, the blocked_by delete and insert, "+
				"the two reads that load the issue it answers with, the read resolving the blocker its event names, "+
				"the batch appending issue.updated and its COMMIT"),
	},
	// A patch naming external links reads their owners before its first write, in one statement
	// (refuseTakenExternalLinks), and rewrites them in one batch (writeExternalLinks): the delete
	// of the links it held and the insert of every link it names. The patch names twenty, so a
	// write phase that read or wrote a link at a time - a select and an insert for each - holds
	// forty more statements in its window.
	{
		name: "the issue patch setting twenty external links", route: "PATCH /api/v1/issues/{key} naming external_links (patchIssue, refuseTakenExternalLinks, writeExternalLinks)",
		ready: readyIssuePatchSettingExternalLinks, window: storetest.XidWindowOf(5,
			"the batch deleting the issue's links and inserting the twenty it names, "+
				"the two reads that load the issue it answers with, the batch appending issue.updated and its COMMIT"),
	},
	// A session's move between two issues of two other projects that share a rank, a move between
	// equal neighbours, rewrites the rank of the second neighbour and of the issue after it
	// (boardrank.Plan.Run). It reads their new ranks under its locks and writes them in the write
	// phase, before the issue row's own update (boardrank.WriteRun), so its window opens there and
	// holds neither its write advice nor, with a close, the close's document work; it reads the
	// run's two payloads, ancestors included, in one statement (loadIssueEventPayloads).
	{
		name: "the issue patch moving it between equal neighbours", route: "PATCH /api/v1/issues/{key} naming rank between equal neighbours (patchIssue, boardrank.WriteRun)",
		ready: readyIssuePatchEqualMove(false), window: storetest.XidWindowOf(7, equalMoveWindow),
	},
	{
		name: "the issue patch moving it between equal neighbours while closing it", route: "PATCH /api/v1/issues/{key} naming rank between equal neighbours and done (patchIssue, prepareWithdrawal, boardrank.WriteRun)",
		ready: readyIssuePatchEqualMove(true), window: storetest.XidWindowOf(7, equalMoveWindow),
	},
}

// readyIssuePatchEqualMove drives PATCH /api/v1/issues/{key} by a session that moves the issue
// between EQA-1 and EQB-1, two issues of other projects that share a rank with EQC-1 after them,
// so the move rewrites EQB-1 and EQC-1, the run; with closing it also closes the issue, whose close
// withdraws the ask settlement opened from the spec's `:::ask` block and writes the block resolved
// into the spec (prepareWithdrawal). The session's write advice is read too.
func readyIssuePatchEqualMove(closing bool) func(t *testing.T, base routeFixture) lockedItemWrite {
	return func(t *testing.T, base routeFixture) lockedItemWrite {
		t.Helper()
		if closing {
			base.spec += "\n" + transportAsk
		}
		fixture := base.issue(t, "Equal move")
		if closing {
			awaitIndexedAskBlock(t, fixture.handler, fixture.artifactID, "decision", "Which transport?")
		}
		var neighbours []string
		for ordinal, project := range []string{"EQA", "EQB", "EQC"} {
			createTestProject(t, fixture.handler, project)
			key := createOutcomeIssue(t, fixture.handler, project, "Equal neighbour in "+project)
			seedExec(t, fixture.database, "an equal rank", `update issues set rank = 'M', created_at = $2 where key = $1`,
				key, time.Date(2026, 1, 1, 0, 0, ordinal+1, 0, time.UTC))
			neighbours = append(neighbours, key)
		}
		body := map[string]any{"rank": map[string]string{"after": neighbours[0], "before": neighbours[1]}, "actor": sessionActor()}
		if closing {
			body["status"] = "done"
		}
		return fixture.routeWrite(t, "the issue's place between equal neighbours and the run's ranks",
			func(handler http.Handler) *httptest.ResponseRecorder {
				return sessionRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+fixture.issueKey, body)
			},
			func(t *testing.T, answer *httptest.ResponseRecorder) {
				if answer.Code != http.StatusOK {
					t.Fatalf("move the issue: status=%d body=%s", answer.Code, answer.Body.String())
				}
				var order []string
				if err := fixture.database.Pool.QueryRow(context.Background(), `select array_agg(key order by rank, created_at, key collate "C")
					from issues where key = any($1)`, append([]string{fixture.issueKey}, neighbours...)).Scan(&order); err != nil {
					t.Fatal(err)
				}
				want := []string{neighbours[0], fixture.issueKey, neighbours[1], neighbours[2]}
				if rewritten := fixture.rowCount(t, `select count(*) from issues where rank = 'M' and key = any($1)`, neighbours[1:]); !slices.Equal(order, want) || rewritten != 0 {
					t.Fatalf("the one order is %v with %d of the run still at rank M, want %v with the run rewritten", order, rewritten, want)
				}
				if patched := decodeBody[model.Issue](t, answer); closing && patched.Status != "done" {
					t.Fatalf("the moved issue's status = %q, want done", patched.Status)
				}
				if open := fixture.rowCount(t, `select count(*) from asks where issue_key = $1 and state = 'open'`, fixture.issueKey); closing && open != 0 {
					t.Fatalf("the closed issue still holds %d open asks, want the block ask its close withdrew", open)
				}
			})
	}
}

// readyIssueReopen drives PATCH /api/v1/issues/{key} reopening a closed issue whose close
// withdrew an anchored ask and the ask settlement opened from the spec's `:::ask` block, so the
// reopen restores both and writes the block's state back into the spec (prepareRestoration).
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

// readyIssueCreateNamingRepository drives POST /api/v1/issues by a session naming a repository no
// project names as its default as the new issue's repository, with a spec of the harness's size,
// whose seed, task count and reference index are the create's document work, read before its
// first write with the session's write advice.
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

// readyIssueCreateBlockedAcrossProjects drives POST /api/v1/issues by a session filing an issue of
// the fixture's project with a spec of the harness's size, blocked by an issue of another project
// (lockIssueDependencyWrite, writeBlockedBy).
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
