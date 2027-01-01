//go:build testhooks

package issuestate_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// The role-holder-session-set carries the claim each holder holds its role by and whether that claim works the
// role's step, and it holds two sessions of one role: ses-keyed, the keyed agent that works the
// tester's step and the fold's winner, beside ses-own, the tester's own claim that the fold drops.
// The set answers both, ordered by role then session. The /api/v1
// set answers the fold, one session per role — the holder whose claim works the step — with no
// claim, as the release before answered it, and a session that holds a role by either claim reads
// its role (readIssueActorRole).
func TestV2RoleHolderSessionSetCarriesClaimAndWorksStep(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.RoleHolderIssue(t, handler)
	set := []legionkit.IssueRoleHolderSetEntryForTest{
		{Role: "architect", Session: "ses-arch", Claim: testserver.ClaimTokenOf(issue, "architect"), WorksStep: true},
		{Role: "tester", Session: "ses-own", Claim: testserver.ClaimTokenOf(issue, "tester")},
		{Role: "tester", Session: "ses-keyed", Claim: testserver.ClaimTokenOf(issue, "implementer"), WorksStep: true},
	}
	published := testserver.PublishRoleHolderSessionSet(t, handler, issue, set)
	want := []legionkit.IssueRoleHolderSetRecordForTest{
		{Role: "architect", Session: "ses-arch", Claim: testserver.ClaimTokenOf(issue, "architect"), WorksStep: true},
		{Role: "tester", Session: "ses-keyed", Claim: testserver.ClaimTokenOf(issue, "implementer"), WorksStep: true},
		{Role: "tester", Session: "ses-own", Claim: testserver.ClaimTokenOf(issue, "tester"), WorksStep: false},
	}
	if len(published.Holders) != len(want) {
		t.Fatalf("the set answered %+v, want the three holders of %v", published.Holders, want)
	}
	for i, holder := range want {
		got := published.Holders[i]
		if got.Role != holder.Role || got.Session != holder.Session || got.Claim != holder.Claim || got.WorksStep != holder.WorksStep {
			t.Fatalf("holder %d = %+v, want %+v", i, got, holder)
		}
	}
	if read := testserver.ReadRoleHolderSessionSet(t, handler, issue); len(read.Holders) != 3 || read.Holders[1].Session != "ses-keyed" || !read.Holders[1].WorksStep {
		t.Fatalf("the GET answered %+v, want the three holders by session with the keyed tester working the step", read.Holders)
	}

	v1 := testserver.ReadRoleHolders(t, handler, issue)
	if len(v1.Holders) != 2 || v1.Holders[0].Role != "architect" || v1.Holders[0].Session != "ses-arch" ||
		v1.Holders[1].Role != "tester" || v1.Holders[1].Session != "ses-keyed" {
		t.Fatalf("the /api/v1 set answered %+v, want the fold architect=ses-arch and tester=ses-keyed", v1.Holders)
	}

	testserver.RequireHeldRole(t, database, issue, "ses-keyed", "tester")
	testserver.RequireHeldRole(t, database, issue, "ses-own", "tester")
	testserver.RequireHeldRole(t, database, issue, "ses-arch", "architect")

	flipped := []legionkit.IssueRoleHolderSetEntryForTest{
		{Role: "architect", Session: "ses-arch", Claim: testserver.ClaimTokenOf(issue, "architect"), WorksStep: true},
		{Role: "tester", Session: "ses-own", Claim: testserver.ClaimTokenOf(issue, "tester"), WorksStep: true},
		{Role: "tester", Session: "ses-keyed", Claim: testserver.ClaimTokenOf(issue, "implementer")},
	}
	moved := testserver.PublishRoleHolderSessionSet(t, handler, issue, flipped)
	if moved.Holders[1].Session != "ses-keyed" || moved.Holders[1].WorksStep {
		t.Fatalf("after the flip the keyed tester = %+v, want works_step false", moved.Holders[1])
	}
	if v1 := testserver.ReadRoleHolders(t, handler, issue); v1.Holders[1].Session != "ses-own" {
		t.Fatalf("after the flip the /api/v1 fold names the tester %s, want ses-own, which now works the step", v1.Holders[1].Session)
	}
}

// The role-holder-session-set route refuses a claim named twice, a claim of another issue, a claim
// that is no claim token, and works_step with no claim, each 400 INVALID_ROLE_HOLDER, and stores
// nothing — the claim checks the by-session route carries.
func TestV2RoleHolderSessionSetRefusesABadClaim(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.RoleHolderIssue(t, handler)
	tester := testserver.ClaimTokenOf(issue, "tester")
	refused := map[string][]legionkit.IssueRoleHolderSetEntryForTest{
		"a claim named twice": {
			{Role: "tester", Session: "ses-a", Claim: tester},
			{Role: "implementer", Session: "ses-b", Claim: tester},
		},
		"a claim of another issue":       {{Role: "tester", Session: "ses-a", Claim: testserver.ClaimTokenOf("ACME-999", "tester")}},
		"a claim that is no claim token": {{Role: "tester", Session: "ses-a", Claim: "tester"}},
		"works_step with no claim":       {{Role: "tester", Session: "ses-a", WorksStep: true}},
	}
	for name, holders := range refused {
		response := apitest.BearerRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue+"/role-holder-session-set",
			map[string]any{"holders": holders, "actor": apitest.DaemonSessionOf("ACME")})
		code, _ := testserver.RefusalOf(t, response)
		if response.Code != http.StatusBadRequest || code != "INVALID_ROLE_HOLDER" {
			t.Errorf("%s: status=%d body=%s, want 400 INVALID_ROLE_HOLDER", name, response.Code, response.Body.String())
		}
	}
	if set := testserver.ReadRoleHolderSessionSet(t, handler, issue); len(set.Holders) != 0 {
		t.Fatalf("the set holds %+v after the refusals, want none", set.Holders)
	}
}

// role-holder-set's no-op check reads the by-session set, so a role-holder-set PUT equal to the
// one-session-per-role fold, but not to the whole by-session set, is a change: it clears a session
// the fold hides. Both testers have no claim and do not work the step; ses-b wins the session
// tie-break, so publishing ses-b alone changes no visible fold member or claim metadata but must
// still remove ses-a. A check that compares the fold alone leaves ses-a.
func TestRoleHolderSetClearsASessionTheFoldHides(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.RoleHolderIssue(t, handler)
	testserver.PublishRoleHolderSessionSet(t, handler, issue, []legionkit.IssueRoleHolderSetEntryForTest{
		{Role: "tester", Session: "ses-a"},
		{Role: "tester", Session: "ses-b"},
	})
	testserver.RequireHeldRole(t, database, issue, "ses-a", "tester")
	before := testserver.ReadRoleHolders(t, handler, issue)
	if len(before.Holders) != 1 || before.Holders[0].Session != "ses-b" {
		t.Fatalf("before the lossy publication the fold holds %+v, want ses-b", before.Holders)
	}

	response := apitest.BearerRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue+"/role-holder-set",
		map[string]any{"holders": []issues.IssueRoleHolderForTest{{Role: "tester", Session: "ses-b"}}, "actor": apitest.DaemonSessionOf("ACME")})
	if response.Code != http.StatusOK {
		t.Fatalf("role-holder-set of the fold: status=%d body=%s", response.Code, response.Body.String())
	}
	if answer := apitest.DecodeBody[issues.IssueRoleHoldersForTest](t, response); !testserver.SameRoleHolderAnswer(answer, before) {
		t.Fatalf("the lossy publication answered %+v, want the unchanged visible fold %+v", answer, before)
	}
	testserver.RequireHeldRole(t, database, issue, "ses-a", "")
	if set := testserver.ReadRoleHolderSessionSet(t, handler, issue); len(set.Holders) != 1 || set.Holders[0].Session != "ses-b" {
		t.Fatalf("after the role-holder-set the by-session set holds %+v, want ses-b alone", set.Holders)
	}
}

// role-holder-set folds to one session per role, so a role named twice is refused 400, as the
// /api/v1 route refuses it (its shape's oneSessionPerRole on). Control: the shape with
// oneSessionPerRole off takes the doubled role.
func TestRoleHolderSetRefusesADoubledRole(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.RoleHolderIssue(t, handler)
	response := apitest.BearerRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue+"/role-holder-set",
		map[string]any{"holders": []issues.IssueRoleHolderForTest{
			{Role: "tester", Session: "ses-a"}, {Role: "tester", Session: "ses-b"},
		}, "actor": apitest.DaemonSessionOf("ACME")})
	code, _ := testserver.RefusalOf(t, response)
	if response.Code != http.StatusBadRequest || code != "INVALID_ROLE_HOLDER" {
		t.Fatalf("a doubled role to role-holder-set: status=%d body=%s, want 400 INVALID_ROLE_HOLDER", response.Code, response.Body.String())
	}
	if set := testserver.ReadRoleHolderSessionSet(t, handler, issue); len(set.Holders) != 0 {
		t.Fatalf("after the refusal the by-session set holds %+v, want none", set.Holders)
	}
}

func readHeldRoleHolderSessionSet(t *testing.T, contract *testserver.TourContract, handler http.Handler, issue string) legionkit.IssueRoleHolderSetForTest {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue+"/role-holder-session-set", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the role-holder set of %s: status=%d body=%s", issue, response.Code, response.Body.String())
	}
	contract.Hold(t, testserver.TableRoute(t, "GET /api/v2/issues/{key}/role-holder-session-set"), response)
	return apitest.DecodeBody[legionkit.IssueRoleHolderSetForTest](t, response)
}

// The role-holder GETs, each publication's previous event fold and both v2 routes' no-op comparison
// read the complete by-session set. A publication answers that set (or its fold) even when the
// legacy copy has drifted, and repairs the copy for its remaining consumers. A complete-set
// republication with an intact copy writes nothing.
func TestTheRoleHolderReadsUseTheTableBySession(t *testing.T) {
	t.Parallel()
	t.Run("GET", func(t *testing.T) {
		t.Parallel()
		handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
		issue := testserver.RoleHolderIssue(t, handler)
		published := testserver.PublishRoleHolderSessionSet(t, handler, issue, []legionkit.IssueRoleHolderSetEntryForTest{
			{Role: "tester", Session: "ses-a", Claim: testserver.ClaimTokenOf(issue, "implementer")},
			{Role: "tester", Session: "ses-z", Claim: testserver.ClaimTokenOf(issue, "tester")},
		})
		if _, err := database.Pool.Exec(t.Context(), `
			update issue_role_session_holders set recorded_at = recorded_at - interval '1 hour'
			where issue_key = $1 and session = 'ses-z'
		`, issue); err != nil {
			t.Fatalf("make ses-z the older holder: %v", err)
		}
		clearLegacyRoleHolderFold(t, database, issue)
		want := issues.IssueRoleHoldersForTest{Issue: issue, Holders: []model.IssueRoleHolderRecord{
			{Role: "tester", Session: "ses-a", RecordedAt: published.Holders[0].RecordedAt},
		}}
		contract := testserver.NewTourContract(t)
		for _, path := range []string{
			"/api/v1/issues/" + issue + "/role-holders",
			"/api/v2/issues/" + issue + "/role-holder-set",
		} {
			response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s: status=%d body=%s", path, response.Code, response.Body.String())
			}
			if strings.HasPrefix(path, "/api/v2/") {
				contract.Hold(t, testserver.TableRoute(t, "GET /api/v2/issues/{key}/role-holder-set"), response)
			}
			answer := apitest.DecodeStrict[issues.IssueRoleHoldersForTest](t, response)
			if !testserver.SameRoleHolderAnswer(answer, want) {
				t.Errorf("GET %s answered %+v, want the authoritative fold %+v", path, answer, want)
			}
		}
	})

	t.Run("previous event fold", func(t *testing.T) {
		t.Parallel()
		handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
		issue := testserver.RoleHolderIssue(t, handler)
		before := testserver.PublishRoleHolderSessionSet(t, handler, issue, []legionkit.IssueRoleHolderSetEntryForTest{
			{Role: "tester", Session: "ses-a", Claim: testserver.ClaimTokenOf(issue, "implementer"), WorksStep: true},
			{Role: "tester", Session: "ses-z", Claim: testserver.ClaimTokenOf(issue, "tester")},
		})
		clearLegacyRoleHolderFold(t, database, issue)
		after := testserver.PublishRoleHolders(t, handler, issue, []issues.IssueRoleHolderForTest{{Role: "tester", Session: "ses-next"}})
		changes := roleHolderEvents(t, handler, issue)
		if len(changes) != 2 {
			t.Fatalf("the two changing publications appended %d events, want two: %+v", len(changes), changes)
		}
		change := changes[1]
		wantPrevious := issues.IssueRoleHoldersForTest{Issue: issue, Holders: []model.IssueRoleHolderRecord{
			{Role: "tester", Session: "ses-a", RecordedAt: before.Holders[0].RecordedAt},
		}}
		if previous := (issues.IssueRoleHoldersForTest{Issue: change.Payload.Key, Holders: change.Payload.PreviousHolders}); !testserver.SameRoleHolderAnswer(previous, wantPrevious) {
			t.Errorf("the event's previous fold is %+v, want the authoritative before set's fold %+v", previous, wantPrevious)
		}
		if current := (issues.IssueRoleHoldersForTest{Issue: change.Payload.Key, Holders: change.Payload.Holders}); !testserver.SameRoleHolderAnswer(current, after) {
			t.Errorf("the event's current fold is %+v, want the publication's answer %+v", current, after)
		}
		if read := testserver.ReadRoleHolders(t, handler, issue); !testserver.SameRoleHolderAnswer(read, after) {
			t.Errorf("the changed publication reads back as %+v, want %+v", read, after)
		}
		legacy := apitest.ReadStoredRoleHolders(t, database, issue)
		testserver.RequireStoredRoleHolders(t, legacy, []issues.IssueRoleHolderForTest{{Role: "tester", Session: "ses-next"}})
		requireStoredRoleHolderTimes(t, legacy, map[string]time.Time{
			after.Holders[0].Role: after.Holders[0].RecordedAt,
		}, "after the changed publication")
		wantSession := legionkit.IssueRoleHolderSetForTest{Issue: issue, Holders: []legionkit.IssueRoleHolderSetRecordForTest{
			{Role: "tester", Session: "ses-next", RecordedAt: after.Holders[0].RecordedAt},
		}}
		if set := readHeldRoleHolderSessionSet(t, testserver.NewTourContract(t), handler, issue); !testserver.SameRoleHolderSetAnswer(set, wantSession) {
			t.Errorf("the changed by-session set is %+v, want %+v", set, wantSession)
		}
	})

	t.Run("no-op compare", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			body any
		}{
			{"role-holder-set", []issues.IssueRoleHolderForTest{{Role: "architect", Session: "ses-o"}}},
			{"role-holder-session-set", []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: "ses-o"}}},
		} {
			t.Run("a drifted copy is repaired through "+tc.name, func(t *testing.T) {
				t.Parallel()
				handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
				issue := testserver.RoleHolderIssue(t, handler)
				set := testserver.PublishRoleHolderSessionSet(t, handler, issue, []legionkit.IssueRoleHolderSetEntryForTest{
					{Role: "architect", Session: "ses-o"},
				})
				clearLegacyRoleHolderFold(t, database, issue)
				if legacy := apitest.ReadStoredRoleHolders(t, database, issue); len(legacy) != 0 {
					t.Fatalf("the legacy copy holds %+v after the drift, want no rows", legacy)
				}
				want := issues.IssueRoleHoldersForTest{Issue: issue, Holders: []model.IssueRoleHolderRecord{
					{Role: "architect", Session: "ses-o", RecordedAt: set.Holders[0].RecordedAt},
				}}
				beforeEvents := roleHolderEvents(t, handler, issue)

				response := apitest.BearerRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue+"/"+tc.name,
					map[string]any{"holders": tc.body, "actor": apitest.DaemonSessionOf("ACME")})
				if response.Code != http.StatusOK {
					t.Fatalf("republish the set the drifted copy no longer matches: status=%d body=%s", response.Code, response.Body.String())
				}
				contract := testserver.NewTourContract(t)
				contract.Hold(t, testserver.TableRoute(t, "PUT /api/v2/issues/{key}/"+tc.name), response)
				if tc.name == "role-holder-set" {
					if answer := apitest.DecodeStrict[struct {
						issues.IssueRoleHoldersForTest
						core.WriteRecipientFieldsForTest
					}](t, response); !testserver.SameRoleHolderAnswer(answer.IssueRoleHoldersForTest, want) {
						t.Errorf("the republication answered %+v, want the authoritative fold %+v", answer.IssueRoleHoldersForTest, want)
					}
				} else if answer := apitest.DecodeStrict[struct {
					legionkit.IssueRoleHolderSetForTest
					core.WriteRecipientFieldsForTest
				}](t, response); !testserver.SameRoleHolderSetAnswer(answer.IssueRoleHolderSetForTest, set) {
					t.Errorf("the republication answered %+v, want the complete authoritative set %+v", answer.IssueRoleHolderSetForTest, set)
				}
				legacy := apitest.ReadStoredRoleHolders(t, database, issue)
				testserver.RequireStoredRoleHolders(t, legacy, []issues.IssueRoleHolderForTest{{Role: "architect", Session: "ses-o"}})
				requireStoredRoleHolderTimes(t, legacy, map[string]time.Time{
					set.Holders[0].Role: set.Holders[0].RecordedAt,
				}, "after repairing the drifted copy")
				if read := readHeldRoleHolderSessionSet(t, contract, handler, issue); !testserver.SameRoleHolderSetAnswer(read, set) {
					t.Errorf("the repair changed the by-session set: %+v, want %+v", read, set)
				}
				if changes := roleHolderEvents(t, handler, issue); len(changes) != len(beforeEvents) {
					t.Errorf("the repair appended an event though the fold did not change: before=%+v after=%+v", beforeEvents, changes)
				}
			})
		}

		t.Run("a complete set writes nothing through role-holder-session-set", func(t *testing.T) {
			t.Parallel()
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
			issue := testserver.RoleHolderIssue(t, handler)
			stored := testserver.PublishRoleHolderSessionSet(t, handler, issue, []legionkit.IssueRoleHolderSetEntryForTest{
				{Role: "architect", Session: "ses-k", Claim: testserver.ClaimTokenOf(issue, "architect"), WorksStep: true},
				{Role: "architect", Session: "ses-o"},
			})
			legacy := apitest.ReadStoredRoleHolders(t, database, issue)
			testserver.RequireStoredRoleHolders(t, legacy, []issues.IssueRoleHolderForTest{{Role: "architect", Session: "ses-k"}})
			beforeEvents := roleHolderEvents(t, handler, issue)
			if _, err := database.Pool.Exec(t.Context(), `
				create function role_holder_refuse_write() returns trigger language plpgsql as $$
				begin raise exception 'a complete-set republication must not write'; end $$;
				create trigger role_holder_refuse_write
				  before insert or update or delete on issue_role_session_holders
				  for each statement execute function role_holder_refuse_write();
				create trigger role_holder_refuse_write
				  before insert or update or delete on issue_role_holders
				  for each statement execute function role_holder_refuse_write()
			`); err != nil {
				t.Fatalf("install the private fixture's write refusal: %v", err)
			}
			response := apitest.BearerRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue+"/role-holder-session-set",
				map[string]any{"holders": []legionkit.IssueRoleHolderSetEntryForTest{
					{Role: "architect", Session: "ses-o"},
					{Role: "architect", Session: "ses-k", Claim: testserver.ClaimTokenOf(issue, "architect"), WorksStep: true},
				}, "actor": apitest.DaemonSessionOf("ACME")})
			if response.Code != http.StatusOK {
				t.Fatalf("a complete-set republication must not write: status=%d body=%s", response.Code, response.Body.String())
			}
			contract, setPut := testserver.NewTourContract(t), testserver.TableRoute(t, "PUT /api/v2/issues/{key}/role-holder-session-set")
			contract.Hold(t, setPut, response)
			if answer := apitest.DecodeStrict[struct {
				legionkit.IssueRoleHolderSetForTest
				core.WriteRecipientFieldsForTest
			}](t, response); !testserver.SameRoleHolderSetAnswer(answer.IssueRoleHolderSetForTest, stored) {
				t.Errorf("the no-op answered %+v, want the complete authoritative set %+v", answer.IssueRoleHolderSetForTest, stored)
			}
			refused := apitest.BearerRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue+"/role-holder-session-set",
				map[string]any{"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: "ses-changed"}}, "actor": apitest.DaemonSessionOf("ACME")})
			if refused.Code != http.StatusInternalServerError {
				t.Fatalf("the database did not refuse a changing publication: status=%d body=%s", refused.Code, refused.Body.String())
			}
			contract.HoldStatusOrDefault(t, setPut, refused)
			if read := readHeldRoleHolderSessionSet(t, contract, handler, issue); !testserver.SameRoleHolderSetAnswer(read, stored) {
				t.Errorf("the no-op or refused change altered the by-session set: %+v, want %+v", read, stored)
			}
			if read := apitest.ReadStoredRoleHolders(t, database, issue); !sameStoredRoleHolders(read, legacy) {
				t.Errorf("the no-op or refused change altered the legacy copy: %+v, want %+v", read, legacy)
			}
			if changes := roleHolderEvents(t, handler, issue); len(changes) != len(beforeEvents) {
				t.Errorf("the no-op or refused change appended an event: before=%+v after=%+v", beforeEvents, changes)
			}
		})
	})
}

// A mixed roll can leave a session in the by-session set with no row in the legacy fold: an older
// writer deletes the fold's winner, and the mirror removes only that session from the new table.
// Both v2 routes repair the copy when the remaining set is republished, and the repair, which
// changes no pair of the answered fold, leaves the set's revision. The legacy assertions read
// issue_role_holders by SQL, because the v1 GET answers the by-session fold.
func TestRoleHolderV2ChecksRepairADriftedFold(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		route string
		body  any
	}{
		{"role-holder-set", "/role-holder-set", []issues.IssueRoleHolderForTest{{Role: "architect", Session: "ses-o"}}},
		{"role-holder-session-set", "/role-holder-session-set", []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: "ses-o"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
			issue := testserver.RoleHolderIssue(t, handler)
			testserver.PublishRoleHolderSessionSet(t, handler, issue, []legionkit.IssueRoleHolderSetEntryForTest{
				{Role: "architect", Session: "ses-k", Claim: testserver.ClaimTokenOf(issue, "architect"), WorksStep: true},
				{Role: "architect", Session: "ses-o"},
			})
			if _, err := database.Pool.Exec(t.Context(), `
				delete from issue_role_holders
				where issue_key = $1
				  and (role, session) not in (select * from unnest($2::text[], $3::text[]))
			`, issue, []string{}, []string{}); err != nil {
				t.Fatalf("the release before's write removing ses-k: %v", err)
			}
			testserver.RequireHeldRole(t, database, issue, "ses-k", "")
			if legacy := apitest.ReadStoredRoleHolders(t, database, issue); len(legacy) != 0 {
				t.Fatalf("the stored fold names %+v after the drift, want no architect", legacy)
			}
			if set := testserver.ReadRoleHolderSessionSet(t, handler, issue); len(set.Holders) != 1 || set.Holders[0].Session != "ses-o" {
				t.Fatalf("the by-session set holds %+v after the drift, want ses-o alone", set.Holders)
			}

			revision, _ := storedRevisionRow(t, database, issue)
			response := apitest.BearerRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue+tc.route,
				map[string]any{"holders": tc.body, "actor": apitest.DaemonSessionOf("ACME")})
			if response.Code != http.StatusOK {
				t.Fatalf("%s of ses-o: status=%d body=%s", tc.name, response.Code, response.Body.String())
			}
			testserver.RequireStoredRoleHolders(t, apitest.ReadStoredRoleHolders(t, database, issue),
				[]issues.IssueRoleHolderForTest{{Role: "architect", Session: "ses-o"}})
			if repaired, _ := storedRevisionRow(t, database, issue); repaired != revision {
				t.Errorf("%s's repair of the copy moved the revision from %d to %d, want it kept", tc.name, revision, repaired)
			}
		})
	}
}

// Publications still write the fold into issue_role_holders so servers of the release before read
// no stale set while this release rolls. Each subtest reads issue_role_holders directly by SQL,
// never through the moved read helpers.
func TestTheRoleHolderPublicationsStillWriteTheLegacyFold(t *testing.T) {
	t.Parallel()

	t.Run("v1 PUT", func(t *testing.T) {
		t.Parallel()
		handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
		issue := testserver.RoleHolderIssue(t, handler)
		published := testserver.PublishRoleHolders(t, handler, issue, []issues.IssueRoleHolderForTest{
			{Role: "tester", Session: "ses-tester"},
			{Role: "architect", Session: "ses-arch"},
		})
		legacy := apitest.ReadStoredRoleHolders(t, database, issue)
		testserver.RequireStoredRoleHolders(t, legacy, []issues.IssueRoleHolderForTest{
			{Role: "architect", Session: "ses-arch"},
			{Role: "tester", Session: "ses-tester"},
		})
		recordedAt := make(map[string]time.Time, len(published.Holders))
		for _, holder := range published.Holders {
			recordedAt[holder.Role] = holder.RecordedAt
		}
		requireStoredRoleHolderTimes(t, legacy, recordedAt, "after v1 PUT")
	})

	t.Run("v2 role-holder-session-set PUT", func(t *testing.T) {
		t.Parallel()
		handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
		issue := testserver.RoleHolderIssue(t, handler)
		published := testserver.PublishRoleHolderSessionSet(t, handler, issue, []legionkit.IssueRoleHolderSetEntryForTest{
			{Role: "architect", Session: "ses-arch", Claim: testserver.ClaimTokenOf(issue, "architect"), WorksStep: true},
			{Role: "tester", Session: "ses-own", Claim: testserver.ClaimTokenOf(issue, "tester")},
			{Role: "tester", Session: "ses-keyed", Claim: testserver.ClaimTokenOf(issue, "implementer"), WorksStep: true},
		})
		recordedAt := make(map[string]legionkit.IssueRoleHolderSetRecordForTest, len(published.Holders))
		for _, holder := range published.Holders {
			recordedAt[holder.Session] = holder
		}
		want := map[string]time.Time{
			"architect": recordedAt["ses-arch"].RecordedAt,
			"tester":    recordedAt["ses-keyed"].RecordedAt,
		}
		legacy := apitest.ReadStoredRoleHolders(t, database, issue)
		testserver.RequireStoredRoleHolders(t, legacy, []issues.IssueRoleHolderForTest{
			{Role: "architect", Session: "ses-arch"},
			{Role: "tester", Session: "ses-keyed"},
		})
		requireStoredRoleHolderTimes(t, legacy, want, "after v2 session-set PUT")
	})
}

func clearLegacyRoleHolderFold(t *testing.T, database *store.Store, issue string) {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin clearing legacy fold: %v", err)
	}
	defer tx.Rollback(t.Context())
	if _, err := tx.Exec(t.Context(), `set local legion.role_holders_by_session = 'on'`); err != nil {
		t.Fatalf("mark the legacy-only fixture delete: %v", err)
	}
	if _, err := tx.Exec(t.Context(), `delete from issue_role_holders where issue_key = $1`, issue); err != nil {
		t.Fatalf("clear the legacy fold: %v", err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit clearing legacy fold: %v", err)
	}
}
