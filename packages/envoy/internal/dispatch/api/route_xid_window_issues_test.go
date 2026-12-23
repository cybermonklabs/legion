//go:build !race && testhooks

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
)

const roleHolderWriteWindow = "the clear of both role-holder tables, " +
	"the insert of the new set and its fold, the batch appending issue.role_holders_changed and the COMMIT ending them"

const equalMoveWindow = "the run's rank write, the issue row's own update, the two reads that load the issue it answers with, " +
	"the one read of the run's payloads, the batch appending the events (and, with a close, withdrawing its asks) and its COMMIT"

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

// readyRoleHolderSet drives PUT /api/v2/issues/{key}/role-holder-set, the v1-shaped set.
func readyRoleHolderSet(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	return roleHolderRouteWrite(t, base, "/api/v2/issues/{key}/role-holder-set", func(session string) any {
		return issueRoleHolder{Role: "tester", Session: session}
	})
}

// readyRoleHolderSessionSet drives PUT /api/v2/issues/{key}/role-holder-session-set, the by-session
// route, which carries each holder's claim and works_step.
func readyRoleHolderSessionSet(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	return roleHolderRouteWrite(t, base, "/api/v2/issues/{key}/role-holder-session-set", func(session string) any {
		return issueRoleHolderSetEntry{Role: "tester", Session: session}
	})
}

// readyIssuePatchNamingRepository drives PATCH /api/v1/issues/{key} by a session that sets the
// issue's repository to one no project names as its default and closes it in the same request:
// the close withdraws the ask settlement opened from the spec's `:::ask` block and writes the
// block resolved into the spec (prepareWithdrawal), and the session's write advice is read, all
// before the patch's first write.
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

// readyIssueCreateUnrecordedNearCopy drives POST /api/v1/issues by a session filing a near copy of
// the fixture's issue - its title and its spec, of the harness's size - while near_copy_checks
// refuses every refused row (a trigger, as putUnseenRefusal's), so the gate's refusal cannot be
// recorded and the create goes in unchecked, its own row written in its transaction
// (nearCopyOutcome.unrecorded, writeNearCopyCheck).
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

// readyIssuePatchSettingExternalLinks drives PATCH /api/v1/issues/{key} naming twenty external
// links, none of which another issue holds.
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

// readyIssuePatchStatingAdvances drives PATCH /api/v1/issues/{key} naming one priority in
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

// readyIssuePatchBlockedAcrossProjects drives PATCH /api/v1/issues/{key} naming an issue of another
// project as the issue's one blocker (lockIssueDependencyWrite, writeBlockedBy).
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

// readyHandoff drives POST /api/v1/issues/{key}/handoffs/{phase}, a session's handoff of one
// phase, which writes its next version under the issue's owner lock (recordHandoff).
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

// readyClaimRelease drives DELETE /api/v1/issues/{key}/claim on an issue a person claimed, which
// clears the claim (claimWrite).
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
