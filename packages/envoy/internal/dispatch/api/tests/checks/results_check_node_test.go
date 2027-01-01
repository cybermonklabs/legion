//go:build testhooks

package checks_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// checkNodeRig is a server with one issue whose conversation tree the tests write requirement and
// check nodes into, through the node operations route, as a person (settled) or a session
// (proposed).
type checkNodeRig struct {
	t        *testing.T
	handler  http.Handler
	database *store.Store
	project  string
	issue    string
}

type checkNodeAnswer struct {
	Address  string `json:"address"`
	State    string `json:"state"`
	Revision string `json:"revision"`
}

func newCheckNodeRig(t *testing.T, project string, options testserver.TestServerOptions) checkNodeRig {
	t.Helper()
	handler, database, _ := testserver.NewTestServer(t, options)
	issue := apitest.CreateInteractionIssue(t, handler, project, "Check nodes take results", "A spec\n")
	return checkNodeRig{t: t, handler: handler, database: database, project: project, issue: issue.Key}
}

func (r checkNodeRig) childIssue(parent, title string) string {
	r.t.Helper()
	return apitest.CreateIssue(r.t, r.handler, map[string]any{
		"project": r.project, "title": title, "spec": "A spec\n", "parent": parent, "force": true,
	}, "alice").Key
}

func (r checkNodeRig) siblingIssue(title string) string {
	r.t.Helper()
	return apitest.CreateIssue(r.t, r.handler, map[string]any{"project": r.project, "title": title, "spec": "A spec\n"}, "alice").Key
}

func (r checkNodeRig) ops(issue string, session bool, ops ...map[string]any) []checkNodeAnswer {
	r.t.Helper()
	path := "/api/v2/issues/" + issue + "/node-operations"
	var response *httptest.ResponseRecorder
	if session {
		response = apitest.SessionRequest(r.t, r.handler, http.MethodPost, path, map[string]any{"ops": ops, "actor": apitest.SessionActor()})
	} else {
		response = apitest.DispatchRequest(r.t, r.handler, http.MethodPost, path, map[string]any{"ops": ops}, "alice")
	}
	if response.Code != http.StatusOK {
		r.t.Fatalf("node operations on %s: status=%d body=%s", issue, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[struct {
		Nodes []checkNodeAnswer `json:"nodes"`
	}](r.t, response).Nodes
}

// requirement is a requirement a person made, settled, under a message of the issue.
func (r checkNodeRig) requirement(issue string) checkNodeAnswer {
	r.t.Helper()
	return r.ops(issue, false, map[string]any{
		"op": "create", "kind": "requirement", "text": "Writes keep their order.", "under": r.message(issue),
	})[0]
}

// proposedRequirement is a requirement a session made, proposed, under a message of the issue.
func (r checkNodeRig) proposedRequirement(issue string) checkNodeAnswer {
	r.t.Helper()
	return r.ops(issue, true, map[string]any{
		"op": "create", "kind": "requirement", "text": "An agent's requirement.", "under": r.message(issue),
	})[0]
}

// message is the address of a new message of the issue, which a requirement is made under.
func (r checkNodeRig) message(issue string) string {
	r.t.Helper()
	response := apitest.DispatchRequest(r.t, r.handler, http.MethodPost, "/api/v1/issues/"+issue+"/messages",
		map[string]any{"body": "Every write keeps its order."}, "alice")
	if response.Code != http.StatusCreated {
		r.t.Fatalf("write the message: status=%d body=%s", response.Code, response.Body.String())
	}
	return "dispatch://" + issue + "/message/" + apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](r.t, response).ID
}

func (r checkNodeRig) check(issue, text string, serves checkNodeAnswer, fields map[string]string) checkNodeAnswer {
	r.t.Helper()
	return r.ops(issue, false, map[string]any{
		"op": "create", "kind": "check", "text": text, "serves": []string{serves.Address}, "fields": fields,
	})[0]
}

func (r checkNodeRig) record(issue string, body map[string]any) *httptest.ResponseRecorder {
	r.t.Helper()
	delete(body, "role")
	return apitest.DispatchRequest(r.t, r.handler, http.MethodPost, "/api/v2/issues/"+issue+"/results", body, "alice")
}

func (r checkNodeRig) recorded(issue string, body map[string]any) displaymodel.CheckResult {
	r.t.Helper()
	response := r.record(issue, body)
	if response.Code != http.StatusCreated {
		r.t.Fatalf("record %v on %s: status=%d body=%s, want 201", body["check"], issue, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[apitest.RecordedResult](r.t, response).Result
}

func (r checkNodeRig) checks(issue string) apitest.IssueResults {
	r.t.Helper()
	response := apitest.DispatchRequest(r.t, r.handler, http.MethodGet, "/api/v2/issues/"+issue+"/checks", nil, "alice")
	if response.Code != http.StatusOK {
		r.t.Fatalf("read the checks of %s: status=%d body=%s", issue, response.Code, response.Body.String())
	}
	page := apitest.DecodeBody[struct {
		Issue                  string                    `json:"issue"`
		VerificationArtifactID string                    `json:"verification_artifact_id"`
		Items                  []displaymodel.CheckBlock `json:"items"`
	}](r.t, response)
	return apitest.IssueResults{Issue: page.Issue, VerificationArtifactID: page.VerificationArtifactID, Checks: page.Items}
}

func (r checkNodeRig) nodeResults() int64 {
	r.t.Helper()
	return apitest.CountRows(r.t, r.database, `select count(*) from check_results where check_block_id like 'dispatch://check/%'`)
}

func revisionOf(t *testing.T, node checkNodeAnswer) int64 {
	t.Helper()
	revision, err := strconv.ParseInt(node.Revision, 10, 64)
	if err != nil {
		t.Fatalf("the revision %q of %s: %v", node.Revision, node.Address, err)
	}
	return revision
}

func listedCheck(t *testing.T, read apitest.IssueResults, ref string) (displaymodel.CheckBlock, bool) {
	t.Helper()
	for _, check := range read.Checks {
		if check.Ref == ref {
			return check, true
		}
	}
	return displaymodel.CheckBlock{}, false
}

const afterMergeWords = "Production answers at the merged commit."

// A result names a check node of its issue, or of an issue above it, by the node's address, in any
// case: it is recorded against the node's accepted version, stored with no document and with the
// revision of that version, and its check is the address in lower case.
func TestACheckNodeTakesAResultFromItsIssueAndFromAnIssueBelow(t *testing.T) {
	t.Parallel()
	rig := newCheckNodeRig(t, "CNRES", testserver.TestServerOptions{})
	check := rig.check(rig.issue, afterMergeWords, rig.requirement(rig.issue), map[string]string{"when": "after_merge"})
	child := rig.childIssue(rig.issue, "The work below")

	upper := "dispatch://check/" + strings.ToUpper(strings.TrimPrefix(check.Address, "dispatch://check/"))
	for _, at := range []struct{ issue, check string }{{rig.issue, check.Address}, {child, upper}} {
		result := rig.recorded(at.issue, apitest.ResultBody(at.check, "pass", apitest.HeadCommit, nil))
		if result.CheckBlockID != check.Address || result.CheckIssueKey != rig.issue || result.CheckArtifactID != "" || result.IssueKey != at.issue {
			t.Fatalf("a result on %s against %s = check %q of %s in document %q on %s, want check %s of %s in no document",
				at.issue, at.check, result.CheckBlockID, result.CheckIssueKey, result.CheckArtifactID, result.IssueKey, check.Address, rig.issue)
		}
		if result.CheckRevision == nil || *result.CheckRevision != revisionOf(t, check) {
			t.Errorf("the result's check_revision = %v, want the node's revision %s", result.CheckRevision, check.Revision)
		}
		var artifact *string
		var revision *int64
		if err := rig.database.Pool.QueryRow(t.Context(),
			`select check_artifact_id::text, check_revision from check_results where id = $1`, result.ID).Scan(&artifact, &revision); err != nil {
			t.Fatalf("read the stored result: %v", err)
		}
		if artifact != nil || revision == nil || *revision != revisionOf(t, check) {
			t.Errorf("the stored result names document %v at revision %v, want none at %s", artifact, revision, check.Revision)
		}
	}
}

// Each refusal a result against a check block has stands for a check node: a value that names no
// check node of the issue or of one above it, a node that is gone, and a pin are unknown; a pass
// with no negative control, a check CI proves, a screenshot that names no image and a closed issue
// are refused as for a block, and an after_merge check of a closed issue still takes a result.
// No refused write stores a result.
func TestAResultAgainstACheckNodeIsRefusedAsOneAgainstABlockIs(t *testing.T) {
	t.Parallel()
	rig := newCheckNodeRig(t, "CNREF", testserver.TestServerOptions{})
	requirement := rig.requirement(rig.issue)
	beforeMerge := rig.check(rig.issue, "The command runs.", requirement, map[string]string{"negative_control": "Break it and watch it fail."})
	afterMerge := rig.check(rig.issue, afterMergeWords, requirement, map[string]string{"when": "after_merge"})
	ci := rig.check(rig.issue, "The suite passes in CI.", requirement, map[string]string{"negative_control": "Break it and watch it fail.", "ci_check": "go-test"})
	gone := rig.check(rig.issue, "A check withdrawn.", requirement, map[string]string{"when": "after_merge"})
	rig.ops(rig.issue, false, map[string]any{"op": "delete", "node": gone.Address, "revision": gone.Revision})
	sibling := rig.siblingIssue("Another piece of work")
	elsewhere := rig.check(sibling, afterMergeWords, rig.requirement(sibling), map[string]string{"when": "after_merge"})

	withoutControl := apitest.ResultBody(beforeMerge.Address, "pass", apitest.HeadCommit, nil)
	delete(withoutControl, "negative_control")
	for _, c := range []struct {
		name   string
		body   map[string]any
		status int
		code   string
	}{
		{"no such node", apitest.ResultBody("dispatch://check/"+uuid.NewString(), "pass", apitest.HeadCommit, nil), http.StatusBadRequest, "UNKNOWN_CHECK"},
		{"no uuid", apitest.ResultBody("dispatch://check/not-a-uuid", "pass", apitest.HeadCommit, nil), http.StatusBadRequest, "UNKNOWN_CHECK"},
		{"a requirement", apitest.ResultBody(requirement.Address, "pass", apitest.HeadCommit, nil), http.StatusBadRequest, "UNKNOWN_CHECK"},
		{"a requirement's id as a check", apitest.ResultBody(strings.Replace(requirement.Address, "/requirement/", "/check/", 1), "pass", apitest.HeadCommit, nil), http.StatusBadRequest, "UNKNOWN_CHECK"},
		{"a check of a sibling issue", apitest.ResultBody(elsewhere.Address, "pass", apitest.HeadCommit, nil), http.StatusBadRequest, "UNKNOWN_CHECK"},
		{"a pin", apitest.ResultBody(afterMerge.Address+"@v1", "pass", apitest.HeadCommit, nil), http.StatusBadRequest, "UNKNOWN_CHECK"},
		{"a gone check", apitest.ResultBody(gone.Address, "pass", apitest.HeadCommit, nil), http.StatusBadRequest, "UNKNOWN_CHECK"},
		{"a pass with no negative control", withoutControl, http.StatusBadRequest, "NEGATIVE_CONTROL_REQUIRED"},
		{"a check CI proves", apitest.ResultBody(ci.Address, "pass", apitest.HeadCommit, nil), http.StatusConflict, "CHECK_PROVED_BY_CI"},
		{"a screenshot of no image", apitest.ResultBody(afterMerge.Address, "pass", apitest.HeadCommit, map[string]any{
			"screenshots": []string{"dispatch://" + rig.issue + "/artifact/no-such-image"},
		}), http.StatusBadRequest, "RESULT_INPUT"},
	} {
		response := rig.record(rig.issue, c.body)
		if code, text := testserver.RefusalOf(t, response); response.Code != c.status || code != c.code {
			t.Errorf("%s: status=%d code=%s (%s), want %d %s", c.name, response.Code, code, text, c.status, c.code)
		}
	}
	if stored := rig.nodeResults(); stored != 0 {
		t.Errorf("the refused writes stored %d results against check nodes, want none", stored)
	}

	apitest.CloseIssue(t, rig.handler, rig.issue)
	response := rig.record(rig.issue, apitest.ResultBody(beforeMerge.Address, "pass", apitest.HeadCommit, nil))
	if code, text := testserver.RefusalOf(t, response); response.Code != http.StatusConflict || code != "ISSUE_CLOSED" {
		t.Errorf("a before_merge check of a closed issue: status=%d code=%s (%s), want 409 ISSUE_CLOSED", response.Code, code, text)
	}
	before := rig.nodeResults()
	rig.recorded(rig.issue, apitest.ResultBody(afterMerge.Address, "pass", apitest.HeadCommit, nil))
	if stored := rig.nodeResults(); stored != before+1 {
		t.Errorf("the closed issue's writes stored %d results against check nodes, want the after_merge one", stored-before)
	}
}

// A request's attempts at a check node are numbered under the request and the node's address, as
// a block's are under its id.
func TestAttemptsAtACheckNodeAreNumberedUnderItsAddress(t *testing.T) {
	t.Parallel()
	rig := newCheckNodeRig(t, "CNATT", testserver.TestServerOptions{})
	check := rig.check(rig.issue, afterMergeWords, rig.requirement(rig.issue), map[string]string{"when": "after_merge"})
	for attempt := 1; attempt <= 2; attempt++ {
		result := rig.recorded(rig.issue, apitest.ResultBody(check.Address, "fail", apitest.HeadCommit, map[string]any{"request_id": "step/run-1"}))
		if want := fmt.Sprintf("step/run-1/%s/%s/%d", rig.issue, check.Address, attempt); result.AttemptID != want {
			t.Errorf("attempt %d = %q, want %q", attempt, result.AttemptID, want)
		}
	}
}

// While an agent's change to a settled check waits for a person, a result is recorded against the
// settled words and the checks read lists the node as proposed with those words, the result's
// words unmoved; once a person settles the change, the node's words have moved from the result's.
func TestAResultWhileAChangeWaitsIsRecordedAgainstTheSettledWords(t *testing.T) {
	t.Parallel()
	rig := newCheckNodeRig(t, "CNACC", testserver.TestServerOptions{})
	settled := rig.check(rig.issue, afterMergeWords, rig.requirement(rig.issue), map[string]string{"when": "after_merge"})
	proposed := rig.ops(rig.issue, true, map[string]any{"op": "text", "node": settled.Address, "revision": settled.Revision, "text": "Production answers at every commit."})[0]
	if proposed.State != graphstore.StateProposed {
		t.Fatalf("an agent's change of a settled check left it %s, want proposed", proposed.State)
	}
	result := rig.recorded(rig.issue, apitest.ResultBody(settled.Address, "pass", apitest.HeadCommit, nil))
	if result.CheckRevision == nil || *result.CheckRevision != revisionOf(t, settled) {
		t.Errorf("a result while the change waits is recorded at revision %v, want the settled %s", result.CheckRevision, settled.Revision)
	}
	check, held := listedCheck(t, rig.checks(rig.issue), settled.Address)
	if !held || check.State != graphstore.StateProposed || check.Text != afterMergeWords || check.Revision != revisionOf(t, settled) {
		t.Fatalf("the check while the change waits = %+v (listed %v), want it proposed with the settled words at %s", check, held, settled.Revision)
	}
	if len(check.Results) != 1 || check.Results[0].CheckWordsMoved == nil || *check.Results[0].CheckWordsMoved {
		t.Fatalf("the result while the change waits = %+v, want one whose words have not moved", check.Results)
	}

	rig.ops(rig.issue, false, map[string]any{"op": "settle", "node": settled.Address, "revision": proposed.Revision})
	check, _ = listedCheck(t, rig.checks(rig.issue), settled.Address)
	if check.State != graphstore.StateSettled || check.Text != "Production answers at every commit." {
		t.Fatalf("the check once settled = %+v, want the new words settled", check)
	}
	if len(check.Results) != 1 || check.Results[0].CheckWordsMoved == nil || !*check.Results[0].CheckWordsMoved {
		t.Errorf("the result once the change is settled = %+v, want its words moved", check.Results)
	}
}

// The checks read, v1 and v2, lists each proposed or settled check node of the issue after the
// document's checks, by its address, with the requirements it serves, its state, revision and
// results, and judges whether its pass stands as it judges a block's with the same words and
// result. An issue with no Verification document lists its nodes; a gone node is not listed.
func TestTheChecksReadListsEachCheckNodeAsItListsABlock(t *testing.T) {
	t.Parallel()
	rig := newCheckNodeRig(t, "CNRED", testserver.TestServerOptions{})
	requirement := rig.requirement(rig.issue)
	check := rig.check(rig.issue, afterMergeWords, requirement, map[string]string{"when": "after_merge"})
	gone := rig.check(rig.issue, "A check withdrawn.", requirement, map[string]string{"when": "after_merge"})
	rig.ops(rig.issue, false, map[string]any{"op": "delete", "node": gone.Address, "revision": gone.Revision})
	result := rig.recorded(rig.issue, apitest.ResultBody(check.Address, "pass", apitest.HeadCommit, nil))

	read := rig.checks(rig.issue)
	if read.VerificationArtifactID != "" || len(read.Checks) != 1 {
		t.Fatalf("the checks of an issue with no Verification document = %+v, want its one standing check node", read)
	}
	node := read.Checks[0]
	if node.BlockID != check.Address || node.Ref != check.Address || node.ArtifactID != "" || node.IssueKey != rig.issue ||
		node.State != graphstore.StateSettled || node.Revision != revisionOf(t, check) || node.When != "after_merge" ||
		node.Text != afterMergeWords || !reflect.DeepEqual(node.Serves, []string{requirement.Address}) {
		t.Fatalf("the check node = %+v, want %s of %s, settled at %s, serving %s", node, check.Address, rig.issue, check.Revision, requirement.Address)
	}
	if len(node.Results) != 1 || node.Results[0].ID != result.ID {
		t.Fatalf("the check node's results = %+v, want %s", node.Results, result.ID)
	}

	owner := "/api/v1/issues/" + rig.issue
	apitest.UploadDocument(t, rig.handler, owner, "verification.md", apitest.TwoChecks)
	rig.recorded(rig.issue, apitest.ResultBody("k2", "pass", apitest.HeadCommit, nil))
	for _, read := range []apitest.IssueResults{rig.checks(rig.issue), apitest.ReadResults(t, rig.handler, rig.issue)} {
		if len(read.Checks) != 3 || read.Checks[2].Ref != check.Address {
			t.Fatalf("the checks = %+v, want k1, k2 and then the node", read.Checks)
		}
		block, node := read.Checks[1], read.Checks[2]
		if !reflect.DeepEqual(node.PassStands, block.PassStands) || !reflect.DeepEqual(node.ComparedWith, block.ComparedWith) ||
			node.ComparedNothing != block.ComparedNothing {
			t.Errorf("the node's pass_stands %+v, compared_with %+v (%s), want the block's with the same words and result: %+v, %+v (%s)",
				node.PassStands, node.ComparedWith, node.ComparedNothing, block.PassStands, block.ComparedWith, block.ComparedNothing)
		}
	}
}

// A check block the conversion moved to a check node keeps its results: they count for the node
// once, the block is listed no more, its words have not moved where the node's are the block's,
// and the tree read gives the node the block's address in moved_from.
func TestAResultOfAMovedBlockCountsOnceForTheNode(t *testing.T) {
	t.Parallel()
	rig := newCheckNodeRig(t, "CNMOV", testserver.TestServerOptions{})
	owner := "/api/v1/issues/" + rig.issue
	document := apitest.UploadDocument(t, rig.handler, owner, "verification.md", apitest.TwoChecks).Artifact.ID
	moved := rig.recorded(rig.issue, apitest.ResultBody("k2", "pass", apitest.HeadCommit, nil))
	blockRef := apitest.CheckOf(t, apitest.ReadResults(t, rig.handler, rig.issue), "k2").Ref
	check := rig.check(rig.issue, afterMergeWords, rig.requirement(rig.issue), map[string]string{"when": "after_merge"})
	apitest.UploadDocument(t, rig.handler, owner, "verification.md", strings.SplitAfter(apitest.TwoChecks, ":::\n\n")[0])
	var refKey string
	if err := rig.database.Pool.QueryRow(t.Context(), `select ref_key from artifacts where id = $1`, document).Scan(&refKey); err != nil {
		t.Fatalf("read the document's graph key: %v", err)
	}
	apitest.PlantMovedTo(t, rig.database, refKey+"#k2", graphstore.KindCheck, strings.TrimPrefix(check.Address, "dispatch://check/"))

	read := rig.checks(rig.issue)
	if len(read.Checks) != 2 || read.Checks[0].BlockID != "k1" || read.Checks[1].Ref != check.Address {
		t.Fatalf("the checks after the move = %+v, want k1 and the node", read.Checks)
	}
	node := read.Checks[1]
	if len(node.Results) != 1 || node.Results[0].ID != moved.ID {
		t.Fatalf("the node's results = %+v, want the moved block's %s once", node.Results, moved.ID)
	}
	if words := node.Results[0].CheckWordsMoved; words == nil || *words {
		t.Errorf("the moved result's check_words_moved = %v, want false: the node holds the block's words", words)
	}

	tree := apitest.DispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/issues/"+rig.issue+"/tree?view=conversation", nil, "alice")
	if tree.Code != http.StatusOK {
		t.Fatalf("the tree read: status=%d body=%s", tree.Code, tree.Body.String())
	}
	var nodes struct {
		Nodes []struct {
			Kind      string   `json:"kind"`
			ID        string   `json:"id"`
			MovedFrom []string `json:"moved_from"`
		} `json:"nodes"`
	}
	if err := json.Unmarshal(tree.Body.Bytes(), &nodes); err != nil {
		t.Fatalf("decode the tree read: %v", err)
	}
	var movedFrom []string
	for _, node := range nodes.Nodes {
		if "dispatch://"+node.Kind+"/"+node.ID == check.Address {
			movedFrom = node.MovedFrom
		}
	}
	if !reflect.DeepEqual(movedFrom, []string{blockRef}) {
		t.Errorf("the tree read's moved_from of the node = %v, want [%s]", movedFrom, blockRef)
	}
}

// The checks read and the Verification tab's read (results=standing) each send as many statements
// for an issue with 50 check nodes as for one with 2, each check holding a result: they read the
// nodes, their moved blocks and their results in statements of their own, never one a node.
func TestTheChecksReadSendsNoStatementACheckNode(t *testing.T) {
	t.Parallel()
	statements := &requestStatements{}
	rig := newCheckNodeRig(t, "CNSTM", testserver.TestServerOptions{Tracer: statements})
	reads := []struct{ name, path string }{
		{"the checks read", "/api/v2/issues/%s/checks"},
		{"the Verification tab's read", "/api/v1/issues/%s/results?results=standing"},
	}
	sent := func(issue string, count int) []int {
		t.Helper()
		requirement := rig.requirement(issue)
		for made := 0; made < count; made += 10 {
			var ops []map[string]any
			for index := made; index < min(made+10, count); index++ {
				ops = append(ops, map[string]any{
					"op": "create", "kind": "check", "text": fmt.Sprintf("Check %d answers.", index),
					"serves": []string{requirement.Address}, "fields": map[string]string{"when": "after_merge"},
				})
			}
			for _, check := range rig.ops(issue, false, ops...) {
				rig.recorded(issue, apitest.ResultBody(check.Address, "pass", apitest.HeadCommit, nil))
			}
		}
		var counts []int
		for _, read := range reads {
			path := fmt.Sprintf(read.path, issue)
			apitest.DispatchRequest(t, rig.handler, http.MethodGet, path, nil, "alice")
			since := statements.Mark()
			response := apitest.DispatchRequest(t, rig.handler, http.MethodGet, path, nil, "alice")
			counts = append(counts, statements.Mark()-since)
			if response.Code != http.StatusOK {
				t.Fatalf("%s of %s: status=%d body=%s", read.name, issue, response.Code, response.Body.String())
			}
			page := apitest.DecodeBody[struct {
				Items  []displaymodel.CheckBlock `json:"items"`
				Checks []displaymodel.CheckBlock `json:"checks"`
			}](t, response)
			listed := append(page.Items, page.Checks...)
			if len(listed) != count {
				t.Fatalf("%s of %s lists %d checks, want its %d check nodes", read.name, issue, len(listed), count)
			}
			for _, check := range listed {
				if len(check.Results) != 1 {
					t.Fatalf("%s lists %d results of %s, want 1", read.name, len(check.Results), check.Ref)
				}
			}
		}
		return counts
	}
	two, fifty := sent(rig.issue, 2), sent(rig.siblingIssue("Fifty checks"), 50)
	for index, read := range reads {
		t.Logf("%s sent %d statements for 2 check nodes and %d for 50", read.name, two[index], fifty[index])
		if two[index] != fifty[index] {
			t.Errorf("%s sent %d statements for 2 check nodes and %d for 50, want the same", read.name, two[index], fifty[index])
		}
	}
}

// A check node whose words change between the write's resolve and its lock, at each attempt, is
// refused as a check block reworded at each attempt is: 409 CHECK_CONTENDED, retry after a second,
// and nothing is recorded.
func TestAResultAgainstACheckNodeChangedAtEveryAttemptIsContended(t *testing.T) {
	t.Parallel()
	rig := newCheckNodeRig(t, "CNCON", testserver.TestServerOptions{})
	current := rig.check(rig.issue, afterMergeWords, rig.requirement(rig.issue), map[string]string{"when": "after_merge"})
	edits := 0
	hook := func() {
		edits++
		current = rig.ops(rig.issue, false, map[string]any{
			"op": "text", "node": current.Address, "revision": current.Revision, "text": fmt.Sprintf("Production answers, edit %d.", edits),
		})[0]
	}
	contended := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rig.handler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), issues.CheckNodeResolvedHookForTest{}, hook)))
	})
	body := apitest.ResultBody(current.Address, "pass", apitest.HeadCommit, nil)
	delete(body, "role")
	response := apitest.DispatchRequest(t, contended, http.MethodPost, "/api/v2/issues/"+rig.issue+"/results", body, "alice")
	if code, text := testserver.RefusalOf(t, response); response.Code != http.StatusConflict || code != "CHECK_CONTENDED" || response.Header().Get("Retry-After") != "1" {
		t.Fatalf("a check node changed at each attempt: status=%d code=%s (%s) Retry-After=%q, want 409 CHECK_CONTENDED after 1",
			response.Code, code, text, response.Header().Get("Retry-After"))
	}
	if edits < 2 {
		t.Errorf("the node was changed %d times, want once at each attempt", edits)
	}
	if stored := rig.nodeResults(); stored != 0 {
		t.Errorf("the contended write stored %d results, want none", stored)
	}
}

// A check node of an issue above the result's issue, in a project the caller does not see, is an
// unknown check, and the answer names nothing of that project; once the project is public, the
// same result is taken.
func TestACheckNodeOfAHiddenAncestorIsAnUnknownCheck(t *testing.T) {
	t.Parallel()
	fixture := testserver.NewSightFixture(t)
	handler := fixture.Rig.Handler
	rig := checkNodeRig{t: t, handler: handler, database: fixture.Rig.Database, project: apitest.SightHidden, issue: fixture.Hidden.Issue}
	node := rig.check(fixture.Hidden.Issue, afterMergeWords, rig.requirement(fixture.Hidden.Issue), map[string]string{"when": "after_merge"})
	child := apitest.CreatedIssue(t, "file SEEN's child of HIDDEN's issue", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": apitest.SightSeen, "title": "Under a hidden parent", "parent": fixture.Hidden.Issue}, "alice")).Key
	refused := testserver.RecordResult(t, handler, child, apitest.ResultBody(node.Address, "pass", apitest.HeadCommit, nil))
	if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusBadRequest || code != "UNKNOWN_CHECK" ||
		strings.Contains(refused.Body.String(), apitest.SightHidden) {
		t.Errorf("a result on %s naming HIDDEN's check node: %d %s, want 400 UNKNOWN_CHECK naming nothing of HIDDEN", child, refused.Code, refused.Body.String())
	}
	if stored := rig.nodeResults(); stored != 0 {
		t.Errorf("the refused write stored %d results against check nodes, want none", stored)
	}
	fixture.HiddenNoLonger(t)
	if taken := testserver.RecordResult(t, handler, child, apitest.ResultBody(node.Address, "pass", apitest.HeadCommit, nil)); taken.Code != http.StatusCreated {
		t.Errorf("the same result once HIDDEN is public: %d %s, want 201", taken.Code, taken.Body.String())
	}
}

// listing is a check of a results read as JSON, with the fields that name the check or its results
// taken out (its address, document, version, digest, state, revision, serves, and each result's id
// in its check, time, event and attempt), and each string of names (a result id, the node's address
// in a line) replaced by the one it maps to: what a check block and a check node with the same
// words and results list alike.
func listing(t *testing.T, check displaymodel.CheckBlock, names map[string]string) map[string]any {
	t.Helper()
	encoded, err := json.Marshal(check)
	if err != nil {
		t.Fatal(err)
	}
	text := string(encoded)
	for from, to := range names {
		text = strings.ReplaceAll(text, from, to)
	}
	var fields map[string]any
	if err := json.Unmarshal([]byte(text), &fields); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"block_id", "ref", "artifact_id", "version", "sha256", "state", "revision", "serves", "text_tree"} {
		delete(fields, name)
	}
	var strip func(any)
	strip = func(value any) {
		switch value := value.(type) {
		case map[string]any:
			for _, name := range []string{"check_artifact_id", "check_block_id", "check_version", "check_revision", "check_sha256",
				"created_at", "event_seq", "attempt_id", "observed_tree"} {
				delete(value, name)
			}
			for _, inner := range value {
				strip(inner)
			}
		case []any:
			for _, inner := range value {
				strip(inner)
			}
		}
	}
	strip(fields)
	return fields
}

// The Verification tab's read (results=standing) lists a check node with all it lists for a check
// block of the same words, fields and results: ref, when, subject, pass_stands, ci and ci_unread,
// result_count, and its newest and deciding results with verdict, commit, observed, commit_stands,
// check_words_moved, not_counted and retracted. A retraction of the node's result answers it, in
// no document and at the node's address. check=<the node's address>, in any case, answers the
// node's whole history, v1 and v2, as check=<block id> answers the block's.
func TestTheVerificationTabListsACheckNodeAsItListsABlock(t *testing.T) {
	t.Parallel()
	served := testserver.NewAfterMergeRig(t)
	const live, suite = "The running program answers.", "The suite passes in CI."
	issue := served.Issue(t, "A live check as a block and as a node",
		":::check{#live when=\"after_merge\" subject=\"production\" program=\"renderer\"}\n"+live+"\n:::\n\n"+
			":::check{#ci negative_control=\"Break it and watch it fail.\" ci_check=\"go-test\"}\n"+suite+"\n:::\n")
	apitest.WriteKnownMergeOnBase(t, served.Database, "acme/widgets", 71, afterMergeH1, issue, "main", apitest.AfterMergeM)
	apitest.PostDeploy(t, served.Handler, apitest.DeployBody("renderer", apitest.AfterMergeC1), http.StatusCreated)
	rig := checkNodeRig{t: t, handler: served.Handler, database: served.Database, project: apitest.AfterMergeProject, issue: issue}
	requirement := rig.requirement(issue)
	node := rig.check(issue, live, requirement, map[string]string{"when": "after_merge", "subject": "production", "program": "renderer"})
	ciNode := rig.check(issue, suite, requirement, map[string]string{"negative_control": "Break it and watch it fail.", "ci_check": "go-test"})

	ids := map[string]string{}
	var newest, blockNewest string
	for _, step := range []struct{ role, verdict, commit string }{
		{"tester", "pass", apitest.AfterMergeC0},
		{"tester", "fail", apitest.AfterMergeC1},
		{"reviewer", "pass", apitest.AfterMergeC1},
		{"tester", "pass", apitest.AfterMergeC1},
	} {
		blockNewest = served.Record(t, issue, "live", step.role, step.verdict, step.commit)
		newest = served.Record(t, issue, node.Address, step.role, step.verdict, step.commit)
		ids[newest] = blockNewest
	}
	for _, id := range []string{blockNewest, newest} {
		response := apitest.DispatchRequest(t, served.Handler, http.MethodPut, "/api/v2/results/"+id+"/state",
			map[string]any{"state": "retracted", "reason": "The run read a stale deploy."}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("retract %s: status=%d body=%s", id, response.Code, response.Body.String())
		}
		if id == newest {
			answered := apitest.DecodeBody[displaymodel.CheckResult](t, response)
			if answered.CheckBlockID != node.Address || answered.CheckArtifactID != "" || answered.Retracted == nil {
				t.Errorf("the retraction answers check %q in document %q, retracted %v; want %s in none, retracted",
					answered.CheckBlockID, answered.CheckArtifactID, answered.Retracted, node.Address)
			}
		}
	}

	response := apitest.DispatchRequest(t, served.Handler, http.MethodGet, "/api/v1/issues/"+issue+"/results?results=standing", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("the Verification tab's read: status=%d body=%s", response.Code, response.Body.String())
	}
	standing := apitest.DecodeBody[apitest.IssueResults](t, response)
	for _, pair := range []struct{ block, node string }{{"live", node.Address}, {"ci", ciNode.Address}} {
		block, listedNode := apitest.CheckOf(t, standing, pair.block), apitest.CheckOf(t, standing, pair.node)
		if listedNode.Ref != pair.node {
			t.Errorf("the node lists ref %q, want %s", listedNode.Ref, pair.node)
		}
		names := maps.Clone(ids)
		names[pair.node] = pair.block
		if want, got := listing(t, block, nil), listing(t, listedNode, names); !reflect.DeepEqual(got, want) {
			wantJSON, _ := json.Marshal(want)
			gotJSON, _ := json.Marshal(got)
			t.Errorf("the Verification tab lists the node %s as\n%s\nand the block %s as\n%s", pair.node, gotJSON, pair.block, wantJSON)
		}
		t.Logf("%s: when=%s subject=%s pass_stands=%s ci=%v ci_unread=%v result_count=%v results=%d",
			pair.node, listedNode.When, listedNode.Subject, listedNode.PassStands.Answer, listedNode.CI, listedNode.CIUnread, listedNode.ResultCount, len(listedNode.Results))
	}
	listedNode := apitest.CheckOf(t, standing, node.Address)
	if listedNode.ResultCount == nil || *listedNode.ResultCount != 4 || listedNode.Subject != "production" || listedNode.When != "after_merge" ||
		len(listedNode.Results) == 0 || listedNode.PassStands.Answer == "" {
		t.Errorf("the node lists result_count %v, subject %q, when %q, %d results, pass_stands %q; want 4, production, after_merge, its newest and deciding ones, an answer",
			listedNode.ResultCount, listedNode.Subject, listedNode.When, len(listedNode.Results), listedNode.PassStands.Answer)
	}

	upper := "DISPATCH://CHECK/" + strings.ToUpper(strings.TrimPrefix(node.Address, "dispatch://check/"))
	for _, path := range []string{"/api/v1/issues/" + issue + "/results?check=", "/api/v2/issues/" + issue + "/checks?check="} {
		history := func(check string) []displaymodel.CheckBlock {
			response := apitest.DispatchRequest(t, served.Handler, http.MethodGet, path+url.QueryEscape(check), nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("%s%s: status=%d body=%s", path, check, response.Code, response.Body.String())
			}
			page := apitest.DecodeBody[struct {
				Items  []displaymodel.CheckBlock `json:"items"`
				Checks []displaymodel.CheckBlock `json:"checks"`
			}](t, response)
			return append(page.Items, page.Checks...)
		}
		nodeHistory, blockHistory := history(upper), history("live")
		if len(nodeHistory) != 1 || nodeHistory[0].Ref != node.Address || len(nodeHistory[0].Results) != 4 || len(blockHistory) != 1 {
			t.Errorf("%s<the node's address> = %+v, want the node alone with its 4 results", path, nodeHistory)
			continue
		}
		names := maps.Clone(ids)
		names[node.Address] = "live"
		if want, got := listing(t, blockHistory[0], nil), listing(t, nodeHistory[0], names); !reflect.DeepEqual(got, want) {
			wantJSON, _ := json.Marshal(want)
			gotJSON, _ := json.Marshal(got)
			t.Errorf("%s answers the node's history as\n%s\nand the block's as\n%s", path, gotJSON, wantJSON)
		}
		var notCounted, retracted, judged bool
		for _, result := range nodeHistory[0].Results {
			notCounted = notCounted || result.NotCounted != ""
			retracted = retracted || result.Retracted != nil
			judged = judged || result.CommitStands != nil && result.CheckWordsMoved != nil
		}
		if !notCounted || !retracted || !judged {
			t.Errorf("%s: the node's results %+v hold not_counted %v, retracted %v, commit_stands and check_words_moved %v; want each",
				path, nodeHistory[0].Results, notCounted, retracted, judged)
		}
	}
}

// A later result of a check node supersedes an earlier one of the same node, as one of a block
// does: the annotation is stored, the node's pass stands on the later result alone, and a
// retraction of the node's later result still removes it from consideration.
func TestAResultOfACheckNodeIsSupersededAsABlocksIs(t *testing.T) {
	t.Parallel()
	branch := newBranchNewestRig(t)
	rig := checkNodeRig{t: t, handler: branch.rig.Handler, database: branch.rig.Database, project: apitest.AfterMergeProject, issue: branch.issue}
	node := rig.check(rig.issue, "Production runs the image of the merged commit.", rig.requirement(rig.issue), map[string]string{"when": "after_merge"})
	fail := apitest.RecordBranchResultAsPerson(t, rig.handler, rig.issue, "bob",
		apitest.ResultBody(node.Address, "fail", branchNewestC, map[string]any{"failed": 1, "run_branch": "main"})).ID
	pass := apitest.RecordBranchResultAsPerson(t, rig.handler, rig.issue, "bob",
		apitest.ResultBody(node.Address, "pass", branchNewestC, map[string]any{"run_branch": "main"})).ID
	annotateTestResult(t, rig.handler, pass, fail)
	if stored := apitest.CountRows(t, rig.database, `select count(*) from check_result_supersessions where later_result_id = '`+pass+`'`); stored != 1 {
		t.Fatalf("the node's supersession stored %d rows, want 1", stored)
	}
	check, _ := listedCheck(t, rig.checks(rig.issue), node.Address)
	if check.PassStands.Answer != "yes" || !reflect.DeepEqual(check.PassStands.Results, []string{pass}) {
		t.Fatalf("the node after the supersession = %+v, want its pass to stand on %s alone", check.PassStands, pass)
	}
	response := apitest.DispatchRequest(t, rig.handler, http.MethodPut, "/api/v2/results/"+pass+"/state",
		map[string]any{"state": "retracted", "reason": "The replay used the wrong input."}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("retract the node's later pass: status=%d body=%s", response.Code, response.Body.String())
	}
	check, _ = listedCheck(t, rig.checks(rig.issue), node.Address)
	if check.PassStands.Answer != "no" || !reflect.DeepEqual(check.PassStands.Results, []string{fail}) {
		t.Fatalf("the node after the retraction = %+v, want its earlier fail to count", check.PassStands)
	}
}

// The merge gate and the close of an issue count the checks of its Verification document alone:
// a check node whose result fails at the merged head is listed by the checks read as not passing,
// and still holds back neither the gate's read nor the close.
func TestTheMergeGateAndTheCloseOfAnIssueLeaveItsCheckNodesOut(t *testing.T) {
	t.Parallel()
	handler, database, served := testserver.ResultsGitHubServed(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Merged with a passing check and a failing check node").Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
	head := apitest.CloseCheckStoredMerge(t, database, issue)
	testserver.CloseCheckResult(t, handler, issue, "k1", "pass", head)
	rig := checkNodeRig{t: t, handler: handler, database: database, project: "CLOSE", issue: issue}
	node := rig.check(issue, "The command runs.", rig.requirement(issue), map[string]string{"negative_control": "Break it and watch it fail."})
	testserver.CloseCheckResult(t, handler, issue, node.Address, "fail", head)
	if listed, held := listedCheck(t, rig.checks(issue), node.Address); !held || listed.PassStands.Answer != "no" {
		t.Fatalf("the checks read lists the node %v with pass_stands %+v, want it listed and not passing", held, listed.PassStands)
	}

	gate, _, err := api.ServerReadIssueChecksForTest(served, t.Context(), issue, head, false, &checkkit.CiGate{}, nil)
	if err != nil {
		t.Fatalf("the merge gate's read of %s: %v", issue, err)
	}
	if len(gate.Checks) != 1 || gate.Checks[0].BlockID != "k1" {
		t.Errorf("the merge gate reads the checks %+v, want k1 alone", gate.Checks)
	}
	apitest.RequireTaken(t, "close with the document's check passing and a check node failing",
		apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": "done"}, "alice"), http.StatusOK)
	apitest.CloseCheckStatus(t, database, issue, "done", true)
}

// A pass of a check node is carried to a later head of the pull request as a block's pass is: the
// carry names the node's address, the carried result names the node in no document, and it stands
// for the node at the new head.
func TestAPassOfACheckNodeIsCarriedAsABlocksIs(t *testing.T) {
	t.Parallel()
	r := testserver.NewCarryRig(t, apitest.TwoChecks)
	rig := checkNodeRig{t: t, handler: r.Handler, database: r.Database, issue: apitest.CarryIssue}
	node := rig.check(apitest.CarryIssue, "The command runs.", rig.requirement(apitest.CarryIssue), map[string]string{"negative_control": "Break it and watch it fail."})
	source := apitest.RecordResultAsSession(t, r.Handler, apitest.CarryIssue, apitest.CarrySession, apitest.ResultBody(node.Address, "pass", apitest.FormerA, map[string]any{
		"run": "bun test source.test.ts", "surface": "api", "negative_control": "Removed the guard and the run failed.",
	})).ID
	r.WriteHead(t, apitest.MarksOwnRepo, 70, apitest.CarryIssue, apitest.PushOf(apitest.FormerA, apitest.FormerB, 10))

	body := carryBody(apitest.FormerA, apitest.FormerB)
	body["check"] = node.Address
	response := apitest.BearerRequest(t, r.Handler, http.MethodPost, carryWritePath, body)
	if response.Code != http.StatusCreated {
		t.Fatalf("carry of the node's pass = HTTP %d %s, want 201", response.Code, response.Body)
	}
	carried := apitest.DecodeBody[apitest.RecordedResult](t, response).Result
	if carried.CheckBlockID != node.Address || carried.CheckArtifactID != "" || carried.CommitSHA != apitest.FormerB || carried.Verdict != "pass" ||
		carried.CheckRevision == nil || *carried.CheckRevision != revisionOf(t, node) {
		t.Fatalf("the carried result = %+v, want a pass of %s in no document at %s and revision %s", carried, node.Address, apitest.FormerB, node.Revision)
	}
	read := apitest.BearerRequest(t, r.Handler, http.MethodGet, carryPath+"?at="+apitest.FormerB, nil)
	if read.Code != http.StatusOK {
		t.Fatalf("read at %s: HTTP %d %s", apitest.FormerB, read.Code, read.Body)
	}
	check := apitest.CheckOf(t, apitest.DecodeBody[apitest.IssueResults](t, read), node.Address)
	if check.PassStands.Answer != "yes" || check.PassStands.Commit != apitest.FormerB || !reflect.DeepEqual(check.PassStands.Results, []string{carried.ID}) {
		t.Errorf("the node at %s = %+v, want the carry of %s to stand there", apitest.FormerB, check.PassStands, source)
	}
}
