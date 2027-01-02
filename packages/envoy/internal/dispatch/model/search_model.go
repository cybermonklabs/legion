package model

import wiresearch "github.com/sjawhar/envoy/dispatchwire/search"

// SearchOwner is the shared search response field.
type SearchOwner = wiresearch.SearchOwner

// SearchArtifact is the shared search response field.
type SearchArtifact = wiresearch.SearchArtifact

// SearchIssue is the shared search response field.
type SearchIssue = wiresearch.SearchIssue

// SearchQueryReading is the shared search response field.
type SearchQueryReading = wiresearch.SearchQueryReading

// SearchFilters is the shared search response field.
type SearchFilters = wiresearch.SearchFilters

// SearchCoverage is how much of what meaning search covers has a current vector from the
// configured embedder (INFRA-393, GET /api/v2/search-coverage).
// Identity is the embedder's identity (embed.Embedder.Identity), Place ("bedrock", "azure", or
// "dev" for the local harness's own embedder, which no deployment runs) and Model are read from
// it; all three are null when no embedder is configured, and then nothing is current.
//
// Kinds and Total cover what the index holds; NotIndexed names what it does not, so a reader
// can tell a kind that is covered and complete from one nothing indexes at all.
type SearchCoverage struct {
	Identity   *string                    `json:"identity"`
	Place      *string                    `json:"place"`
	Model      *string                    `json:"model"`
	Total      SearchCoverageCounts       `json:"total"`
	Kinds      SearchCoverageKinds        `json:"kinds"`
	NotIndexed []SearchCoverageNotIndexed `json:"not_indexed"`
}

// SearchCoverageKinds is SearchCoverage's counts for each kind meaning search ranks: the issue,
// whose vector is its title and the head of its spec, and one kind for each kind of window of
// blocks - a document's, a comment's, a message's and an ask's parts - whose items are the
// windows themselves, not the documents or the comments they belong to.
type SearchCoverageKinds struct {
	Issue         SearchCoverageCounts `json:"issue"`
	DocumentBlock SearchCoverageCounts `json:"document_block"`
	CommentBlock  SearchCoverageCounts `json:"comment_block"`
	MessageBlock  SearchCoverageCounts `json:"message_block"`
	AskPart       SearchCoverageCounts `json:"ask_part"`
}

// SearchCoverageNotIndexed is one kind of node neither search leg holds a row of: Kind names it
// and Items is how many of it the database holds, counted from the table that holds it. It is a
// list of its own rather than a kind of SearchCoverageKinds on purpose: a kind with no row of
// its own would read there as items 0, current 0, lacking 0, which is what a covered kind with
// nothing left to embed reads as, and the two mean opposite things. A row here carries no
// current, lacking or failed, because none of those is defined for a kind nothing indexes, and
// its Items is in no total: Total sums the covered kinds alone.
type SearchCoverageNotIndexed struct {
	Kind  string `json:"kind"`
	Items int64  `json:"items"`
}

// SearchCoverageCounts splits Items, the searchable items of a kind (or of all of them), into
// Current (embedded at the item's current text by the configured identity), Failed (dead and not
// current) and Lacking (the rest). An item whose text is empty or only white space is not
// searchable by meaning and is in none of them: it needs no vector. OldestLackingSeconds is how
// long the longest-waiting lacking item has waited for its vector, counted from when its row last
// became pending or from when the item was written, whichever is later; null when nothing lacks.
type SearchCoverageCounts struct {
	Items                int64  `json:"items"`
	Current              int64  `json:"current"`
	Lacking              int64  `json:"lacking"`
	Failed               int64  `json:"failed"`
	OldestLackingSeconds *int64 `json:"oldest_lacking_seconds"`
}
