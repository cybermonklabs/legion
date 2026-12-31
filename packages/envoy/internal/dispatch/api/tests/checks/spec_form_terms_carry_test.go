//go:build testhooks

package checks_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
)

func carriedTermsBlock(question string, options ...string) string {
	block := ":::ask{#wind urgency=\"med\" multiple=\"false\"}\n" + question + "\n\n"
	for _, option := range options {
		block += "- " + option + "\n"
	}
	return block + ":::\n"
}

func carriedSpec(term, definition string, wind bool) string {
	spec := apitest.SpecWithTerms(apitest.TermLine(term, definition))
	if wind {
		spec += "\n## Wind\n\nThe winds that this spec names.\n"
	}
	return spec
}

func approvedWithABlock(t *testing.T, tree testserver.SpecFormTree, spec string, options ...string) (apitest.FormIssue, string) {
	t.Helper()
	const question = "Which wind does this spec use?"
	issue := apitest.CreateFormIssue(t, tree.Handler, tree.Outside, "Approved first", spec)
	apitest.InsertDecisionMarkdown(t, tree.Handler, issue.PrimaryArtifactID, carriedTermsBlock(question, options...), 2)
	testserver.AwaitSettled(t, tree.Database, issue.PrimaryArtifactID)
	asks := apitest.IndexedDecisionBlocks(t, tree.Handler, issue.Key, issue.PrimaryArtifactID, map[string]string{"wind": question})
	apitest.ApproveVersion(t, tree.Handler, issue.PrimaryArtifactID, "alice", 2)
	return issue, asks["wind"]
}

func answerTheBlock(t *testing.T, tree testserver.SpecFormTree, issue apitest.FormIssue, askID, chosen string) {
	t.Helper()
	apitest.AnswerDecisionBlock(t, tree.Handler, askID, "alice", []string{chosen}, "", nil)
	testserver.AwaitSettled(t, tree.Database, issue.PrimaryArtifactID)
	apitest.WaitForArtifactVersion(t, tree.Handler, issue.PrimaryArtifactID, 3)
}

func requireNoCarryOverATerm(t *testing.T, tree testserver.SpecFormTree, issue apitest.FormIssue, why string) {
	t.Helper()
	if got := approvedVersions(t, tree, issue.PrimaryArtifactID); len(got) != 1 || got[0] != 2 {
		t.Errorf("%s: the approved versions of %s are %v; want only version 2", why, issue.Key, got)
	}
	for _, finding := range specFormReadAtVersion(t, tree, issue.PrimaryArtifactID, 3).Findings {
		if finding.Rule == "term-second-definition" {
			return
		}
	}
	t.Errorf("%s: the read of version 3 of %s names no second definition", why, issue.Key)
}

func TestTheAnswerCarryLetsNoSecondDefinitionOfAListedTermThrough(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		why, term, definition string
		wind, carries         bool
	}{
		{"zephyr under Terms", "zephyr", "The warm wind of one harbour.", false, false},
		{"zephyr under Wind", "zephyr", "The warm wind of one harbour.", true, false},
		{"control, sirocco under Wind", "sirocco", "The hot wind of one desert.", true, true},
	} {
		t.Run(c.why, func(t *testing.T) {
			t.Parallel()
			tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
			x, ask := approvedWithABlock(t, tree, carriedSpec("mistral", "The cold north wind of one coast.", c.wind),
				apitest.TermLine(c.term, c.definition), "Other: Another wind.")
			y := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Defines zephyr", apitest.SpecWithTerms(apitest.TermLine("zephyr", "The west wind of one valley.")))
			apitest.ApproveFormDocument(t, tree.Handler, y.PrimaryArtifactID)
			apitest.ReparentFormIssue(t, tree.Handler, x.Key, tree.Root)
			listed := core.SpecFormTermForTest{Term: "zephyr", Definition: "The west wind of one valley.", Document: "spec.md", Version: 1, Issue: y.Key}
			if got, count := testserver.ListedOf(t, tree.Handler, y.PrimaryArtifactID, "zephyr"); count != 1 || got != listed {
				t.Fatalf("%s: control, before the answer: the list holds zephyr %d times, as %#v; want %#v", c.why, count, got, listed)
			}
			answerTheBlock(t, tree, x, ask, c.term)

			if got, count := testserver.ListedOf(t, tree.Handler, y.PrimaryArtifactID, "zephyr"); count != 1 || got != listed {
				t.Errorf("%s: after the answer, the list holds zephyr %d times, as %#v; want %#v", c.why, count, got, listed)
			}
			if read := testserver.SpecFormReadOf(t, tree.Handler, y.PrimaryArtifactID); read.FindingsTotal != 0 {
				t.Errorf("%s: the read of %s, whose zephyr the list holds, has findings %+v; want none", c.why, y.Key, read.Findings)
			}
			if c.carries {
				apitest.RequireReviewCarriedWith(t, tree.Handler, x.PrimaryArtifactID, 3, 2, apitest.AttributeRemovalSentence(2), nil)
				return
			}
			requireNoCarryOverATerm(t, tree, x, c.why)
		})
	}
}

func TestTheAnswerCarryApprovesNoVersionThatDefinesATermTwice(t *testing.T) {
	t.Parallel()
	cold := apitest.TermLine("bora", "The cold wind that falls from one mountain.")
	for _, c := range []struct {
		why, term     string
		second        string
		wind, carries bool
	}{
		{"bora twice under Terms", "levanter", apitest.TermLine("bora", "The dry wind of one winter coast."), false, false},
		{"bora under Terms of the spec, and bora as an option under Wind", "bora", apitest.TermLine("foehn", "The dry wind of one winter coast."), true, false},
		{"control, bora twice under Wind, which nothing defines", "levanter", apitest.TermLine("bora", "The dry wind of one winter coast."), true, true},
		{"control, bora and foehn under Wind", "levanter", apitest.TermLine("foehn", "The dry wind of one winter coast."), true, true},
	} {
		t.Run(c.why, func(t *testing.T) {
			t.Parallel()
			tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
			x, ask := approvedWithABlock(t, tree, carriedSpec(c.term, "The east wind of one sea.", c.wind), cold, c.second)
			apitest.ReparentFormIssue(t, tree.Handler, x.Key, tree.Root)
			answerTheBlock(t, tree, x, ask, "bora")
			if c.carries {
				apitest.RequireReviewCarriedWith(t, tree.Handler, x.PrimaryArtifactID, 3, 2, apitest.AttributeRemovalSentence(2), nil)
				return
			}
			requireNoCarryOverATerm(t, tree, x, c.why)
		})
	}
}

func TestTheCarryJudgesTheTermsOfEachDocumentOfTheRequestItWouldAnswer(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		term   string
		breaks bool
	}{
		{"lease", true},
		{"sirocco", false},
	} {
		t.Run(test.term, func(t *testing.T) {
			t.Parallel()
			tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
			issue := apitest.CreateFormIssue(t, tree.Handler, tree.Outside, "Keep each message", apitest.CarrySpec("Dispatch keeps each message."))
			verification := testserver.UploadFormDocument(t, tree.Handler, issue.Key, "verification.md",
				"# Verification\n\n## Terms\n\n- "+apitest.TermLine(test.term, apitest.OtherLease)+"\n")
			apitest.ReviewDocument(t, tree.Handler, issue.PrimaryArtifactID, "alice", "approved", "")
			apitest.ReviewDocument(t, tree.Handler, verification.ID, "alice", "approved", "")
			testserver.AgentEdit(t, tree.Handler, issue.PrimaryArtifactID, 2, apitest.ReplaceOp("Dispatch keeps each message.", "Dispatch stores each message."))
			request := testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, issue.PrimaryArtifactID, map[string]any{"include_verification": true})).Ask
			if len(request.Approval.Documents) != 2 {
				t.Fatalf("%s: the request names %+v, want the spec and the Verification document", test.term, request.Approval.Documents)
			}
			listed := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Defines lease", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.LeaseDefinition)))
			apitest.ApproveFormDocument(t, tree.Handler, listed.PrimaryArtifactID)
			apitest.ReparentFormIssue(t, tree.Handler, issue.Key, tree.Root)
			if got, count := testserver.ListedOf(t, tree.Handler, listed.PrimaryArtifactID, "lease"); count != 1 || got.Issue != listed.Key {
				t.Fatalf("%s: the list holds lease %d times, as %#v; want once, from %s", test.term, count, got, listed.Key)
			}
			if test.breaks {
				refused := answerFormApproval(t, tree.Handler, request.ID, docs.ApprovalOptionApprove, "")
				if refused.Code != http.StatusConflict {
					t.Fatalf("control: the person's own Approve of the request: status=%d body=%s, want 409", refused.Code, refused.Body.String())
				}
				body := apitest.DecodeBody[core.SpecFormErrorForTest](t, refused)
				if body.Code != "SPEC_FORM" || len(body.Findings) != 1 || body.Findings[0].Document != "verification.md" ||
					body.Findings[0].Rule != "term-second-definition" || body.Findings[0].Node != "lease" {
					t.Fatalf("control: the person's own Approve of the request is refused with %+v, want the second definition of lease in verification.md", body)
				}
			}

			testserver.AgentEdit(t, tree.Handler, issue.PrimaryArtifactID, 3, apitest.ReplaceOp("Dispatch stores each message.", "Dispatch keeps each message."))

			state := testserver.ReadBlockAsk(t, tree.Handler, request.ID).State
			if !test.breaks {
				apitest.RequireReviewCarriedWith(t, tree.Handler, issue.PrimaryArtifactID, 3, 1, apitest.RestoreSentence(1), &request.ID)
				if state != "answered" {
					t.Fatalf("%s: the request after the carry is %q, want answered", test.term, state)
				}
				return
			}
			if got := approvedVersions(t, tree, issue.PrimaryArtifactID); len(got) != 1 || got[0] != 1 {
				t.Errorf("%s: the approved versions of the spec are %v; want only version 1, which the person approved", test.term, got)
			}
			if state != "open" {
				t.Errorf("%s: the carry answered the request that names verification.md, which defines lease again: the request is %q, want open", test.term, state)
			}
		})
	}
}
