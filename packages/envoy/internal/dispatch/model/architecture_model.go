package model

import (
	"time"
)

// ArchitectureSource names a repository and branch a project's architecture
// documents are imported from; a project has one per repository, and its
// component model is every source's components together. ID names the source
// within its project (the first source of a project before sources were per
// repository is 0) and is a server detail kept out of the JSON shape, as the
// repository already addresses a source. InstallationID caches the GitHub App
// installation the access check resolved — the importer re-resolves it on
// sync — and is kept out of the JSON shape too. The sync bookkeeping fields
// stay null until the importer runs; Components is how many components the
// source currently projects.
type ArchitectureSource struct {
	Project        string     `json:"project"`
	ID             int64      `json:"-"`
	Repo           string     `json:"repo"`
	Branch         string     `json:"branch"`
	Enabled        bool       `json:"enabled"`
	InstallationID int64      `json:"-"`
	CreatedBy      Actor      `json:"created_by"`
	CreatedAt      time.Time  `json:"created_at"`
	LastSyncAt     *time.Time `json:"last_sync_at"`
	LastCommit     *string    `json:"last_commit"`
	LastError      *string    `json:"last_error"`
	LastTreeSha    *string    `json:"-"`
	Components     int        `json:"components"`
}

// ArchitectureTreeSource is one source row's sync bookkeeping; the tree lists
// them in the order the project added its sources.
type ArchitectureTreeSource struct {
	Repo       string     `json:"repo"`
	Branch     string     `json:"branch"`
	LastCommit *string    `json:"last_commit"`
	LastSyncAt *time.Time `json:"last_sync_at"`
	LastError  *string    `json:"last_error"`
}

// ArchitectureTreeTotals are project-level counts: every filed issue (icebox
// and closed included), and the sizes of the three side lists plus the
// components that count no work.
type ArchitectureTreeTotals struct {
	IssuesDone            int `json:"issues_done"`
	IssuesTotal           int `json:"issues_total"`
	Unassigned            int `json:"unassigned"`
	NotArchitectural      int `json:"not_architectural"`
	ComponentsWithoutWork int `json:"components_without_work"`
	RetiredLinks          int `json:"retired_links"`
}

// ArchitectureTreeDependency is one depends_on edge of a component: the id of
// the component it depends on, and the edge's kind, build or runtime, each as
// notes.DependencyKind defines it.
// Kind is null for an edge a build from before the kinds stored, until its
// source is imported again.
type ArchitectureTreeDependency struct {
	ID   string  `json:"id"`
	Kind *string `json:"kind" enum:"build,runtime"`
}

// ArchitectureTreeIssue is an issue counted for a component. Attached is how:
// "direct" (its own row names the component), "inherited" (the row of an
// ancestor in its own project does), or "contained" (its effective set names
// a component this one contains; Via is that component). When several apply
// the strongest wins.
type ArchitectureTreeIssue struct {
	Key              string         `json:"key"`
	Title            string         `json:"title"`
	Status           string         `json:"status"`
	Priority         *int           `json:"priority"`
	ResolvedPriority *int           `json:"resolved_priority"`
	PriorityFrom     *string        `json:"priority_from"`
	Parent           *string        `json:"parent"`
	ExternalLinks    []ExternalLink `json:"external_links"`
	UpdatedAt        time.Time      `json:"updated_at"`
	Attached         string         `json:"attached"`
	Via              *string        `json:"via,omitempty"`
}

// ArchitectureTreeIssueRef is an issue in the unassigned list.
type ArchitectureTreeIssueRef struct {
	Key    string `json:"key"`
	Title  string `json:"title"`
	Status string `json:"status"`
}

// ArchitectureTreeNone is an issue declared not architectural, with the reason
// and, when the declaration is an ancestor's in its own project, that ancestor.
type ArchitectureTreeNone struct {
	Key           string  `json:"key"`
	Title         string  `json:"title"`
	Status        string  `json:"status"`
	Reason        string  `json:"reason"`
	InheritedFrom *string `json:"inherited_from"`
}
