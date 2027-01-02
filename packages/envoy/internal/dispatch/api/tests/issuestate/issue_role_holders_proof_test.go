//go:build testhooks

package issuestate_test

import (
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/plans"
)

func TestRoleHolderWritesRequireProvenDaemonSession(t *testing.T) {
	t.Parallel()
	for _, route := range []struct {
		version, suffix string
	}{
		{"/api/v2", "role-holder-set"},
		{"/api/v2", "role-holder-session-set"},
	} {
		for _, provenSessions := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/%s/proven_sessions=%t", strings.TrimPrefix(route.version, "/api/"), route.suffix, provenSessions), func(t *testing.T) {
				handler, database, _, _ := testserver.NewStepTestServer(t, testserver.TestServerOptions{})
				issue := testserver.RoleHolderIssue(t, handler)
				testserver.SetDaemonWriteTestProvenSessions(t, handler, "ACME", provenSessions)
				path := route.version + "/issues/" + issue + "/" + route.suffix
				old := legionkit.IssueRoleHolderSetEntryForTest{Role: "tester", Session: "old-tester"}
				next := legionkit.IssueRoleHolderSetEntryForTest{Role: "reviewer", Session: "new-reviewer"}
				if route.suffix == "role-holder-session-set" {
					old.Claim, old.WorksStep = testserver.ClaimTokenOf(issue, old.Role), true
					next.Claim, next.WorksStep = testserver.ClaimTokenOf(issue, next.Role), true
				}
				body := func(holder legionkit.IssueRoleHolderSetEntryForTest) map[string]any {
					return map[string]any{"actor": apitest.DaemonSessionOf("ACME"), "holders": []legionkit.IssueRoleHolderSetEntryForTest{holder}}
				}
				seed := body(old)
				replace := body(next)
				apitest.RequireTaken(t, "proven seed", apitest.DaemonStepRequest(t, handler, path, seed), http.StatusOK)
				readSession := func(t *testing.T) legionkit.IssueRoleHolderSetForTest {
					t.Helper()
					got, found, err := legionkit.ReadIssueRoleHolderSet(t.Context(), database.Pool, issue)
					if err != nil || !found {
						t.Fatalf("read by-session holders of %s: found=%t, %v", issue, found, err)
					}
					return got
				}
				events := func(t *testing.T) int64 {
					t.Helper()
					return apitest.CountRows(t, database, `select count(*) from events where issue_key = $1`, issue)
				}
				assertStored := func(t *testing.T, want legionkit.IssueRoleHolderSetEntryForTest) {
					t.Helper()
					testserver.RequireStoredRoleHolders(t, apitest.ReadStoredRoleHolders(t, database, issue), []issues.IssueRoleHolderForTest{{Role: want.Role, Session: want.Session}}, true)
					got := readSession(t).Holders
					if len(got) != 1 || got[0].Role != want.Role || got[0].Session != want.Session ||
						got[0].Claim != want.Claim || got[0].WorksStep != want.WorksStep {
						t.Errorf("stored by-session holders = %+v, want %+v", got, want)
					} else if !got[0].DaemonProven {
						t.Error("the broker-proven publication did not mark the stored holder")
					}
					requireNoRoleHolderMark(t, database, "ACME")
				}
				assertStored(t, old)
				beforeStored, beforeSession, beforeEvents := apitest.ReadStoredRoleHolders(t, database, issue), readSession(t), events(t)
				assertUnchanged := func(t *testing.T, stored []apitest.StoredRoleHolder, session legionkit.IssueRoleHolderSetForTest, eventCount int64) {
					t.Helper()
					if got := apitest.ReadStoredRoleHolders(t, database, issue); !sameStoredRoleHolders(got, stored) {
						t.Errorf("stored holders changed: before %+v, after %+v", stored, got)
					}
					if got := readSession(t); !reflect.DeepEqual(got, session) {
						t.Errorf("by-session holders changed: before %+v, after %+v", session, got)
					}
					requireNoRoleHolderMark(t, database, "ACME")
					if got := events(t); got != eventCount {
						t.Errorf("issue events = %d, want %d", got, eventCount)
					}
				}
				for _, attempt := range []struct {
					name string
					body map[string]any
				}{
					{"replay", seed},
					{"replace", replace},
				} {
					t.Run(attempt.name, func(t *testing.T) {
						response := apitest.SessionRequest(t, handler, http.MethodPut, path, attempt.body)
						code, reason := testserver.RefusalOf(t, response)
						if response.Code != http.StatusForbidden || code != "ROLE_HOLDER_NOT_PROVEN" ||
							!strings.Contains(reason, "legion-daemon:ACME") ||
							!strings.Contains(reason, "does not prove") {
							t.Errorf("status=%d code=%q reason=%q, want 403 ROLE_HOLDER_NOT_PROVEN naming missing proof of legion-daemon:ACME",
								response.Code, code, reason)
						}
						assertUnchanged(t, beforeStored, beforeSession, beforeEvents)
					})
				}

				requireProvenAnswer := func(stage string) {
					t.Helper()
					answer := apitest.DaemonStepRequest(t, handler, path, replace)
					apitest.RequireTaken(t, stage, answer, http.StatusOK)
					if route.suffix == "role-holder-session-set" {
						got := apitest.DecodeBody[legionkit.IssueRoleHolderSetForTest](t, answer)
						want := readSession(t)
						for i := range want.Holders {
							want.Holders[i].DaemonProven = false
						}
						if !reflect.DeepEqual(got, want) {
							t.Errorf("%s answered %+v, want stored by-session holders %+v", stage, got, want)
						}
						return
					}
					got := apitest.DecodeBody[plans.IssueRoleHoldersForTest](t, answer)
					if got.Issue != issue || len(got.Holders) != 1 ||
						got.Holders[0].Role != next.Role || got.Holders[0].Session != next.Session {
						t.Errorf("%s answered %+v, want issue %s with holder %+v", stage, got, issue, next)
					}
				}
				requireProvenAnswer("proven replacement")
				assertStored(t, next)
				afterStored, afterSession, afterEvents := apitest.ReadStoredRoleHolders(t, database, issue), readSession(t), events(t)
				if afterEvents != beforeEvents+1 {
					t.Errorf("replacement left %d issue events, want %d", afterEvents, beforeEvents+1)
				}
				requireProvenAnswer("proven replay")
				assertUnchanged(t, afterStored, afterSession, afterEvents)

				if route.version == "/api/v2" {
					t.Run("replay of a historical unproven set", func(t *testing.T) {
						testserver.MarkRoleHolderUnproven(t, database, issue, next.Session)
						historicalStored, historical := apitest.ReadStoredRoleHolders(t, database, issue), readSession(t)
						apitest.RequireRefused(t, apitest.SessionRequest(t, handler, http.MethodPut, path, replace),
							http.StatusForbidden, "ROLE_HOLDER_NOT_PROVEN")
						assertUnchanged(t, historicalStored, historical, afterEvents)
					})
				}
			})
		}
	}
}
