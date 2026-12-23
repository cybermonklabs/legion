package mergewindow

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
)

const (
	MergeableUnknown     = ""
	MergeableYes         = "MERGEABLE"
	MergeableConflicting = "CONFLICTING"
)

const GitHubCaller = "merge_window"

const MergeWindowChannel = "dispatch_merge_window"

const (
	UnreadState         = "state"
	UnreadReviews       = "reviews"
	UnreadChecks        = "checks"
	UnreadStack         = "stack"
	UnreadQueue         = "queue"
	UnreadApprovalCheck = "approval_check"
)

const UnreadCodeOwners = "code_owners"

const UnreadReviewRules = "review_rules"

const (
	RuleApprovals         = "required_approving_review_count"
	RuleCodeOwners        = "require_code_owner_review"
	RuleLastPushApproval  = "require_last_push_approval"
	RuleThreadResolution  = "required_review_thread_resolution"
	RuleRequiredReviewers = "required_reviewers"
)

type DeliveryRank struct {
	Known             bool
	Unread            string
	HasIssue          bool
	IssueKey, Project string
	Ranked            deliveryrank.Ranked
	Priority          *int
	BoardRank         string
}

type Approval struct {
	Reviewer, Commit string
	ReviewID         int64
	At               time.Time
}

type ReviewRules struct {
	Approvals                                      int
	CodeOwners, LastPushApproval, ThreadResolution bool
	RequiredReviewers                              bool
}

type CodeOwnerSet struct {
	Path            string
	Owners, Members []string
	Team            bool
}

const ReviewDecisionApproved = "APPROVED"

type StackPlace struct {
	Number int
	Trunk  string
}

type PullRequest struct {
	Number                            int
	Head, FactsHead, HeadRef, BaseRef string
	StoredHeadRef                     string
	Draft, Queued                     bool
	QueueHead                         string
	Approvals                         []Approval
	ApprovalCheck                     *ApprovalCheckRun
	FailedChecks                      []string
	PassedChecks                      []string
	RunningChecks                     []string
	SuccessfulChecks                  []string
	StatusContexts                    []string   `json:",omitempty"`
	CheckRuns                         []CheckRun `json:",omitempty"`
	ChecksHead                        string
	Stack                             *StackPlace
	StackKnown                        bool
	Rank                              DeliveryRank
	ClaimIssueMissing                 bool `json:",omitempty"`
	IssueBacklog                      bool `json:",omitempty"`
	Unread                            []string
	UnreadCauses                      map[string]string
	QueueStay                         bool
	Mergeable                         string
	ReviewRules                       ReviewRules
	CodeOwners                        []CodeOwnerSet
	ChangesRequested                  []string
	ReviewDecision                    string
}

type CheckRun struct {
	Name, Conclusion string
	App              int64
	Failed           bool
}

type Readiness struct {
	Ready                              bool
	Basis, Unread, Fact, Cause, Reason string
	Failed                             string
	Since                              time.Time
}

type QueueEntry struct {
	Number, Position   int
	Head, Group, State string
	AgainstHeld        bool
}
