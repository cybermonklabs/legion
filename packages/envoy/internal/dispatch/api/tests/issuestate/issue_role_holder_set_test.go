//go:build testhooks

package issuestate_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
func TestTheRoleHolderSetKeepsTheRunOfAnArchitectsTeam(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.RoleHolderIssue(t, handler)
	const first, second = "0f4b1f9e-62f5-4f43-9d0c-5b9d2a2c7b11", "7b0e0f8e-7f3d-4a53-8a52-8f3a7a0c4d22"
	publish := func(run string) legionkit.IssueRoleHolderSetForTest {
		t.Helper()
		testserver.PublishRoleHolderSessionSet(t, handler, issue, []legionkit.IssueRoleHolderSetEntryForTest{
			{Role: "architect", Session: "ses-arch", TeamRun: run}, {Role: "tester", Session: "ses-tester"},
		})
		return testserver.ReadRoleHolderSessionSet(t, handler, issue)
	}
	before := publish("")
	for _, run := range []string{first, second, ""} {
		set := publish(run)
		if len(set.Holders) != 2 || set.Holders[0].TeamRun != run || set.Holders[1].TeamRun != "" || !set.Holders[0].RecordedAt.Equal(before.Holders[0].RecordedAt) {
			t.Fatalf("publishing run %q of the team stored %+v, want it with the architect of %s alone", run, set.Holders, before.Holders[0].RecordedAt)
		}
	}
	for _, refused := range []legionkit.IssueRoleHolderSetEntryForTest{
		{Role: "architect", Session: "ses-arch", TeamRun: "no-uuid"}, {Role: "tester", Session: "ses-tester", TeamRun: first},
	} {
		response := apitest.BearerRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue+"/role-holder-session-set",
			map[string]any{"holders": []legionkit.IssueRoleHolderSetEntryForTest{refused}, "actor": apitest.DaemonSessionOf(core.LegionProjectOfForTest(issue))})
		apitest.RequireRefused(t, response, http.StatusBadRequest, "INVALID_ROLE_HOLDER")
	}
}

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

// role-holder-set folds to one session per role, so a role named twice is refused 400
// (its shape's oneSessionPerRole on). Control: the shape with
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

// The role-holder GETs, each publication's previous event fold and the no-op comparison of the v2
// by-session route read the complete by-session set. A complete-set republication writes nothing.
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
		handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
		issue := testserver.RoleHolderIssue(t, handler)
		before := testserver.PublishRoleHolderSessionSet(t, handler, issue, []legionkit.IssueRoleHolderSetEntryForTest{
			{Role: "tester", Session: "ses-a", Claim: testserver.ClaimTokenOf(issue, "implementer"), WorksStep: true},
			{Role: "tester", Session: "ses-z", Claim: testserver.ClaimTokenOf(issue, "tester")},
		})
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
		wantSession := legionkit.IssueRoleHolderSetForTest{Issue: issue, Holders: []legionkit.IssueRoleHolderSetRecordForTest{
			{Role: "tester", Session: "ses-next", RecordedAt: after.Holders[0].RecordedAt},
		}}
		if set := readHeldRoleHolderSessionSet(t, testserver.NewTourContract(t), handler, issue); !testserver.SameRoleHolderSetAnswer(set, wantSession) {
			t.Errorf("the changed by-session set is %+v, want %+v", set, wantSession)
		}
	})

	t.Run("a complete set writes nothing through role-holder-session-set", func(t *testing.T) {
		t.Parallel()
		handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
		issue := testserver.RoleHolderIssue(t, handler)
		stored := testserver.PublishRoleHolderSessionSet(t, handler, issue, []legionkit.IssueRoleHolderSetEntryForTest{
			{Role: "architect", Session: "ses-k", Claim: testserver.ClaimTokenOf(issue, "architect"), WorksStep: true},
			{Role: "architect", Session: "ses-o"},
		})
		beforeEvents := roleHolderEvents(t, handler, issue)
		if _, err := database.Pool.Exec(t.Context(), `
			create function role_holder_refuse_write() returns trigger language plpgsql as $$
			begin raise exception 'a complete-set republication must not write'; end $$;
			create trigger role_holder_refuse_write
			  before insert or update or delete on issue_role_session_holders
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
		if changes := roleHolderEvents(t, handler, issue); len(changes) != len(beforeEvents) {
			t.Errorf("the no-op or refused change appended an event: before=%+v after=%+v", beforeEvents, changes)
		}
	})
}

// The role-holder routes read and write issue_role_session_holders alone: this test's database has no
// issue_role_holders, so a route that reads that table, writes it too or writes it alone answers 500.
// Each PUT that changes the set raises its revision by one, a PUT of the stored set leaves it, and no
// PUT touches the role holders of another issue.
func TestTheRoleHolderRoutesUseTheTableBySessionAlone(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	if _, err := database.Pool.Exec(t.Context(), `drop table issue_role_holders`); err != nil {
		t.Fatalf("drop the older table: %v", err)
	}
	another := testserver.RoleHolderIssue(t, handler)
	testserver.PublishRoleHolders(t, handler, another, []issues.IssueRoleHolderForTest{{Role: "tester", Session: "ses-of-another"}})
	ofAnother := apitest.ReadStoredRoleHolders(t, database, another)
	if len(ofAnother) != 1 {
		t.Fatalf("the other issue stores %+v, want the one holder published on it", ofAnother)
	}
	for _, route := range []struct {
		put   string
		reads []string
	}{
		{"/api/v2/issues/%s/role-holder-set", []string{"/api/v1/issues/%s/role-holders", "/api/v2/issues/%s/role-holder-set"}},
		{"/api/v2/issues/%s/role-holder-session-set", []string{"/api/v2/issues/%s/role-holder-session-set"}},
	} {
		t.Run(route.put, func(t *testing.T) {
			issue := testserver.CreateAdviceIssue(t, handler, "ACME", "Role holders", nil).Key
			for _, publication := range []struct {
				what     string
				holders  []issues.IssueRoleHolderForTest
				revision int64
			}{
				{"the first set", []issues.IssueRoleHolderForTest{{Role: "tester", Session: "ses-a"}}, 1},
				{"the stored set", []issues.IssueRoleHolderForTest{{Role: "tester", Session: "ses-a"}}, 1},
				{"another set", []issues.IssueRoleHolderForTest{{Role: "architect", Session: "ses-a"}, {Role: "tester", Session: "ses-b"}}, 2},
				{"no holder", []issues.IssueRoleHolderForTest{}, 3},
			} {
				put := apitest.BearerRequest(t, handler, http.MethodPut, fmt.Sprintf(route.put, issue), map[string]any{"holders": publication.holders, "actor": apitest.DaemonSessionOf("ACME")})
				apitest.RequireTaken(t, "the PUT of "+publication.what, put, http.StatusOK)
				answers := []*httptest.ResponseRecorder{put}
				for _, path := range route.reads {
					read := apitest.DispatchRequest(t, handler, http.MethodGet, fmt.Sprintf(path, issue), nil, "alice")
					apitest.RequireTaken(t, "the read of "+path+" after the PUT of "+publication.what, read, http.StatusOK)
					answers = append(answers, read)
				}
				for _, answer := range answers {
					if pairs := sortedPairs(apitest.DecodeBody[issues.IssueRoleHoldersForTest](t, answer).Holders); !slices.Equal(pairs, publication.holders) {
						t.Errorf("after the PUT of %s a route answered %v, want %v", publication.what, pairs, publication.holders)
					}
				}
				testserver.RequireStoredRoleHolders(t, apitest.ReadStoredRoleHolders(t, database, issue), publication.holders, false)
				if revision, _ := storedRevisionRow(t, database, issue); revision != publication.revision {
					t.Errorf("after the PUT of %s the set is at revision %d, want %d", publication.what, revision, publication.revision)
				}
				if kept := apitest.ReadStoredRoleHolders(t, database, another); !sameStoredRoleHolders(kept, ofAnother) {
					t.Fatalf("the PUT of %s on %s left %+v on %s, want %+v", publication.what, issue, kept, another, ofAnother)
				}
			}
		})
	}
}
