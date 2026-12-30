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

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/testwait"
)

const carryIssue = "ACME-1"
const carrySession = "ses-carry-tester"
const carryReason = "merge of main only"
const carryPath = "/api/v1/issues/" + carryIssue + "/results"
const carryWritePath = "/api/v1/issues/" + carryIssue + "/result-carries"

func newCarryRig(t *testing.T, verification string) *marksRig {
	t.Helper()
	handler, database, _, _ := testserver.NewStepTestServer(t, testserver.TestServerOptions{})
	r := seedMarksRig(t, handler, database, 1)
	apitest.UploadDocument(t, r.handler, "/api/v1/issues/"+carryIssue, "verification.md", verification)
	testserver.HoldRole(t, handler, carryIssue, "tester", carrySession)
	r.writeHead(t, marksOwnRepo, 70, carryIssue, prEventOf("opened", apitest.FormerA, 0))
	return r
}

func carryBody(from, to string) map[string]any {
	return map[string]any{
		"actor": map[string]string{"kind": "session", "id": carrySession},
		"check": "k1", "commit": to, "carried_from": from, "reason": carryReason,
	}
}

func (r *marksRig) carrySourceResult(t *testing.T, commit, verdict string) string {
	t.Helper()
	return apitest.RecordResultAsSession(t, r.handler, carryIssue, carrySession, apitest.ResultBody("k1", verdict, commit, map[string]any{
		"run": "bun test source.test.ts", "surface": "api", "negative_control": "Removed the guard and the run failed.",
	})).ID
}

func (r *marksRig) requireNoCarryWrite(t *testing.T) {
	t.Helper()
	var rows, events int
	err := r.database.Pool.QueryRow(context.Background(), `
		select (select count(*) from check_results where commit_sha = $1),
		       (select count(*) from events where issue_key = $2 and type = 'result.recorded' and payload->>'commit_sha' = $1)
	`, apitest.FormerB, carryIssue).Scan(&rows, &events)
	if err != nil || rows != 0 || events != 0 {
		t.Fatalf("carry left %d result rows and %d result events at the new head, want none (read error: %v)", rows, events, err)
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
	if !strings.Contains(read.Body.String(), `"carried_from":"`+apitest.FormerA+`"`) || !strings.Contains(read.Body.String(), "carried from "+apitest.FormerA+": "+carryReason) {
		t.Fatalf("results read does not show carry provenance: %s", read.Body)
	}
}

func TestACarriedPassIsStoredAsAPassAtTheNewCommit(t *testing.T) {
	t.Parallel()
	for _, path := range []string{carryWritePath, "/api/v2/issues/" + carryIssue + "/result-carries"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			r := newCarryRig(t, apitest.TwoChecks)
			apitest.RecordResultAsSession(t, r.handler, carryIssue, carrySession, apitest.ResultBody("k1", "pass", apitest.FormerA, map[string]any{
				"run": "go test older_copy.go", "surface": "cli",
			}))
			r.carrySourceResult(t, apitest.FormerA, "pass")
			r.writeHead(t, marksOwnRepo, 70, carryIssue, pushOf(apitest.FormerA, apitest.FormerB, 10))
			dry := apitest.BearerRequest(t, r.handler, http.MethodPost, path+"/dry-run", carryBody(apitest.FormerA, apitest.FormerB))
			if dry.Code != http.StatusOK {
				t.Fatalf("carry dry run = HTTP %d %s, want 200", dry.Code, dry.Body)
			}
			r.requireNoCarryWrite(t)
			res := apitest.BearerRequest(t, r.handler, http.MethodPost, path, carryBody(apitest.FormerA, apitest.FormerB))
			if res.Code != http.StatusCreated {
				t.Fatalf("carry = HTTP %d %s, want 201", res.Code, res.Body)
			}
			stored := apitest.DecodeBody[apitest.RecordedResult](t, res)
			got := stored.Result
			if got.Verdict != "pass" || got.CommitSHA != apitest.FormerB || got.Session != carrySession || got.Role != "tester" || got.Run != "bun test source.test.ts" || got.Surface != "api" || got.NegativeControl != "Removed the guard and the run failed." {
				t.Fatalf("stored carry has wrong provenance or evidence: %+v", got)
			}
			if !strings.Contains(res.Body.String(), `"carried_from":"`+apitest.FormerA+`"`) {
				t.Fatalf("carry response does not show its source: %s", res.Body)
			}
			if want := "carried from " + apitest.FormerA + ": " + carryReason; got.Observed != want {
				t.Fatalf("stored observed = %q, want %q", got.Observed, want)
			}
			if got := apitest.DecodeBody[struct{ Line string }](t, dry).Line; got != stored.Line || !strings.Contains(got, "carried from "+apitest.FormerA+": "+carryReason) {
				t.Fatalf("dry-run line %q does not match recorded carry line %q", got, stored.Line)
			}
			requireCarryAt(t, r.handler, apitest.FormerB, got.ID)
		})
	}
}

func TestACarryRefusesASourceWithNoNegativeControl(t *testing.T) {
	t.Parallel()
	for _, control := range []string{"", " \t\n"} {
		t.Run(fmt.Sprintf("%q", control), func(t *testing.T) {
			t.Parallel()
			r := newCarryRig(t, apitest.TwoChecks)
			id := r.carrySourceResult(t, apitest.FormerA, "pass")
			apitest.SeedExec(t, r.database, "the historical source pass's control",
				`update check_results set negative_control = $1 where id = $2`, control, id)
			r.writeHead(t, marksOwnRepo, 70, carryIssue, pushOf(apitest.FormerA, apitest.FormerB, 10))
			for _, path := range []string{carryWritePath, "/api/v2/issues/" + carryIssue + "/result-carries"} {
				for _, suffix := range []string{"", "/dry-run"} {
					res := apitest.BearerRequest(t, r.handler, http.MethodPost, path+suffix, carryBody(apitest.FormerA, apitest.FormerB))
					requireCarryRefusal(t, res, http.StatusBadRequest, "NEGATIVE_CONTROL_REQUIRED", "k1", "negative_control")
					r.requireNoCarryWrite(t)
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
		{name: "a parent's pull request read through the issue's repository", repo: parentRepo, issue: carryIssue, readVia: marksOwnRepo},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newCarryRig(t, apitest.TwoChecks)
			r.head(t, row.repo, 80, formerC, "open", row.issue)
			if row.readVia == "" {
				r.link(t, carryIssue, "https://github.com/"+row.repo+"/pull/80")
			} else {
				r.Exec(t, `update pull_request_heads set read_via = $1 where repo = $2 and number = 80`, row.readVia, row.repo)
			}
			r.formerHead(t, row.repo, 80, apitest.FormerA)
			r.formerHead(t, row.repo, 80, apitest.FormerB)
			if row.ownHeldBoth {
				r.writeHead(t, marksOwnRepo, 70, carryIssue, pushOf(apitest.FormerA, apitest.FormerB, 10))
				r.writeHead(t, marksOwnRepo, 70, carryIssue, pushOf(apitest.FormerB, formerC, 20))
			}
			r.carrySourceResult(t, apitest.FormerA, "pass")
			for _, to := range []struct{ name, commit string }{{"the current head", formerC}, {"another former head", apitest.FormerB}} {
				res := apitest.BearerRequest(t, r.handler, http.MethodPost, carryWritePath, carryBody(apitest.FormerA, to.commit))
				if res.Code != http.StatusCreated {
					t.Fatalf("carry from a former head to %s = HTTP %d %s, want 201", to.name, res.Code, res.Body)
				}
				repo := apitest.StoredCommitRepo(t, r.database, apitest.DecodeBody[apitest.RecordedResult](t, res).Result)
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
			r := newCarryRig(t, apitest.TwoChecks)
			source := formerC
			if name == "another pull request" {
				r.writeHead(t, marksOwnRepo, 71, carryIssue, prEventOf("opened", source, 0))
			}
			r.carrySourceResult(t, source, "pass")
			r.writeHead(t, marksOwnRepo, 70, carryIssue, pushOf(apitest.FormerA, apitest.FormerB, 10))
			if name == "closed without a merge" {
				source = apitest.FormerA
				r.carrySourceResult(t, source, "pass")
				r.writeHead(t, marksOwnRepo, 70, carryIssue, prEventOf("closed", apitest.FormerB, 20))
			}
			if name == "the parent's head and the fork's former head" {
				source = apitest.FormerA
				r.carrySourceResult(t, source, "pass")
				r.writeHead(t, marksOwnRepo, 70, carryIssue, pushOf(formerC, formerD, 20))
				const parentRepo = "acme-upstream/widgets"
				r.head(t, parentRepo, 70, apitest.FormerB, "open", carryIssue)
				r.Exec(t, `update pull_request_heads set read_via = $1 where repo = $2 and number = 70`, marksOwnRepo, parentRepo)
				r.formerHead(t, parentRepo, 70, formerE)
			}
			if name == "merged before heads were kept" {
				source = apitest.FormerA
				r.carrySourceResult(t, source, "pass")
				r.writeHead(t, marksOwnRepo, 70, carryIssue, prEventOf("merged", apitest.FormerB, 20))
				if _, err := r.database.Pool.Exec(context.Background(), `delete from pull_request_former_heads where repo = $1 and number = 70`, marksOwnRepo); err != nil {
					t.Fatal(err)
				}
			}
			res := apitest.BearerRequest(t, r.handler, http.MethodPost, carryWritePath, carryBody(source, apitest.FormerB))
			requireCarryRefusal(t, res, http.StatusConflict, "CARRY_SOURCE_NOT_IN_PULL_REQUEST", source, apitest.FormerB)
			r.requireNoCarryWrite(t)
		})
	}
}

func TestACarryFromACommitWithoutAPassIsRefused(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, state string }{{"fail", "fail"}, {"retracted", "no_result"}, {"conflict", "pass_and_fail"}, {"older revision", "no_result"}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newCarryRig(t, apitest.TwoChecks)
			switch row.name {
			case "fail":
				r.carrySourceResult(t, apitest.FormerA, "fail")
			case "retracted":
				id := r.carrySourceResult(t, apitest.FormerA, "pass")
				if res := apitest.RetractAsSession(t, r.handler, id, carrySession, "Read the wrong run."); res.Code != http.StatusCreated {
					t.Fatalf("retract source: HTTP %d %s", res.Code, res.Body)
				}
			case "conflict":
				r.carrySourceResult(t, apitest.FormerA, "pass")
				r.carrySourceResult(t, apitest.FormerA, "fail")
			case "older revision":
				r.carrySourceResult(t, apitest.FormerA, "pass")
				apitest.UploadDocument(t, r.handler, "/api/v1/issues/"+carryIssue, "verification.md", siblingChecksReworded)
			}
			r.writeHead(t, marksOwnRepo, 70, carryIssue, pushOf(apitest.FormerA, apitest.FormerB, 10))
			res := apitest.BearerRequest(t, r.handler, http.MethodPost, carryWritePath, carryBody(apitest.FormerA, apitest.FormerB))
			requireCarryRefusal(t, res, http.StatusConflict, "CARRY_SOURCE_HAS_NO_PASS", apitest.FormerA, row.state)
			r.requireNoCarryWrite(t)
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
			r := newCarryRig(t, ":::check{#k1 "+row.attributes+"}\nThe check passes.\n:::\n")
			if row.name == "CI job" {
				testserver.AwaitSettledDocuments(t, r.database)
				check := apitest.ReadResults(t, r.handler, carryIssue).Checks[0]
				apitest.SeedExec(t, r.database, "the CI source pass", `
					insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id,
						check_version, check_sha256, role, commit_sha, verdict, actor, negative_control)
					values ($1, $1, $2, 'k1', $3, $4, 'ci', $5, 'pass', '{"kind":"user","id":"alice"}', 'The broken build failed.')
				`, carryIssue, check.ArtifactID, check.Version, check.SHA256, apitest.FormerA)
			} else {
				r.carrySourceResult(t, apitest.FormerA, "pass")
			}
			r.writeHead(t, marksOwnRepo, 70, carryIssue, pushOf(apitest.FormerA, apitest.FormerB, 10))
			res := apitest.BearerRequest(t, r.handler, http.MethodPost, carryWritePath, carryBody(apitest.FormerA, apitest.FormerB))
			requireCarryRefusal(t, res, http.StatusConflict, row.code, "k1")
			r.requireNoCarryWrite(t)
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
			r := newCarryRig(t, apitest.TwoChecks)
			body := carryBody(apitest.FormerA, apitest.FormerB)
			body[row.field] = row.value
			for _, path := range []string{carryWritePath, "/api/v2/issues/" + carryIssue + "/result-carries"} {
				for _, suffix := range []string{"", "/dry-run"} {
					res := apitest.BearerRequest(t, r.handler, http.MethodPost, path+suffix, body)
					requireCarryRefusal(t, res, http.StatusBadRequest, "RESULT_INPUT", row.field)
				}
			}
		})
	}
}

func TestACarryAfterTheMergeIsTaken(t *testing.T) {
	t.Parallel()
	r := newCarryRig(t, apitest.TwoChecks)
	r.carrySourceResult(t, apitest.FormerA, "pass")
	r.writeHead(t, marksOwnRepo, 70, carryIssue, pushOf(apitest.FormerA, apitest.FormerB, 10))
	r.writeHead(t, marksOwnRepo, 70, carryIssue, prEventOf("merged", apitest.FormerB, 20))
	res := apitest.BearerRequest(t, r.handler, http.MethodPost, carryWritePath, carryBody(apitest.FormerA, apitest.FormerB))
	if res.Code != http.StatusCreated {
		t.Fatalf("carry to merged head = HTTP %d %s, want 201", res.Code, res.Body)
	}
	id := apitest.DecodeBody[apitest.RecordedResult](t, res).Result.ID
	requireCarryAt(t, r.handler, apitest.FormerB, id)
	check := apitest.CheckOf(t, apitest.ReadResults(t, r.handler, carryIssue), "k1")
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
	r := newCarryRig(t, apitest.TwoChecks)
	id := apitest.RecordResultAsSession(t, r.handler, carryIssue, carrySession, apitest.ResultBody("k1", "pass", apitest.FormerA, map[string]any{
		"observed": "carried from " + formerC + ": still good",
	})).ID
	var columnPresent bool
	var carriedFrom *string
	err := r.database.Pool.QueryRow(context.Background(), `
		select to_jsonb(r) ? 'carried_from', to_jsonb(r)->>'carried_from' from check_results r where id = $1
	`, id).Scan(&columnPresent, &carriedFrom)
	if err != nil || !columnPresent || carriedFrom != nil {
		t.Fatalf("ordinary result provenance column: present=%v carried_from=%v error=%v, want a stored NULL", columnPresent, carriedFrom, err)
	}
	res := apitest.BearerRequest(t, r.handler, http.MethodGet, carryPath, nil)
	var read struct {
		Checks []struct{ Results []map[string]json.RawMessage }
	}
	if res.Code != http.StatusOK || json.Unmarshal(res.Body.Bytes(), &read) != nil || len(read.Checks) == 0 || len(read.Checks[0].Results) != 1 || read.Checks[0].Results[0]["carried_from"] != nil {
		t.Fatalf("ordinary observed text is not carry provenance: %s", res.Body)
	}
	for _, path := range []string{carryPath, "/api/v2/issues/" + carryIssue + "/results"} {
		body := apitest.ResultBody("k1", "pass", apitest.FormerB, map[string]any{
			"actor":        map[string]string{"kind": "session", "id": carrySession},
			"carried_from": apitest.FormerA,
		})
		recorded := apitest.BearerRequest(t, r.handler, http.MethodPost, path, body)
		if recorded.Code != http.StatusCreated || strings.Contains(recorded.Body.String(), `"carried_from"`) {
			t.Fatalf("fresh result naming carried_from at %s = HTTP %d %s, want a fresh result with no carry provenance", path, recorded.Code, recorded.Body)
		}
	}
	var forged int
	if err := r.database.Pool.QueryRow(t.Context(), `select count(*) from check_results where carried_from is not null`).Scan(&forged); err != nil || forged != 0 {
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
	document := apitest.UploadDocument(t, handler, owner, "verification.md", siblingChecks).Artifact.ID
	apitest.UploadDocument(t, handler, owner, "verification.md", siblingChecksReworded+"\n"+strings.Repeat("- A list item.\n", blockBound))
	if indexed := apitest.BlockIndexVersion(t, database, document); indexed != nil {
		t.Fatalf("block index stands at v%d, want it owed", *indexed)
	}
	body := map[string]any{
		"check":  "dispatch://" + issue.Key + "/artifact/verification-md#b-k1@v2",
		"commit": apitest.FormerB, "carried_from": apitest.FormerA, "reason": carryReason,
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
