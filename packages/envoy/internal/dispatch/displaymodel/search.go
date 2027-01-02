package displaymodel

import (
	wiresearch "github.com/sjawhar/envoy/dispatchwire/search"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type SearchAsk struct {
	State      string                 `json:"state" closedset:"ask_state,v1"`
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

type SearchResult wiresearch.SearchResult[model.Actor, SearchAsk, DisplayTree, model.TextScope]

// SearchProtection is what protects the words of a stored row. Table and ID name that row. Unfilled says that it has no
// keys yet, so what protects its words is not known.
type SearchProtection struct {
	Project             *string
	Owner               *string
	Parties             []string
	TargetProjectKeys   []string
	TargetOwnerRequired bool
	TargetParties       []string

	Table, ID string
	Unfilled  bool
}

type SearchResponse wiresearch.SearchResponse[SearchResult]
