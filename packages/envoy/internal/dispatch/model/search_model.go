package model

// SearchOwner identifies the issue or standalone project document that owns a search result.
// An issue owner carries Key, Title and Status; a document owner carries Project, Slug,
// ArtifactID and Name.
type SearchOwner struct {
	Kind       string `json:"kind" enum:"issue,document"`
	Key        string `json:"key,omitempty"`
	Title      string `json:"title,omitempty"`
	Status     string `json:"status,omitempty" closedset:"issue_status"`
	Project    string `json:"project,omitempty"`
	Slug       string `json:"slug,omitempty"`
	ArtifactID string `json:"artifact_id,omitempty"`
	Name       string `json:"name,omitempty"`
}

// SearchArtifact identifies an artifact attached to a global search result.
type SearchArtifact struct {
	Slug string `json:"slug"`
	Name string `json:"name"`
}

// SearchIssue is the legacy issue-owner shape of a search hit.
type SearchIssue struct {
	Key    string `json:"key"`
	Title  string `json:"title"`
	Status string `json:"status" closedset:"issue_status"`
}

// SearchQueryReading is how GET /api/v1/search and GET /api/v2/search-results read the words they
// were given: Operators names the operator forms the query was read as using
// (contracts.SearchOperatorPhrase, SearchOperatorOr, SearchOperatorExclude), empty for a query that
// wrote none. A caller showing a person what was done with their words reads it rather than
// parsing them again. Mirrors contracts' SearchQueryReading.
//
// Broadened is whether the answer came from the query's words read with no condition: a search of
// the present whose query writes an operator (a phrase, an OR, an exclusion), and whose conditions
// no item the search keeps meets, drops those conditions and reads the query's words as plain
// words, ranked as a query of those words ranks them, where any item holds one (api.readBM25). Its
// keyword hits each hold one of the words, and its meaning hits are held to no word. It is false
// for every other answer: one whose words no item holds either, and a search at a past time's,
// which runs no such read.
//
// WordsLeftOut is how many of the search's different words its keyword half did not rank by, and is
// absent where it ranked by all of them: that half ranks by at most searchkit.SearchRankedWordsMax.
// The keyword matches in the answer's total are then those of the words it used alone. A phrase or a -word still
// holds whole, and the meaning half reads every word.
type SearchQueryReading struct {
	Operators    []string `json:"operators"`
	Broadened    bool     `json:"broadened"`
	WordsLeftOut int      `json:"words_left_out,omitempty"`
}

// SearchFilters is what one search narrowed every leg of itself by: the project, the issue
// status a row belongs to, who wrote the item it names, and the time the item was last written
// (RFC 3339). Each is absent when the request named it not at all. Mirrors contracts'
// SearchFilters.
type SearchFilters struct {
	Project      string `json:"project,omitempty"`
	Status       string `json:"status,omitempty"`
	Author       string `json:"author,omitempty"`
	UpdatedSince string `json:"updated_since,omitempty"`
}

// SearchCoverage is how much of what meaning search covers has a current vector from the
// configured embedder (INFRA-393, GET /api/v1/search/coverage and GET /api/v2/search-coverage).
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
