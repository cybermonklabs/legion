package model

import (
	"slices"
	"time"
)

// SearchRecordProjectKeys is how many projects, or pairs of a kind and a project, one search record names at most.
const SearchRecordProjectKeys = 10

// SearchRecordStoreTimeout is how long after its answer a search may take to store its record.
const SearchRecordStoreTimeout = 30 * time.Second

// SearchShapeIssueKey is the shape of a search of issues that answered an issue's key directly.
const SearchShapeIssueKey = "issue-key"

// SearchShapeReferences is the shape of a search whose only word is an issue's key, and which listed
// the issue and what references it.
const SearchShapeReferences = "references"

// SearchKeywordListMatches is how many items of one author may match in a kind for the keyword list to read them
// from the author's items.
const SearchKeywordListMatches = 120

// SearchBM25RescoreDepth is how many of each kind's keyword candidates are scored again from their text.
const SearchBM25RescoreDepth = 20

// SearchStep is one step that a search ran, as its record keeps it.
type SearchStep struct {
	Name    string            `json:"name"`
	US      int64             `json:"us"`
	Outcome string            `json:"outcome"`
	Path    string            `json:"path,omitempty"`
	Calls   []SearchEmbedCall `json:"calls,omitempty"`
	Dropped *SearchColdDrops  `json:"dropped,omitempty"`
	Helpers *SearchHelpers    `json:"helpers,omitempty"`
}

// SearchEmbedCall is one call that a search's query embedding sent to the model service.
type SearchEmbedCall struct {
	Deployment   string            `json:"deployment"`
	US           int64             `json:"us"`
	Outcome      string            `json:"outcome" enum:"ok,failed,canceled,timed_out"`
	Taken        bool              `json:"taken"`
	IdleUS       *int64            `json:"idle_us"`
	Headers      map[string]string `json:"headers,omitempty"`
	OtherHeaders []string          `json:"other_headers,omitempty"`
}

// SearchColdDrops counts the meaning items that a search dropped before their walk, and samples them as pairs of a
// kind and a project.
type SearchColdDrops struct {
	Count  int         `json:"count"`
	Sample [][2]string `json:"sample"`
}

// Add counts one dropped item, and samples it while the sample has room.
func (d *SearchColdDrops) Add(kind, project string) {
	d.Count++
	if len(d.Sample) < SearchRecordProjectKeys {
		if d.Sample == nil {
			d.Sample = make([][2]string, 0, SearchRecordProjectKeys)
		}
		d.Sample = append(d.Sample, [2]string{kind, project})
	}
}

// KeepReadable leaves in the sample only the pairs whose project viewer reads.
func (d *SearchColdDrops) KeepReadable(viewer Viewer) {
	if d != nil {
		d.Sample = slices.DeleteFunc(d.Sample, func(slice [2]string) bool { return !viewer.Reads(slice[1]) })
	}
}

// SearchHelpers is how many helper connections a search asked for and how many opened a transaction.
type SearchHelpers struct {
	Asked  int `json:"asked"`
	Opened int `json:"opened"`
}

// SearchRecordFilters is what a search narrowed by, as its record keeps it.
type SearchRecordFilters struct {
	Projects      []string `json:"projects,omitempty"`
	ProjectCount  int      `json:"project_count,omitempty"`
	NumberProject string   `json:"number_project,omitempty"`
	Status        string   `json:"status,omitempty" closedset:"issue_status"`
	Author        string   `json:"author,omitempty"`
	Since         string   `json:"since,omitempty"`
	Until         string   `json:"until,omitempty"`
	Kinds         []string `json:"kinds,omitempty"`
	AsOf          string   `json:"as_of,omitempty"`
}
