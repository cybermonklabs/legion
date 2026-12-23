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
	State      string                 `json:"state" enum:"open,answered,resolved"`
	Answer     *AskAnswerWithTree     `json:"answer,omitempty"`
	Resolution *AskResolutionWithTree `json:"resolution,omitempty"`
}

// AskAnswerWithTree is an answer a read gives with the trees of its texts: its own text, and the
// label of each option it chose. It is the read's own shape rather than fields on model.AskAnswer
// itself: the answer is an event payload's shape, and no payload gains a tree field. A search
// hit's ask, a person's answer history, an ask's thread and the ask itself all answer with it.
type AskAnswerWithTree struct {
	model.AskAnswer
	TextTree      DisplayTree   `json:"text_tree,omitempty"`
	SelectedTrees []DisplayTree `json:"selected_trees,omitempty"`
}

// AskResolutionWithTree is why an ask no longer needs an answer, with the tree of that reason.
// It is the read's own shape rather than fields on model.AskResolution itself, for the reason
// AskAnswerWithTree gives: the resolution is part of an event payload's shape, and no payload
// gains a tree field. Every read that answers a resolution answers it with this shape - an ask
// read, a search hit's ask and a document's decision entry.
type AskResolutionWithTree struct {
	model.AskResolution
	ReasonTree DisplayTree `json:"reason_tree,omitempty"`
}

// SearchResult is one ranked Dispatch search hit.
type SearchResult struct {
	Kind                    string                `json:"kind"`
	Owner                   model.SearchOwner     `json:"owner"`
	Issue                   *model.SearchIssue    `json:"issue,omitempty"`
	Artifact                *model.SearchArtifact `json:"artifact,omitempty"`
	ID                      string                `json:"id"`
	BlockID                 *string               `json:"block_id,omitempty"`
	Snippet                 string                `json:"snippet"`
	SnippetTree             DisplayTree           `json:"snippet_tree,omitempty"`
	SnippetTreeTaskComments []int                 `json:"snippet_tree_task_comments,omitempty"`
	Rank                    float64               `json:"rank"`
	Href                    string                `json:"href"`
	EditedAt                *time.Time            `json:"edited_at,omitempty"`
	DeletedAt               *time.Time            `json:"deleted_at,omitempty"`
	DeletedBy               *model.Actor          `json:"deleted_by,omitempty"`
	Ask                     *SearchAsk            `json:"ask,omitempty"`
	Author                  *model.Actor          `json:"author,omitempty"`
}

// SearchResponse is one page of the fused search result list.
type SearchResponse struct {
	Results     []SearchResult           `json:"results"`
	Total       int                      `json:"total"`
	Reachable   int                      `json:"reachable"`
	TotalCapped bool                     `json:"total_capped,omitempty"`
	Limit       int                      `json:"limit"`
	Offset      int                      `json:"offset"`
	TookMS      int64                    `json:"took_ms"`
	Degraded    string                   `json:"degraded,omitempty"`
	Query       model.SearchQueryReading `json:"query"`
	Filters     model.SearchFilters      `json:"filters"`
	SearchID    string                   `json:"search_id,omitempty"`
}
