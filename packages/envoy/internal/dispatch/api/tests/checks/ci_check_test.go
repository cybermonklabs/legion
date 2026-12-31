//go:build testhooks

package checks_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
)

const ciCheckRecordedRule = "this check already holds a recorded result, so it does not become CI's; write a new check block under a new id and delete this one"

func ciCheckRefusal(id, rule string) string {
	return ciCheckRefusalOf(id, apitest.CiCheckRun, rule)
}

func ciCheckRefusalOf(id, value, rule string) string {
	return "check " + id + ` (ci_check "` + value + `"): ` + rule
}

var ciCheckSelfDependentNames = []string{
	"Dispatch verification", "Legion verification", "legion-verdict",
	"Legion merge order", "merge-window", "merge-bot",
}

const ciCheckSelfDependentRule = "ci_check names a check that Dispatch's or Legion's own processes post " +
	"(Dispatch verification, Legion verification, legion-verdict, Legion merge order, merge-window or merge-bot), " +
	"which is no CI evidence of a check"

func ciCheckSelfDependentMarkdown(name string) string {
	return apitest.CiCheckOrdinary + ` ci_check="` + name + `"`
}

// Each tool spec that tells an agent which checks prove nothing lists every check that Dispatch's or
// Legion's own processes post, as one list (checknames.DispatchWrittenList), so a spec that leaves a
// name out of its list fails even where it names that check elsewhere: the tool specs that carry the
// ci_check rule or the CHECK_PROVED_BY_CI rule, in their own description or an argument's. Those
// specs are generated from a second copy of the names (SELF_POSTED_CHECKS in
// packages/contracts/src/dispatch-tools.ts), which this test holds to checknames; the route texts
// are built from checknames.DispatchWrittenList itself.
func TestTheToolDescriptionsNameEverySelfPostedCheck(t *testing.T) {
	t.Parallel()
	for _, name := range ciCheckSelfDependentNames {
		if !checknames.DispatchWritten(name) {
			t.Fatalf("checknames.DispatchWritten(%q) = false, want the list to hold only self-posted checks", name)
		}
	}
	list := checknames.DispatchWrittenList()
	for _, name := range ciCheckSelfDependentNames {
		if !strings.Contains(list, name) {
			t.Fatalf("checknames.DispatchWrittenList() = %q, want it to name %q", list, name)
		}
	}
	requireList := func(surface, description string) {
		t.Helper()
		if description == "" {
			t.Errorf("%s has no description", surface)
			return
		}
		if !strings.Contains(description, "("+list+")") {
			t.Errorf("%s's description does not list (%s)", surface, list)
		}
	}
	tools := make(map[string]string, len(toolspec.DispatchTools))
	for _, tool := range toolspec.DispatchTools {
		texts := []string{tool.Description}
		for _, argument := range tool.Arguments {
			texts = append(texts, argument.Description)
		}
		tools[tool.Name] = strings.Join(texts, "\n")
	}
	for _, name := range []string{"dispatch_issue", "dispatch_artifact", "dispatch_doc_edit", "dispatch_result", "dispatch_results"} {
		requireList("the tool "+name, tools[name])
	}
}

var ciCheckBreaks = []struct {
	name       string
	markdown   string
	attributes map[string]any
	rule       string
}{
	{
		name:       "a run",
		markdown:   `run="go test ./..." ` + apitest.CiCheckKept,
		attributes: map[string]any{"run": "go test ./...", "negative_control": apitest.CiCheckNegativeControl, "ci_check": apitest.CiCheckRun},
		rule:       "a check proved by CI carries no run",
	},
	{
		name:       "a when of after_merge",
		markdown:   `when="after_merge" ` + apitest.CiCheckKept,
		attributes: map[string]any{"when": "after_merge", "negative_control": apitest.CiCheckNegativeControl, "ci_check": apitest.CiCheckRun},
		rule:       "ci_check takes when of before_merge",
	},
	{
		name:       "no negative control",
		markdown:   `ci_check="` + apitest.CiCheckRun + `"`,
		attributes: map[string]any{"ci_check": apitest.CiCheckRun},
		rule:       "a check proved by CI names its negative control",
	},
}

// Each rule a check carrying ci_check keeps is refused on every route that writes a document, 400
// INVALID_CI_CHECK naming the block and the rule, never INVALID_OP on the edit route: an issue
// whose spec holds it, a new document, a replacement, an inserted block, a retype setting its
// attributes and a rebuild from markdown. A ci_check naming a check that Dispatch's or Legion's
// own processes post is refused the same way, each name on one route, so every route refuses a
// name and every name is refused. Nothing of a refused write is stored, and a check that keeps
// every rule is written and reads back with its ci_check.
func TestEveryDocumentWriteRefusesACICheckThatBreaksARule(t *testing.T) {
	t.Parallel()
	handler, _, broken := testserver.NewBrokenTestServer(t)
	issue := apitest.CreateInteractionIssue(t, handler, "CIC", "CI checks", "A spec\n")
	verification := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.CiCheckBlock("c1", apitest.CiCheckOrdinary))
	id := verification.Artifact.ID
	before := testserver.DocumentMarkdown(t, handler, id)

	routes := []struct {
		label, block string
		write        func(t *testing.T, markdown string, attributes map[string]any) *httptest.ResponseRecorder
	}{
		{"an issue whose spec holds it", "c2", func(t *testing.T, markdown string, _ map[string]any) *httptest.ResponseRecorder {
			return apitest.CreateIssueRequest(t, handler, map[string]any{"project": "CIC", "title": "Refused", "spec": apitest.CiCheckBlock("c2", markdown)})
		}},
		{"a new document holding it", "c2", func(t *testing.T, markdown string, _ map[string]any) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
				"name": "other.md", "content": apitest.CiCheckBlock("c2", markdown),
			}, "alice")
		}},
		{"a replacement adding it", "c2", func(t *testing.T, markdown string, _ map[string]any) *httptest.ResponseRecorder {
			return apitest.UploadVerification(t, handler, issue.Key, before+"\n"+apitest.CiCheckBlock("c2", markdown))
		}},
		{"an inserted block", "c2", func(t *testing.T, markdown string, _ map[string]any) *httptest.ResponseRecorder {
			return apitest.ApplyOp(t, handler, id, map[string]any{"op": "insert", "after": "end", "markdown": apitest.CiCheckBlock("c2", markdown)})
		}},
		{"a retype setting its attributes", "c1", func(t *testing.T, _ string, attributes map[string]any) *httptest.ResponseRecorder {
			return apitest.ApplyOp(t, handler, id, map[string]any{"op": "retype", "block": "c1", "type": "check", "attributes": attributes})
		}},
		{"a rebuild from markdown", "c2", func(t *testing.T, markdown string, _ map[string]any) *httptest.ResponseRecorder {
			broken.FailNextLoad(id)
			return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+id+"/rebuild",
				map[string]any{"markdown": before + "\n" + apitest.CiCheckBlock("c2", markdown)}, "alice")
		}},
	}
	refuses := func(t *testing.T, route int, markdown string, attributes map[string]any, refusal func(blockID string) string) {
		t.Helper()
		write := routes[route]
		apitest.ExpectRefusal(t, write.label, write.write(t, markdown, attributes), http.StatusBadRequest, "INVALID_CI_CHECK", refusal(write.block))
		if after := testserver.DocumentMarkdown(t, handler, id); after != before {
			t.Fatalf("verification.md after %s was refused = %q, want %q unchanged", write.label, after, before)
		}
	}
	for _, test := range ciCheckBreaks {
		t.Run(test.name, func(t *testing.T) {
			for route := range routes {
				refuses(t, route, test.markdown, test.attributes, func(blockID string) string { return ciCheckRefusal(blockID, test.rule) })
			}
		})
	}
	if len(ciCheckSelfDependentNames) < len(routes) {
		t.Fatalf("%d self-posted names for %d routes, want a name for each route", len(ciCheckSelfDependentNames), len(routes))
	}
	for index, name := range ciCheckSelfDependentNames {
		route := index % len(routes)
		t.Run("a ci_check of "+name+" in "+routes[route].label, func(t *testing.T) {
			attributes := map[string]any{"negative_control": apitest.CiCheckNegativeControl, "ci_check": name}
			refuses(t, route, ciCheckSelfDependentMarkdown(name), attributes, func(blockID string) string {
				return ciCheckRefusalOf(blockID, name, ciCheckSelfDependentRule)
			})
		})
	}

	if response := apitest.ApplyOp(t, handler, id, map[string]any{
		"op": "insert", "after": "end", "markdown": apitest.CiCheckBlock("c2", apitest.CiCheckKept),
	}); response.Code != http.StatusOK {
		t.Fatalf("insert a check that keeps every rule: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
	if check := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "c2"); check.CICheck != apitest.CiCheckRun {
		t.Fatalf("the written check reads back %+v, want ci_check %q", check, apitest.CiCheckRun)
	}
}

// A check whose ci_check names ci-ok, the verdict over every job of a run, is refused on every
// route that writes a document, 400 INVALID_CI_CHECK naming the block and the rule, and nothing of
// the refused write is stored: the same routes as TestEveryDocumentWriteRefusesACICheckThatBreaksARule.
func TestEveryDocumentWriteRefusesACICheckNamingCIOK(t *testing.T) {
	t.Parallel()
	handler, _, broken := testserver.NewBrokenTestServer(t)
	issue := apitest.CreateInteractionIssue(t, handler, "CIOK", "CI checks naming ci-ok", "A spec\n")
	verification := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.CiCheckBlock("c1", apitest.CiCheckOrdinary))
	id := verification.Artifact.ID
	before := testserver.DocumentMarkdown(t, handler, id)
	const rule = "ci_check names the job that runs the check, never ci-ok, which judges every job of a run and passes on a run that tested nothing"
	for _, ciOK := range []string{"ci-ok", "ci-ok (dispatch)"} {
		t.Run(ciOK, func(t *testing.T) {
			markdown := `negative_control="` + apitest.CiCheckNegativeControl + `" ci_check="` + ciOK + `"`
			added := before + "\n" + apitest.CiCheckBlock("c2", markdown)
			refusal := func(block string) string { return "check " + block + ` (ci_check "` + ciOK + `"): ` + rule }
			want := refusal("c2")
			apitest.ExpectRefusal(t, "an issue whose spec holds it", apitest.CreateIssueRequest(t, handler, map[string]any{
				"project": "CIOK", "title": "Refused", "spec": apitest.CiCheckBlock("c2", markdown),
			}), http.StatusBadRequest, "INVALID_CI_CHECK", want)
			apitest.ExpectRefusal(t, "a new document holding it", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
				"name": "other.md", "content": apitest.CiCheckBlock("c2", markdown),
			}, "alice"), http.StatusBadRequest, "INVALID_CI_CHECK", want)
			apitest.ExpectRefusal(t, "a replacement adding it", apitest.UploadVerification(t, handler, issue.Key, added),
				http.StatusBadRequest, "INVALID_CI_CHECK", want)
			apitest.ExpectRefusal(t, "an inserted block", apitest.ApplyOp(t, handler, id, map[string]any{
				"op": "insert", "after": "end", "markdown": apitest.CiCheckBlock("c2", markdown),
			}), http.StatusBadRequest, "INVALID_CI_CHECK", want)
			apitest.ExpectRefusal(t, "a retype setting its attributes", apitest.ApplyOp(t, handler, id, map[string]any{
				"op": "retype", "block": "c1", "type": "check",
				"attributes": map[string]any{"negative_control": apitest.CiCheckNegativeControl, "ci_check": ciOK},
			}), http.StatusBadRequest, "INVALID_CI_CHECK", refusal("c1"))
			broken.FailNextLoad(id)
			apitest.ExpectRefusal(t, "a rebuild from markdown", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+id+"/rebuild",
				map[string]any{"markdown": added}, "alice"), http.StatusBadRequest, "INVALID_CI_CHECK", want)
			if after := testserver.DocumentMarkdown(t, handler, id); after != before {
				t.Fatalf("verification.md after refused writes = %q, want %q unchanged", after, before)
			}
		})
	}
}

// A check holding a recorded result does not become CI's: giving it a ci_check is refused with the
// fourth rule through a replacement, a retype and a rebuild, and so is a new block written under
// its id once it is deleted, since the results still stand against that id. A ci_check on a fresh
// block id of the same document is written.
func TestACICheckOnACheckHoldingAResultIsRefused(t *testing.T) {
	t.Parallel()
	handler, _, broken := testserver.NewBrokenTestServer(t)
	issue := apitest.CreateInteractionIssue(t, handler, "CIR", "CI checks", "A spec\n")
	verification := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.CiCheckBlock("c1", apitest.CiCheckOrdinary))
	id := verification.Artifact.ID
	if recorded := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("c1", "pass", apitest.HeadCommit, nil)); recorded.Code != http.StatusCreated {
		t.Fatalf("record a result against c1: status=%d body=%s", recorded.Code, recorded.Body.String())
	}
	before := testserver.DocumentMarkdown(t, handler, id)
	want := ciCheckRefusal("c1", ciCheckRecordedRule)

	apitest.ExpectRefusal(t, "a replacement giving it a ci_check", apitest.UploadVerification(t, handler, issue.Key, apitest.CiCheckBlock("c1", apitest.CiCheckKept)),
		http.StatusBadRequest, "INVALID_CI_CHECK", want)
	apitest.ExpectRefusal(t, "a retype giving it a ci_check", apitest.ApplyOp(t, handler, id, map[string]any{
		"op": "retype", "block": "c1", "type": "check",
		"attributes": map[string]any{"negative_control": apitest.CiCheckNegativeControl, "ci_check": apitest.CiCheckRun},
	}), http.StatusBadRequest, "INVALID_CI_CHECK", want)
	broken.FailNextLoad(id)
	apitest.ExpectRefusal(t, "a rebuild giving it a ci_check", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+id+"/rebuild",
		map[string]any{"markdown": apitest.CiCheckBlock("c1", apitest.CiCheckKept)}, "alice"), http.StatusBadRequest, "INVALID_CI_CHECK", want)
	if after := testserver.DocumentMarkdown(t, handler, id); after != before {
		t.Fatalf("verification.md after refused writes = %q, want %q unchanged", after, before)
	}

	if response := apitest.ApplyOp(t, handler, id, map[string]any{
		"op": "insert", "after": "end", "markdown": apitest.CiCheckBlock("c3", apitest.CiCheckKept),
	}); response.Code != http.StatusOK {
		t.Fatalf("a ci_check on a fresh block id: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
	if check := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "c3"); check.CICheck != apitest.CiCheckRun || len(check.Results) != 0 {
		t.Fatalf("the fresh check reads %+v, want ci_check %q and no result", check, apitest.CiCheckRun)
	}

	if response := apitest.ApplyOp(t, handler, id, map[string]any{"op": "delete", "block": "c1"}); response.Code != http.StatusOK {
		t.Fatalf("delete c1: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
	apitest.ExpectRefusal(t, "a new block under the old id", apitest.ApplyOp(t, handler, id, map[string]any{
		"op": "insert", "after": "end", "markdown": apitest.CiCheckBlock("c1", apitest.CiCheckKept),
	}), http.StatusBadRequest, "INVALID_CI_CHECK", want)
}

// A block another writer left breaking a rule - a browser's, which settlement repairs - refuses no
// write that leaves it as it is: an edit of another block and a replacement that carries it on
// unchanged are both written. A write that changes it is held to the rules.
func TestAnEditBesideABrokenCICheckIsNotRefused(t *testing.T) {
	t.Parallel()
	documents, handler, _ := testserver.BrowserDocumentService(t)
	issue := apitest.CreateInteractionIssue(t, handler, "CIB", "CI checks", "A spec\n")
	verification := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", "Intro.\n\n"+apitest.CiCheckBlock("c1", apitest.CiCheckOrdinary))
	id := verification.Artifact.ID
	apitest.WriteBrowserDocument(t, documents, id, "Intro.\n\n"+apitest.CiCheckBlock("c1", ciCheckBreaks[0].markdown))

	if response := apitest.ApplyOp(t, handler, id, map[string]any{"op": "replace", "find": "Intro.", "with": "Introduction."}); response.Code != http.StatusOK {
		t.Fatalf("an edit beside the broken check: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
	current := testserver.DocumentMarkdown(t, handler, id)
	if !strings.Contains(current, `ci_check="`+apitest.CiCheckRun+`"`) || !strings.Contains(current, "Introduction.") {
		t.Fatalf("verification.md after the edit = %q, want the edit beside the broken check", current)
	}
	if response := apitest.UploadVerification(t, handler, issue.Key, strings.Replace(current, "Introduction.", "Intro again.", 1)); response.Code != http.StatusCreated {
		t.Fatalf("a replacement carrying the broken check on: status=%d body=%s, want 201", response.Code, response.Body.String())
	}

	apitest.ExpectRefusal(t, "a retype changing the broken check's run", apitest.ApplyOp(t, handler, id, map[string]any{
		"op": "retype", "block": "c1", "type": "check",
		"attributes": map[string]any{"run": "go test ./internal/...", "negative_control": apitest.CiCheckNegativeControl, "ci_check": apitest.CiCheckRun},
	}), http.StatusBadRequest, "INVALID_CI_CHECK", ciCheckRefusal("c1", ciCheckBreaks[0].rule))
}

// A check carrying neither ci_check nor a run, one whose ci_check is blank, which names no
// check run, and one whose run and negative control carry spaces around them store and take a
// result as every check did before ci_check: the spaces the rules trim from what they read stay
// in what the results read shows (spec R7). None of them carries ci_repo, and the results read
// serves none for any of them.
func TestACheckWithNeitherCICheckNorRunStoresAsToday(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "CIN", "Ordinary checks", "A spec\n")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		":::check{#c1}\nThe server builds at the head.\n:::\n\n"+apitest.CiCheckBlock("c2", `run="go test ./..." ci_check=" "`)+"\n"+
			apitest.CiCheckBlock("c3", `run="  go test ./...  " negative_control=" Break it. "`))
	read := apitest.ReadResults(t, handler, issue.Key)
	if check := apitest.CheckOf(t, read, "c1"); check.CICheck != "" || check.Run != "" || check.NegativeControl != "" || check.When != "before_merge" {
		t.Fatalf("the bare check reads %+v, want no ci_check, run or negative control, when before_merge", check)
	}
	if check := apitest.CheckOf(t, read, "c2"); strings.TrimSpace(check.CICheck) != "" || check.Run != "go test ./..." {
		t.Fatalf("the check with a blank ci_check reads %+v, want its run and a blank ci_check", check)
	}
	if check := apitest.CheckOf(t, read, "c3"); check.Run != "  go test ./...  " || check.NegativeControl != " Break it. " {
		t.Fatalf("the check with spaced attributes reads %+v, want its run and negative control as written", check)
	}
	served := servedCheckMembers(t, handler, issue.Key)
	for _, id := range []string{"c1", "c2", "c3"} {
		requireCheckMember(t, served, id, "ci_repo", "")
	}
	for _, id := range []string{"c1", "c2", "c3"} {
		if recorded := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody(id, "pass", apitest.HeadCommit, nil)); recorded.Code != http.StatusCreated {
			t.Fatalf("record a result against %s: status=%d body=%s, want 201", id, recorded.Code, recorded.Body.String())
		}
	}
}

type ciCheckRefusalEvent struct {
	BlockID   string `json:"block_id"`
	Reason    string `json:"reason"`
	BlockType string `json:"block_type"`
}

func ciCheckRefusalEvents(t *testing.T, handler http.Handler, issueKey string) []ciCheckRefusalEvent {
	t.Helper()
	var found []ciCheckRefusalEvent
	for _, event := range apitest.IssueEventsOfType(t, handler, issueKey, "block.invalid") {
		var payload ciCheckRefusalEvent
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatalf("decode block.invalid payload %s: %v", event.Payload, err)
		}
		found = append(found, payload)
	}
	return found
}

// A browser peer's write is never refused, so the room's settlement refuses it: each check block
// the peer wrote with a ci_check that breaks a rule - a run, a when of after_merge, no negative
// control, a result already recorded against it, and a ci_check naming a check that Dispatch's or
// Legion's own processes post - reads back without its ci_check, and one block.invalid names the
// block, the rule and block_type check. A check keeping every rule keeps its ci_check. A second
// settlement, after the peer edits elsewhere, repairs nothing again.
func TestSettlementRefusesEachBrokenCICheckABrowserPeerWrites(t *testing.T) {
	t.Parallel()
	documents, handler, _ := testserver.BrowserDocumentService(t)
	issue := apitest.CreateInteractionIssue(t, handler, "CIS", "CI checks", "A spec\n")
	verification := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.CiCheckBlock("c1", apitest.CiCheckOrdinary))
	id := verification.Artifact.ID
	if recorded := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("c1", "pass", apitest.HeadCommit, nil)); recorded.Code != http.StatusCreated {
		t.Fatalf("record a result against c1: status=%d body=%s", recorded.Code, recorded.Body.String())
	}
	written := []string{apitest.CiCheckBlock("c1", apitest.CiCheckKept)}
	want := []ciCheckRefusalEvent{{BlockID: "c1", Reason: ciCheckRecordedRule, BlockType: "check"}}
	for index, test := range ciCheckBreaks {
		blockID := "c" + string(rune('2'+index))
		written = append(written, apitest.CiCheckBlock(blockID, test.markdown))
		want = append(want, ciCheckRefusalEvent{BlockID: blockID, Reason: test.rule, BlockType: "check"})
	}
	for index, name := range ciCheckSelfDependentNames {
		blockID := "self-proof-" + strconv.Itoa(index+1)
		written = append(written, apitest.CiCheckBlock(blockID, ciCheckSelfDependentMarkdown(name)))
		want = append(want, ciCheckRefusalEvent{BlockID: blockID, Reason: ciCheckSelfDependentRule, BlockType: "check"})
	}
	written = append(written, apitest.CiCheckBlock("c5", apitest.CiCheckKept))
	apitest.WriteBrowserDocument(t, documents, id, strings.Join(written, "\n"))

	assertSettled := func(stage string) {
		t.Helper()
		if err := documents.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
			t.Fatalf("%s: settle the issue's documents: %v", stage, err)
		}
		if got := ciCheckRefusalEvents(t, handler, issue.Key); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: block.invalid events = %+v, want %+v", stage, got, want)
		}
		read := apitest.ReadResults(t, handler, issue.Key)
		for _, refusal := range want {
			blockID := refusal.BlockID
			if check := apitest.CheckOf(t, read, blockID); check.CICheck != "" {
				t.Fatalf("%s: %s reads %+v, want it without its ci_check", stage, blockID, check)
			}
		}
		if check := apitest.CheckOf(t, read, "c5"); check.CICheck != apitest.CiCheckRun {
			t.Fatalf("%s: c5 reads %+v, want its ci_check %q kept", stage, check, apitest.CiCheckRun)
		}
		if text := testserver.DocumentMarkdown(t, handler, id); strings.Count(text, "ci_check=") != 1 {
			t.Fatalf("%s: verification.md = %q, want c5's ci_check alone", stage, text)
		}
	}
	assertSettled("the browser's write settled")

	apitest.WriteBrowserDocument(t, documents, id, testserver.DocumentMarkdown(t, handler, id)+"\nLater.\n")
	assertSettled("an edit elsewhere settled")
}

const ciRepoWidgets = `ci_repo="acme/widgets"`

const ciRepoRuleRepository = "ci_repo names one GitHub repository as owner/repo"

func ciRepoRefusal(id, repo, rule string) string {
	return "check " + id + ` (ci_repo "` + repo + `"): ` + rule
}

var ciRepoBreaks = []struct {
	name       string
	repo       string
	markdown   string
	attributes map[string]any
	rule       string
}{
	{
		name:       "an owner alone",
		repo:       "acme",
		markdown:   apitest.CiCheckKept + ` ci_repo="acme"`,
		attributes: map[string]any{"negative_control": apitest.CiCheckNegativeControl, "ci_check": apitest.CiCheckRun, "ci_repo": "acme"},
		rule:       ciRepoRuleRepository,
	},
	{
		name:       "a path past the name",
		repo:       "acme/widgets/extra",
		markdown:   apitest.CiCheckKept + ` ci_repo="acme/widgets/extra"`,
		attributes: map[string]any{"negative_control": apitest.CiCheckNegativeControl, "ci_check": apitest.CiCheckRun, "ci_repo": "acme/widgets/extra"},
		rule:       ciRepoRuleRepository,
	},
	{
		name:       "a name of ..",
		repo:       "acme/..",
		markdown:   apitest.CiCheckKept + ` ci_repo="acme/.."`,
		attributes: map[string]any{"negative_control": apitest.CiCheckNegativeControl, "ci_check": apitest.CiCheckRun, "ci_repo": "acme/.."},
		rule:       ciRepoRuleRepository,
	},
}

// Each rule of ci_repo is refused on every route that writes a document, as each rule of a check
// CI proves is (TestEveryDocumentWriteRefusesACICheckThatBreaksARule): 400 INVALID_CI_CHECK
// naming the block, its ci_repo and the rule. Nothing of a refused write is stored, and a check
// whose ci_check and ci_repo keep every rule reads back under this build's own manifest.
func TestEveryDocumentWriteRefusesACIRepoThatBreaksARule(t *testing.T) {
	t.Parallel()
	handler, _, broken := testserver.NewBrokenTestServer(t)
	issue := apitest.CreateInteractionIssue(t, handler, "CIP", "CI repositories", "A spec\n")
	verification := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.CiCheckBlock("c1", apitest.CiCheckOrdinary))
	id := verification.Artifact.ID
	before := testserver.DocumentMarkdown(t, handler, id)

	for _, test := range ciRepoBreaks {
		t.Run(test.name, func(t *testing.T) {
			added := before + "\n" + apitest.CiCheckBlock("c2", test.markdown)
			want := ciRepoRefusal("c2", test.repo, test.rule)
			apitest.ExpectRefusal(t, "an issue whose spec holds it", apitest.CreateIssueRequest(t, handler, map[string]any{
				"project": "CIP", "title": "Refused", "spec": apitest.CiCheckBlock("c2", test.markdown),
			}), http.StatusBadRequest, "INVALID_CI_CHECK", want)
			apitest.ExpectRefusal(t, "a new document holding it", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
				"name": "other.md", "content": apitest.CiCheckBlock("c2", test.markdown),
			}, "alice"), http.StatusBadRequest, "INVALID_CI_CHECK", want)
			apitest.ExpectRefusal(t, "a replacement adding it", apitest.UploadVerification(t, handler, issue.Key, added),
				http.StatusBadRequest, "INVALID_CI_CHECK", want)
			apitest.ExpectRefusal(t, "an inserted block", apitest.ApplyOp(t, handler, id, map[string]any{
				"op": "insert", "after": "end", "markdown": apitest.CiCheckBlock("c2", test.markdown),
			}), http.StatusBadRequest, "INVALID_CI_CHECK", want)
			apitest.ExpectRefusal(t, "a retype setting its attributes", apitest.ApplyOp(t, handler, id, map[string]any{
				"op": "retype", "block": "c1", "type": "check", "attributes": test.attributes,
			}), http.StatusBadRequest, "INVALID_CI_CHECK", ciRepoRefusal("c1", test.repo, test.rule))
			broken.FailNextLoad(id)
			apitest.ExpectRefusal(t, "a rebuild from markdown", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+id+"/rebuild",
				map[string]any{"markdown": added}, "alice"), http.StatusBadRequest, "INVALID_CI_CHECK", want)
			if after := testserver.DocumentMarkdown(t, handler, id); after != before {
				t.Fatalf("verification.md after refused writes = %q, want %q unchanged", after, before)
			}
		})
	}

	if response := apitest.ApplyOp(t, handler, id, map[string]any{
		"op": "insert", "after": "end", "markdown": apitest.CiCheckBlock("c2", apitest.CiCheckKept+" "+ciRepoWidgets),
	}); response.Code != http.StatusOK {
		t.Fatalf("insert a check whose ci_check and ci_repo keep every rule: status=%d body=%s, want 200", response.Code, response.Body.String())
	}

	checks := servedCheckMembers(t, handler, issue.Key)
	requireCheckMember(t, checks, "c2", "ci_repo", `"acme/widgets"`)
	requireCheckMember(t, checks, "c2", "ci_check", `"`+apitest.CiCheckRun+`"`)
	requireCheckMember(t, checks, "c1", "ci_repo", "")
}

// This build creates ci_repo in a document that holds none. The repository scope survives edits
// beside the check and removal of CI derivation, while a malformed repository stays refused.
func TestThisBuildHoldsTheCIRepoRulesInADocumentThatHoldsOne(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "CIT", "Check repositories", "A spec\n")
	verification := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		"Intro.\n\n"+apitest.CiCheckBlock("c1", apitest.CiCheckKept))
	id := verification.Artifact.ID
	before := testserver.DocumentMarkdown(t, handler, id)
	withRepo := before + "\n" + apitest.CiCheckBlock("c2", apitest.CiCheckKept+" "+ciRepoWidgets)
	if response := apitest.UploadVerification(t, handler, issue.Key, withRepo); response.Code != http.StatusCreated {
		t.Fatalf("this build adding ci_repo to a document that holds none: status=%d body=%s, want 201", response.Code, response.Body.String())
	}
	if response := apitest.ApplyOp(t, handler, id, map[string]any{"op": "replace", "find": "Intro.", "with": "Introduction."}); response.Code != http.StatusOK {
		t.Fatalf("edit beside scoped check: status=%d body=%s", response.Code, response.Body.String())
	}
	if response := apitest.ApplyOp(t, handler, id, map[string]any{
		"op": "retype", "block": "c2", "type": "check",
		"attributes": map[string]any{"run": "Read the source head.", "negative_control": apitest.CiCheckNegativeControl, "ci_repo": "acme/widgets"},
	}); response.Code != http.StatusOK {
		t.Fatalf("remove CI derivation while retaining applicability: status=%d body=%s", response.Code, response.Body.String())
	}
	held := testserver.DocumentMarkdown(t, handler, id)
	if !strings.Contains(held, "Introduction.") {
		t.Fatalf("the unrelated edit was lost: %s", held)
	}
	requireCheckMember(t, servedCheckMembers(t, handler, issue.Key), "c2", "ci_repo", `"acme/widgets"`)
	requireCheckMember(t, servedCheckMembers(t, handler, issue.Key), "c2", "ci_check", "")
	apitest.ExpectRefusal(t, "a replacement making ci_repo no repository",
		apitest.UploadVerification(t, handler, issue.Key, strings.Replace(held, ciRepoWidgets, `ci_repo="acme"`, 1)),
		http.StatusBadRequest, "INVALID_CI_CHECK", ciRepoRefusal("c2", "acme", ciRepoRuleRepository))
	if after := testserver.DocumentMarkdown(t, handler, id); after != held {
		t.Fatalf("a refused write changed the document: %q, want %q", after, held)
	}
}

// Settlement validates repository scope independently: an ordinary check keeps its valid
// scope, a malformed repository is removed, and removing broken CI derivation leaves
// valid scope intact. A second settlement repairs nothing again.
func TestSettlementRefusesEachBrokenCIRepoABrowserPeerWrites(t *testing.T) {
	t.Parallel()
	documents, handler, _ := testserver.BrowserDocumentService(t)
	issue := apitest.CreateInteractionIssue(t, handler, "CIU", "CI repositories", "A spec\n")
	verification := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.CiCheckBlock("c1", apitest.CiCheckOrdinary))
	id := verification.Artifact.ID
	want := []ciCheckRefusalEvent{
		{BlockID: "c2", Reason: ciRepoRuleRepository, BlockType: "check"},
		{BlockID: "c3", Reason: ciCheckBreaks[0].rule, BlockType: "check"},
	}
	settle := func(stage string) {
		t.Helper()
		if err := documents.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
			t.Fatalf("%s: settle the issue's documents: %v", stage, err)
		}
	}
	assertSettled := func(stage string) {
		t.Helper()
		if got := ciCheckRefusalEvents(t, handler, issue.Key); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: block.invalid events = %+v, want %+v", stage, got, want)
		}
		checks := servedCheckMembers(t, handler, issue.Key)
		requireCheckMember(t, checks, "c2", "ci_repo", "")
		for _, blockID := range []string{"c1", "c3"} {
			requireCheckMember(t, checks, blockID, "ci_repo", `"acme/widgets"`)
		}
		requireCheckMember(t, checks, "c1", "ci_check", "")
		requireCheckMember(t, checks, "c2", "ci_check", `"`+apitest.CiCheckRun+`"`)
		requireCheckMember(t, checks, "c3", "ci_check", "")
		requireCheckMember(t, checks, "c4", "ci_check", `"`+apitest.CiCheckRun+`"`)
		requireCheckMember(t, checks, "c4", "ci_repo", `"acme/widgets"`)
		if text := testserver.DocumentMarkdown(t, handler, id); strings.Count(text, "ci_repo=") != 3 || strings.Count(text, "ci_check=") != 2 {
			t.Fatalf("%s: verification.md = %q, want c1, c3 and c4 scoped, and c2 and c4 CI-derived", stage, text)
		}
	}

	apitest.WriteBrowserDocument(t, documents, id, strings.Join([]string{
		apitest.CiCheckBlock("c1", apitest.CiCheckOrdinary+" "+ciRepoWidgets),
		apitest.CiCheckBlock("c2", apitest.CiCheckKept+` ci_repo="acme"`),
		apitest.CiCheckBlock("c3", ciCheckBreaks[0].markdown+" "+ciRepoWidgets),
		apitest.CiCheckBlock("c4", apitest.CiCheckKept+" "+ciRepoWidgets),
	}, "\n"))
	settle("the browser's write")
	assertSettled("the browser's write settled")

	apitest.WriteBrowserDocument(t, documents, id, testserver.DocumentMarkdown(t, handler, id)+"\nLater.\n")
	settle("an edit elsewhere")
	assertSettled("an edit elsewhere settled")
}
