package search

import "time"

const SearchStepEmbedWait = "embed_wait"

const SearchRecordStoreTimeout = 30 * time.Second

const BM25RescoreDepth = 20

type SearchStep struct {
	Name    string `json:"name"`
	US      int64  `json:"us"`
	Outcome string `json:"outcome"`
	Path    string `json:"path,omitempty"`
}

type SearchRecordFilters struct {
	Projects      []string `json:"projects,omitempty"`
	ProjectCount  int      `json:"project_count,omitempty"`
	NumberProject string   `json:"number_project,omitempty"`
	Status        string   `json:"status,omitempty"`
	Author        string   `json:"author,omitempty"`
	Since         string   `json:"since,omitempty"`
	Until         string   `json:"until,omitempty"`
	Kinds         []string `json:"kinds,omitempty"`
	AsOf          string   `json:"as_of,omitempty"`
}
