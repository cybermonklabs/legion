//go:build !race

package api

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/xidwindowtest"
)

const roleHolderWriteWindow = "the clear of both role-holder tables, " +
	"the insert of the new set and its fold, the batch appending issue.role_holders_changed and the COMMIT ending them"

const equalMoveWindow = "the run's rank write, the issue row's own update, the two reads that load the issue it answers with, " +
	"the one read of the run's payloads, the batch appending the events (and, with a close, withdrawing its asks) and its COMMIT"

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

func readyRoleHolderSet(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	return roleHolderRouteWrite(t, base, "/api/v2/issues/{key}/role-holder-set", func(session string) any {
		return issueRoleHolder{Role: "tester", Session: session}
	})
}

func readyRoleHolderSessionSet(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	return roleHolderRouteWrite(t, base, "/api/v2/issues/{key}/role-holder-session-set", func(session string) any {
		return issueRoleHolderSetEntry{Role: "tester", Session: session}
	})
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

func readyIssuePatchNamingRepository(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	base.spec += "\n" + transportAsk
	fixture := base.issue(t, "Patch naming a repository")
	awaitIndexedAskBlock(t, fixture.handler, fixture.artifactID, "decision", "Which transport?")
	return fixture.routeWrite(t, "the issue's repository and its close",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return sessionRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+fixture.issueKey, map[string]any{
				"status": "done", "repo": "owner/repo", "actor": sessionActor(),
			})
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("patch the issue: status=%d body=%s", answer.Code, answer.Body.String())
			}
			if patched := decodeBody[model.Issue](t, answer); patched.Repo == nil || *patched.Repo != "owner/repo" || patched.Status != "done" {
				t.Fatalf("the patched issue = repo %v status %q, want owner/repo and done", patched.Repo, patched.Status)
			}
			if open := fixture.rowCount(t, `select count(*) from asks where issue_key = $1 and state = 'open'`, fixture.issueKey); open != 0 {
				t.Fatalf("the closed issue still holds %d open asks, want the block ask its close withdrew", open)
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

func readyIssueCreateUnrecordedNearCopy(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	const title = "Create of a near copy whose refusal was not recorded"
	fixture := base.issue(t, title)
	for _, statement := range []string{
		`create function near_copy_checks_lose_refusal() returns trigger language plpgsql as $$
		begin raise exception 'the refusal''s row was not written'; end $$`,
		`create trigger near_copy_checks_lose_refusal before insert on near_copy_checks
		  for each row when (new.outcome = 'refused') execute function near_copy_checks_lose_refusal()`,
	} {
		if _, err := fixture.database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("make the refusal's write err: %v", err)
		}
	}
	spec := cmp.Or(base.spec, "A spec.\n")
	return fixture.routeWrite(t, "the near copy let in unchecked and its near_copy_checks row",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return sessionRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": "LOCK", "title": title, "spec": spec, "actor": sessionActor(),
			})
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusCreated {
				t.Fatalf("create the near copy: status=%d body=%s", answer.Code, answer.Body.String())
			}
			created := decodeBody[model.Issue](t, answer)
			if rows := fixture.rowCount(t, `
				select count(*) from near_copy_checks
				 where issue_key = $1 and outcome = 'not_made' and reason = 'unrecorded'`, created.Key); rows != 1 {
				t.Fatalf("near_copy_checks holds %d unrecorded rows naming %s, want the one its transaction wrote", rows, created.Key)
			}
		})
}

func readyIssuePatchSettingExternalLinks(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	fixture := base.issue(t, "Patch setting external links")
	links := make([]map[string]string, 20)
	for index := range links {
		links[index] = map[string]string{"url": fmt.Sprintf("https://github.com/acme/widgets/pull/%d", index+1)}
	}
	return fixture.routeWrite(t, "the issue's twenty external links",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+fixture.issueKey,
				map[string]any{"external_links": links}, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("set the external links: status=%d body=%s", answer.Code, answer.Body.String())
			}
			if patched := decodeBody[model.Issue](t, answer); len(patched.ExternalLinks) != len(links) {
				t.Fatalf("the patched issue holds %d external links, want %d", len(patched.ExternalLinks), len(links))
			}
		})
}

// advances, with no revision, which a single act needs none of (refuseAdvancesRevision).
func readyIssuePatchStatingAdvances(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	fixture := base.issue(t, "Patch stating advances")
	createTestPriority(t, fixture.handler, map[string]any{"id": "ship-the-daemon", "title": "Ship the daemon"}, "alice")
	return fixture.routeWrite(t, "the issue's advances relation",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+fixture.issueKey,
				map[string]any{"advances": []string{"ship-the-daemon"}}, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("state the advances relation: status=%d body=%s", answer.Code, answer.Body.String())
			}
			if patched := decodeBody[model.Issue](t, answer); len(patched.Advances) != 1 || patched.Advances[0].ID != "ship-the-daemon" {
				t.Fatalf("the patched issue advances %+v, want ship-the-daemon", patched.Advances)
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

func readyIssuePatchBlockedAcrossProjects(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	fixture := base.issue(t, "Patch blocked across projects")
	target := createListedIssues(t, fixture.handler, "AWAY", 1)[0]
	return fixture.routeWrite(t, "the issue's blocker in another project",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+fixture.issueKey,
				map[string]any{"blocked_by": []string{target}}, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("patch the issue's blocker: status=%d body=%s", answer.Code, answer.Body.String())
			}
			if patched := decodeBody[model.Issue](t, answer); len(patched.BlockedBy) != 1 || patched.BlockedBy[0] != target {
				t.Fatalf("the patched issue's blocked_by = %v, want [%s]", patched.BlockedBy, target)
			}
		})
}

func readyHandoff(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	fixture := base.issue(t, "Handoff")
	return fixture.routeWrite(t, "the handoff",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return postHandoff(t, handler, fixture.issueKey, "implement", `{"summary":"The migration section is in."}`)
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusCreated {
				t.Fatalf("record the handoff: status=%d body=%s", answer.Code, answer.Body.String())
			}
		})
}

func readyClaimRelease(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	fixture := base.issue(t, "Claim release")
	if claimed := dispatchRequest(t, fixture.handler, http.MethodPost, "/api/v1/issues/"+fixture.issueKey+"/claim", map[string]any{}, "alice"); claimed.Code != http.StatusOK {
		t.Fatalf("claim the issue: status=%d body=%s", claimed.Code, claimed.Body.String())
	}
	return fixture.routeWrite(t, "the released claim",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodDelete, "/api/v1/issues/"+fixture.issueKey+"/claim", nil, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("release the claim: status=%d body=%s", answer.Code, answer.Body.String())
			}
		})
}
