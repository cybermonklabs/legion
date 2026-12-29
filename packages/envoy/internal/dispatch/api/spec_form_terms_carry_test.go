package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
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
	spec := specWithTerms(termLine(term, definition))
	if wind {
		spec += "\n## Wind\n\nThe winds that this spec names.\n"
	}
	return spec
}

func approvedWithABlock(t *testing.T, tree specFormTree, spec string, options ...string) (formIssue, string) {
	t.Helper()
	const question = "Which wind does this spec use?"
	issue := createFormIssue(t, tree.handler, tree.outside, "Approved first", spec)
	insertDecisionMarkdown(t, tree.handler, issue.PrimaryArtifactID, carriedTermsBlock(question, options...), 2)
	awaitSettled(t, tree.database, issue.PrimaryArtifactID)
	asks := indexedDecisionBlocks(t, tree.handler, issue.Key, issue.PrimaryArtifactID, map[string]string{"wind": question})
	approveVersion(t, tree.handler, issue.PrimaryArtifactID, "alice", 2)
	return issue, asks["wind"]
}

func answerTheBlock(t *testing.T, tree specFormTree, issue formIssue, askID, chosen string) {
	t.Helper()
	answerDecisionBlock(t, tree.handler, askID, "alice", []string{chosen}, "", nil)
	awaitSettled(t, tree.database, issue.PrimaryArtifactID)
	waitForArtifactVersion(t, tree.handler, issue.PrimaryArtifactID, 3)
}

func requireNoCarryOverATerm(t *testing.T, tree specFormTree, issue formIssue, why string) {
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
			tree := newSpecFormTree(t, testServerOptions{specRoots: "ACME-1", documentClock: clocktest.New(time.Now())})
			x, ask := approvedWithABlock(t, tree, carriedSpec("mistral", "The cold north wind of one coast.", c.wind),
				termLine(c.term, c.definition), "Other: Another wind.")
			y := createFormIssue(t, tree.handler, tree.root, "Defines zephyr", specWithTerms(termLine("zephyr", "The west wind of one valley.")))
			approveFormDocument(t, tree.handler, y.PrimaryArtifactID)
			reparentFormIssue(t, tree.handler, x.Key, tree.root)
			listed := specFormTerm{Term: "zephyr", Definition: "The west wind of one valley.", Document: "spec.md", Version: 1, Issue: y.Key}
			if got, count := listedOf(t, tree.handler, y.PrimaryArtifactID, "zephyr"); count != 1 || got != listed {
				t.Fatalf("%s: control, before the answer: the list holds zephyr %d times, as %#v; want %#v", c.why, count, got, listed)
			}
			answerTheBlock(t, tree, x, ask, c.term)

			if got, count := listedOf(t, tree.handler, y.PrimaryArtifactID, "zephyr"); count != 1 || got != listed {
				t.Errorf("%s: after the answer, the list holds zephyr %d times, as %#v; want %#v", c.why, count, got, listed)
			}
			if read := specFormReadOf(t, tree.handler, y.PrimaryArtifactID); read.FindingsTotal != 0 {
				t.Errorf("%s: the read of %s, whose zephyr the list holds, has findings %+v; want none", c.why, y.Key, read.Findings)
			}
			if c.carries {
				requireReviewCarriedWith(t, tree.handler, x.PrimaryArtifactID, 3, 2, attributeRemovalSentence(2), nil)
				return
			}
			requireNoCarryOverATerm(t, tree, x, c.why)
		})
	}
}

func TestTheAnswerCarryApprovesNoVersionThatDefinesATermTwice(t *testing.T) {
	t.Parallel()
	cold := termLine("bora", "The cold wind that falls from one mountain.")
	for _, c := range []struct {
		why, term     string
		second        string
		wind, carries bool
	}{
		{"bora twice under Terms", "levanter", termLine("bora", "The dry wind of one winter coast."), false, false},
		{"bora under Terms of the spec, and bora as an option under Wind", "bora", termLine("foehn", "The dry wind of one winter coast."), true, false},
		{"control, bora twice under Wind, which nothing defines", "levanter", termLine("bora", "The dry wind of one winter coast."), true, true},
		{"control, bora and foehn under Wind", "levanter", termLine("foehn", "The dry wind of one winter coast."), true, true},
	} {
		t.Run(c.why, func(t *testing.T) {
			t.Parallel()
			tree := newSpecFormTree(t, testServerOptions{specRoots: "ACME-1", documentClock: clocktest.New(time.Now())})
			x, ask := approvedWithABlock(t, tree, carriedSpec(c.term, "The east wind of one sea.", c.wind), cold, c.second)
			reparentFormIssue(t, tree.handler, x.Key, tree.root)
			answerTheBlock(t, tree, x, ask, "bora")
			if c.carries {
				requireReviewCarriedWith(t, tree.handler, x.PrimaryArtifactID, 3, 2, attributeRemovalSentence(2), nil)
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
			tree := newSpecFormTree(t, testServerOptions{specRoots: "ACME-1", documentClock: clocktest.New(time.Now())})
			issue := createFormIssue(t, tree.handler, tree.outside, "Keep each message", carrySpec("Dispatch keeps each message."))
			verification := uploadFormDocument(t, tree.handler, issue.Key, "verification.md",
				"# Verification\n\n## Terms\n\n- "+termLine(test.term, otherLease)+"\n")
			reviewDocument(t, tree.handler, issue.PrimaryArtifactID, "alice", "approved", "")
			reviewDocument(t, tree.handler, verification.ID, "alice", "approved", "")
			agentEdit(t, tree.handler, issue.PrimaryArtifactID, 2, replaceOp("Dispatch keeps each message.", "Dispatch stores each message."))
			request := requireFormRequestOpened(t, requestFormApproval(t, tree.handler, issue.PrimaryArtifactID, map[string]any{"include_verification": true})).Ask
			if len(request.Approval.Documents) != 2 {
				t.Fatalf("%s: the request names %+v, want the spec and the Verification document", test.term, request.Approval.Documents)
			}
			listed := createFormIssue(t, tree.handler, tree.root, "Defines lease", specWithTerms(termLine("lease", leaseDefinition)))
			approveFormDocument(t, tree.handler, listed.PrimaryArtifactID)
			reparentFormIssue(t, tree.handler, issue.Key, tree.root)
			if got, count := listedOf(t, tree.handler, listed.PrimaryArtifactID, "lease"); count != 1 || got.Issue != listed.Key {
				t.Fatalf("%s: the list holds lease %d times, as %#v; want once, from %s", test.term, count, got, listed.Key)
			}
			if test.breaks {
				refused := answerFormApproval(t, tree.handler, request.ID, docs.ApprovalOptionApprove, "")
				if refused.Code != http.StatusConflict {
					t.Fatalf("control: the person's own Approve of the request: status=%d body=%s, want 409", refused.Code, refused.Body.String())
				}
				body := decodeBody[specFormError](t, refused)
				if body.Code != "SPEC_FORM" || len(body.Findings) != 1 || body.Findings[0].Document != "verification.md" ||
					body.Findings[0].Rule != "term-second-definition" || body.Findings[0].Node != "lease" {
					t.Fatalf("control: the person's own Approve of the request is refused with %+v, want the second definition of lease in verification.md", body)
				}
			}

			agentEdit(t, tree.handler, issue.PrimaryArtifactID, 3, replaceOp("Dispatch stores each message.", "Dispatch keeps each message."))

			state := readBlockAsk(t, tree.handler, request.ID).State
			if !test.breaks {
				requireReviewCarriedWith(t, tree.handler, issue.PrimaryArtifactID, 3, 1, restoreSentence(1), &request.ID)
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
