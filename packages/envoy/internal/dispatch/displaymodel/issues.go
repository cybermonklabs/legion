package displaymodel

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type IssueSummary struct {
	Key              string                    `json:"key"`
	Title            string                    `json:"title"`
	Status           string                    `json:"status" closedset:"issue_status"`
	Priority         *int                      `json:"priority"`
	ResolvedPriority *int                      `json:"resolved_priority"`
	PriorityFrom     *string                   `json:"priority_from"`
	Rank             string                    `json:"rank"`
	Labels           []string                  `json:"labels"`
	Parent           *string                   `json:"parent"`
	BlockedBy        []string                  `json:"blocked_by"`
	Needs            []string                  `json:"needs"`
	Advances         []model.IssueAdvance      `json:"advances"`
	AdvancesRevision int64                     `json:"advances_revision"`
	MovedAt          *time.Time                `json:"moved_at,omitempty"`
	MovedBy          *model.Actor              `json:"moved_by,omitempty"`
	Assignee         *string                   `json:"assignee"`
	Claim            *model.IssueClaim         `json:"claim"`
	ClaimLiveness    *model.IssueClaimLiveness `json:"claim_liveness,omitempty"`
	Components       model.IssueComponents     `json:"components"`
	Route            *string                   `json:"route"`
	Repo             *string                   `json:"repo"`
	ResolvedRepo     *string                   `json:"resolved_repo"`
	DueDate          *string                   `json:"due_date"`
	model.IssueRouteReach
	CreatedBy            *model.Actor        `json:"created_by"`
	CreatedAt            time.Time           `json:"created_at"`
	UpdatedAt            time.Time           `json:"updated_at"`
	ClosedAt             *time.Time          `json:"closed_at"`
	CancelledCloseSeq    int64               `json:"cancelled_close_seq,omitempty"`
	LastSeq              int                 `json:"last_seq"`
	RankRevision         *int64              `json:"rank_revision,omitempty"`
	PrimaryArtifactID    string              `json:"primary_artifact_id"`
	OpenAsks             int                 `json:"open_asks"`
	Progress             model.IssueProgress `json:"progress"`
	BillingOwnerEmail    **string            `json:"billing_owner_email,omitempty" nullable:"true"`
	ComponentsReasonTree DisplayTree         `json:"components_reason_tree,omitempty"`
}

type IssueSummaryPage struct {
	Issues    []IssueSummary `json:"issues"`
	Total     int            `json:"total"`
	Limit     int            `json:"limit"`
	Offset    int            `json:"offset"`
	NextAfter string         `json:"next_after,omitempty"`
}
