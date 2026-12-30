//go:build testhooks

package checks_test

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
)

func carryBlock(statement string) string {
	return fmt.Sprintf(":::ask{#which urgency=\"med\" multiple=\"false\"}\nWhich statement does this spec keep?\n\n"+
		"- **%s** `keep-comments` · under: `dispatch` · check: none\n- Keep it: The spec keeps the statement.\n:::\n", statement)
}

func carrySpec(statement string) string {
	return "# Spec\n\n:::requirement{#keep}\n" + statement + "\n:::\n"
}

func approvedVersions(t *testing.T, tree testserver.SpecFormTree, artifactID string) []int {
	t.Helper()
	var versions []int
	for _, review := range apitest.DocumentReviews(t, tree.Handler, artifactID) {
		if review.State == "approved" {
			versions = append(versions, review.Version)
		}
	}
	return versions
}

func answeredUnderTheRoot(t *testing.T, statement string) (testserver.SpecFormTree, string) {
	t.Helper()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	document := apitest.CreateFormIssue(t, tree.Handler, tree.Outside, "Keep each message", carrySpec("Dispatch keeps each message."))
	apitest.InsertDecisionMarkdown(t, tree.Handler, document.PrimaryArtifactID, carryBlock(statement), 2)
	testserver.AwaitSettled(t, tree.Database, document.PrimaryArtifactID)
	asks := apitest.IndexedDecisionBlocks(t, tree.Handler, document.Key, document.PrimaryArtifactID, map[string]string{"which": "Which statement does this spec keep?"})
	apitest.ApproveVersion(t, tree.Handler, document.PrimaryArtifactID, "alice", 2)
	apitest.ReparentFormIssue(t, tree.Handler, document.Key, tree.Root)
	apitest.AnswerDecisionBlock(t, tree.Handler, asks["which"], "alice", []string{"Keep it"}, "", nil)
	testserver.AwaitSettled(t, tree.Database, document.PrimaryArtifactID)
	apitest.WaitForArtifactVersion(t, tree.Handler, document.PrimaryArtifactID, 3)
	return tree, document.PrimaryArtifactID
}

// The person approves a spec and its Verification document outside every root, the agent changes
// the spec and requests approval of both, and the issue moves under a root, where the
// Verification document's claim breaks the form. The agent's edit then puts the approved spec
// text back: the restore carry would approve that version of the spec in her name and answer the
// request, which names both documents. An approval of that request covers both, so the carry
// judges both, as her own Approve does: it carries nothing, and the request stays open. The
// controls: her own Approve of the request is refused for the Verification document, and the same
// steps with a claim that keeps the form carry the spec's approval and answer the request, as
// they always did.
func TestTheCarryJudgesEachDocumentOfTheRequestItWouldAnswer(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		claim  string
		breaks bool
	}{
		{"The check passes when pull request #12 merges.", true},
		{"The check passes when the change merges.", false},
	} {
		t.Run(test.claim, func(t *testing.T) {
			t.Parallel()
			tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
			issue := apitest.CreateFormIssue(t, tree.Handler, tree.Outside, "Keep each message", carrySpec("Dispatch keeps each message."))
			verification := testserver.UploadFormDocument(t, tree.Handler, issue.Key, "verification.md", "# Verification\n\n:::check{#c-merge}\n"+test.claim+"\n:::\n")
			apitest.ReviewDocument(t, tree.Handler, issue.PrimaryArtifactID, "alice", "approved", "")
			apitest.ReviewDocument(t, tree.Handler, verification.ID, "alice", "approved", "")
			testserver.AgentEdit(t, tree.Handler, issue.PrimaryArtifactID, 2, apitest.ReplaceOp("Dispatch keeps each message.", "Dispatch stores each message."))
			request := testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, issue.PrimaryArtifactID, map[string]any{"include_verification": true})).Ask
			if len(request.Approval.Documents) != 2 {
				t.Fatalf("%q: the request names %+v, want the spec and the Verification document", test.claim, request.Approval.Documents)
			}
			apitest.ReparentFormIssue(t, tree.Handler, issue.Key, tree.Root)
			if broken := len(specFormReadAtVersion(t, tree, verification.ID, 1).Findings) > 0; broken != test.breaks {
				t.Fatalf("%q: verification.md version 1 under the root breaks the form: %t, want %t", test.claim, broken, test.breaks)
			}
			if test.breaks {
				refused := answerFormApproval(t, tree.Handler, request.ID, docs.ApprovalOptionApprove, "")
				if refused.Code != http.StatusConflict {
					t.Fatalf("control: the person's own Approve of the request: status=%d body=%s, want 409", refused.Code, refused.Body.String())
				}
				body := apitest.DecodeBody[core.SpecFormErrorForTest](t, refused)
				if body.Code != "SPEC_FORM" || len(body.Findings) != 1 || body.Findings[0].Document != "verification.md" || body.Findings[0].Version != 1 {
					t.Fatalf("control: the person's own Approve of the request is refused with %+v, want SPEC_FORM for verification.md version 1", body)
				}
			}

			testserver.AgentEdit(t, tree.Handler, issue.PrimaryArtifactID, 3, apitest.ReplaceOp("Dispatch stores each message.", "Dispatch keeps each message."))

			state := testserver.ReadBlockAsk(t, tree.Handler, request.ID).State
			if !test.breaks {
				apitest.RequireReviewCarriedWith(t, tree.Handler, issue.PrimaryArtifactID, 3, 1, apitest.RestoreSentence(1), &request.ID)
				if state != "answered" {
					t.Fatalf("%q: the request after the carry is %q, want answered", test.claim, state)
				}
				return
			}
			if got := approvedVersions(t, tree, issue.PrimaryArtifactID); len(got) != 1 || got[0] != 1 {
				t.Errorf("%q: the approved versions of the spec are %v; want only version 1, which the person approved", test.claim, got)
			}
			if state != "open" {
				t.Errorf("%q: the carry answered the request that names verification.md version 1, which breaks the form: the request is %q, want open", test.claim, state)
			}
		})
	}
}

func requireNoCarryOver(t *testing.T, tree testserver.SpecFormTree, artifactID string, fault testserver.FormFault, approved int) {
	t.Helper()
	findings := specFormReadAtVersion(t, tree, artifactID, 3).Findings
	if !slices.ContainsFunc(findings, func(finding core.SpecFormFindingForTest) bool { return string(finding.Rule) == fault.Rule }) {
		t.Errorf("the read of version 3 has findings %+v; want one of rule %q", findings, fault.Rule)
	}
	if got := approvedVersions(t, tree, artifactID); !slices.Equal(got, []int{approved}) {
		t.Errorf("the approved versions are %v; want only version %d, which the person approved: the carry approved a version that breaks the form", got, approved)
	}
}

// Each of the seven fixtures of v-form (formFaults) goes through the answer carry: the person
// approves, outside every root, a spec that holds a decision block whose option holds the
// fixture's broken text, the issue moves under a root, and the person answers the block. The
// version the answer writes breaks the form, so it stays unapproved. The control: a statement of
// two sentences of 25 words each, which no rule refuses, is carried, so the carry runs in this
// tree and no fixture passes for want of it.
// If this test fails because it is brittle, delete it.
func TestTheAnswerCarryApprovesNoVersionThatBreaksTheFormForEachFixture(t *testing.T) {
	t.Parallel()
	for _, fault := range testserver.FormFaults {
		t.Run(fault.Name, func(t *testing.T) {
			t.Parallel()
			tree, artifactID := answeredUnderTheRoot(t, fault.Broken)
			requireNoCarryOver(t, tree, artifactID, fault, 2)
		})
	}
	t.Run("the control: two sentences of 25 words each", func(t *testing.T) {
		t.Parallel()
		tree, artifactID := answeredUnderTheRoot(t, twentyFiveWords)
		if findings := specFormReadAtVersion(t, tree, artifactID, 3).Findings; len(findings) != 0 {
			t.Fatalf("the read of version 3 has findings %+v; want none", findings)
		}
		apitest.RequireReviewCarriedWith(t, tree.Handler, artifactID, 3, 2, apitest.AttributeRemovalSentence(2), nil)
	})
}

// Each of the seven fixtures of v-form goes through the restore carry: the person approves a spec
// that holds the fixture's broken text outside every root, the issue moves under a root, and the
// agent writes the fixture's clean text and then the broken text again. The version that holds the
// approved text again breaks the form, so it stays unapproved. The control: a statement of two
// sentences of 25 words each is carried, as above.
// If this test fails because it is brittle, delete it.
func TestTheRestoreCarryApprovesNoVersionThatBreaksTheFormForEachFixture(t *testing.T) {
	t.Parallel()
	restored := func(t *testing.T, fault testserver.FormFault, approved string) (testserver.SpecFormTree, string) {
		t.Helper()
		tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
		document := apitest.CreateFormIssue(t, tree.Handler, tree.Outside, "Restore "+fault.Name, fault.Document(approved))
		apitest.ReviewDocument(t, tree.Handler, document.PrimaryArtifactID, "alice", "approved", "")
		apitest.ReparentFormIssue(t, tree.Handler, document.Key, tree.Root)
		testserver.AgentEdit(t, tree.Handler, document.PrimaryArtifactID, 2, apitest.ReplaceOp(approved, fault.Clean))
		if findings := specFormReadAtVersion(t, tree, document.PrimaryArtifactID, 2).Findings; len(findings) != 0 {
			t.Fatalf("the read of version 2, the clean text, has findings %+v; want none", findings)
		}
		testserver.AgentEdit(t, tree.Handler, document.PrimaryArtifactID, 3, apitest.ReplaceOp(fault.Clean, approved))
		return tree, document.PrimaryArtifactID
	}
	for _, fault := range testserver.FormFaults {
		t.Run(fault.Name, func(t *testing.T) {
			t.Parallel()
			tree, artifactID := restored(t, fault, fault.Broken)
			requireNoCarryOver(t, tree, artifactID, fault, 1)
		})
	}
	t.Run("the control: two sentences of 25 words each", func(t *testing.T) {
		t.Parallel()
		control := testserver.FormFault{Name: "the control", Node: "show-person", Kind: specform.KindStatement, Clean: "Dispatch shows the person each question."}
		tree, artifactID := restored(t, control, twentyFiveWords)
		if findings := specFormReadAtVersion(t, tree, artifactID, 3).Findings; len(findings) != 0 {
			t.Fatalf("the read of version 3 has findings %+v; want none", findings)
		}
		apitest.RequireReviewCarriedWith(t, tree.Handler, artifactID, 3, 1, apitest.RestoreSentence(1), nil)
	})
}

func specFormReadAtVersion(t *testing.T, tree testserver.SpecFormTree, artifactID string, version int) documents.SpecFormReadForTest {
	t.Helper()
	response := apitest.DispatchRequest(t, tree.Handler, "GET", fmt.Sprintf("/api/v1/artifacts/%s/spec-form?version=%d", artifactID, version), nil, "alice")
	if response.Code != 200 {
		t.Fatalf("read the form of version %d of %s: status=%d body=%s", version, artifactID, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[documents.SpecFormReadForTest](t, response)
}
