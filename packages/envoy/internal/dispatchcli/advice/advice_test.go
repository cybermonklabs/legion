package advice_test

import (
	"errors"
	"strings"
	"testing"

	wire "github.com/sjawhar/envoy/dispatchwire/advice"
	"github.com/sjawhar/envoy/internal/dispatchcli/advice"
)

func intOf(n int) *int { return &n }

func TestLinesOfNoAdviceAreNone(t *testing.T) {
	if got := advice.Lines("dispatch_issue", "DSP-1", nil, advice.Options{}); len(got) != 0 {
		t.Errorf("lines %q, want none", got)
	}
}

func TestLinesNameTypedBlockOpeningsLeftAsTextOnIssueAndArtifactWrites(t *testing.T) {
	one := &advice.Advice{DocumentBlocks: &wire.DocumentBlocks{DecisionBlocks: 1, UnparsedOpeners: &wire.UnparsedOpeners{Count: 1, Examples: []string{`:::ask{id="a"} <b>`}}}}
	wantLines(t, advice.Lines("dispatch_issue", "DSP-1", one, advice.Options{}),
		"1 typed-block opening in this document is text, not a block: \":::ask{id=\\\"a\\\"} <b>\". An opening like `:::ask{…}` makes a block only as a line of its own, also after a list, quote or footnote marker, so as text it asks nobody. Mentioning the syntax on purpose? Put it in code. Run `dispatch artifact edit --help` for how to write one.")
	two := &advice.Advice{DocumentBlocks: &wire.DocumentBlocks{DecisionBlocks: 1, UnparsedOpeners: &wire.UnparsedOpeners{Count: 2, Examples: []string{":::ask", ":::check\t"}}}}
	got := advice.Lines("dispatch_artifact", "DSP-1", two, advice.Options{})
	if len(got) != 1 || !strings.HasPrefix(got[0], `2 typed-block openings in this document are text, not blocks: ":::ask", ":::check\t". An opening like`) {
		t.Errorf("two openers: %q", got)
	}
	if got := advice.Lines("dispatch_comment", "DSP-1", two, advice.Options{}); len(got) != 0 {
		t.Errorf("a comment names no openers: %q", got)
	}
}

func TestLinesSayAPrimarySpecHoldsNoAskBlock(t *testing.T) {
	a := &advice.Advice{DocumentBlocks: &wire.DocumentBlocks{DecisionBlocks: 0}}
	const want = "This spec holds no ask blocks. A person does not watch your chat. They see that you need them only through an open ask or a spec that waits for their approval. If the design needs a person's choice, add an ask block. If it does not, request approval with `dispatch approval-request create`."
	wantLines(t, advice.Lines("dispatch_issue", "DSP-1", a, advice.Options{PrimarySpec: true}), want)
	if got := advice.Lines("dispatch_issue", "DSP-1", a, advice.Options{}); len(got) != 0 {
		t.Errorf("not the primary spec: %q", got)
	}
	if got := advice.Lines("dispatch_issue", "DSP-1", &advice.Advice{}, advice.Options{PrimarySpec: true}); len(got) != 0 {
		t.Errorf("no block count: %q", got)
	}
}

func TestLinesSayAnIssueIsStillInTriageExceptOnItsCreateAndStatusWrite(t *testing.T) {
	a := &advice.Advice{IssueStatus: "triage"}
	const want = "DSP-1 is still in triage — nobody can see its development status. See the `using-dispatch` skill."
	wantLines(t, advice.Lines("dispatch_issue_update", "DSP-1", a, advice.Options{}), want)
	for _, c := range []struct {
		tool string
		opts advice.Options
		a    *advice.Advice
	}{
		{"dispatch_issue", advice.Options{}, a},
		{"dispatch_issue_update", advice.Options{SetsStatus: true}, a},
		{"dispatch_message", advice.Options{}, &advice.Advice{IssueStatus: "triage", LegionManagedStatus: new(true)}},
		{"dispatch_message", advice.Options{}, &advice.Advice{IssueStatus: "todo"}},
	} {
		if got := advice.Lines(c.tool, "DSP-1", c.a, c.opts); len(got) != 0 {
			t.Errorf("%s %+v: %q, want none", c.tool, c.opts, got)
		}
	}
}

func TestLinesNameAtMostTwoOpenAsksCutAtEightyUnits(t *testing.T) {
	long := strings.Repeat("a", 79) + "😀tail"
	a := &advice.Advice{IssueStatus: "todo", YourOpenAsks: []wire.AdviceAsk{{ID: "a1", Question: long}, {ID: "a2", Question: "Short?"}, {ID: "a3", Question: "Third?"}}}
	wantLines(t, advice.Lines("dispatch_issue_update", "DSP-1", a, advice.Options{}),
		`You still have an open ask on DSP-1: "`+strings.Repeat("a", 79)+`" (a1). Still needed? See the `+"`using-dispatch`"+` skill.`,
		`You still have an open ask on DSP-1: "Short?" (a2). Still needed? See the `+"`using-dispatch`"+` skill.`)
	if got := advice.Lines("dispatch_comment", "DSP-1", a, advice.Options{ReplyToOwnAsk: true}); len(got) != 0 {
		t.Errorf("a reply to one's own ask: %q", got)
	}
	if got := advice.Lines("dispatch_issue", "DSP-1", a, advice.Options{}); len(got) != 0 {
		t.Errorf("an issue create: %q", got)
	}
	if got := advice.Lines("dispatch_comment", "DSP-1", a, advice.Options{}); len(got) != 2 {
		t.Errorf("a comment: %q, want two lines", got)
	}
}

func TestLinesSayAnEditMovedTheApprovalRequestBack(t *testing.T) {
	a := &advice.Advice{MovedApprovalRequest: &wire.MovedApprovalRequest{AskID: "ask-1", Issue: "DSP-1", Documents: []wire.MovedApprovalDocument{
		{ArtifactID: "spec-id", Name: "Spec", Primary: true, RequestedVersion: 3, Version: 4},
		{ArtifactID: "ver-id", Name: "Verification", Role: "verification", RequestedVersion: 2, Version: 2},
	}}}
	wantLines(t, advice.Lines("dispatch_doc_edit", "DSP-1", a, advice.Options{}),
		"This write moved the open approval request (ask ask-1): it waits on an agent now, not on the person, and nothing tells the person. "+
			"Spec asked about version 3 and is now version 4. Once the human has agreed to every point in it, hand the same request back: "+
			"dispatch approval-request create --artifact DSP-1/spec --include-verification --summary '<what changed since version 3>'. Not yours to hand back? Tell the issue's architect.")
	project := &advice.Advice{MovedApprovalRequest: &wire.MovedApprovalRequest{AskID: "ask-2", Project: "DSP", Documents: []wire.MovedApprovalDocument{
		{ArtifactID: "notes-id", Name: "Notes", RequestedVersion: 1, Version: 3},
	}}}
	got := advice.Lines("dispatch_artifact", "DSP", project, advice.Options{})
	if len(got) != 1 || !strings.Contains(got[0], "hand the same request back: dispatch approval-request create --artifact notes-id --summary '<what changed since version 1>'.") {
		t.Errorf("project document: %q", got)
	}
	other := &advice.Advice{MovedApprovalRequest: &wire.MovedApprovalRequest{AskID: "ask-3", Issue: "DSP-1", Documents: []wire.MovedApprovalDocument{
		{ArtifactID: "notes-id", Name: "Notes", RequestedVersion: 1, Version: 2},
		{ArtifactID: "ver-id", Name: "Verification", Role: "verification", RequestedVersion: 1, Version: 1},
	}}}
	got = advice.Lines("dispatch_doc_edit", "DSP-1", other, advice.Options{})
	if len(got) != 1 || !strings.Contains(got[0], "hand the same request back: dispatch approval-request create --artifact notes-id --summary '<what changed since version 1>'.") {
		t.Errorf("an issue document that is not the spec: %q", got)
	}
	unmoved := &advice.Advice{MovedApprovalRequest: &wire.MovedApprovalRequest{AskID: "ask-4", Issue: "DSP-1", Documents: []wire.MovedApprovalDocument{
		{ArtifactID: "spec-id", Name: "Spec", Primary: true, RequestedVersion: 4, Version: 4},
	}}}
	if got := advice.Lines("dispatch_doc_edit", "DSP-1", unmoved, advice.Options{}); len(got) != 0 {
		t.Errorf("no document moved past its asked version: %q", got)
	}
	if got := advice.Lines("dispatch_comment", "DSP-1", a, advice.Options{}); len(got) != 0 {
		t.Errorf("a comment: %q", got)
	}
}

func TestLinesSayAnEditChangedAnAnsweredAsk(t *testing.T) {
	a := &advice.Advice{EditBlocks: &wire.EditBlocks[advice.Hit]{AnsweredAsksReverting: []wire.AdviceAsk{{ID: "a1", Question: "Which?"}}}}
	wantLines(t, advice.Lines("dispatch_doc_edit", "DSP-1", a, advice.Options{}),
		`This edit changed what the answered ask a1 asks: "Which?". Dispatch writes back what the person answered when the document next settles, so this change does not last. A different question needs a new ask.`)
}

func TestLinesSayAWriteSupersededTheApprovedVersion(t *testing.T) {
	a := &advice.Advice{SupersededApproval: &wire.SupersededApproval{ApprovedVersion: 2, Version: 3, ApprovedBy: "person@example.com", DesignGates: []wire.SupersededApprovalGate{{Issue: "DSP-1", Step: "spec"}}}}
	wantLines(t, advice.Lines("dispatch_doc_edit", "DSP-1", a, advice.Options{}),
		"Stored version 3, superseding version 2, which person@example.com approved. That approval is stale until someone approves version 3 or a later write stores the text of version 2 again exactly, with no ask block in it decided since. "+
			"A Legion design gate records this document, so every READY in its tree is refused until that approval comes back: DSP-1, step spec. "+
			"Meant to change the approved design? Request approval with `dispatch approval-request create`. Meant a correction beside it? Tell the issue's architect, and keep the next one in a comment or in the plan.")
	plan := &advice.Advice{SupersededApproval: &wire.SupersededApproval{ApprovedVersion: 1, Version: 2, ApprovedBy: "x", DesignGates: []wire.SupersededApprovalGate{{Issue: "DSP-1", Step: "spec"}, {Issue: "DSP-2", Step: "criteria"}}}}
	got := advice.Lines("dispatch_artifact", "DSP-1", plan, advice.Options{Plan: true})
	if len(got) != 1 || !strings.Contains(got[0], "so every READY in each tree is refused until that approval comes back: DSP-1, step spec; DSP-2, step criteria. ") ||
		!strings.HasSuffix(got[0], "A plan is approved by its plan review, and Dispatch refuses a request for a person's approval of a plan. Once a plan review approves version 2, record it with `dispatch artifact approve DSP-1/plan@v2`.") {
		t.Errorf("plan: %q", got)
	}
}

func TestLinesCountMessagesWithNoHumanResponse(t *testing.T) {
	for _, c := range []struct {
		count int
		want  string
	}{
		{3, "Posted. You've sent 3 messages on DSP-1 with no human response. Progress ledger or scratchpad? If so, stop. See the `using-dispatch` skill."},
		{6, "Posted. You've sent 6 messages on DSP-1 with no human response. Stop posting here until a human replies or your next check-in reminder comes. Then post what you held back. See the `using-dispatch` skill."},
		{100, "Posted. You've sent 100 or more messages on DSP-1 with no human response. Stop posting here until a human replies or your next check-in reminder comes. Then post what you held back. See the `using-dispatch` skill."},
	} {
		a := &advice.Advice{IssueStatus: "todo", SessionWritesSinceHuman: intOf(c.count)}
		wantLines(t, advice.Lines("dispatch_ask", "DSP-1", a, advice.Options{}), c.want)
	}
	a := &advice.Advice{IssueStatus: "todo", SessionWritesSinceHuman: intOf(5)}
	for _, c := range []struct {
		tool string
		opts advice.Options
	}{
		{"dispatch_comment", advice.Options{AskReply: true}},
		{"dispatch_message", advice.Options{LegionRunsIssue: true}},
		{"dispatch_issue_update", advice.Options{}},
	} {
		if got := advice.Lines(c.tool, "DSP-1", a, c.opts); len(got) != 0 {
			t.Errorf("%s %+v: %q, want none", c.tool, c.opts, got)
		}
	}
	if got := advice.Lines("dispatch_message", "DSP-1", &advice.Advice{IssueStatus: "todo", SessionWritesSinceHuman: intOf(2)}, advice.Options{}); len(got) != 0 {
		t.Errorf("two messages: %q", got)
	}
}

func TestOtherLinesNameARenderFailure(t *testing.T) {
	wantLines(t, advice.OtherLines(func() ([]string, error) { return []string{"a"}, nil }), "a")
	wantLines(t, advice.OtherLines(func() ([]string, error) { return nil, errors.New("read failed") }), "Other advice could not be shown: read failed")
}
