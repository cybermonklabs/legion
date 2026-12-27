package displaymodel

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type SearchAsk struct {
	State      string                 `json:"state" enum:"open,answered,resolved"`
	Answer     *AskAnswerWithTree     `json:"answer,omitempty"`
	Resolution *AskResolutionWithTree `json:"resolution,omitempty"`
}

type AskAnswerWithTree struct {
	model.AskAnswer
	TextTree      DisplayTree   `json:"text_tree,omitempty"`
	SelectedTrees []DisplayTree `json:"selected_trees,omitempty"`
}

type AskResolutionWithTree struct {
	model.AskResolution
	ReasonTree DisplayTree `json:"reason_tree,omitempty"`
}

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
	Protection              SearchProtection      `json:"-"`
	model.NamedDocument
}

// SearchProtection is the stored source protection captured with a search hit's words.
type SearchProtection struct {
	Project             *string
	Owner               *string
	Parties             []string
	TargetProjectKeys   []string
	TargetOwnerRequired bool
	TargetParties       []string

	// Table and ID name the row that holds this protection.
	Table, ID string
	// Unfilled says that the row has no keys yet, so what protects its words is not known.
	Unfilled bool
}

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
