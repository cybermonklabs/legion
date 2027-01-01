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

// ArchitectureTree is GET /api/v1/projects/{key}/architecture and GET
// /api/v2/projects/{key}/architecture (checks.getArchitectureTree): the project's
// component model — every source's components together — with the work
// attached to it. Counting rule: a component
// counts every distinct issue whose effective set names it or any component it
// contains (transitively over parent), parents and icebox included, each once;
// Own* restricts that to issues whose effective set names this component
// itself. Unassigned lists issues no ancestor chain attached; NotArchitectural
// those resolving to a `none` row; RetiredLinks those whose effective set names
// a component a re-import retired.
type ArchitectureTree struct {
	Sources          []ArchitectureTreeSource    `json:"sources"`
	Totals           ArchitectureTreeTotals      `json:"totals"`
	Components       []ArchitectureTreeComponent `json:"components"`
	Unassigned       []ArchitectureTreeIssueRef  `json:"unassigned"`
	NotArchitectural []ArchitectureTreeNone      `json:"not_architectural"`
	RetiredLinks     []ArchitectureTreeRetired   `json:"retired_links"`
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

// ArchitectureTreeComponent is one component with its counts and the issues
// counted, each saying how it qualified. Source is the repository of the
// source whose files define it. DependsOn is the ids of the components it
// depends on, sorted, as clients from before the kinds read them; Dependencies
// is the same edges in the same order, each with its kind.
type ArchitectureTreeComponent struct {
	ID           string                       `json:"id"`
	Source       string                       `json:"source"`
	Title        string                       `json:"title"`
	Parent       *string                      `json:"parent"`
	DependsOn    []string                     `json:"depends_on"`
	Dependencies []ArchitectureTreeDependency `json:"dependencies"`
	Paths        []string                     `json:"paths"`
	External     bool                         `json:"external"`
	Prose        string                       `json:"prose"`
	Done         int                          `json:"done"`
	Total        int                          `json:"total"`
	OwnDone      int                          `json:"own_done"`
	OwnTotal     int                          `json:"own_total"`
	Issues       []ArchitectureTreeIssue      `json:"issues"`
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
	Status           string         `json:"status" closedset:"issue_status"`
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
	Status string `json:"status" closedset:"issue_status"`
}

// ArchitectureTreeNone is an issue declared not architectural, with the reason
// and, when the declaration is an ancestor's in its own project, that ancestor.
type ArchitectureTreeNone struct {
	Key           string  `json:"key"`
	Title         string  `json:"title"`
	Status        string  `json:"status" closedset:"issue_status"`
	Reason        string  `json:"reason"`
	InheritedFrom *string `json:"inherited_from"`
}

// ArchitectureTreeRetired is an issue whose effective set names retired
// components; IDs are those ids.
type ArchitectureTreeRetired struct {
	Key    string   `json:"key"`
	Title  string   `json:"title"`
	Status string   `json:"status" closedset:"issue_status"`
	IDs    []string `json:"ids"`
}
