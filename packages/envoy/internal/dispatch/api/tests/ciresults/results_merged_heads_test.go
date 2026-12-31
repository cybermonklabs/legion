//go:build testhooks

package ciresults_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/checkstest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type wirePassSubject struct {
	Basis struct {
		Kind        string `json:"kind"`
		Commit      string `json:"commit"`
		Branch      string `json:"branch"`
		PullRequest *int   `json:"pull_request"`
	} `json:"basis"`
	Answer string `json:"answer"`
	Reason string `json:"reason"`
}

type wirePassStands struct {
	Answer   string            `json:"answer"`
	Reason   string            `json:"reason"`
	Subjects []wirePassSubject `json:"subjects"`
}

func passStandsOnWire(t *testing.T, handler http.Handler, issue, blockID string) wirePassStands {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the results of %s: status=%d body=%s", issue, response.Code, response.Body.String())
	}
	var read struct {
		Checks []struct {
			BlockID    string          `json:"block_id"`
			PassStands json.RawMessage `json:"pass_stands"`
		} `json:"checks"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil {
		t.Fatal(err)
	}
	for _, check := range read.Checks {
		if check.BlockID == blockID {
			var stands wirePassStands
			if err := json.Unmarshal(check.PassStands, &stands); err != nil {
				t.Fatal(err)
			}
			return stands
		}
	}
	t.Fatalf("the read of %s holds no check %s", issue, blockID)
	return wirePassStands{}
}

func subjectAt(t *testing.T, stands wirePassStands, commit string) wirePassSubject {
	t.Helper()
	for _, subject := range stands.Subjects {
		if subject.Basis.Commit == commit {
			return subject
		}
	}
	t.Fatalf("pass_stands %+v names no subject at %s", stands, commit)
	return wirePassSubject{}
}

type jobResult struct {
	ID              string      `json:"id"`
	IssueKey        string      `json:"issue_key"`
	CheckIssueKey   string      `json:"check_issue_key"`
	CheckBlockID    string      `json:"check_block_id"`
	Role            string      `json:"role"`
	Run             string      `json:"run"`
	Surface         string      `json:"surface"`
	NegativeControl string      `json:"negative_control"`
	Branch          string      `json:"branch"`
	Session         string      `json:"session"`
	Actor           model.Actor `json:"actor"`
	CommitSHA       string      `json:"commit_sha"`
	Verdict         string      `json:"verdict"`
	Observed        string      `json:"observed"`
	CreatedAt       time.Time   `json:"created_at"`
}

func jobRecorded(t *testing.T, what string, response *httptest.ResponseRecorder) jobResult {
	t.Helper()
	if response.Code != http.StatusCreated {
		t.Fatalf("%s: status=%d body=%s, want 201", what, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[struct {
		Result jobResult `json:"result"`
	}](t, response).Result
}

func passStandsFrom(t *testing.T, check displaymodel.CheckBlock, what, answer string, roles ...string) {
	t.Helper()
	if check.PassStands.Answer != answer || !slices.Equal(check.PassStands.Roles, roles) {
		t.Fatalf("%s: %s answers pass_stands %+v, want %s from %v", what, check.BlockID, check.PassStands, answer, roles)
	}
}

func TestAMergedHeadStaysABasisWhileAPullRequestIsOpen(t *testing.T) {
	t.Parallel()
	rig := testserver.NewHeadRuleRig(t)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 69, checkstest.CiJobCommit, "merged", rig.Issue)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, ciJobHead, "open", rig.Issue)
	if recorded := testserver.RecordResult(t, rig.Handler, rig.Issue, apitest.ResultBody("k1", "pass", checkstest.CiJobCommit, map[string]any{"role": "tester"})); recorded.Code != http.StatusCreated {
		t.Fatalf("the tester's pass of k1: status=%d body=%s", recorded.Code, recorded.Body.String())
	}
	check := apitest.CheckOf(t, apitest.ReadResults(t, rig.Handler, rig.Issue), "k1")
	heads := map[int]string{}
	for _, basis := range check.ComparedWith {
		if basis.PullRequest != nil {
			heads[*basis.PullRequest] = basis.Commit
		}
	}
	if len(check.ComparedWith) != 2 || heads[69] != checkstest.CiJobCommit || heads[70] != ciJobHead {
		t.Fatalf("k1 compares with %+v, want the heads of #69 (%s) and #70 (%s)", check.ComparedWith, checkstest.CiJobCommit, ciJobHead)
	}
	if len(check.Results) != 1 || check.Results[0].CommitStands == nil || check.Results[0].CommitStands.Answer != model.CommitAtBasis {
		t.Fatalf("the tester's pass at the merged head reads %+v, want at_basis", check.Results)
	}
	stands := passStandsOnWire(t, rig.Handler, rig.Issue, "k1")
	if stands.Answer != model.PassStandsNo || len(stands.Subjects) != 1 || stands.Subjects[0].Basis.Commit != ciJobHead {
		t.Fatalf("k1 reads %+v, want no, with the open head %s its one subject", stands, ciJobHead)
	}
}

func TestTheNewestMergedHeadIsASubjectWhereNoPullRequestIsOpen(t *testing.T) {
	t.Parallel()
	rig := testserver.NewHeadRuleRig(t)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 69, checkstest.CiJobCommit, "merged", rig.Issue)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, ciJobHead, "merged", rig.Issue)
	older := jobRecorded(t, "the tester's pass of k1 at #69's head", testserver.RecordResult(t, rig.Handler, rig.Issue,
		apitest.ResultBody("k1", "pass", checkstest.CiJobCommit, map[string]any{"role": "tester"})))
	read := apitest.ReadResults(t, rig.Handler, rig.Issue)
	check := apitest.CheckOf(t, read, "k1")
	heads := map[int]string{}
	for _, basis := range check.ComparedWith {
		if basis.PullRequest != nil {
			heads[*basis.PullRequest] = basis.Commit
		}
	}
	if len(check.ComparedWith) != 2 || heads[69] != checkstest.CiJobCommit || heads[70] != ciJobHead {
		t.Fatalf("k1 compares with %+v, want the heads of #69 (%s) and #70 (%s)", check.ComparedWith, checkstest.CiJobCommit, ciJobHead)
	}
	apitest.StandsAt(t, read, "k1", older.ID, "the tester's pass at the older merged head", model.CommitAtBasis, false)
	stands := passStandsOnWire(t, rig.Handler, rig.Issue, "k1")
	if subject := subjectAt(t, stands, ciJobHead); stands.Answer != model.PassStandsNo || len(stands.Subjects) != 1 ||
		subject.Basis.PullRequest == nil || *subject.Basis.PullRequest != 70 || subject.Answer != model.PassStandsNo || subject.Reason != "no_result" {
		t.Fatalf("k1 reads %+v, want no, with #70's head %s its one subject and no result there", stands, ciJobHead)
	}

	jobRecorded(t, "the control: the tester's pass of k1 at #70's head", testserver.RecordResult(t, rig.Handler, rig.Issue,
		apitest.ResultBody("k1", "pass", ciJobHead, map[string]any{"role": "tester"})))
	stands = passStandsOnWire(t, rig.Handler, rig.Issue, "k1")
	if subject := subjectAt(t, stands, ciJobHead); stands.Answer != model.PassStandsYes || len(stands.Subjects) != 1 || subject.Answer != model.PassStandsYes {
		t.Fatalf("the control: with a pass at #70's head k1 reads %+v, want yes at its one subject", stands)
	}
	passStandsFrom(t, apitest.CheckOf(t, apitest.ReadResults(t, rig.Handler, rig.Issue), "k1"), "the control", model.PassStandsYes, "tester")
}
