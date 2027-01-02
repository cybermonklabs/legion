//go:build testhooks

package issues_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type belowChecksRig struct {
	t       *testing.T
	handler http.Handler
	sent    *storetest.SentStatements
}

func (r belowChecksRig) read(target, login string, trees bool) *httptest.ResponseRecorder {
	r.t.Helper()
	request := apitest.NewDispatchRequest(r.t, http.MethodGet, target, nil, login)
	if trees {
		request.Header.Set("Dispatch-Trees", "1")
	}
	response := httptest.NewRecorder()
	r.handler.ServeHTTP(response, request)
	apitest.RequireTaken(r.t, "GET "+target+" as "+login, response, http.StatusOK)
	return response
}

func (r belowChecksRig) statementsOf(target, login string) (string, int) {
	r.t.Helper()
	mark := r.sent.StatementCount()
	body := r.read(target, login, false).Body.String()
	count := 0
	for _, statement := range r.sent.StatementsSince(mark) {
		if strings.Contains(statement.SQL, "served_below") {
			count++
		}
	}
	return body, count
}

func (r belowChecksRig) child(project, title, parent string) string {
	r.t.Helper()
	return apitest.DecodeBody[model.Issue](r.t, apitest.DispatchRequest(r.t, r.handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": project, "title": title, "parent": parent, "force": true}, "alice")).Key
}

func (r belowChecksRig) standingRef(issue, block string) string {
	r.t.Helper()
	standing := apitest.DecodeBody[struct {
		Checks []struct {
			BlockID string `json:"block_id"`
			Ref     string `json:"ref"`
		} `json:"checks"`
	}](r.t, r.read("/api/v1/issues/"+issue+"/results?results=standing", "alice", false))
	for _, check := range standing.Checks {
		if check.BlockID == block {
			return check.Ref
		}
	}
	r.t.Fatalf("the standing read of %s holds no check %s: %+v", issue, block, standing.Checks)
	return ""
}

func servedCheck(id, words string, serves ...string) string {
	return ":::check{#" + id + ` serves="` + strings.Join(serves, " ") + `" surface="cli" run="go test ./..." when="after_merge"}` + "\n" +
		words + "\n:::\n"
}

func treeRequirement(t *testing.T, body []byte, block string) displaymodel.IssueTreeNode {
	t.Helper()
	var read displaymodel.IssueTreeRead
	if err := json.Unmarshal(body, &read); err != nil {
		t.Fatalf("decode the tree: %v", err)
	}
	for _, node := range read.Nodes {
		if node.Kind == "block" && node.Supertag == "requirement" && node.BlockID == block {
			return node
		}
	}
	t.Fatalf("the tree holds no requirement %s: %s", block, apitest.CutBody(string(body)))
	return displaymodel.IssueTreeNode{}
}

func coverageRequirement(t *testing.T, body []byte, block string) displaymodel.RequirementCoverage {
	t.Helper()
	var coverage displaymodel.IssueCoverage
	if err := json.Unmarshal(body, &coverage); err != nil {
		t.Fatalf("decode the coverage: %v", err)
	}
	return apitest.RequirementOf(t, coverage, block)
}

func belowAddresses(checks []displaymodel.IssueTreeServingCheck) []string {
	addresses := make([]string, len(checks))
	for index, check := range checks {
		addresses[index] = check.Address
	}
	return addresses
}

// A check block of the Verification document of an issue below, at any depth, whose serves names
// requirements of an issue's spec stands under each of them in the issue's tree read and coverage
// read, once under each, with the address the checks read gives it, in the order they were made.
// Coverage counts it once for each requirement. Each read asks for them in one statement.
// If this test fails because it is brittle, delete it.
func TestAVerificationCheckBelowStandsUnderEachStatementItServes(t *testing.T) {
	t.Parallel()
	sent := &storetest.SentStatements{}
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: storetest.SentStore(t, storetest.Open(t), sent)})
	rig := belowChecksRig{t: t, handler: handler, sent: sent}
	root := apitest.CreateInteractionIssue(t, handler, "BCHK", "Statements a child proves", apitest.TwoRequirements)
	first, second := "dispatch://"+root.Key+"/spec#b-r1", "dispatch://"+root.Key+"/spec#b-r2"
	child := rig.child("BCHK", "The child that proves both", root.Key)
	grandchild := rig.child("BCHK", "The grandchild that proves one", child)
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+child, "verification.md",
		servedCheck("k1", "The child's check proves **both** statements.", first, second))
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+grandchild, "verification.md",
		servedCheck("k2", "The grandchild's check proves the first.", first))
	below, deeper := rig.standingRef(child, "k1"), rig.standingRef(grandchild, "k2")

	treeBody, treeReads := rig.statementsOf("/api/v2/issues/"+root.Key+"/tree", "alice")
	coverageBody, coverageReads := rig.statementsOf("/api/v1/issues/"+root.Key+"/coverage", "alice")
	if treeReads != 1 || coverageReads != 1 {
		t.Errorf("the tree read asked for the checks below in %d statements and the coverage read in %d, want one each",
			treeReads, coverageReads)
	}
	for _, read := range []struct {
		name          string
		first, second []displaymodel.IssueTreeServingCheck
	}{
		{"the tree", treeRequirement(t, []byte(treeBody), "r1").DescendantChecks, treeRequirement(t, []byte(treeBody), "r2").DescendantChecks},
		{"the coverage", coverageRequirement(t, []byte(coverageBody), "r1").DescendantChecks, coverageRequirement(t, []byte(coverageBody), "r2").DescendantChecks},
	} {
		if got, want := belowAddresses(read.first), []string{below, deeper}; !slices.Equal(got, want) {
			t.Errorf("%s: r1 is served by %v, want %v in the order they were made", read.name, got, want)
		}
		if got, want := belowAddresses(read.second), []string{below}; !slices.Equal(got, want) {
			t.Errorf("%s: r2 is served by %v, want %v", read.name, got, want)
		}
		if len(read.first) == 0 {
			continue
		}
		item := read.first[0]
		if item.Issue != child || item.Parent != "dispatch://"+child || item.Text != "The child's check proves **both** statements." ||
			item.State != graphstore.StateLive || item.MadeAt == nil || len(item.Author) != 1 ||
			item.Attributes["when"] != "after_merge" || item.Attributes["surface"] != "cli" || item.Attributes["run"] != "go test ./..." {
			t.Errorf("%s: the child's check reads %+v, want its issue, words, state, time, author and check fields", read.name, item)
		}
		if !slices.Equal(item.Serves, []string{first, second}) {
			t.Errorf("%s: the child's check serves %v, want %v", read.name, item.Serves, []string{first, second})
		}
		encoded, _ := json.Marshal(item)
		t.Logf("%s: %s", read.name, encoded)
	}
	covered := coverageRequirement(t, []byte(coverageBody), "r1")
	if other := coverageRequirement(t, []byte(coverageBody), "r2"); covered.Checks != 2 || other.Checks != 1 {
		t.Errorf("coverage counts %d checks for r1 and %d for r2, want 2 and 1", covered.Checks, other.Checks)
	}
	treed := rig.read("/api/v2/issues/"+root.Key+"/tree", "alice", true).Body.Bytes()
	covering := rig.read("/api/v1/issues/"+root.Key+"/coverage", "alice", true).Body.Bytes()
	for name, checks := range map[string][]displaymodel.IssueTreeServingCheck{
		"the tree":     treeRequirement(t, treed, "r1").DescendantChecks,
		"the coverage": coverageRequirement(t, covering, "r1").DescendantChecks,
	} {
		if len(checks) != 2 || len(checks[0].TextTree) == 0 || len(checks[1].TextTree) == 0 {
			t.Errorf("%s under Dispatch-Trees: 1 draws r1's checks below as %+v, want two, each with its words' tree", name, checks)
		}
	}
}

// A reader who may not see an issue below reads nothing of its checks: the tree and coverage reads
// answer the bytes they answered before the check was written. An issue with no check below that
// serves its spec reads as it did before its child wrote a check of the child's own statement.
// If this test fails because it is brittle, delete it.
func TestAVerificationCheckBelowTheReaderMayNotSeeLeavesTheReadsAsTheyWere(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	rig := belowChecksRig{t: t, handler: handler}
	root := apitest.CreateInteractionIssue(t, handler, "BHID", "Statements a hidden child proves", apitest.TwoRequirements)
	first := "dispatch://" + root.Key + "/spec#b-r1"
	child := rig.child("BHID", "A child everyone reads", root.Key)
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+child, "verification.md",
		servedCheck("k1", "The public check.", first))
	private := apitest.CreateInteractionIssue(t, handler, "BPRV", "A child of alice's own project", "Its spec.\n")
	apitest.ChangeIssue(t, handler, private.Key, map[string]any{"parent": root.Key}, "alice")
	apitest.SeedExec(t, database, "make the child's project alice's own",
		`update projects set owner = 'alice', visibility = 'private' where key = 'BPRV'`)
	alone := apitest.CreateInteractionIssue(t, handler, "BALN", "Quarterly budget reconciliation", apitest.TwoRequirements)
	own := apitest.CreateInteractionIssue(t, handler, "BOWN", "A child with a spec of its own", apitest.TwoRequirements)
	apitest.ChangeIssue(t, handler, own.Key, map[string]any{"parent": alone.Key}, "alice")

	targets := []string{"/api/v2/issues/" + root.Key + "/tree", "/api/v1/issues/" + root.Key + "/coverage"}
	lone := []string{"/api/v2/issues/" + alone.Key + "/tree", "/api/v1/issues/" + alone.Key + "/coverage"}
	before := map[string]string{}
	for _, target := range append(slices.Clone(targets), lone...) {
		before[target] = rig.read(target, "bob", false).Body.String()
		before[target+" trees"] = rig.read(target, "alice", true).Body.String()
	}
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+private.Key, "verification.md",
		servedCheck("k9", "The **private** check.", first))
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+own.Key, "verification.md",
		servedCheck("k3", "A check of the child's own statement.", "dispatch://"+own.Key+"/spec#b-r1"))

	for _, target := range targets {
		body := rig.read(target, "bob", false).Body.String()
		if body != before[target] {
			t.Errorf("bob's read of %s changed once a check he may not see was written:\nbefore %s\nafter  %s",
				target, apitest.CutBody(before[target]), apitest.CutBody(body))
		}
		for _, word := range []string{"The **private** check.", private.Key, "BPRV"} {
			if strings.Contains(body, word) {
				t.Errorf("bob's read of %s holds %q", target, word)
			}
		}
		if !strings.Contains(body, "The public check.") {
			t.Errorf("bob's read of %s holds no public check below: %s", target, apitest.CutBody(body))
		}
		if alice := rig.read(target, "alice", false).Body.String(); !strings.Contains(alice, "The **private** check.") {
			t.Errorf("alice's read of %s holds no check of her own project's issue below: %s", target, apitest.CutBody(alice))
		}
	}
	for _, target := range lone {
		for _, reader := range []struct{ key, login string }{{target, "bob"}, {target + " trees", "alice"}} {
			body := rig.read(target, reader.login, reader.key != target).Body.String()
			if body != before[reader.key] || strings.Contains(body, "served_by_descendants") {
				t.Errorf("%s's read of %s with no check below serving its spec changed:\nbefore %s\nafter  %s",
					reader.login, target, apitest.CutBody(before[reader.key]), apitest.CutBody(body))
			}
		}
	}
}
