package displaymodel

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// SearchAsk is where an ask hit stands, read when the search ran, so a reader of the hit knows
// whether the question still waits on a human and, once it does not, how it was settled.
// Answer is the ask's current answer when it is answered; on a resolved ask it is the last
// answer its ask.answered events recorded, the only place the answer survives on a row that
// document settlement retracted while it was answered, and nil when nobody answered.
// Answer.Selected is an empty list, never null, when the answer chose no option.
type SearchAsk struct {
	// State is "open", "answered" or "resolved": it is the asks row's own state, which
	// asks_state_check holds to those three (migration 0007_ask_resolution).
	State      string               `json:"state" enum:"open,answered,resolved"`
	Answer     *AskAnswerWithTree   `json:"answer,omitempty"`
	Resolution *model.AskResolution `json:"resolution,omitempty"`
}

// AskAnswerWithTree is an answer a read gives with the trees of its texts: its own text, and the
// label of each option it chose. It is the read's own shape rather than fields on model.AskAnswer
// itself: the answer is an event payload's shape, and no payload gains a tree field. A search
// hit's ask, a person's answer history, an ask's thread and the ask itself all answer with it.
type AskAnswerWithTree struct {
	model.AskAnswer
	// TextTree is the ProseMirror tree Text is shown as, present only for a caller that sent
	// `Dispatch-Trees: 1`.
	TextTree DisplayTree `json:"text_tree,omitempty"`
	// SelectedTrees is the ProseMirror tree each label of Selected is shown as, at that label's
	// own index, present only for a caller that sent `Dispatch-Trees: 1` and only where Selected
	// holds a label. A label is the label of an option the ask held when it was answered, which
	// the ask's write stored the tree of; it may be one the ask has since renamed or removed.
	SelectedTrees []DisplayTree `json:"selected_trees,omitempty"`
}

// SearchResult is one ranked Dispatch search hit.
type SearchResult struct {
	Kind  string            `json:"kind"`
	Owner model.SearchOwner `json:"owner"`
	// Issue mirrors Owner for issue-owned hits so agent clients built before the owner-only
	// shape keep rendering; remove once no installed pi-legion-envoy /
	// opencode-legion-envoy / claude-envoy (or a legacy claude-envoy-bridge install) predates it.
	Issue    *model.SearchIssue    `json:"issue,omitempty"`
	Artifact *model.SearchArtifact `json:"artifact,omitempty"`
	ID       string                `json:"id"`
	// BlockID is the block of the hit whose own text matched, among the blocks the window the
	// meaning leg found covers: for a document a block of the document, for a comment or a message
	// a block of its body, for an ask the part of its question, options or answer. It is nil on an
	// issue hit, which has no blocks, and on a hit only the keyword list found, which matched the
	// item's whole text rather than one of its windows.
	BlockID *string `json:"block_id,omitempty"`
	Snippet string  `json:"snippet"`
	// SnippetTree is the ProseMirror tree the snippet is shown as, with the match marked
	// (pmdoc.DisplaySnippetJSON): present only for a caller that sent `Dispatch-Trees: 1`.
	SnippetTree DisplayTree `json:"snippet_tree,omitempty"`
	// SnippetTreeTaskComments is the sorted zero-based ordinals among only snippet_tree's
	// html nodes whose whole value is "<!-- -->". Each listed occurrence was the sole
	// content of a boolean task's first paragraph in its full authored source. Present only
	// with Dispatch-Trees: 1 and a nonempty list; absence means cut context with no eligible
	// occurrences, never permission to infer ancestry from the cut tree.
	SnippetTreeTaskComments []int   `json:"snippet_tree_task_comments,omitempty"`
	Rank                    float64 `json:"rank"`
	Href                    string  `json:"href"`
	// EditedAt is the time a comment's or a message's author last edited it, absent on a hit of
	// another kind and on a post never edited.
	EditedAt *time.Time `json:"edited_at,omitempty"`
	// DeletedAt and DeletedBy are the mark of a comment or a message its author deleted, as the
	// reads of the post itself carry them (model.Comment, model.Message), absent on a hit of another kind and
	// on a post that stands. The delete clears the body and drops the post's windows in the same
	// transaction (api's clearDeletedPostBody, refs.TombstoneItem), so neither arm finds the
	// post once it commits. The mark is the backstop for a hit that reaches a deleted post all
	// the same, which no path of this build produces: such a hit's Snippet is empty, and the mark
	// is what tells its reader the post is deleted rather than blank.
	DeletedAt *time.Time   `json:"deleted_at,omitempty"`
	DeletedBy *model.Actor `json:"deleted_by,omitempty"`
	// Ask is set on ask hits and nil on every other kind; an ask removed between the search and
	// the read of its state keeps it nil too.
	Ask *SearchAsk `json:"ask,omitempty"`
	// Author is who wrote a comment, a message or an ask hit, read from the item's row once
	// GET /api/v1/search or GET /api/v2/search-results ran (api.attachAskStates,
	// api.attachItemAuthors), so a reader of the hit alone can say who said it. It is nil on an
	// issue hit and a document hit, and on an item removed after the search ran.
	Author *model.Actor `json:"author,omitempty"`
	// Lists is where the hit stood in each list its search of the present fused, which the search's
	// record keeps (SearchLists). It is no part of the wire shape.
	Lists SearchLists `json:"-"`
}

// SearchLists is where a hit of a search of the present stood in each of the three lists the
// search fuses by reciprocal rank (api's searchBM25FusedSQL): the body list and the title list,
// which rank an item's text and its name by BM25, and the meaning list, which ranks its windows by
// their cosine similarity with the query. Each is the zero SearchListPlace where its list does not
// hold the hit: every list of a hit of a search at a past time, which ranks by one weighted score
// and no place, and the meaning list of a keyword-only search, which runs none.
type SearchLists struct {
	Body, Title, Meaning SearchListPlace
}

// SearchListPlace is a hit's place in one list, 1-based among the list's distinct hits in the
// list's own order, the place the fusion read, and that list's own score of the hit: its BM25
// score in the body and the title list, higher for a better match, and its best window's cosine
// similarity with the query in the meaning list. Place is nil where the list does not hold the hit.
// Score is nil there too, and where the list holds the hit with no score: the body list of a query
// of conditions alone, which holds the newest items that meet them, and an issue the query names
// by key that the body list's read did not find.
type SearchListPlace struct {
	Place *int32
	Score *float64
}

// SearchResponse is one page of the fused search result list.
type SearchResponse struct {
	Results []SearchResult `json:"results"`
	// Total counts the matching items up to contracts.SearchTotalCap and adds reachable hits
	// omitted by that count. A search at a past time counts without a cap. Reachable is the
	// number of hits the pages can return.
	Total       int   `json:"total"`
	Reachable   int   `json:"reachable"`
	TotalCapped bool  `json:"total_capped,omitempty"`
	Limit       int   `json:"limit"`
	Offset      int   `json:"offset"`
	TookMS      int64 `json:"took_ms"`
	// Degraded names why search returned less than its full answer: "embedder_unavailable" when
	// no query embedding came back or no meaning slot came free, or "meaning_timeout" when the
	// meaning statement timed out, each a keyword-only answer; or "indexes_building" when a
	// search of the present ran while a search index it reads was still being built after a
	// deploy, so its keywords may miss items, unless one of the other two already marks it.
	// Empty for a normal or explicitly keyword-only answer.
	Degraded string `json:"degraded,omitempty"`
	// Query is how the words were read and Filters what the search narrowed every leg by: the
	// route answers both on every path, so a caller never has to guess which of its chips the
	// search applied (api's searchReading, api.searchAppliedFilters).
	Query   model.SearchQueryReading `json:"query"`
	Filters model.SearchFilters      `json:"filters"`
	// SearchID is the id of the search's record, made when the route took the search
	// and before it ran, so the command bar can name the search a person opened a hit of. It is
	// optional and additive: a client built before it ignores it, and an answer of a build before
	// it carries none. Set by the search routes alone (api's searchAnswer).
	SearchID string `json:"search_id,omitempty"`
}
