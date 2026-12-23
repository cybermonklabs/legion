package displaymodel

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// IssueSummary is the lightweight issue listing representation.
type IssueSummary struct {
	Key              string                `json:"key"`
	Title            string                `json:"title"`
	Status           string                `json:"status"`
	Priority         *int                  `json:"priority"`
	ResolvedPriority *int                  `json:"resolved_priority"`
	PriorityFrom     *string               `json:"priority_from"`
	Rank             string                `json:"rank"`
	Labels           []string              `json:"labels"`
	Parent           *string               `json:"parent"`
	BlockedBy        []string              `json:"blocked_by"`
	Needs            []string              `json:"needs"`
	Advances         []model.IssueAdvance  `json:"advances"`
	AdvancesRevision int64                 `json:"advances_revision"`
	MovedAt          *time.Time            `json:"moved_at,omitempty"`
	MovedBy          *model.Actor          `json:"moved_by,omitempty"`
	Assignee         *string               `json:"assignee"`
	Claim            *model.IssueClaim     `json:"claim"`
	Components       model.IssueComponents `json:"components"`
	Route            *string               `json:"route"`
	Repo             *string               `json:"repo"`
	ResolvedRepo     *string               `json:"resolved_repo"`
	DueDate          *string               `json:"due_date"`
	model.IssueRouteReach
	CreatedBy            *model.Actor        `json:"created_by"`
	CreatedAt            time.Time           `json:"created_at"`
	UpdatedAt            time.Time           `json:"updated_at"`
	ClosedAt             *time.Time          `json:"closed_at"`
	LastSeq              int                 `json:"last_seq"`
	RankRevision         *int64              `json:"rank_revision,omitempty"`
	PrimaryArtifactID    string              `json:"primary_artifact_id"`
	OpenAsks             int                 `json:"open_asks"`
	Progress             model.IssueProgress `json:"progress"`
	ComponentsReasonTree DisplayTree         `json:"components_reason_tree,omitempty"`
}

// IssueSummaryPage is one page of GET /api/v1/issues?limit=&offset=: the issues at [offset,
// offset+limit) of the filtered listing, in its order, and Total, how many the filters matched.
// A page read with after= answers Offset 0, and its issues are the Limit rows after the cursor's
// row, not the rows at [Offset, Offset+Limit).
// A page of one priority's issues and nothing else (advances=<id>, with open, limit, offset or
// after alone) carries NextAfter where more rows follow its last, but only once the server sends
// that page's own statement, which it does once it has read the fills of priority_members'
// membership, fields and order done. NextAfter is the cursor of the last row, which `after=` reads
// the next page from. Until then such a page carries no NextAfter even where more rows follow, so
// a caller that gets none pages on by Total, Limit and Offset. Every other page, and the last,
// carries none.
type IssueSummaryPage struct {
	Issues    []IssueSummary `json:"issues"`
	Total     int            `json:"total"`
	Limit     int            `json:"limit"`
	Offset    int            `json:"offset"`
	NextAfter string         `json:"next_after,omitempty"`
}
