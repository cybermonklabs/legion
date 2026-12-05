package api

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The carry of an approval (docs/approval_carry.go) writes an approval in the person's name, so
// the form gate judges the version it would approve, as it judges a person's own Approve. A
// version whose text breaks the form takes no carried approval: the person approves it, or not,
// through a judged route. Both kinds of carry go through the gate: the person's answer to an ask
// block, whose version changes only the block's server-owned attributes (R5's case), and a version
// whose text is the approved text again.
//
// Both carries run only on a document whose issue has not converted: INFRA-1253's R14 says "On a
// converted query document `docs.carryApproval` writes no carry, the answer carry among them",
// since such a version leaves the record's digest, and with it the approval, where it stands, and
// "On a document whose issue has not converted, `main`'s carries, the answer carry among them, are
// unchanged". So each tree of these tests creates its issues as before the issue room
// (newUnconvertedSpecFormTree), where the carry writes the approval it carries.

// newUnconvertedSpecFormTree is newSpecFormTree with each issue of the tree created as before the
// issue room (holdIssuesUnconverted), its root and the issue outside every root among them, so a
// version that the carry would approve writes a carried review, through the form gate.
func newUnconvertedSpecFormTree(t *testing.T, options testServerOptions) specFormTree {
	t.Helper()
	handler, database, deps := newTestServer(t, options)
	holdIssuesUnconverted(t, database)
	return seedSpecFormTree(t, handler, database, deps)
}

// carryThreeSentences and carryTwoSentences are a statement that breaks the form and one that
// keeps it.
const (
	carryThreeSentences = "Dispatch keeps each comment. Dispatch indexes each comment. Dispatch shows each comment."
	carryTwoSentences   = "Dispatch keeps each comment. Dispatch shows each comment."
)

// carryBlock is a decision block whose first option is a statement of The Spec in the form of an
// entry line, which the form reads wherever it stands.
func carryBlock(statement string) string {
	return fmt.Sprintf(":::ask{#which urgency=\"med\" multiple=\"false\"}\nWhich statement does this spec keep?\n\n"+
		"- **%s** `keep-comments` · under: `dispatch` · check: none\n- Keep it: The spec keeps the statement.\n:::\n", statement)
}

// carrySpec is a spec of one statement.
func carrySpec(statement string) string {
	return "# Spec\n\n:::requirement{#keep}\n" + statement + "\n:::\n"
}

// approvedVersions is each version of the document that a review approves.
func approvedVersions(t *testing.T, tree specFormTree, artifactID string) []int {
	t.Helper()
	var versions []int
	for _, review := range documentReviews(t, tree.handler, artifactID) {
		if review.State == "approved" {
			versions = append(versions, review.Version)
		}
	}
	return versions
}

// answeredUnderTheRoot is a spec whose version 2 holds a decision block whose option is
// statement, which the person approves outside every root. The issue then moves under the root,
// and the person answers the block: the version the answer writes, version 3, changes only the
// block's server-owned attributes, so the carry would approve it (R5's case). It answers the tree
// and the spec's id once version 3 is written.
func answeredUnderTheRoot(t *testing.T, statement string) (specFormTree, string) {
	t.Helper()
	tree := newUnconvertedSpecFormTree(t, testServerOptions{specRoots: "ACME-1", settle: 20 * time.Millisecond})
	document := createFormIssue(t, tree.handler, tree.outside, "Keep each message", carrySpec("Dispatch keeps each message."))
	asks := insertDecisionBlocks(t, tree.handler, document.Key, document.PrimaryArtifactID, carryBlock(statement), 2,
		map[string]string{"which": "Which statement does this spec keep?"})
	approveVersion(t, tree.handler, document.PrimaryArtifactID, "alice", 2)
	reparentFormIssue(t, tree.handler, document.Key, tree.root)
	answerDecisionBlock(t, tree.handler, asks["which"], "alice", []string{"Keep it"}, "", nil)
	waitForArtifactVersion(t, tree.handler, document.PrimaryArtifactID, 3)
	return tree, document.PrimaryArtifactID
}

// The person approves a spec that holds a decision block whose option is a statement, outside
// every root, the issue moves under a root, and the person answers the block. The answer's
// version changes only the block's server-owned attributes, so the carry would approve it. With
// a statement of three sentences in it, that version breaks the form, and it stays unapproved.
// The control: the same block with a statement of two sentences carries the approval, by R5's
// case.
func TestTheAnswerCarryApprovesNoVersionThatBreaksTheForm(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		statement string
		breaks    bool
	}{
		{carryThreeSentences, true},
		{carryTwoSentences, false},
	} {
		tree, artifactID := answeredUnderTheRoot(t, test.statement)
		findings := specFormReadAtVersion(t, tree, artifactID, 3).Findings
		if broken := len(findings) > 0; broken != test.breaks {
			t.Fatalf("%q: the read of version 3 has findings %+v; want a break: %t", test.statement, findings, test.breaks)
		}
		if !test.breaks {
			requireReviewCarriedWith(t, tree.handler, artifactID, 3, 2, attributeRemovalSentence(2), nil)
			continue
		}
		if got := approvedVersions(t, tree, artifactID); len(got) != 1 || got[0] != 2 {
			t.Errorf("%q: the approved versions are %v; want only version 2, which the person approved", test.statement, got)
		}
	}
}

// The person approves a spec outside every root, the issue moves under a root, and the agent
// changes the text and then puts it back. The restore carry would approve the version that holds
// the approved text again. With a statement of three sentences in it, that version breaks the
// form, and it stays unapproved: also where the changed version keeps the form, so the version
// before the carry's is no stand-in for the one it judges (spec_form.go reads the version that
// the carry queued). The control: the same steps with a statement of two sentences carry the
// approval, as they always did.
func TestTheRestoreCarryApprovesNoVersionThatBreaksTheForm(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name          string
		statement     string
		change, back  map[string]string
		breaks        bool
		changedBreaks bool
	}{
		{"a changed word, in a text of three sentences", carryThreeSentences,
			replaceOp("Dispatch keeps", "Dispatch stores"), replaceOp("Dispatch stores", "Dispatch keeps"), true, true},
		{"a change that keeps the form, then the approved text of three sentences again", carryThreeSentences,
			replaceOp("Dispatch indexes each comment. ", ""),
			replaceOp("Dispatch keeps each comment. Dispatch shows", "Dispatch keeps each comment. Dispatch indexes each comment. Dispatch shows"),
			true, false},
		{"the control: a changed word, in a text of two sentences", carryTwoSentences,
			replaceOp("Dispatch keeps", "Dispatch stores"), replaceOp("Dispatch stores", "Dispatch keeps"), false, false},
	} {
		tree := newUnconvertedSpecFormTree(t, testServerOptions{specRoots: "ACME-1", settle: 20 * time.Millisecond})
		document := createFormIssue(t, tree.handler, tree.outside, "Keep each comment", carrySpec(test.statement))
		reviewDocument(t, tree.handler, document.PrimaryArtifactID, "alice", "approved", "")
		reparentFormIssue(t, tree.handler, document.Key, tree.root)
		agentEdit(t, tree.handler, document.PrimaryArtifactID, 2, test.change)
		if broken := len(specFormReadAtVersion(t, tree, document.PrimaryArtifactID, 2).Findings) > 0; broken != test.changedBreaks {
			t.Fatalf("%s: the read of version 2 breaks the form: %t; want %t", test.name, broken, test.changedBreaks)
		}
		agentEdit(t, tree.handler, document.PrimaryArtifactID, 3, test.back)

		findings := specFormReadAtVersion(t, tree, document.PrimaryArtifactID, 3).Findings
		if broken := len(findings) > 0; broken != test.breaks {
			t.Fatalf("%s: the read of version 3 has findings %+v; want a break: %t", test.name, findings, test.breaks)
		}
		if !test.breaks {
			requireReviewCarriedWith(t, tree.handler, document.PrimaryArtifactID, 3, 1, restoreSentence(1), nil)
			continue
		}
		if got := approvedVersions(t, tree, document.PrimaryArtifactID); len(got) != 1 || got[0] != 1 {
			t.Errorf("%s: the approved versions are %v; want only version 1, which the person approved outside the root", test.name, got)
		}
	}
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
		tree := newUnconvertedSpecFormTree(t, testServerOptions{specRoots: "ACME-1", settle: 20 * time.Millisecond})
		issue := createFormIssue(t, tree.handler, tree.outside, "Keep each message", carrySpec("Dispatch keeps each message."))
		verification := uploadFormDocument(t, tree.handler, issue.Key, "verification.md", "# Verification\n\n:::check{#c-merge}\n"+test.claim+"\n:::\n")
		reviewDocument(t, tree.handler, issue.PrimaryArtifactID, "alice", "approved", "")
		reviewDocument(t, tree.handler, verification.ID, "alice", "approved", "")
		agentEdit(t, tree.handler, issue.PrimaryArtifactID, 2, replaceOp("Dispatch keeps each message.", "Dispatch stores each message."))
		request := requireFormRequestOpened(t, requestFormApproval(t, tree.handler, issue.PrimaryArtifactID, map[string]any{"include_verification": true})).Ask
		if len(request.Approval.Documents) != 2 {
			t.Fatalf("%q: the request names %+v, want the spec and the Verification document", test.claim, request.Approval.Documents)
		}
		reparentFormIssue(t, tree.handler, issue.Key, tree.root)
		if broken := len(specFormReadAtVersion(t, tree, verification.ID, 1).Findings) > 0; broken != test.breaks {
			t.Fatalf("%q: verification.md version 1 under the root breaks the form: %t, want %t", test.claim, broken, test.breaks)
		}
		if test.breaks {
			refused := answerFormApproval(t, tree.handler, request.ID, docs.ApprovalOptionApprove, "")
			if refused.Code != http.StatusConflict {
				t.Fatalf("control: the person's own Approve of the request: status=%d body=%s, want 409", refused.Code, refused.Body.String())
			}
			body := decodeBody[specFormError](t, refused)
			if body.Code != "SPEC_FORM" || len(body.Findings) != 1 || body.Findings[0].Document != "verification.md" || body.Findings[0].Version != 1 {
				t.Fatalf("control: the person's own Approve of the request is refused with %+v, want SPEC_FORM for verification.md version 1", body)
			}
		}

		agentEdit(t, tree.handler, issue.PrimaryArtifactID, 3, replaceOp("Dispatch stores each message.", "Dispatch keeps each message."))

		state := readBlockAsk(t, tree.handler, request.ID).State
		if !test.breaks {
			requireReviewCarriedWith(t, tree.handler, issue.PrimaryArtifactID, 3, 1, restoreSentence(1), &request.ID)
			if state != "answered" {
				t.Fatalf("%q: the request after the carry is %q, want answered", test.claim, state)
			}
			continue
		}
		if got := approvedVersions(t, tree, issue.PrimaryArtifactID); len(got) != 1 || got[0] != 1 {
			t.Errorf("%q: the approved versions of the spec are %v; want only version 1, which the person approved", test.claim, got)
		}
		if state != "open" {
			t.Errorf("%q: the carry answered the request that names verification.md version 1, which breaks the form: the request is %q, want open", test.claim, state)
		}
	}
}

// requireNoCarryOver judges the version a carry wrote: the read of version 3 names the fault's
// rule, and the only approved version is approved, which the person approved. Each part fails on
// its own, so a build that breaks both shows both.
func requireNoCarryOver(t *testing.T, tree specFormTree, artifactID string, fault formFault, approved int) {
	t.Helper()
	findings := specFormReadAtVersion(t, tree, artifactID, 3).Findings
	if !slices.ContainsFunc(findings, func(finding specFormFinding) bool { return string(finding.Rule) == fault.rule }) {
		t.Errorf("the read of version 3 has findings %+v; want one of rule %q", findings, fault.rule)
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
func TestTheAnswerCarryApprovesNoVersionThatBreaksTheFormForEachFixture(t *testing.T) {
	t.Parallel()
	for _, fault := range formFaults {
		t.Run(fault.name, func(t *testing.T) {
			tree, artifactID := answeredUnderTheRoot(t, fault.broken)
			requireNoCarryOver(t, tree, artifactID, fault, 2)
		})
	}
	t.Run("the control: two sentences of 25 words each", func(t *testing.T) {
		tree, artifactID := answeredUnderTheRoot(t, twentyFiveWords)
		if findings := specFormReadAtVersion(t, tree, artifactID, 3).Findings; len(findings) != 0 {
			t.Fatalf("the read of version 3 has findings %+v; want none", findings)
		}
		requireReviewCarriedWith(t, tree.handler, artifactID, 3, 2, attributeRemovalSentence(2), nil)
	})
}

// Each of the seven fixtures of v-form goes through the restore carry: the person approves a spec
// that holds the fixture's broken text outside every root, the issue moves under a root, and the
// agent writes the fixture's clean text and then the broken text again. The version that holds the
// approved text again breaks the form, so it stays unapproved. The control: a statement of two
// sentences of 25 words each is carried, as above.
func TestTheRestoreCarryApprovesNoVersionThatBreaksTheFormForEachFixture(t *testing.T) {
	t.Parallel()
	restored := func(t *testing.T, fault formFault, approved string) (specFormTree, string) {
		t.Helper()
		tree := newUnconvertedSpecFormTree(t, testServerOptions{specRoots: "ACME-1", settle: 20 * time.Millisecond})
		document := createFormIssue(t, tree.handler, tree.outside, "Restore "+fault.name, fault.document(approved))
		reviewDocument(t, tree.handler, document.PrimaryArtifactID, "alice", "approved", "")
		reparentFormIssue(t, tree.handler, document.Key, tree.root)
		agentEdit(t, tree.handler, document.PrimaryArtifactID, 2, replaceOp(approved, fault.clean))
		if findings := specFormReadAtVersion(t, tree, document.PrimaryArtifactID, 2).Findings; len(findings) != 0 {
			t.Fatalf("the read of version 2, the clean text, has findings %+v; want none", findings)
		}
		agentEdit(t, tree.handler, document.PrimaryArtifactID, 3, replaceOp(fault.clean, approved))
		return tree, document.PrimaryArtifactID
	}
	for _, fault := range formFaults {
		t.Run(fault.name, func(t *testing.T) {
			tree, artifactID := restored(t, fault, fault.broken)
			requireNoCarryOver(t, tree, artifactID, fault, 1)
		})
	}
	t.Run("the control: two sentences of 25 words each", func(t *testing.T) {
		control := formFault{name: "the control", node: "show-person", kind: specform.KindStatement, clean: "Dispatch shows the person each question."}
		tree, artifactID := restored(t, control, twentyFiveWords)
		if findings := specFormReadAtVersion(t, tree, artifactID, 3).Findings; len(findings) != 0 {
			t.Fatalf("the read of version 3 has findings %+v; want none", findings)
		}
		requireReviewCarriedWith(t, tree.handler, artifactID, 3, 1, restoreSentence(1), nil)
	})
}

// specFormReadAtVersion is GET /api/v1/artifacts/{id}/spec-form?version=N as alice reads it.
func specFormReadAtVersion(t *testing.T, tree specFormTree, artifactID string, version int) specFormRead {
	t.Helper()
	response := dispatchRequest(t, tree.handler, "GET", fmt.Sprintf("/api/v1/artifacts/%s/spec-form?version=%d", artifactID, version), nil, "alice")
	if response.Code != 200 {
		t.Fatalf("read the form of version %d of %s: status=%d body=%s", version, artifactID, response.Code, response.Body.String())
	}
	return decodeBody[specFormRead](t, response)
}

// standingEntry and standingOption are the statement of an entry line and the words of an option
// of an ask block of standingSpec: texts that the form of The Spec reads, and that no node of the
// spec query holds.
const (
	standingEntry  = "Dispatch shows each record."
	standingOption = "One file for each record."
)

// standingSpec is a spec of one requirement, keep-record, beside a term line under Terms, an entry
// line, and an ask block whose options are no entry lines.
const standingSpec = "# Spec\n\n:::requirement{#keep-record}\n" + keptRecord + "\n:::\n\n" +
	"## Terms\n\n- **lease**: " + leaseDefinition + "\n\n" +
	"## Entries\n\n- **" + standingEntry + "** `show-records` · under: `dispatch` · check: none\n\n" +
	"## Store\n\n:::ask{#store urgency=\"med\" multiple=\"false\"}\nWhich store keeps the records?\n\n" +
	"- Postgres: The store that the server runs on.\n- Files: " + standingOption + "\n:::\n"

// approvedStandingSpec is a converted issue outside every root whose spec is spec, settled, and the
// person's approval of its latest version.
func approvedStandingSpec(t *testing.T, tree specFormTree, spec string) (formIssue, model.ArtifactReview) {
	t.Helper()
	issue := createFormIssue(t, tree.handler, tree.outside, "Keeps each record", spec)
	awaitSettled(t, tree.database, issue.PrimaryArtifactID)
	return issue, reviewDocument(t, tree.handler, issue.PrimaryArtifactID, "alice", "approved", "")
}

// requireDigestVerdict fails t unless version number of the document artifactID, which what
// wrote, holds an artifact.digest that answers approval_current as stands for approved, the
// person's approval, and unless the document reads approved at approved's version where it stands
// and stale where it does not, with approved its only review: no version writes a carried one.
func requireDigestVerdict(t *testing.T, tree specFormTree, artifactID string, number int, approved model.ArtifactReview, stands bool, what string) {
	t.Helper()
	digests := testwait.Until(t, fmt.Sprintf("the artifact.digest of version %d of %s, which %s wrote", number, artifactID, what), func() ([]hashGateEvent, bool) {
		held := digestEventsOf(t, tree.database, artifactID, number)
		return held, len(held) > 0
	})
	payload := digests[len(digests)-1].payload
	if current, present := payload["approval_current"].(bool); !present || current != stands {
		t.Errorf("%s: the artifact.digest of version %d carries approval_current %v, want %t", what, number, payload["approval_current"], stands)
	}
	if version, _ := payload["approved_version"].(float64); int(version) != approved.Version {
		t.Errorf("%s: the artifact.digest of version %d carries approved_version %v, want %d", what, number, payload["approved_version"], approved.Version)
	}
	if reviews := documentReviews(t, tree.handler, artifactID); len(reviews) != 1 || reviews[0].ID != approved.ID {
		t.Errorf("%s: the reviews are %+v, want the person's approval %s alone: no version writes a carried review", what, reviews, approved.ID)
	}
	want := map[bool]string{true: "approved", false: "stale"}[stands]
	if approval := readApproval(t, tree.handler, artifactID).Approval; approval == nil || approval.State != want ||
		approval.Version == nil || *approval.Version != approved.Version {
		t.Errorf("%s: the approval reads %+v, want %s, of version %d", what, approval, want, approved.Version)
	}
}

// The root's R28 (dispatch://INFRA-1098/spec#b-r-approval-hash): "An approval covers the digest of
// a query"; the spec query returns the memo callout and the criterion and requirement nodes "and
// nothing else"; "A change anywhere else leaves the digest where it is". INFRA-1253's R14 holds a
// converted issue to it: "a prose edit, an ask-attribute rewrite, a reading, a restore of the
// approved text and a recorded result each leave the covered digest where it stands: the fill's
// `artifact.digest` answers `approval_current: true`, and no review is written." So on a converted
// spec a version that changes only a term line, only an entry line, or only an option of an ask
// block keeps the person's approval standing, though the form of The Spec reads each of those
// texts: its artifact.digest answers approval_current true for the approved version, the approval
// reads approved, and the person's review stays the only one. The control is
// TestAVersionThatChangesARequirementStalesTheApproval.
func TestAVersionThatChangesNoNodeOfTheSpecQueryKeepsTheApproval(t *testing.T) {
	t.Parallel()
	tree := newSpecFormTree(t, testServerOptions{specRoots: "ACME-1", settle: 20 * time.Millisecond})
	issue, approved := approvedStandingSpec(t, tree, standingSpec)
	for _, row := range []struct {
		name string
		edit map[string]string
	}{
		{"a term line", replaceOp(leaseDefinition, otherLease)},
		{"an entry line", replaceOp(standingEntry, "Dispatch lists each record.")},
		{"an option of an ask block", replaceOp(standingOption, "One file of each record.")},
	} {
		number := newestVersionOf(t, tree.database, issue.PrimaryArtifactID) + 1
		agentEdit(t, tree.handler, issue.PrimaryArtifactID, number, row.edit)
		requireDigestVerdict(t, tree, issue.PrimaryArtifactID, number, approved, true, "a version that changes only "+row.name)
	}
}

// The control of TestAVersionThatChangesNoNodeOfTheSpecQueryKeepsTheApproval: a version that
// changes the words of the requirement changes a node that the spec query returns, so it moves the
// digest that the approval covers (R28) and stales the approval: its artifact.digest answers
// approval_current false, the approval reads stale, and no review is written for it.
func TestAVersionThatChangesARequirementStalesTheApproval(t *testing.T) {
	t.Parallel()
	tree := newSpecFormTree(t, testServerOptions{specRoots: "ACME-1", settle: 20 * time.Millisecond})
	issue, approved := approvedStandingSpec(t, tree, standingSpec)
	number := newestVersionOf(t, tree.database, issue.PrimaryArtifactID) + 1
	agentEdit(t, tree.handler, issue.PrimaryArtifactID, number, replaceOp(keptRecord, storedRecord))
	requireDigestVerdict(t, tree, issue.PrimaryArtifactID, number, approved, false, "a version that changes the words of the requirement")
}
