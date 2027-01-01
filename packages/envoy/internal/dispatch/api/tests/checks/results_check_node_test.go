//go:build testhooks

package checks_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/checknodes"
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

func (r checkNodeRig) requirement(issue string) checkNodeAnswer {
	r.t.Helper()
	response := apitest.DispatchRequest(r.t, r.handler, http.MethodPost, "/api/v1/issues/"+issue+"/messages",
		map[string]any{"body": "Every write keeps its order."}, "alice")
	if response.Code != http.StatusCreated {
		r.t.Fatalf("write the message: status=%d body=%s", response.Code, response.Body.String())
	}
	message := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](r.t, response).ID
	return r.ops(issue, false, map[string]any{
		"op": "create", "kind": "requirement", "text": "Writes keep their order.", "under": "dispatch://" + issue + "/message/" + message,
	})[0]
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
		t.Fatalf("the refused writes stored %d results against check nodes, want none", stored)
	}

	apitest.CloseIssue(t, rig.handler, rig.issue)
	response := rig.record(rig.issue, apitest.ResultBody(beforeMerge.Address, "pass", apitest.HeadCommit, nil))
	if code, text := testserver.RefusalOf(t, response); response.Code != http.StatusConflict || code != "ISSUE_CLOSED" {
		t.Errorf("a before_merge check of a closed issue: status=%d code=%s (%s), want 409 ISSUE_CLOSED", response.Code, code, text)
	}
	rig.recorded(rig.issue, apitest.ResultBody(afterMerge.Address, "pass", apitest.HeadCommit, nil))
	if stored := rig.nodeResults(); stored != 1 {
		t.Errorf("the closed issue's writes stored %d results against check nodes, want the after_merge one", stored)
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
// the tree read gives the node the block's address in moved_from, and the node's newest result
// is the block's.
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

	newest, err := checknodes.NewestResults(t.Context(), rig.database.Pool, []string{strings.TrimPrefix(check.Address, "dispatch://check/")})
	if err != nil {
		t.Fatalf("read the newest results: %v", err)
	}
	if got := newest[strings.TrimPrefix(check.Address, "dispatch://check/")]; got.ID != moved.ID || got.Revision != nil {
		t.Errorf("the node's newest result = %+v, want the moved block's %s, at no revision", got, moved.ID)
	}
}

// The checks read sends as many statements for an issue with 50 check nodes as for one with 2,
// each check holding a result: it reads the nodes, their moved blocks and their results in
// statements of their own, never one a node.
func TestTheChecksReadSendsNoStatementACheckNode(t *testing.T) {
	t.Parallel()
	statements := &requestStatements{}
	rig := newCheckNodeRig(t, "CNSTM", testserver.TestServerOptions{Tracer: statements})
	sent := func(issue string, count int) int {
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
		rig.checks(issue)
		since := statements.Mark()
		read := rig.checks(issue)
		if len(read.Checks) != count {
			t.Fatalf("the checks of %s list %d checks, want its %d check nodes", issue, len(read.Checks), count)
		}
		for _, check := range read.Checks {
			if len(check.Results) != 1 {
				t.Fatalf("the check %s lists %d results, want 1", check.Ref, len(check.Results))
			}
		}
		return statements.Mark() - since
	}
	two, fifty := sent(rig.issue, 2), sent(rig.siblingIssue("Fifty checks"), 50)
	if two != fifty {
		t.Errorf("the checks read sent %d statements for 2 check nodes and %d for 50, want the same", two, fifty)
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
