package usecases

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/nodes"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/decisions", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Read:  core.ReadNoHistoryNoted(core.DocsCompactionNote),
		Description: "The issue's decisions, read from the store: " +
			"each live `decision` block node of any of its documents that the caller may see and each answered ask the issue " +
			"asked, in the order of entries (below), with its block, ref and text, its text_sha256 (a decision's " +
			"own words, none of the readings it closes with), kind agent for a decision and person for an answered ask " +
			"or a decision a person decided that nobody kept, the asks it came from, its uncertainty, whether it is " +
			"replaced, the version its words last changed in, the keep a person recorded, whether it waits for review, " +
			"and one link per spec node it shaped, each stale when the decision's words changed after the tie and the " +
			"node's text has not changed since. No read answers from the text of a decisions document. limit 1 to 200 " +
			"(default 50) and offset; document is the dispatch:// address of the issue's decisions document, or null if none stands. " +
			"A retired document stands again if it has a version newer than its latest retirement, or a content-changing update or checkpoint above its retirement's update mark. " +
			"include=open_questions adds open_questions beside them, its open asks whose " +
			"block is in its spec, oldest first, each as GET /api/v2/asks answers it. " +
			"include=entries adds entries beside them, always whole: limit and offset page items alone, so a caller that " +
			"wants entries only sends limit=1. entries holds the issue's decision records, the open and the declined asks " +
			"that items leaves out among them: one entry for each ask node of a question the issue asked, on any of its " +
			"documents or on the issue itself, and each `decision` block node of any of its documents that the caller may see, each at any state " +
			"but gone, found by its node and not by a block-index row, so a document that still owes its block index lists " +
			"its decisions; a copy of an answered ask is no entry. Open asks come first, oldest first, then every other " +
			"entry by its time (an answer's, a resolution's, or the version its words last changed in). Each entry names the " +
			"node that holds it (node {kind, id}, ref, document {artifact_id, ref, block_id, block}) and that node's state " +
			"(live, proposed, settled or overtaken), kind person for an ask, agent for a decision and declined for an ask " +
			"the person declined, its text (an ask's question, a decision's own words) and text_sha256, an ask's question, " +
			"options, urgency and multiple from its row and its answer_state, answer, selected, answered_by, answered_at and " +
			"resolution from its node, declined and declined_note (a declined ask carries no answer), a decision's " +
			"uncertainty, uncertainty_reason, kept_by and kept_text_sum, decided_by (the far end of its decided_by tuple, " +
			"{kind, id, title?}: title is a session's, the newest title it stamped on anything it wrote, absent for a person " +
			"and for a session that stamped none), from_ask (a decision's, the id of each ask its from_ask tuples reach; [] " +
			"on an ask), replaced, kept (of the agreements with the decision the newest with its present words, or the newest " +
			"of all where none has them), waiting_review, changed_version and changed_at (the version its own words last " +
			"changed in, readings left out), shaped (one link for each spec node a shaped tuple reaches, with the tuple's " +
			"event, the event that wrote the version the node's text last changed in, text_changed_event, stale, true when " +
			"the decision's own words changed after the tuple and the node's text has not changed since they did, and " +
			"changed_since_tie, true when the node's text changed after the tuple), and readings (each reading node, at any " +
			"state but gone, whose part_of reaches it and whose document the caller may see, in the order the readings were made, each with its state, its " +
			"created_at, the time its node was made, which a server of an earlier build leaves out, its text, the reading's own words without its fence lines, null " +
			"where the block index holds no text of it, and its authored_by, null where it holds none). An " +
			"entry whose stored value does not parse is left out and logged. " +
			"view=spec-marks narrows items, total and entries to the decisions and the answered asks that shaped a block of " +
			"the issue's spec, each with every link it holds, and an issue with no spec answers none; it changes neither " +
			"document nor open_questions. " +
			"index_owed names the documents whose block index is behind, as GET /api/v1/issues/{key}/decisions answers it. 404 ISSUE_NOT_FOUND.",
		Handler:  (&Server{Server: s}).listIssueDecisionsV2,
		Resource: "decisions", Kind: core.KindCollectionForAPI, Key: "{block_id}",
		Query:    apiissues.IssueDecisionsV2Query{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: nodes.IssueDecisionsV2{}},
		Refusals: core.ListRefusals(documentkit.IssueMissingRefusal),
	}
})
