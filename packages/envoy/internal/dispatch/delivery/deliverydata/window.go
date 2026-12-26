package deliverydata

import (
	"encoding/json"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// PullRequestReview is one reviewer's latest stored opinion (APPROVED, CHANGES_REQUESTED, or
// DISMISSED) at its commit; only opinions confirmed by a writers-only GitHub read count as approvals.
type PullRequestReview struct {
	Repo             string
	Number           int
	Reviewer         string
	ReviewID         int64
	State, CommitSHA string
	SubmittedAt      time.Time
}

// WindowFacts contains a pull request's stored merge-window evidence at its current head.
// Unread holds sorted, deduplicated fact names whose last read failed, is missing, or includes an
// unconfirmed approval; a pending queue request or QueueHead differing from the head row marks queue
// state unread. Mergeable reflects the current head and base (UNKNOWN clears an affirmative answer
// while retaining a known conflict). SuccessfulChecks tracks strict successes separately from
// PassedChecks (which may include neutral or skipped runs). ReviewDecision is populated only for
// reads taken at the current head.
type WindowFacts struct {
	HeadSHA                                                                     string
	Draft                                                                       *bool
	Queued                                                                      bool
	QueueHead                                                                   string
	QueueStay                                                                   bool
	FailedChecks, PassedChecks, RunningChecks, SuccessfulChecks, StatusContexts []string
	EventCIEvidence                                                             bool
	NotPassedChecks                                                             map[string]string
	CheckRuns                                                                   []mergewindow.CheckRun
	ChecksHead                                                                  string
	StackHead, StackBase                                                        string
	StackNumber                                                                 *int
	StackBaseRef                                                                *string
	Unread                                                                      []string
	UnreadCauses                                                                map[string]string
	Mergeable                                                                   string
	MergeableReadAt                                                             time.Time
	ReviewDecision                                                              string
	Labels                                                                      []string
	GitHubReadiness                                                             *mergewindow.GitHubReadiness
	ApprovalCheck                                                               *WindowApprovalCheckRead
	ApprovalCheckAnswered                                                       int64
	Runs                                                                        []cievents.RunRef
}

// AddCause associates an unread fact with the stored read failure.
func (f *WindowFacts) AddCause(fact, cause string) {
	if f.UnreadCauses == nil {
		f.UnreadCauses = map[string]string{}
	}
	f.UnreadCauses[fact] = cause
}

// WindowApprovalCheckRead is the approval-check evidence observed at one head.
type WindowApprovalCheckRead struct {
	Head, Name string
	Run        *mergewindow.ApprovalCheckRun
}

// WindowRepository contains a repository's ruleset and branch state from merge_window_repositories.
// ReviewsRead is false when review rules have not yet been recorded by a complete read.
type WindowRepository struct {
	Repo, DefaultBranch, BaseSHA string
	RequiredChecks               []string
	Rules                        mergewindow.BranchRules
	Reviews                      mergewindow.ReviewRules
	ReviewsRead, Private         bool
	ReadAt                       time.Time
	GitHubReadinessCompleteAt    *time.Time
}

// WindowPullRequest combines one open head row with its merge-window evidence from one snapshot.
// LinkReadOwed means an issue link changed after Head.IssueKey was decided and the owed refresh
// has not answered yet, so the window treats the issue as unread. SelectedLayer marks the single
// open pull request chosen as the stack layer for its head branch (never a fork or a pull request
// already observed as closed or merged at its head).
type WindowPullRequest struct {
	Head                   HeadRecord
	LinkReadOwed           bool
	Facts                  *WindowFacts
	Reviews                []PullRequestReview
	SelectedLayer          bool
	Cross                  *bool
	ClosedRead             bool
	LinkedFrom, ClaimIssue *string
	ClaimDeclared          bool
	Files                  []string
	FilesRead              bool
	FilesUnread            string
}

// WindowRead contains the stored inputs of a merge-window snapshot.
type WindowRead struct {
	Repository    *WindowRepository
	PullRequests  []WindowPullRequest
	MergeGroups   []string
	Queue         []mergewindow.QueueEntry
	QueueReadAt   *time.Time
	ApprovalCheck mergewindow.ApprovalCheck
	CodeOwners    *WindowCodeOwners
	ClaimsOnly    bool
}

// WindowCodeOwners contains the last observed CODEOWNERS file or its read failure.
type WindowCodeOwners struct{ Path, Content, Unread string }

// WindowQueueEntry is an observed queue member and its retained hold evidence.
type WindowQueueEntry struct {
	Number      int    `json:"number,omitempty"`
	Head        string `json:"head,omitempty"`
	Group       string `json:"group,omitempty"`
	Position    int    `json:"position,omitempty"`
	State       string `json:"state,omitempty"`
	AgainstHeld bool   `json:"against_held,omitempty"`
}

// WindowPullRequestRow contains stored evidence before CI projections are interpreted.
type WindowPullRequestRow struct {
	Pull                     WindowPullRequest
	FactsHead, ChecksHead    *string
	QueueWaits, ChecksUnread bool
	Settlement               []byte
	Causes                   map[string]string
}

// WindowReviewRow distinguishes an event opinion from a writers-only observation.
type WindowReviewRow struct {
	Review      PullRequestReview
	Unconfirmed bool
}

// WindowFileRow is one current changed-file observation.
type WindowFileRow struct {
	Number     int
	Head, Base string
	Files      []string
	Unread     string
}

// WindowFileFailure identifies a failed or catch-up file read.
type WindowFileFailure struct {
	Number     int
	Head, Base string
	FailedAt   *time.Time
}

// WindowFileRead identifies the file evidence held when a read began.
type WindowFileRead struct {
	Started time.Time
	Current *time.Time
	Counts  []*int64
	CatchUp bool
}

// WindowMergeableTarget identifies a head whose mergeability needs an observation.
type WindowMergeableTarget struct {
	Repo       string
	Number     int
	Head, Base string
}

// WindowLinkRead identifies one generation of an owed issue-link read.
type WindowLinkRead struct {
	Repo       string
	Number     int
	Generation int64
	HeadRepo   string
}

// WindowApprovalAsk is one owed approval-check read.
type WindowApprovalAsk struct {
	Number int
	At     time.Time
}

// WindowChecksRow identifies the selected CI projection's stored version.
type WindowChecksRow struct {
	Found   bool
	Version *int64
	Legacy  bool
}

// WindowReadinessRepair identifies a subject selected for readiness repair.
type WindowReadinessRepair struct {
	Number  int
	Landing bool
	Trunk   string
}

// WindowReadinessRow keeps the encoded review fence at its storage boundary.
type WindowReadinessRow struct {
	Number      int
	Head        string
	Observation *mergewindow.GitHubReadiness
	Fence       json.RawMessage
	Verified    bool
	Required    []string
	Apps        map[string][]int64
}

// WindowReadinessHeld contains the evidence locked before a readiness observation is stored.
type WindowReadinessHeld struct {
	Observation           *mergewindow.GitHubReadiness
	Fence                 json.RawMessage
	Invalidated, PolicyAt *time.Time
	Settlement            []byte
	CheckVersion          *int64
}

// WindowReviewFenceRow contains the encoded review proofs retained for one pull request.
type WindowReviewFenceRow struct {
	Number               int
	Dismissals, Requests json.RawMessage
}

// WindowPolicyRow is one encoded ruleset witness with its recording clock.
type WindowPolicyRow struct {
	Witness    json.RawMessage
	RecordedAt time.Time
}

// WindowIssueFacts contains the issue facts read beside delivery ranks.
type WindowIssueFacts struct {
	Key      string
	Backlog  bool
	Priority *int
}
