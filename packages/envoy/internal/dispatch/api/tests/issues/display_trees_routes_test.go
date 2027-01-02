//go:build testhooks

package issues_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/cipherwire"
	nodeops "github.com/sjawhar/envoy/dispatchops/nodes"
	documentswire "github.com/sjawhar/envoy/dispatchwire/documents"
	issuewire "github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apicheckins "github.com/sjawhar/envoy/internal/dispatch/api/checkins"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	apidocuments "github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/nodes"
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/checkinreport"
	deliverymodel "github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func bodyMode(_, _ map[string]any) pmdoc.DisplayMode { return pmdoc.DisplayBody }

func kindMode(_, holder map[string]any) pmdoc.DisplayMode {
	return texttrees.ModeOfKind(apitest.MemberString(holder, "kind"))
}

func replyRowMode(_, holder map[string]any) pmdoc.DisplayMode { return rowKindMode(holder) }

func replyLineMode(above, holder map[string]any) pmdoc.DisplayMode {
	if apitest.MemberString(holder, "kind") == "answer" {
		return pmdoc.DisplayLatest
	}
	if apitest.MemberString(above, "kind") == "message" {
		return texttrees.ModeOfKind("message")
	}
	return texttrees.ModeOfKind("comment")
}

func rowKindMode(row map[string]any) pmdoc.DisplayMode {
	kind := apitest.MemberString(row, "kind")
	if kind == inbox.MyReplyKindAgentForTest {
		kind = "comment"
	}
	return texttrees.ModeOfKind(kind)
}

func ownNodeMode(_, holder map[string]any) pmdoc.DisplayMode { return nodeMode(holder) }

func pinnedNodeMode(above, _ map[string]any) pmdoc.DisplayMode { return nodeMode(above) }

func edgeExcerptMode(above, _ map[string]any) pmdoc.DisplayMode {
	return nodeMode(memberObject(above, "node"))
}

func rowNodeMode(_, holder map[string]any) pmdoc.DisplayMode {
	return nodeMode(memberObject(holder, "node"))
}

func nodeMode(node map[string]any) pmdoc.DisplayMode {
	kind := apitest.MemberString(node, "kind")
	if kind == "block" {
		if parent := memberObject(node, "parent"); parent != nil {
			kind = apitest.MemberString(parent, "kind")
		}
	}
	return texttrees.ModeOfKind(kind)
}

func memberObject(holder map[string]any, member string) map[string]any {
	object, _ := holder[member].(map[string]any)
	return object
}

func descriptionAct(holder map[string]any) bool {
	field, _ := holder["field"].(string)
	return field == "description"
}

func nameTreeTarget(holder map[string]any) bool {
	gone, _ := holder["gone"].(bool)
	_, bare := apitest.TargetNamesWithoutATree[apitest.MemberString(holder, "kind")]
	return !gone && !bare
}

func listedTitleTree(holder map[string]any) bool {
	_, bare := apitest.TargetNamesWithoutATree[apitest.MemberString(holder, "kind")]
	return !bare && apitest.MemberString(holder, "state") != graphstore.StateGone
}

func blockOfNodeMode(above, _ map[string]any) pmdoc.DisplayMode {
	return texttrees.ModeOfKind(apitest.MemberString(above, "kind"))
}

var storedTextRegistry = []apitest.StoredTextField{
	{Row: model.Comment{}, Field: "Body", Form: apitest.TreeSibling, Mode: bodyMode, Reads: "the comment lists and threads, one comment, the inbox, the event logs", Only: nil},
	{
		Row: model.Suggestion{}, Field: "ReplaceWith", Form: apitest.TreeSibling, Mode: bodyMode, Reads: "every read that answers a comment", Only: nil},
	{Row: conversations.PostHistoryEntryForTest{}, Field: "Body", Form: apitest.TreeSibling, Mode: bodyMode, Reads: "a comment's and a message's history and corrections entries", Only: nil},
	{Row: displaymodel.MyAnswerReply{}, Field: "Body", Form: apitest.TreeSibling, Mode: bodyMode, Reads: "the reply of a row of the caller's answer history", Only: nil},
	{Row: model.Message{}, Field: "Body", Form: apitest.TreeSibling, Mode: bodyMode, Reads: "the message lists and threads, one message, the agent's messages, the event logs", Only: nil},
	{Row: displaymodel.ItemBlock{}, Field: "Text", Form: apitest.TreeSibling, Mode: bodyMode, Reads: "the comment and message block reads, and include=blocks of /api/v2's reads of one", Only: nil},
	{Row: model.ReplyBlock{}, Field: "Text", Form: apitest.TreeSibling, Mode: apitest.ReplyBlockMode, Reads: "the block a reply answers, on every read that carries a reply", Only: nil},
	{Row: conversations.BroadcastForTest{}, Field: "Body", Form: apitest.TreeSibling, Mode: bodyMode, Reads: "the broadcast list and one broadcast", Only: nil},
	{Row: model.Ask{}, Field: "Question", Form: apitest.TreeSibling, Mode: nil, Reads: "every ask read", Only: nil},
	{Row: workflowstore.WorkflowAsk{}, Field: "Question", Form: apitest.TreeSibling, Mode: nil, Reads: "the workflow snapshot's asks", Only: nil},
	{Row: model.AskOption{}, Field: "Label", Form: apitest.TreeSibling, Mode: nil, Reads: "every ask read", Only: nil},
	{Row: model.AskOption{}, Field: "Description", Form: apitest.TreeSibling, Mode: nil, Reads: "every ask read", Only: nil},
	{Row: model.AskAnswer{}, Field: "Text", Form: apitest.TreeSibling, Mode: nil, Reads: "every read that answers an ask's answer", Only: nil},
	{Row: model.AskAnswer{}, Field: "Selected", Form: apitest.TreeSiblingList, Mode: nil, Reads: "every read that answers an ask's answer", Only: nil},
	{Row: model.AskResolution{}, Field: "Reason", Form: apitest.TreeSibling, Mode: nil, Reads: "every read that answers an ask's resolution", Only: nil},
	{Row: model.AskEditPrevious{}, Field: "Question", Form: apitest.TreeSibling, Mode: nil, Reads: "an ask's recorded rewordings", Only: nil},
	{Row: displaymodel.RewriteWordingRead{}, Field: "Body", Form: apitest.TreeSibling, Mode: nil, Reads: "an ask rewrite's original question", Only: nil},
	{Row: askroutes.OpenAsk{}, Field: "Question", Form: apitest.TreeSibling, Mode: nil, Reads: "GET /api/v1/asks/open", Only: nil},
	{Row: displaymodel.MyAnswerAsk{}, Field: "Question", Form: apitest.TreeSibling, Mode: nil, Reads: "the caller's answer history, the row of /api/v1 and each item of /api/v2, answer or reply", Only: nil},
	{Row: displaymodel.SessionAnswerWithTrees{}, Field: "Text", Form: apitest.TreeSibling, Mode: kindMode, Reads: "the session answers reads", Only: nil},
	{Row: displaymodel.SessionAnswerWithTrees{}, Field: "Selected", Form: apitest.TreeSiblingList, Mode: nil, Reads: "the session answers reads", Only: nil},
	{Row: model.SessionAnswerAsk{}, Field: "Question", Form: apitest.TreeSibling, Mode: nil, Reads: "the session answers reads", Only: nil},
	{Row: model.TextAsk{}, Field: "Answer", Form: apitest.TreeSibling, Mode: nil, Reads: "the text reads' asks", Only: nil},
	{Row: model.TextAsk{}, Field: "Selected", Form: apitest.TreeSiblingList, Mode: nil, Reads: "the text reads' asks", Only: nil},
	{Row: documentkit.ArtifactTextForTest{}, Field: "Markdown", Form: apitest.TreeSibling, Mode: nil, Reads: "the document text reads", Only: nil},
	{Row: apidocuments.ArtifactVersionTextForTest{}, Field: "Markdown", Form: apitest.TreeSibling, Mode: nil, Reads: "the version reads", Only: nil},
	{Row: documentkit.ArtifactV2ForTest{}, Field: "Markdown", Form: apitest.TreeSibling, Mode: nil, Reads: "include=text of /api/v2's document reads", Only: nil},
	{Row: model.ArtifactApproval{}, Field: "Reason", Form: apitest.TreeSibling, Mode: nil, Reads: "every document read", Only: nil},
	{Row: model.ArtifactReview{}, Field: "Reason", Form: apitest.TreeSibling, Mode: nil, Reads: "the reviews reads", Only: nil},
	{Row: model.Handoff{}, Field: "Body", Form: apitest.TreeHandoffFields, Mode: nil, Reads: "one handoff and the latest of a phase", Only: nil},
	{Row: issues.HandoffBodyForTest{}, Field: "Body", Form: apitest.TreeHandoffFields, Mode: nil, Reads: "the bodies of an issue's handoffs", Only: nil},
	{Row: issues.HandoffV2ForTest{}, Field: "Body", Form: apitest.TreeHandoffFields, Mode: nil, Reads: "include=body of GET /api/v2/issues/{key}/handoffs", Only: nil},
	{Row: model.IssueComponents{}, Field: "Reason", Form: apitest.TreeUpSibling, Mode: nil, Reads: "the issue reads and the issue lists", Only: nil},
	{Row: displaymodel.Priority{}, Field: "Description", Form: apitest.TreeSibling, Mode: nil, Reads: "the priority lists", Only: nil},
	{Row: displaymodel.PriorityAct{}, Field: "Value", Form: apitest.TreeSibling, Mode: nil, Reads: "the priority history and acts", Only: descriptionAct},
	{Row: model.ArchitectureTreeComponent{}, Field: "Prose", Form: apitest.TreeSibling, Mode: nil, Reads: "the architecture reads", Only: nil},
	{Row: model.ArchitectureTreeNone{}, Field: "Reason", Form: apitest.TreeSibling, Mode: nil, Reads: "the architecture reads", Only: nil},
	{Row: displaymodel.RequirementCoverage{}, Field: "Text", Form: apitest.TreeSibling, Mode: nil, Reads: "the coverage reads", Only: nil},
	{Row: displaymodel.Decision{}, Field: "Text", Form: apitest.TreeSibling, Mode: nil, Reads: "the decisions reads", Only: nil},
	{Row: nodes.DecisionEntryForTest{}, Field: "Text", Form: apitest.TreeSibling, Mode: nil, Reads: "the decisions read", Only: nil},
	{Row: nodes.DecisionEntryForTest{}, Field: "Answer", Form: apitest.TreeSibling, Mode: nil, Reads: "the decisions read", Only: nil},
	{Row: displaymodel.CheckBlock{}, Field: "Text", Form: apitest.TreeSibling, Mode: nil, Reads: "the results reads", Only: nil},
	{Row: displaymodel.CheckResult{}, Field: "Observed", Form: apitest.TreeSibling, Mode: nil, Reads: "the results reads", Only: nil},
	{
		Row: displaymodel.IssueTreeNode{}, Field: "Text", Form: apitest.TreeSibling, Mode: kindMode, Reads: "GET /api/v2/issues/{key}/tree", Only: nil},
	{Row: displaymodel.IssueTreeNode{}, Field: "Attributes", Form: apitest.TreeAttributeFields, Mode: nil, Reads: "GET /api/v2/issues/{key}/tree", Only: nil},
	{Row: displaymodel.IssueTreeAnswer{}, Field: "Selected", Form: apitest.TreeSiblingList, Mode: nil, Reads: "GET /api/v2/issues/{key}/tree?view=conversation", Only: nil},
	{Row: displaymodel.IssueTreeAnswer{}, Field: "Text", Form: apitest.TreeSibling, Mode: nil, Reads: "GET /api/v2/issues/{key}/tree?view=conversation", Only: nil},
	{Row: displaymodel.IssueTreeResolution{}, Field: "Reason", Form: apitest.TreeSibling, Mode: nil, Reads: "GET /api/v2/issues/{key}/tree?view=conversation", Only: nil},
	{Row: model.GraphNode{}, Field: "Text", Form: apitest.TreeSibling, Mode: ownNodeMode, Reads: "the references reads", Only: nil},
	{Row: model.BlockPin{}, Field: "Text", Form: apitest.TreeSibling, Mode: pinnedNodeMode, Reads: "the references reads", Only: nil},
	{Row: model.GraphExcerpt{}, Field: "Text", Form: apitest.TreeSibling, Mode: edgeExcerptMode, Reads: "the references reads", Only: nil},
	{Row: model.ReferencedBy{}, Field: "Excerpt", Form: apitest.TreeSibling, Mode: kindMode, Reads: "the artifact references reads", Only: nil},
	{Row: apidocuments.ArtifactReferenceV2ForTest{}, Field: "Excerpt", Form: apitest.TreeSibling, Mode: kindMode, Reads: "GET /api/v2/artifacts/{id}/references", Only: nil},
	{Row: model.ReferenceLink{}, Field: "Name", Form: apitest.TreeSibling, Mode: rowNodeMode, Reads: "the issue references reads", Only: nil},
	{Row: nodes.ReferenceLinkReadForTest{}, Field: "Name", Form: apitest.TreeSibling, Mode: rowNodeMode, Reads: "GET /api/v1/issues/{key}/references", Only: nil},
	{Row: displaymodel.MyReplyRow{}, Field: "Subject", Form: apitest.TreeSibling, Mode: replyRowMode, Reads: "the caller's replies read", Only: nil},
	{Row: displaymodel.MyReplyReply{}, Field: "FirstLine", Form: apitest.TreeSibling, Mode: replyLineMode, Reads: "the caller's replies read", Only: nil},
	{Row: graph.PersonNodeForTest{}, Field: "Title", Form: apitest.TreeSibling, Mode: kindMode, Reads: "GET /api/v1/people/{login}/nodes", Only: nil},
	{Row: nodeops.Node{}, Field: "Title", Form: apitest.TreeSibling, Mode: kindMode, Reads: "GET /api/v2/nodes", Only: listedTitleTree},
	{Row: nodeops.Constraint{}, Field: "Standard", Form: apitest.TreeSibling, Mode: nil, Reads: "GET /api/v2/nodes", Only: nil},
	{Row: nodeops.Constraint{}, Field: "Reference", Form: apitest.TreeSibling, Mode: nil, Reads: "GET /api/v2/nodes", Only: nil},
	{Row: nodeops.Constraint{}, Field: "Measurement", Form: apitest.TreeSibling, Mode: nil, Reads: "GET /api/v2/nodes", Only: nil},
	{Row: nodeops.Constraint{}, Field: "Value", Form: apitest.TreeSibling, Mode: nil, Reads: "GET /api/v2/nodes", Only: nil},
	{Row: nodeops.Constraint{}, Field: "TakenWhere", Form: apitest.TreeSibling, Mode: nil, Reads: "GET /api/v2/nodes", Only: nil},
	{Row: nodeops.LensKind{}, Field: "Words", Form: apitest.TreeSibling, Mode: nil, Reads: "GET /api/v2/nodes", Only: nil},
	{Row: nodeops.Lens{}, Field: "Verdict", Form: apitest.TreeSibling, Mode: nil, Reads: "GET /api/v2/nodes", Only: nil},
	{Row: nodeops.LensFinding{}, Field: "Text", Form: apitest.TreeSibling, Mode: nil, Reads: "GET /api/v2/nodes", Only: nil},
	{Row: nodeops.Risk{}, Field: "Heading", Form: apitest.TreeSibling, Mode: nil, Reads: "GET /api/v2/nodes", Only: nil},
	{Row: nodeops.Risk{}, Field: "EarlyWarning", Form: apitest.TreeSibling, Mode: nil, Reads: "GET /api/v2/nodes", Only: nil},
	{Row: nodeops.Risk{}, Field: "Prevention", Form: apitest.TreeSibling, Mode: nil, Reads: "GET /api/v2/nodes", Only: nil},
	{Row: nodeops.Finding{}, Field: "Text", Form: apitest.TreeSibling, Mode: nil, Reads: "GET /api/v2/nodes", Only: nil},
	{Row: nodeops.Decision{}, Field: "Text", Form: apitest.TreeSibling, Mode: nil, Reads: "GET /api/v2/nodes", Only: nil},
	{Row: nodeops.Decision{}, Field: "Answer", Form: apitest.TreeSibling, Mode: nil, Reads: "GET /api/v2/nodes", Only: nil},
	{Row: nodeops.Decision{}, Field: "Selected", Form: apitest.TreeSiblingList, Mode: nil, Reads: "GET /api/v2/nodes", Only: nil},
	{Row: nodeops.Reading{}, Field: "Text", Form: apitest.TreeSibling, Mode: nil, Reads: "GET /api/v2/nodes", Only: nil},
	{Row: nodeops.Block{}, Field: "Text", Form: apitest.TreeSibling, Mode: blockOfNodeMode, Reads: "GET /api/v2/nodes", Only: nil},
	{Row: displaymodel.SearchResult{}, Field: "Snippet", Form: apitest.TreeSibling, Mode: kindMode, Reads: "the search reads", Only: nil},
	{Row: displaymodel.WriteSuggestion{}, Field: "Snippet", Form: apitest.TreeSibling, Mode: kindMode, Reads: "the related reads", Only: nil},
	{Row: issues.ConstraintReadForTest{}, Field: "Standard", Form: apitest.TreeSibling, Mode: nil, Reads: "the constraints read and its write", Only: nil},
	{Row: issues.ConstraintReadForTest{}, Field: "Reference", Form: apitest.TreeSibling, Mode: nil, Reads: "the constraints read and its write", Only: nil},
	{Row: issues.ConstraintReadForTest{}, Field: "Measurement", Form: apitest.TreeSibling, Mode: nil, Reads: "the constraints read and its write", Only: nil},
	{Row: issues.ConstraintReadForTest{}, Field: "Value", Form: apitest.TreeSibling, Mode: nil, Reads: "the constraints read and its write", Only: nil},
	{Row: issues.ConstraintReadForTest{}, Field: "TakenWhere", Form: apitest.TreeSibling, Mode: nil, Reads: "the constraints read and its write", Only: nil},
	{Row: going.GoingRequestForTest{}, Field: "Words", Form: apitest.TreeSibling, Mode: nil, Reads: "the going requests' writes", Only: nil},
	{
		Row: goingrun.Run{}, Field: "Words", Form: apitest.TreeSibling, Mode: nil, Reads: "GET /api/v2/going-runs/{id}", Only: nil},
	{Row: nodes.DecisionEntryForTest{}, Field: "Selected", Form: apitest.TreeSiblingList, Mode: nil, Reads: "GET /api/v1/issues/{key}/decisions", Only: nil},
	{Row: nodes.DecisionReadingForTest{}, Field: "Text", Form: apitest.TreeSibling, Mode: nil, Reads: "GET /api/v1/issues/{key}/decisions", Only: nil},
	{Row: conversations.CommentBodyV2ForTest{}, Field: "Body", Form: apitest.TreeSibling, Mode: bodyMode, Reads: "GET /api/v2/comments/{id}/body", Only: nil},
	{Row: conversations.CommentBodyBlockV2ForTest{}, Field: "Text", Form: apitest.TreeSibling, Mode: bodyMode, Reads: "GET /api/v2/comments/{id}/body", Only: nil},
	{Row: report.Facts{}, Field: "Body", Form: apitest.TreeHandoffFields, Mode: nil, Reads: "the run report reads and the workflow read", Only: nil},
	{Row: report.PlanTask{}, Field: "Text", Form: apitest.TreeSibling, Mode: nil, Reads: "the workflow read's plan, the finished plans of a project and include=plan_facts of the issue lists", Only: nil},
	{Row: report.PlanTask{}, Field: "RolePrompt", Form: apitest.TreeSibling, Mode: nil, Reads: "the workflow read's plan, the finished plans of a project and include=plan_facts of the issue lists", Only: nil},
	{Row: report.AttemptPlanTask{}, Field: "Text", Form: apitest.TreeSibling, Mode: nil, Reads: "the workflow read's attempts", Only: nil},
	{Row: report.AttemptPlanTask{}, Field: "RolePrompt", Form: apitest.TreeSibling, Mode: nil, Reads: "the workflow read's attempts", Only: nil},
	{Row: graph.LensReadForTest{}, Field: "Verdict", Form: apitest.TreeSibling, Mode: nil, Reads: "GET /api/v1/lenses", Only: nil},
	{Row: graph.LensFindingReadForTest{}, Field: "Text", Form: apitest.TreeSibling, Mode: nil, Reads: "GET /api/v1/lenses", Only: nil},
	{Row: graph.LensReadKindForTest{}, Field: "Words", Form: apitest.TreeSibling, Mode: nil, Reads: "GET /api/v1/lenses", Only: nil},
	{Row: graphkit.RiskTextsForTest{}, Field: "Heading", Form: apitest.TreeSibling, Mode: nil, Reads: "GET /api/v1/lenses, the risk write and the pre-mortem conversion", Only: nil},
	{Row: graphkit.RiskTextsForTest{}, Field: "EarlyWarning", Form: apitest.TreeSibling, Mode: nil, Reads: "GET /api/v1/lenses, the risk write and the pre-mortem conversion", Only: nil},
	{Row: graphkit.RiskTextsForTest{}, Field: "Prevention", Form: apitest.TreeSibling, Mode: nil, Reads: "GET /api/v1/lenses, the risk write and the pre-mortem conversion", Only: nil},
	{Row: issues.LensInvokedForTest{}, Field: "Verdict", Form: apitest.TreeSibling, Mode: nil, Reads: "the lens write", Only: nil},
	{Row: issues.LensFindingForTest{}, Field: "Text", Form: apitest.TreeSibling, Mode: nil, Reads: "the lens and finding writes", Only: nil},
	{Row: apidocuments.PremortemLens{}, Field: "Verdict", Form: apitest.TreeSibling, Mode: nil, Reads: "the pre-mortem conversion", Only: nil},
	{Row: graphkit.LensKindReadForTest{}, Field: "Words", Form: apitest.TreeSibling, Mode: nil, Reads: "the block schema reads", Only: nil},
	{Row: graphkit.LensKindSourceReadForTest{}, Field: "Standard", Form: apitest.TreeSibling, Mode: nil, Reads: "the block schema reads", Only: nil},
	{Row: graphkit.LensKindSourceReadForTest{}, Field: "Reference", Form: apitest.TreeSibling, Mode: nil, Reads: "the block schema reads", Only: nil},
	{Row: displaymodel.ReferenceTarget{}, Field: "Name", Form: apitest.TreeSibling, Mode: kindMode, Reads: "the reference targets reads", Only: nameTreeTarget},
	{Row: displaymodel.ReferenceTargetPin{}, Field: "Text", Form: apitest.TreeSibling, Mode: nil, Reads: "a document block's historical text in the reference targets reads", Only: nil},
	{Row: model.Event{}, Field: "Payload", Form: apitest.TreeEventEnvelope, Mode: nil, Reads: "the event logs", Only: nil},
}

type plainTextField struct {
	row        any
	field, why string
}

const (
	plainIssueTitle   = "an issue's title is plain text"
	plainDocumentName = "a document's name is plain text"
	plainTaskGuidance = "it is taken out of the task's text or of an attribute, and text_tree draws the text"
	plainCutWords     = "it is plain words cut from a stored text: a section's heading or a table's cell"
	plainFixedWord    = "it is one word of a fixed set"
	plainProgramWords = "a program writes it: a label, a cause, a description or a line about a CI run"
	plainUndrawn      = "no page draws it as Markdown"
	plainReportPart   = "it is a part of a check-in report's comment, read back out of its text, and the comment's body has the tree"
	plainQuestion     = "the question of an entry is its text, and text_tree draws it"
)

var plainTextFields = []plainTextField{
	{model.Issue{}, "Title", plainIssueTitle},
	{model.IssueChild{}, "Title", plainIssueTitle},
	{model.IssueBlocker{}, "Title", plainIssueTitle},
	{displaymodel.IssueSummary{}, "Title", plainIssueTitle},
	{issues.IssueSummaryForTest{}, "Title", plainIssueTitle},
	{issues.TimelineTaskForTest{}, "Label", "a timeline task's label is the first line of its plan task, or the name the server makes for it, drawn as plain words"},
	{displaymodel.InboxIssue{}, "Title", plainIssueTitle},
	{nodes.IssueMapHeadForTest{}, "Title", plainIssueTitle},
	{nodes.IssueMapOutsideForTest{}, "Title", plainIssueTitle},
	{core.LegionBoardCardForTest{}, "Title", plainIssueTitle},
	{model.OpenAskIssue{}, "Title", plainIssueTitle},
	{model.PriorityIssue{}, "Title", plainIssueTitle},
	{model.SearchIssue{}, "Title", plainIssueTitle},
	{model.FinishedIssue{}, "Title", plainIssueTitle},
	{model.ArchitectureTreeIssue{}, "Title", plainIssueTitle},
	{model.ArchitectureTreeIssueRef{}, "Title", plainIssueTitle},
	{model.ArchitectureTreeNone{}, "Title", plainIssueTitle},
	{displaymodel.IssueTreeParent{}, "FirstLine", "it names the parent, whose own row carries the tree of its text"},
	{model.Artifact{}, "Name", plainDocumentName},
	{documentkit.ArtifactV2ForTest{}, "Name", plainDocumentName},
	{apidocuments.DocumentSummaryForTest{}, "Name", plainDocumentName},
	{issues.IssueSummaryDocumentForTest{}, "Name", plainDocumentName},
	{displaymodel.InboxDocument{}, "Name", plainDocumentName},
	{model.OpenAskDocument{}, "Name", plainDocumentName},
	{model.MyReviewDocument{}, "Name", plainDocumentName},
	{model.SearchArtifact{}, "Name", plainDocumentName},
	{displaymodel.ReferenceTarget{}, "DocumentName", plainDocumentName},
	{nodeops.Document{}, "Name", plainDocumentName},
	{workflowstore.Milestone{}, "Name", "a milestone's name is plain text"},
	{displaymodel.Priority{}, "Title", "a priority's title is plain text"},
	{model.ArchitectureTreeComponent{}, "Title", "a component's title is plain text"},
	{nodes.DecisionEntryForTest{}, "Question", plainQuestion},
	{nodeops.Decision{}, "Question", plainQuestion},
	{report.PlanTaskGuidance{}, "Skills", plainTaskGuidance},
	{report.PlanTaskGuidance{}, "Docs", plainTaskGuidance},
	{report.TaskSlot{}, "CancelReason", plainUndrawn},
	{issues.IssueCloseStateForTest{}, "Reason", plainUndrawn},
	{displaymodel.CheckResultSupersession{}, "Reason", plainUndrawn},
	{displaymodel.CheckResult{}, "Verdict", plainFixedWord},
	{displaymodel.Decision{}, "Heading", plainCutWords},
	{model.BlockTableCell{}, "Text", plainCutWords},
	{documentswire.ArtifactSectionChange{}, "Heading", plainCutWords},
	{documentswire.ArtifactSectionChange{}, "AfterHeading", plainCutWords},
	{model.CheckResultRetracted{}, "Reason", plainUndrawn},
	{model.CheckCI{}, "Line", plainProgramWords},
	{model.SpecCheckPredicate{}, "Verdict", plainFixedWord},
	{model.AskResolution{}, "DispatchWords", plainUndrawn},
	{displaymodel.SessionAnswerWithTrees{}, "DispatchWords", plainUndrawn},
	{displaymodel.AskRewriteRead{}, "Reason", plainUndrawn},
	{displaymodel.AskRewriteRead{}, "Instructions", plainUndrawn},
	{nodes.DecisionEntryForTest{}, "UncertaintyReason", plainUndrawn},
	{nodeops.Decision{}, "UncertaintyReason", plainUndrawn},
	{graphkit.DefinitionRead{}, "Words", "the words as the person selected them"},
	{graphkit.DefinitionAgent{}, "Question", plainUndrawn},
	{graphkit.DefinitionAgent{}, "Answer", plainUndrawn},
	{reviewer.Definition{}, "Words", "the words as the person selected them"},
	{report.Receipt{}, "Reason", plainUndrawn},
	{report.Facts{}, "RatingReason", plainUndrawn},
	{report.StepRecord{}, "RatingReason", plainUndrawn},
	{report.SavedTaskText{}, "Text", plainUndrawn},
	{report.AgentTask{}, "Text", plainUndrawn},
	{model.PlanRating{}, "Reason", plainUndrawn},
	{report.Facts{}, "Verdict", plainFixedWord},
	{report.ReviewCheckReadiness{}, "Reason", plainProgramWords},
	{report.TaskCheck{}, "Reason", plainProgramWords},
	{cipherwire.PendingEntry{}, "Reason", plainUndrawn},
	{cipherwire.LauncherCredentialResp{}, "Reason", plainUndrawn},
	{core.IssueCloseRecord{}, "Reason", plainUndrawn},
	{issues.IssueReadV2{}, "StartHoldReason", plainProgramWords},
	{access.AgentStateRowForTest{}, "MachineLabel", plainProgramWords},
	{delivery.ForwardMergesResponseForTest{}, "Reason", plainProgramWords},
	{core.HeldMessages{}, "Reason", plainFixedWord},
	{core.GoingActionV2{}, "Description", plainProgramWords},
	{envoy.Session{}, "MachineLabel", plainProgramWords},
	{model.IssueRouteReach{}, "RouteStatusReason", plainProgramWords},
	{goingrun.Run{}, "StopReason", plainProgramWords},
	{issuewire.RankUnread{}, "Reason", plainProgramWords},
	{legion.RankUnread{}, "Reason", plainProgramWords},
	{core.LegionBoardColumnForTest{}, "Label", plainProgramWords},
	{core.LegionBoardWaitingForTest{}, "Reason", plainProgramWords},
	{delivery.MergeBotShadowDifferenceV2ForTest{}, "Reason", plainProgramWords},
	{delivery.MergeBotJournalEntryV2ForTest{}, "RefusedReason", plainProgramWords},
	{delivery.MergeBotBuildJobV2ForTest{}, "LostReason", plainProgramWords},
	{delivery.MergeBotBuildResultV2ForTest{}, "Reason", plainProgramWords},
	{delivery.MergeBotFirstReadinessV2ForTest{}, "FirstUnknownReason", plainFixedWord},
	{delivery.MergeBotStagingPushCancelV2ForTest{}, "Reason", plainFixedWord},
	{delivery.MergeBotStagingV2ForTest{}, "Verdict", plainFixedWord},
	{core.NewIssueSettings{}, "Label", "it is the name of the label that a new issue gets"},
	{core.RouteIndexEntry{}, "Description", plainProgramWords},
	{core.RouteIndexV2Entry{}, "Description", plainProgramWords},
	{toolspec.ToolField{}, "Description", plainProgramWords},
	{search.SearchRecordReadForTest{}, "Words", "the words that a person typed into the search"},
	{search.SearchRecordReadForTest{}, "FallbackReason", plainProgramWords},
	{model.SpecCheckRunRead{}, "Reason", plainProgramWords},
	{specform.Finding{}, "Excerpt", "the words of a spec that its form check quotes, taken out as plain words"},
	{core.SpecFormUnreadForTest{}, "Line", "the line of a spec that its form check could not read, quoted as written"},
	{model.CommentDelivery{}, "Error", plainProgramWords},
	{model.CommentDelivery{}, "ResolveError", plainProgramWords},
	{model.MessageDelivery{}, "Error", plainProgramWords},
	{model.AnchorPosition{}, "AnchorBlockError", plainProgramWords},
	{model.ArchitectureSource{}, "LastError", plainProgramWords},
	{model.ArchitectureTreeSource{}, "LastError", plainProgramWords},
	{access.IssueEventPageErrorV2ForTest{}, "Error", plainProgramWords},
	{core.LegionBoardHeaderForTest{}, "ReadError", plainProgramWords},
	{core.LegionIssueReadForTest{}, "Error", plainProgramWords},
	{deliverymodel.DeliverySettings{}, "LastError", plainProgramWords},
	{goingplan.Row{}, "Reason", plainProgramWords},
	{legion.HeldIssue{}, "Reason", plainProgramWords},
	{issues.CheckInView{}, "Prompt", plainUndrawn},
	{issues.CheckInReminderView{}, "Text", plainUndrawn},
	{apicheckins.SessionCheckInViewForTest{}, "Prompt", plainUndrawn},
	{apicheckins.CheckInReportFormViewForTest{}, "Title", plainIssueTitle},
	{apicheckins.CheckInReportFormViewForTest{}, "Person", "it is a person's name in the people list, or a login"},
	{apicheckins.CheckInReportFormTaskForTest{}, "Name", "it is the first line of a task's text, which the form writes as plain text"},
	{apicheckins.CheckInFormQuestionForTest{}, "Text", "it is a person's comment on one line, which the form gives the agent as plain text; the comment's own read carries its tree"},
	{checkinreport.Report{}, "Overall", plainReportPart},
	{checkinreport.Report{}, "Finished", plainReportPart},
	{checkinreport.Report{}, "Doing", plainReportPart},
	{checkinreport.Report{}, "FromYou", plainReportPart},
	{checkinreport.Blocked{}, "What", plainReportPart},
	{checkinreport.Blocked{}, "Cause", plainReportPart},
	{checkinreport.TaskLine{}, "Task", plainReportPart},
	{checkinreport.TaskLine{}, "Line", plainReportPart},
}

func TestATitleThatIsPlainTextHasNoTreeBesideIt(t *testing.T) {
	t.Parallel()
	for _, problem := range plainTextProblems(plainTextFields) {
		t.Error(problem)
	}
}

func plainTextProblems(fields []plainTextField) []string {
	var problems []string
	plain := map[reflect.Type]map[string]plainTextField{}
	unreached := map[string]bool{}
	for _, entry := range fields {
		row := reflect.TypeOf(entry.row)
		if plain[row] == nil {
			plain[row] = map[string]plainTextField{}
		}
		plain[row][entry.field] = entry
		unreached[row.String()+"."+entry.field] = true
	}
	for _, route := range core.RoutesAndEntries(apptest.Table(false)) {
		shape := core.ApiRouteShapeForTest(route)
		bodies := []any{shape.Response}
		for _, answer := range shape.Also {
			bodies = append(bodies, answer.Body)
		}
		walked := map[reflect.Type]bool{}
		for _, body := range bodies {
			if body == nil {
				continue
			}
			walkAnswerObjects(reflect.TypeOf(body), walked, func(object reflect.Type, members map[string]reflect.StructField, holders map[string]reflect.Type) {
				for name, member := range members {
					entry, listed := plain[holders[name]][member.Name]
					if !listed {
						continue
					}
					delete(unreached, holders[name].String()+"."+member.Name)
					for _, tree := range []string{name + "_tree", name + "_trees"} {
						if _, beside := members[tree]; beside {
							problems = append(problems, fmt.Sprintf("%s %s answers %s beside %s of %s, but %s", route.Method, route.Pattern, tree, name, object, entry.why))
						}
					}
				}
			})
		}
	}
	for name := range unreached {
		problems = append(problems, "no route answers "+name+", which the list says stays plain")
	}
	sort.Strings(problems)
	return problems
}

var wordsThatNameAText = []string{
	"text", "body", "reason", "question", "answer", "description", "words", "prompt", "instructions", "verdict", "excerpt", "heading", "label", "line", "error",
}

// TestEachTextOfAReadHasATreeOrAReason fails for a field of a read's answer that is named as a text
// is and stands neither in storedTextRegistry nor in plainTextFields.
func TestEachTextOfAReadHasATreeOrAReason(t *testing.T) {
	t.Parallel()
	judged := make(map[string]bool, len(storedTextRegistry)+len(plainTextFields))
	for _, entry := range storedTextRegistry {
		judged[reflect.TypeOf(entry.Row).String()+"."+entry.Field] = true
	}
	for _, entry := range plainTextFields {
		judged[reflect.TypeOf(entry.row).String()+"."+entry.field] = true
	}
	unjudged := map[string]string{}
	for _, route := range core.RoutesAndEntries(apptest.Table(false)) {
		read := route.Method + " " + route.Pattern
		if _, posted := storedTextReads[read]; route.Method != http.MethodGet && !posted {
			continue
		}
		shape := core.ApiRouteShapeForTest(route)
		bodies := []any{shape.Response}
		for _, answer := range shape.Also {
			bodies = append(bodies, answer.Body)
		}
		walked := map[reflect.Type]bool{}
		for _, body := range bodies {
			if body == nil {
				continue
			}
			walkAnswerObjects(reflect.TypeOf(body), walked, func(_ reflect.Type, members map[string]reflect.StructField, holders map[string]reflect.Type) {
				for name, member := range members {
					held := member.Type
					for held.Kind() == reflect.Pointer || held.Kind() == reflect.Slice {
						held = held.Elem()
					}
					field := holders[name].String() + "." + member.Name
					if held.Kind() == reflect.String && member.Tag.Get("enum") == "" && !judged[field] &&
						slices.Contains(wordsThatNameAText, name[strings.LastIndexByte(name, '_')+1:]) {
						unjudged[field] = read
					}
				}
			})
		}
	}
	for _, field := range slices.Sorted(maps.Keys(unjudged)) {
		t.Errorf("%s answers %s, which has no entry in storedTextRegistry and no reason in plainTextFields", unjudged[field], field)
	}
}

func walkAnswerObjects(row reflect.Type, walked map[reflect.Type]bool, visit func(reflect.Type, map[string]reflect.StructField, map[string]reflect.Type)) {
	switch row.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Map:
		walkAnswerObjects(row.Elem(), walked, visit)
		return
	case reflect.Struct:
	default:
		return
	}
	if walked[row] {
		return
	}
	walked[row] = true
	members, holders := map[string]reflect.StructField{}, map[string]reflect.Type{}
	var flatten func(reflect.Type)
	flatten = func(holder reflect.Type) {
		for holder.Kind() == reflect.Pointer {
			holder = holder.Elem()
		}
		if holder.Kind() != reflect.Struct {
			return
		}
		for position := range holder.NumField() {
			field := holder.Field(position)
			if field.Anonymous && field.Tag.Get("json") == "" {
				flatten(field.Type)
				continue
			}
			if name, encoded := jsonName(field); encoded {
				members[name], holders[name] = field, holder
			}
		}
	}
	flatten(row)
	visit(row, members, holders)
	for name, member := range members {
		if raw, named := api.RawFieldGoTypeForTest(holders[name], name); named {
			walkAnswerObjects(raw, walked, visit)
			continue
		}
		walkAnswerObjects(member.Type, walked, visit)
	}
}

func storedTextIndex(t *testing.T) map[reflect.Type]map[string]apitest.StoredTextField {
	t.Helper()
	index := map[reflect.Type]map[string]apitest.StoredTextField{}
	for _, entry := range storedTextRegistry {
		row := reflect.TypeOf(entry.Row)
		if _, held := row.FieldByName(entry.Field); !held {
			t.Fatalf("the registry names %s.%s, which that type does not hold", row, entry.Field)
		}
		if index[row] == nil {
			index[row] = map[string]apitest.StoredTextField{}
		}
		index[row][entry.Field] = entry
	}
	return index
}

func jsonName(field reflect.StructField) (string, bool) {
	if field.PkgPath != "" && !field.Anonymous {
		return "", false
	}
	name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
	switch name {
	case "-":
		return "", false
	case "":
		return field.Name, true
	}
	return name, true
}

func walkStoredTexts(row reflect.Type, steps []string, index map[reflect.Type]map[string]apitest.StoredTextField, walking map[reflect.Type]bool, found *[]apitest.StoredTextPath) {
	for row.Kind() == reflect.Pointer {
		row = row.Elem()
	}
	switch row.Kind() {
	case reflect.Slice, reflect.Array:
		walkStoredTexts(row.Elem(), append(steps, apitest.ListStep), index, walking, found)
		return
	case reflect.Map:
		walkStoredTexts(row.Elem(), append(steps, apitest.MapStep), index, walking, found)
		return
	case reflect.Struct:
	default:
		return
	}
	if walking[row] {
		return
	}
	walking[row] = true
	defer delete(walking, row)
	for position := range row.NumField() {
		field := row.Field(position)
		name, encoded := jsonName(field)
		if !encoded {
			continue
		}
		at := steps
		if field.Anonymous && field.Tag.Get("json") == "" {
			walkStoredTexts(field.Type, at, index, walking, found)
			continue
		}
		at = append(slices.Clone(steps), name)
		if entry, registered := index[row][field.Name]; registered {
			*found = append(*found, apitest.StoredTextPath{Steps: at, Entry: entry})
			continue
		}
		walkStoredTexts(field.Type, at, index, walking, found)
	}
	for _, arm := range api.ItemUnionArmsForTest(row) {
		walkStoredTexts(arm, steps, index, walking, found)
	}
}

func storedTextPathsOf(route core.ApiRouteForTest, index map[reflect.Type]map[string]apitest.StoredTextField) []apitest.StoredTextPath {
	shape := core.ApiRouteShapeForTest(route)
	bodies := []any{shape.Response}
	for _, answer := range shape.Also {
		bodies = append(bodies, answer.Body)
	}
	var found []apitest.StoredTextPath
	for _, body := range bodies {
		if body == nil {
			continue
		}
		walkStoredTexts(reflect.TypeOf(body), nil, index, map[reflect.Type]bool{}, &found)
	}
	seen := map[string]bool{}
	paths := make([]apitest.StoredTextPath, 0, len(found))
	for _, path := range found {
		if key := path.At(); !seen[key] {
			seen[key] = true
			paths = append(paths, path)
		}
	}
	sort.Slice(paths, func(left, right int) bool { return paths[left].At() < paths[right].At() })
	return paths
}

type storedTextRead struct {
	target   string
	also     []string
	atTheCut []string
	body     any
	why      string
}

var relatedAsked = map[string]any{
	"title": "The ledger and the rows of its page",
	"text":  "Which ledger posts each row, and which ledger does the page draw its rows from?",
}

var storedTextReads = map[string]storedTextRead{
	apitest.RelatedRead: {
		target: "/api/v1/projects/$project/related",
		body:   relatedAsked,
		why:    "a read served over POST, which the read drive's registry of GET rows does not hold",
	},
	"GET /api/v1/agents/{session_id}/answers": {
		also: []string{"/api/v1/agents/$session/answers?after=$answersCursor"},
		why:  "an after read answers what changed since an earlier read's cursor, which the walk takes before one answer it writes",
	},
	"GET /api/v1/references": {
		also: []string{"/api/v1/references?to=$runRef"},
		why:  "a run target answers the run's whole words at node.text",
	},
	"GET /api/v1/comments/{id}": {also: []string{"/api/v1/comments/$blockReply", "/api/v1/comments/$pieceReply", "/api/v1/comments/$suggestion"},
		why: "the drive names a thread root, which answers no reply_block and suggests no replacement"},
	"GET /api/v1/issues/{key}/messages/{id}": {also: []string{"/api/v1/issues/$issue/messages/$blockReplyMessage"},
		why: "the drive names a thread root, which answers no reply_block"},
	"GET /api/v1/comments/{id}/blocks": {also: []string{"/api/v1/comments/$footerComment/blocks", "/api/v1/comments/$pieceComment/blocks"},
		why: "the drive names a comment whose body holds no HTML and no U+FEFF, which reads alike in both modes and as a whole text or a piece"},
	"GET /api/v1/comments/{id}/history": {also: []string{"/api/v1/comments/$footerComment/history"},
		why: "the drive names a corrected comment whose kept body holds no HTML, which reads alike in both modes"},
	"GET /api/v1/issues/{key}/decisions": {also: []string{"/api/v1/issues/$issue/decisions?view=spec-marks"},
		why: "the drive reads every decision, and the view of the spec's marks answers its entries through a read of its own"},
	"GET /api/v1/issues/{key}/events": {also: []string{"/api/v1/issues/$closedIssue/events"},
		why: "the drive names an issue that stands open and was created with no reason for its components"},
	"GET /api/v1/asks/{id}": {also: []string{"/api/v1/asks/$resolvedAsk"}, why: "the drive names an answered ask, which carries no resolution"},
	"GET /api/v1/issues/{key}/references": {also: []string{"/api/v1/issues/$issue/references?direction=out", "/api/v1/issues/$issue/references?direction=in"},
		why: "the drive reads the whole closure, and a page of one direction alone answers its rows as items"},
	"GET /api/v1/issues": {also: []string{"/api/v1/issues?advances=$priority"},
		why: "the drive reads the listing of a project, and a listing of one priority's issues is answered by a read of its own"},
	"GET /api/v1/lenses": {also: []string{"/api/v1/lenses?on=$specRef", "/api/v1/lenses?on=$lensRef", "/api/v1/lenses?on=$premortemRef"},
		why: "the drive reads the lenses on the issue, and the seed's stand on the spec"},
	"GET /api/v1/reference-targets": {also: []string{"/api/v1/reference-targets?ref=$lensRef&ref=$riskRef&ref=$constraintRef&ref=$specRef%23b-r1%40v1",
		"/api/v1/reference-targets?ref=$issueRef%2Fask%2F$ask&ref=$issueRef%2Fcomment%2F$comment&ref=$issueRef%2Fmessage%2F$message&ref=$resultRef&ref=$runRef",
		"/api/v1/reference-targets?ref=$issueRef&ref=$specRef&ref=$specRef%23b-r1&ref=$componentRef"},
		why: "the drive names an issue and a document, whose names carry no tree"},
}

// TestEveryRouteThatAnswersStoredTextAnswersItsTreeOnlyUnderTheHeader walks every GET route of the
// table, and the two reads served over POST, for the paths at which a stored text of the registry
// stands in the Go type the route answers, including each arm of an item union. It walks a route of
// two addresses at the public one. For each such path, on each variant of the read, that version's
// emitted document declares the tree beside it. A request carrying `Dispatch-Trees: 1` receives the
// tree pmdoc.DisplayJSONWithout makes from that text. A request without the header receives no tree.
// A route that answers a past time is read there too, in a form it serves then.
//
// It fails naming a route and a path that no variant's answer holds as a non-empty text, and an
// event's text that an issue's event log does not hold (apitest.LoggedEventTexts), so a seed that misses a
// record cannot hide a route or an event.
func TestEveryRouteThatAnswersStoredTextAnswersItsTreeOnlyUnderTheHeader(t *testing.T) {
	t.Parallel()
	index := storedTextIndex(t)

	world := newStoredTextWorld(t)
	world.Values["answersCursor"] = world.AnswersCursorBeforeAnAnswer(t)
	cut := world.Cut(t)
	atTheCut, err := asof.ParseCut(cut)
	if err != nil {
		t.Fatalf("read the walk's cut %q: %v", cut, err)
	}
	apitest.FillTextVersionsPast(t, world.Raw, atTheCut)
	documents := readOpenAPIDocuments(t)

	readsStoredText := func(route core.ApiRouteForTest) bool {
		name := apptest.RouteName(route)
		return !route.AtSecondAddress() && (route.Method == http.MethodGet || name == apitest.RelatedRead || name == apitest.RelatedSearchesRead) &&
			len(storedTextPathsOf(route, index)) > 0
	}
	visits := apptest.VisitsOfEntries(t, false, readsStoredText)
	routes, reads := 0, 0
	table := apptest.Table(false)
	for answering := range core.AnsweringRoutes(table) {
		route, name := *answering, apptest.RouteName(*answering)
		if !readsStoredText(route) {
			continue
		}
		paths := storedTextPathsOf(route, index)
		routes++
		read := storedTextReads[name]
		if read.target == "" {
			drive, held := routedrives.ReadRowDrives[name]
			if !held {
				t.Errorf("%s answers registered stored text but has no request target", name)
				continue
			}
			read.target = drive.Target
			if drive.StepReportTarget != "" {
				read.also = append(slices.Clone(read.also), drive.StepReportTarget)
			}
		}
		body := read.body
		fill := func(addresses []string) []string {
			filled := make([]string, len(addresses))
			for index, at := range addresses {
				asked := testserver.AtPublicAddress(t, table, route, at, read.body)
				filled[index], body = world.Fill(t, asked.Target), asked.Body
			}
			return filled
		}
		targets, atTheCut := fill(append([]string{read.target}, read.also...)), fill(read.atTheCut)
		run := name
		method, pattern := route.CalledAddress()
		if method+" "+pattern != name {
			run += " at " + method + " " + pattern
		}
		t.Run(run, func(t *testing.T) {
			reads += world.DriveStoredText(t, route, targets, atTheCut, body, paths, documents.of(t, pattern), cut)
			visits.Add(route)
		})
	}
	t.Logf("walked %d routes that answer stored text, in %d readings", routes, reads)
	t.Run("workflow_question_trees", func(t *testing.T) {
		requireWorkflowQuestionTrees(t, world)
	})
}

func requireWorkflowQuestionTrees(t *testing.T, world *routedrives.DriveWorld) {
	t.Helper()
	target := world.Fill(t, "/api/v2/issues/$workflowIssue/workflow")
	internal := strings.Replace(target, "/api/v2", core.InternalPrefix, 1)
	read := func(target string, trees bool) map[string]any {
		t.Helper()
		request := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, apitest.DrivePerson)
		if trees {
			request.Header.Set(texttrees.Header, "1")
		}
		response := apitest.WantStatus(t, fmt.Sprintf("GET %s (trees=%t)", target, trees), world.Rig.Serve(request), http.StatusOK)
		return apitest.DecodeBody[map[string]any](t, response)
	}
	plain, shaped := read(target, false), read(target, true)
	if got, want := apitest.MustEncode(t, read(internal, true)), apitest.MustEncode(t, shaped); !bytes.Equal(got, want) {
		t.Errorf("GET %s with %s: 1 = %s, want the answer of %s: %s", internal, texttrees.Header, got, target, want)
	}
	const question = "Which **branch** should ship?"
	want := apitest.SameShape(t, json.RawMessage(`{
		"type": "doc",
		"content": [{"type": "paragraph", "content": [
			{"type": "text", "text": "Which "},
			{"type": "text", "text": "branch", "marks": [{"type": "strong", "attrs": {"marker": "*"}}]},
			{"type": "text", "text": " should ship?"}
		]}]
	}`))
	for _, variant := range []struct {
		name  string
		steps []string
		wait  bool
	}{
		{"people_ask", []string{"people", "asks", apitest.ListStep}, false},
		{"scoped_issue_ask", []string{"asks", apitest.ListStep}, true},
	} {
		t.Run(variant.name, func(t *testing.T) {
			path := strings.Join(variant.steps, ".")
			ask := func(answer map[string]any) map[string]any {
				t.Helper()
				var matches []map[string]any
				apitest.EachPlace(answer, variant.steps, 0, nil, nil, func(_, _ map[string]any, value any) {
					row, _ := value.(map[string]any)
					if apitest.MemberString(row, "question") == question {
						matches = append(matches, row)
					}
				})
				if len(matches) != 1 {
					t.Fatalf("%s contains %d asks with question %q, want one", path, len(matches), question)
				}
				return matches[0]
			}
			plainAsk, shapedAsk := ask(plain), ask(shaped)
			if _, held := plainAsk["question_tree"]; held {
				t.Errorf("%s.question_tree is present without Dispatch-Trees: 1", path)
			}
			if got := apitest.MustEncode(t, shapedAsk["question_tree"]); !bytes.Equal(got, want) {
				t.Errorf("%s.question_tree = %s, want %s", path, got, want)
			}
			if wait, held := shapedAsk["wait"]; held != variant.wait || variant.wait && wait == nil {
				t.Errorf("%s.wait = %v (present: %t), want a declared wait only on the scoped issue ask", path, wait, held)
			}
		})
	}
}
