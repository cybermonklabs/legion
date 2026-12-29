package displaymodel

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"

type WriteSuggestion struct {
	Kind        string                `json:"kind"`
	Owner       model.SearchOwner     `json:"owner"`
	Artifact    *model.SearchArtifact `json:"artifact,omitempty"`
	ID          string                `json:"id"`
	Snippet     string                `json:"snippet"`
	SnippetTree DisplayTree           `json:"snippet_tree,omitempty"`
	Href        string                `json:"href"`
	Ask         *model.RelatedAsk     `json:"ask,omitempty"`
}

type Suggestions struct {
	Outcome         string                     `json:"outcome"`
	Search          string                     `json:"search,omitempty"`
	SearchNote      string                     `json:"search_note,omitempty"`
	SearchQuery     string                     `json:"search_query,omitempty"`
	Related         []WriteSuggestion          `json:"related"`
	OtherProjects   []WriteSuggestion          `json:"other_projects,omitempty"`
	Missing         string                     `json:"missing,omitempty"`
	TitleMatches    []model.DuplicateCandidate `json:"title_matches,omitempty"`
	LikelyDuplicate *model.DuplicateCandidate  `json:"likely_duplicate,omitempty"`
	NearCopyCheck   string                     `json:"near_copy_check,omitempty"`
}
