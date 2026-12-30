//go:build testhooks

package checks_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const carryPath = "/api/v1/issues/" + apitest.CarryIssue + "/results"
const carryWritePath = "/api/v1/issues/" + apitest.CarryIssue + "/result-carries"

func carryBody(from, to string) map[string]any {
	return map[string]any{
		"actor": map[string]string{"kind": "session", "id": apitest.CarrySession},
		"check": "k1", "commit": to, "carried_from": from, "reason": apitest.CarryReason,
	}
}

func requireCarryRefusal(t *testing.T, res *httptest.ResponseRecorder, status int, code string, names ...string) {
	t.Helper()
	if res.Code != status || apitest.ResponseCode(t, res) != code {
		t.Fatalf("carry = HTTP %d %s, want HTTP %d %s", res.Code, res.Body, status, code)
	}
	for _, name := range names {
		if !strings.Contains(res.Body.String(), name) {
			t.Errorf("carry refusal %s does not name %q: %s", code, name, res.Body)
		}
	}
}

func requireCarryAt(t *testing.T, handler http.Handler, commit, id string) {
	t.Helper()
	read := apitest.BearerRequest(t, handler, http.MethodGet, carryPath+"?at="+commit, nil)
	if read.Code != http.StatusOK {
		t.Fatalf("read at %s: HTTP %d %s", commit, read.Code, read.Body)
	}
	check := apitest.DecodeBody[apitest.IssueResults](t, read).Checks[0]
	if check.PassStands.Answer != "yes" || check.PassStands.Commit != commit || len(check.PassStands.Results) != 1 || check.PassStands.Results[0] != id {
		t.Fatalf("result %s does not stand at %s: %+v", id, commit, check.PassStands)
	}
	if !strings.Contains(read.Body.String(), `"carried_from":"`+apitest.FormerA+`"`) || !strings.Contains(read.Body.String(), "carried from "+apitest.FormerA+": "+apitest.CarryReason) {
		t.Fatalf("results read does not show carry provenance: %s", read.Body)
	}
}

func TestACarriedPassIsStoredAsAPassAtTheNewCommit(t *testing.T) {
	t.Parallel()
	for _, path := range []string{carryWritePath, "/api/v2/issues/" + apitest.CarryIssue + "/result-carries"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			r := testserver.NewCarryRig(t, apitest.TwoChecks)
			apitest.RecordResultAsSession(t, r.Handler, apitest.CarryIssue, apitest.CarrySession, apitest.ResultBody("k1", "pass", apitest.FormerA, map[string]any{
				"run": "go test older_copy.go", "surface": "cli",
			}))
			r.CarrySourceResult(t, apitest.FormerA, "pass")
			r.WriteHead(t, apitest.MarksOwnRepo, 70, apitest.CarryIssue, apitest.PushOf(apitest.FormerA, apitest.FormerB, 10))
			dry := apitest.BearerRequest(t, r.Handler, http.MethodPost, path+"/dry-run", carryBody(apitest.FormerA, apitest.FormerB))
			if dry.Code != http.StatusOK {
				t.Fatalf("carry dry run = HTTP %d %s, want 200", dry.Code, dry.Body)
			}
			r.RequireNoCarryWrite(t)
			res := apitest.BearerRequest(t, r.Handler, http.MethodPost, path, carryBody(apitest.FormerA, apitest.FormerB))
			if res.Code != http.StatusCreated {
				t.Fatalf("carry = HTTP %d %s, want 201", res.Code, res.Body)
			}
			stored := apitest.DecodeBody[apitest.RecordedResult](t, res)
			got := stored.Result
			if got.Verdict != "pass" || got.CommitSHA != apitest.FormerB || got.Session != apitest.CarrySession || got.Role != "tester" || got.Run != "bun test source.test.ts" || got.Surface != "api" || got.NegativeControl != "Removed the guard and the run failed." {
				t.Fatalf("stored carry has wrong provenance or evidence: %+v", got)
			}
			if !strings.Contains(res.Body.String(), `"carried_from":"`+apitest.FormerA+`"`) {
				t.Fatalf("carry response does not show its source: %s", res.Body)
			}
			if want := "carried from " + apitest.FormerA + ": " + apitest.CarryReason; got.Observed != want {
				t.Fatalf("stored observed = %q, want %q", got.Observed, want)
			}
			if got := apitest.DecodeBody[struct{ Line string }](t, dry).Line; got != stored.Line || !strings.Contains(got, "carried from "+apitest.FormerA+": "+apitest.CarryReason) {
				t.Fatalf("dry-run line %q does not match recorded carry line %q", got, stored.Line)
			}
			requireCarryAt(t, r.Handler, apitest.FormerB, got.ID)
		})
	}
}

func TestACarryRefusesASourceWithNoNegativeControl(t *testing.T) {
	t.Parallel()
	for _, control := range []string{"", " \t\n"} {
		t.Run(fmt.Sprintf("%q", control), func(t *testing.T) {
			t.Parallel()
			r := testserver.NewCarryRig(t, apitest.TwoChecks)
			id := r.CarrySourceResult(t, apitest.FormerA, "pass")
			apitest.SeedExec(t, r.Database, "the historical source pass's control",
				`update check_results set negative_control = $1 where id = $2`, control, id)
			r.WriteHead(t, apitest.MarksOwnRepo, 70, apitest.CarryIssue, apitest.PushOf(apitest.FormerA, apitest.FormerB, 10))
			for _, path := range []string{carryWritePath, "/api/v2/issues/" + apitest.CarryIssue + "/result-carries"} {
				for _, suffix := range []string{"", "/dry-run"} {
					res := apitest.BearerRequest(t, r.Handler, http.MethodPost, path+suffix, carryBody(apitest.FormerA, apitest.FormerB))
					requireCarryRefusal(t, res, http.StatusBadRequest, "NEGATIVE_CONTROL_REQUIRED", "k1", "negative_control")
					r.RequireNoCarryWrite(t)
				}
			}
		})
	}
}

func TestACarryIsTakenBetweenAnyHeadsOfOneLinkedOrParentPullRequest(t *testing.T) {
	t.Parallel()
	const parentRepo = "acme-upstream/widgets"
	for _, row := range []struct {
		name, repo, issue, readVia, commitRepo string
		ownHeldBoth                            bool
	}{
		{name: "a linked pull request", repo: marksLinkedRepo, commitRepo: marksLinkedRepo},
		{name: "a linked pull request whose repository sorts before the issue's own, which learned both later",
			repo: marksLinkedRepo, commitRepo: marksLinkedRepo, ownHeldBoth: true},
		{name: "a parent's pull request read through the issue's repository", repo: parentRepo, issue: apitest.CarryIssue, readVia: apitest.MarksOwnRepo},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := testserver.NewCarryRig(t, apitest.TwoChecks)
			r.Head(t, row.repo, 80, apitest.FormerC, "open", row.issue)
			if row.readVia == "" {
				r.Link(t, apitest.CarryIssue, "https://github.com/"+row.repo+"/pull/80")
			} else {
				r.Exec(t, `update pull_request_heads set read_via = $1 where repo = $2 and number = 80`, row.readVia, row.repo)
			}
			r.FormerHead(t, row.repo, 80, apitest.FormerA)
			r.FormerHead(t, row.repo, 80, apitest.FormerB)
			if row.ownHeldBoth {
				r.WriteHead(t, apitest.MarksOwnRepo, 70, apitest.CarryIssue, apitest.PushOf(apitest.FormerA, apitest.FormerB, 10))
				r.WriteHead(t, apitest.MarksOwnRepo, 70, apitest.CarryIssue, apitest.PushOf(apitest.FormerB, apitest.FormerC, 20))
			}
			r.CarrySourceResult(t, apitest.FormerA, "pass")
			for _, to := range []struct{ name, commit string }{{"the current head", apitest.FormerC}, {"another former head", apitest.FormerB}} {
				res := apitest.BearerRequest(t, r.Handler, http.MethodPost, carryWritePath, carryBody(apitest.FormerA, to.commit))
				if res.Code != http.StatusCreated {
					t.Fatalf("carry from a former head to %s = HTTP %d %s, want 201", to.name, res.Code, res.Body)
				}
				repo := apitest.StoredCommitRepo(t, r.Database, apitest.DecodeBody[apitest.RecordedResult](t, res).Result)
				if core.DerefForTest(repo) != row.commitRepo {
					t.Errorf("carry from a former head to %s stored commit_repo %q, want %q", to.name, core.DerefForTest(repo), row.commitRepo)
				}
			}
		})
	}
}

func TestACarryFromAnotherPullRequestIsRefused(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"another pull request", "no pull request", "closed without a merge", "merged before heads were kept", "the parent's head and the fork's former head"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := testserver.NewCarryRig(t, apitest.TwoChecks)
			source := apitest.FormerC
			if name == "another pull request" {
				r.WriteHead(t, apitest.MarksOwnRepo, 71, apitest.CarryIssue, apitest.PrEventOf("opened", source, 0))
			}
			r.CarrySourceResult(t, source, "pass")
			r.WriteHead(t, apitest.MarksOwnRepo, 70, apitest.CarryIssue, apitest.PushOf(apitest.FormerA, apitest.FormerB, 10))
			if name == "closed without a merge" {
				source = apitest.FormerA
				r.CarrySourceResult(t, source, "pass")
				r.WriteHead(t, apitest.MarksOwnRepo, 70, apitest.CarryIssue, apitest.PrEventOf("closed", apitest.FormerB, 20))
			}
			if name == "the parent's head and the fork's former head" {
				source = apitest.FormerA
				r.CarrySourceResult(t, source, "pass")
				r.WriteHead(t, apitest.MarksOwnRepo, 70, apitest.CarryIssue, apitest.PushOf(apitest.FormerC, apitest.FormerD, 20))
				const parentRepo = "acme-upstream/widgets"
				r.Head(t, parentRepo, 70, apitest.FormerB, "open", apitest.CarryIssue)
				r.Exec(t, `update pull_request_heads set read_via = $1 where repo = $2 and number = 70`, apitest.MarksOwnRepo, parentRepo)
				r.FormerHead(t, parentRepo, 70, apitest.FormerE)
			}
			if name == "merged before heads were kept" {
				source = apitest.FormerA
				r.CarrySourceResult(t, source, "pass")
				r.WriteHead(t, apitest.MarksOwnRepo, 70, apitest.CarryIssue, apitest.PrEventOf("merged", apitest.FormerB, 20))
				if _, err := r.Database.Pool.Exec(context.Background(), `delete from pull_request_former_heads where repo = $1 and number = 70`, apitest.MarksOwnRepo); err != nil {
					t.Fatal(err)
				}
			}
			res := apitest.BearerRequest(t, r.Handler, http.MethodPost, carryWritePath, carryBody(source, apitest.FormerB))
			requireCarryRefusal(t, res, http.StatusConflict, "CARRY_SOURCE_NOT_IN_PULL_REQUEST", source, apitest.FormerB)
			r.RequireNoCarryWrite(t)
		})
	}
}

func TestACarryFromACommitWithoutAPassIsRefused(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, state string }{{"fail", "fail"}, {"retracted", "no_result"}, {"conflict", "pass_and_fail"}, {"older revision", "no_result"}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := testserver.NewCarryRig(t, apitest.TwoChecks)
			switch row.name {
			case "fail":
				r.CarrySourceResult(t, apitest.FormerA, "fail")
			case "retracted":
				id := r.CarrySourceResult(t, apitest.FormerA, "pass")
				if res := apitest.RetractAsSession(t, r.Handler, id, apitest.CarrySession, "Read the wrong run."); res.Code != http.StatusCreated {
					t.Fatalf("retract source: HTTP %d %s", res.Code, res.Body)
				}
			case "conflict":
				r.CarrySourceResult(t, apitest.FormerA, "pass")
				r.CarrySourceResult(t, apitest.FormerA, "fail")
			case "older revision":
				r.CarrySourceResult(t, apitest.FormerA, "pass")
				apitest.UploadDocument(t, r.Handler, "/api/v1/issues/"+apitest.CarryIssue, "verification.md", apitest.SiblingChecksReworded)
			}
			r.WriteHead(t, apitest.MarksOwnRepo, 70, apitest.CarryIssue, apitest.PushOf(apitest.FormerA, apitest.FormerB, 10))
			res := apitest.BearerRequest(t, r.Handler, http.MethodPost, carryWritePath, carryBody(apitest.FormerA, apitest.FormerB))
			requireCarryRefusal(t, res, http.StatusConflict, "CARRY_SOURCE_HAS_NO_PASS", apitest.FormerA, row.state)
			r.RequireNoCarryWrite(t)
		})
	}
}

func TestACIOrLiveCheckCannotBeCarried(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, attributes, code string }{
		{"CI job", apitest.CiCheckKept, "CHECK_PROVED_BY_CI"},
		{"production", `when="after_merge" subject="production"`, "CHECK_CANNOT_BE_CARRIED"},
		{"graph", `when="after_merge" subject="graph"`, "CHECK_CANNOT_BE_CARRIED"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := testserver.NewCarryRig(t, ":::check{#k1 "+row.attributes+"}\nThe check passes.\n:::\n")
			if row.name == "CI job" {
				testserver.AwaitSettledDocuments(t, r.Database)
				check := apitest.ReadResults(t, r.Handler, apitest.CarryIssue).Checks[0]
				apitest.SeedExec(t, r.Database, "the CI source pass", `
					insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id,
						check_version, check_sha256, role, commit_sha, verdict, actor, negative_control)
					values ($1, $1, $2, 'k1', $3, $4, 'ci', $5, 'pass', '{"kind":"user","id":"alice"}', 'The broken build failed.')
				`, apitest.CarryIssue, check.ArtifactID, check.Version, check.SHA256, apitest.FormerA)
			} else {
				r.CarrySourceResult(t, apitest.FormerA, "pass")
			}
			r.WriteHead(t, apitest.MarksOwnRepo, 70, apitest.CarryIssue, apitest.PushOf(apitest.FormerA, apitest.FormerB, 10))
			res := apitest.BearerRequest(t, r.Handler, http.MethodPost, carryWritePath, carryBody(apitest.FormerA, apitest.FormerB))
			requireCarryRefusal(t, res, http.StatusConflict, row.code, "k1")
			r.RequireNoCarryWrite(t)
		})
	}
}

func TestACarryTakesOneLineOfReasonAndNothingToCopy(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, field string
		value       any
	}{
		{"empty reason", "reason", " "}, {"two lines", "reason", "first\nsecond"}, {"too long", "reason", strings.Repeat("é", 301)},
		{"caller run", "run", "go test"}, {"caller surface", "surface", "cli"}, {"caller reading", "observed", "ok"}, {"caller control", "negative_control", "control"},
		{"explicit verdict", "verdict", "pass"}, {"same commit", "carried_from", apitest.FormerB},
		{"caller counter", "failed", 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := testserver.NewCarryRig(t, apitest.TwoChecks)
			body := carryBody(apitest.FormerA, apitest.FormerB)
			body[row.field] = row.value
			for _, path := range []string{carryWritePath, "/api/v2/issues/" + apitest.CarryIssue + "/result-carries"} {
				for _, suffix := range []string{"", "/dry-run"} {
					res := apitest.BearerRequest(t, r.Handler, http.MethodPost, path+suffix, body)
					requireCarryRefusal(t, res, http.StatusBadRequest, "RESULT_INPUT", row.field)
				}
			}
		})
	}
}

func TestACarryAfterTheMergeIsTaken(t *testing.T) {
	t.Parallel()
	r := testserver.NewCarryRig(t, apitest.TwoChecks)
	r.CarrySourceResult(t, apitest.FormerA, "pass")
	r.WriteHead(t, apitest.MarksOwnRepo, 70, apitest.CarryIssue, apitest.PushOf(apitest.FormerA, apitest.FormerB, 10))
	r.WriteHead(t, apitest.MarksOwnRepo, 70, apitest.CarryIssue, apitest.PrEventOf("merged", apitest.FormerB, 20))
	res := apitest.BearerRequest(t, r.Handler, http.MethodPost, carryWritePath, carryBody(apitest.FormerA, apitest.FormerB))
	if res.Code != http.StatusCreated {
		t.Fatalf("carry to merged head = HTTP %d %s, want 201", res.Code, res.Body)
	}
	id := apitest.DecodeBody[apitest.RecordedResult](t, res).Result.ID
	requireCarryAt(t, r.Handler, apitest.FormerB, id)
	check := apitest.CheckOf(t, apitest.ReadResults(t, r.Handler, apitest.CarryIssue), "k1")
	stands := check.PassStands
	if stands.Answer != "yes" || len(stands.Subjects) != 1 {
		t.Fatalf("carry %s does not stand in the results read after the merge: %+v", id, stands)
	}
	subject := stands.Subjects[0]
	if !subject.Basis.Merged || subject.Basis.Commit != apitest.FormerB || subject.Answer != "yes" || len(subject.Results) != 1 || subject.Results[0] != id {
		t.Fatalf("carry %s does not stand at the merged head %s: %+v", id, apitest.FormerB, subject)
	}
}

func TestALookalikeObservedTextIsNoCarry(t *testing.T) {
	t.Parallel()
	r := testserver.NewCarryRig(t, apitest.TwoChecks)
	id := apitest.RecordResultAsSession(t, r.Handler, apitest.CarryIssue, apitest.CarrySession, apitest.ResultBody("k1", "pass", apitest.FormerA, map[string]any{
		"observed": "carried from " + apitest.FormerC + ": still good",
	})).ID
	var columnPresent bool
	var carriedFrom *string
	err := r.Database.Pool.QueryRow(context.Background(), `
		select to_jsonb(r) ? 'carried_from', to_jsonb(r)->>'carried_from' from check_results r where id = $1
	`, id).Scan(&columnPresent, &carriedFrom)
	if err != nil || !columnPresent || carriedFrom != nil {
		t.Fatalf("ordinary result provenance column: present=%v carried_from=%v error=%v, want a stored NULL", columnPresent, carriedFrom, err)
	}
	res := apitest.BearerRequest(t, r.Handler, http.MethodGet, carryPath, nil)
	var read struct {
		Checks []struct{ Results []map[string]json.RawMessage }
	}
	if res.Code != http.StatusOK || json.Unmarshal(res.Body.Bytes(), &read) != nil || len(read.Checks) == 0 || len(read.Checks[0].Results) != 1 || read.Checks[0].Results[0]["carried_from"] != nil {
		t.Fatalf("ordinary observed text is not carry provenance: %s", res.Body)
	}
	for _, path := range []string{carryPath, "/api/v2/issues/" + apitest.CarryIssue + "/results"} {
		body := apitest.ResultBody("k1", "pass", apitest.FormerB, map[string]any{
			"actor":        map[string]string{"kind": "session", "id": apitest.CarrySession},
			"carried_from": apitest.FormerA,
		})
		recorded := apitest.BearerRequest(t, r.Handler, http.MethodPost, path, body)
		if recorded.Code != http.StatusCreated || strings.Contains(recorded.Body.String(), `"carried_from"`) {
			t.Fatalf("fresh result naming carried_from at %s = HTTP %d %s, want a fresh result with no carry provenance", path, recorded.Code, recorded.Body)
		}
	}
	var forged int
	if err := r.Database.Pool.QueryRow(t.Context(), `select count(*) from check_results where carried_from is not null`).Scan(&forged); err != nil || forged != 0 {
		t.Fatalf("ordinary result writes stored %d carries: %v", forged, err)
	}
}

func TestACarryOfAPinnedCheckWhoseIndexIsOwedIsRefused(t *testing.T) {
	t.Parallel()
	const blockBound = 20
	clock := newResultRetryClock()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: clock, DeferBlockIndexBlocks: blockBound})
	issue := apitest.CreateInteractionIssue(t, handler, "RESC", "Carry of a check whose index is owed", "A spec\n")
	owner := "/api/v1/issues/" + issue.Key
	document := apitest.UploadDocument(t, handler, owner, "verification.md", apitest.SiblingChecks).Artifact.ID
	apitest.UploadDocument(t, handler, owner, "verification.md", apitest.SiblingChecksReworded+"\n"+strings.Repeat("- A list item.\n", blockBound))
	if indexed := apitest.BlockIndexVersion(t, database, document); indexed != nil {
		t.Fatalf("block index stands at v%d, want it owed", *indexed)
	}
	body := map[string]any{
		"check":  "dispatch://" + issue.Key + "/artifact/verification-md#b-k1@v2",
		"commit": apitest.FormerB, "carried_from": apitest.FormerA, "reason": apitest.CarryReason,
	}
	for _, path := range []string{owner + "/result-carries/dry-run", owner + "/result-carries"} {
		request := apitest.NewDispatchRequest(t, http.MethodPost, path, body, "alice").
			WithContext(context.WithValue(t.Context(), heldCheckReadKey{}, true))
		done := apitest.StartResultRequest(handler, request)
		clock.Set(clock.awaitWait(t, done))
		requireCarryRefusal(t, testwait.Receive(t, "the carry of a check whose index is owed", done),
			http.StatusConflict, "BLOCK_INDEX_OWED")
	}
	_, rendered := testserver.ReadOpenAPI(t, core.ApiV2ForTest)
	for _, pattern := range []string{"/api/v2/issues/{key}/result-carries", "/api/v2/issues/{key}/result-carries/dry-run"} {
		if _, listed := rendered.Paths[pattern]["post"].RefusalCodes["BLOCK_INDEX_OWED"]; !listed {
			t.Errorf("POST %s answers 409 BLOCK_INDEX_OWED, which its x-refusal-codes does not list", pattern)
		}
	}
}

func newCarryProtectionRig(t *testing.T) (*testserver.PrivateProjectRig, string, string, string, string) {
	t.Helper()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "full", "")
	checkIssue := rig.Issue(t, apitest.BrokerTestProject, "Owns the shared check", nil)
	sourceIssue := rig.Issue(t, apitest.PrivateTestProject, "Records the source pass", map[string]any{"parent": checkIssue})
	targetIssue := rig.Issue(t, apitest.BrokerTestProject, "Records the carried pass", map[string]any{"parent": checkIssue})
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+checkIssue, "verification.md", apitest.TwoChecks)
	testserver.SetDefaultRepository(t, rig.Handler, apitest.BrokerTestProject, apitest.MarksOwnRepo)
	apitest.StoreHead(t, rig.Database, apitest.MarksOwnRepo, 70, apitest.FormerB, "open", checkIssue, time.Now())
	apitest.SeedExec(t, rig.Database, "the source heads of the shared check", `
		insert into pull_request_former_heads (repo, number, head_sha, event_at)
		values ($1, 70, $2, now()), ($1, 70, $3, now())
	`, apitest.MarksOwnRepo, apitest.FormerA, apitest.FormerC)
	source := recordCarryProtectionResult(t, rig, checkIssue, sourceIssue, "pass", apitest.FormerA)
	return rig, checkIssue, sourceIssue, targetIssue, source
}

func recordCarryProtectionResult(t *testing.T, rig *testserver.PrivateProjectRig, checkIssue, issue, verdict, commit string) string {
	t.Helper()
	response := rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/results",
		apitest.ResultBody("dispatch://"+checkIssue+"/artifact/verification-md#b-k1", verdict, commit, map[string]any{"role": ""}))
	apitest.RequireTaken(t, "record a "+verdict+" on "+issue, response, http.StatusCreated)
	return apitest.DecodeBody[apitest.RecordedResult](t, response).Result.ID
}

func carryProtectionBody(checkIssue, from string) map[string]any {
	return map[string]any{
		"check":  "dispatch://" + checkIssue + "/artifact/verification-md#b-k1",
		"commit": apitest.FormerB, "carried_from": from, "reason": apitest.CarryReason,
	}
}

func TestACarryCannotCopyAHiddenSourceResult(t *testing.T) {
	t.Parallel()
	rig, checkIssue, _, targetIssue, _ := newCarryProtectionRig(t)
	carry := func(path, from string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.DispatchRequest(t, rig.Handler, http.MethodPost, path, carryProtectionBody(checkIssue, from), "bob")
	}
	written := "/api/v2/issues/" + targetIssue + "/result-carries"
	apitest.RequireTaken(t, "preview the carry while every project is public", carry(written+"/dry-run", apitest.FormerA), http.StatusOK)
	rig.MakePrivate(t)
	for _, version := range []string{"v1", "v2"} {
		for _, suffix := range []string{"", "/dry-run"} {
			path := "/api/" + version + "/issues/" + targetIssue + "/result-carries" + suffix
			hidden, absent := carry(path, apitest.FormerA), carry(path, apitest.FormerC)
			requireCarryRefusal(t, absent, http.StatusConflict, "CARRY_SOURCE_HAS_NO_PASS", apitest.FormerC)
			if want := strings.ReplaceAll(absent.Body.String(), apitest.FormerC, apitest.FormerA); hidden.Code != absent.Code || hidden.Body.String() != want {
				t.Errorf("POST %s from a hidden pass = %d %s, want the answer of a commit with no result: %d %s", path, hidden.Code, hidden.Body, absent.Code, want)
			}
		}
	}
	var count int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from check_results where issue_key = $1`, targetIssue).Scan(&count); err != nil || count != 0 {
		t.Fatalf("refused carries stored %d destination results: %v", count, err)
	}
	apitest.RequireTaken(t, "copy the same source with access to its recording project",
		rig.AsPerson(t, http.MethodPost, written, carryProtectionBody(checkIssue, apitest.FormerA)), http.StatusCreated)
}

func TestAHiddenFailRefusesACarryToEverybody(t *testing.T) {
	t.Parallel()
	rig, checkIssue, sourceIssue, targetIssue, _ := newCarryProtectionRig(t)
	recordCarryProtectionResult(t, rig, checkIssue, targetIssue, "pass", apitest.FormerC)
	hidden := recordCarryProtectionResult(t, rig, checkIssue, sourceIssue, "fail", apitest.FormerC)
	carry := func(path, login string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.DispatchRequest(t, rig.Handler, http.MethodPost, path, carryProtectionBody(checkIssue, apitest.FormerC), login)
	}
	for _, private := range []bool{false, true} {
		if private {
			rig.MakePrivate(t)
		}
		for _, version := range []string{"v1", "v2"} {
			for _, suffix := range []string{"/dry-run", ""} {
				path := "/api/" + version + "/issues/" + targetIssue + "/result-carries" + suffix
				member, outsider := carry(path, apitest.BrokerTestPerson), carry(path, "bob")
				requireCarryRefusal(t, member, http.StatusConflict, "CARRY_SOURCE_HAS_NO_PASS", apitest.FormerC, "pass_and_fail")
				if outsider.Code != member.Code || outsider.Body.String() != member.Body.String() {
					t.Errorf("private=%t: POST %s as an outsider = %d %s, and as a member = %d %s, want one answer",
						private, path, outsider.Code, outsider.Body, member.Code, member.Body)
				}
				for _, name := range []string{hidden, sourceIssue} {
					if strings.Contains(outsider.Body.String(), name) {
						t.Errorf("private=%t: the refusal of POST %s names %s: %s", private, path, name, outsider.Body)
					}
				}
			}
		}
	}
	apitest.RequireTaken(t, "retract the hidden fail", rig.AsPerson(t, http.MethodPost, "/api/v1/results/"+hidden+"/retract",
		map[string]any{"reason": "The run read the wrong commit."}), http.StatusCreated)
	apitest.RequireTaken(t, "carry the visible pass once no fail stands beside it",
		carry("/api/v2/issues/"+targetIssue+"/result-carries", "bob"), http.StatusCreated)
}

func TestACarriedPassKeepsItsSourcesProject(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig, checkIssue, _, targetIssue, sourceID := newCarryProtectionRig(t)
			path := "/api/" + version + "/issues/" + targetIssue + "/result-carries"
			preview := rig.AsPerson(t, http.MethodPost, path+"/dry-run", carryProtectionBody(checkIssue, apitest.FormerA))
			apitest.RequireTaken(t, "preview the cross-project carry", preview, http.StatusOK)
			var count int
			if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from check_results where issue_key = $1`, targetIssue).Scan(&count); err != nil || count != 0 {
				t.Fatalf("carry preview stored %d results: %v", count, err)
			}
			written := rig.AsPerson(t, http.MethodPost, path, carryProtectionBody(checkIssue, apitest.FormerA))
			apitest.RequireTaken(t, "record the cross-project carry", written, http.StatusCreated)
			carryID := apitest.DecodeBody[apitest.RecordedResult](t, written).Result.ID
			request := storetest.Request(t, rig.Database)
			before := store.WithViewer(t.Context(), store.Viewer{Person: "bob", Sees: []string{apitest.BrokerTestProject, apitest.PrivateTestProject}, Open: true})
			if err := request.Pool.QueryRow(before, `select count(*) from check_results where id = $1`, carryID).Scan(&count); err != nil || count != 1 {
				t.Fatalf("authorized carried result = %d: %v", count, err)
			}
			rig.MakePrivate(t)
			after := store.WithViewer(t.Context(), store.Viewer{Person: "bob", Sees: []string{apitest.BrokerTestProject}, Open: true})
			var sourceCount int
			if err := request.Pool.QueryRow(after, `
				select (select count(*) from check_results where id = $1),
				       (select count(*) from check_results where id = $2)
			`, sourceID, carryID).Scan(&sourceCount, &count); err != nil || sourceCount != 0 || count != 0 {
				t.Fatalf("once the source's project is private: source=%d carry=%d error=%v, want neither", sourceCount, count, err)
			}
			readPath := "/api/v1/issues/" + checkIssue + "/results?at=" + apitest.FormerB
			if version == "v2" {
				readPath = "/api/v2/issues/" + checkIssue + "/checks?at=" + apitest.FormerB
			}
			for login, want := range map[string]bool{"bob": false, apitest.BrokerTestPerson: true} {
				response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, readPath, nil, login)
				apitest.RequireTaken(t, "read the results as "+login, response, http.StatusOK)
				if shown := strings.Contains(response.Body.String(), carryID); shown != want {
					t.Errorf("the results that %s reads hold the carried pass: %t, want %t: %s", login, shown, want, response.Body)
				}
			}
		})
	}
}
