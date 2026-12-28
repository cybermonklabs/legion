package model

// SearchOwner identifies the issue or standalone project document that owns a search result.
// An issue owner carries Key, Title and Status; a document owner carries Project, Slug,
// ArtifactID and Name.
type SearchOwner struct {
	Kind       string `json:"kind" enum:"issue,document"`
	Key        string `json:"key,omitempty"`
	Title      string `json:"title,omitempty"`
	Status     string `json:"status,omitempty"`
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
	Status string `json:"status"`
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
// for every other answer: one whose words no item holds either, one whose second read ran out of
// its bound, and a search at a past time's, which runs no such read.
type SearchQueryReading struct {
	Operators []string `json:"operators"`
	Broadened bool     `json:"broadened"`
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
