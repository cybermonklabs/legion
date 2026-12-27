package deliverydata

import (
	"encoding/json"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// PullRequestReview is one reviewer's latest opinion of a pull request (pull_request_reviews):
// APPROVED, CHANGES_REQUESTED or DISMISSED, at the commit it was given on. ReadWindow answers an
// approval only where a writers-only read of GitHub returned it (write_access), the one evidence the
// window takes that its reviewer can write to the repository; while the pull request holds an
// approval no such read has returned, ReadWindow answers its reviews unread (readWindowPullRequests).
type PullRequestReview struct {
	Repo             string
	Number           int
	Reviewer         string
	ReviewID         int64
	State, CommitSHA string
	SubmittedAt      time.Time
}

// WindowFacts is a pull request's facts as ReadWindow answers them, at the head its head row
// holds. HeadSHA is the head the row's draft flag was read at. Queued is the newest read of the
// merge queue's answer, and QueueHead is the head the last queue read found it queued at, ""
// where none did; a queue move no read has answered since, a failed queue read of a queued row, or
// a queued row's QueueHead that differs from the head row's head adds mergewindow.UnreadQueue to
// Unread, so Ready finds no queued basis on it. ChecksHead is the head row's head when a view of
// that head's checks taken from Dispatch's CI record was read, and "" while none was; FailedChecks
// are every failed check name there, PassedChecks every name that passed, RunningChecks every name
// still running and NotPassedChecks, by name, why each name that reads neither passed nor failed
// does (cievents.WindowChecks, windowCheckLists), and Unread holds mergewindow.UnreadChecks while
// the last read of that head's CI record failed or found none. The stack is known at a head when
// StackHead and StackBase are that head and its base_ref, and StackNumber nil there means no
// stack. Unread names each fact (mergewindow.UnreadState and the rest) whose last read failed,
// or, in a row an event created, that no event or read has given yet, until a read or an event
// carries it, and holds mergewindow.UnreadReviews while the snapshot ReadWindow read the pull
// request's reviews in holds an approval no writers-only read has returned (readWindowPullRequests);
// it is sorted, each name once. UnreadCauses keeps the last failed read's answer beside its fact,
// and, for reviews unread only for an opinion no writers-only read has returned, names that
// opinion and its reviewer.
// Mergeable is GitHub's answer for the current head and base branch.
// UNKNOWN clears that affirmative answer but retains a known conflict. The window's conflict
// worker checks against the current base.
// SuccessfulChecks keeps strict GitHub successes separately from the window's PassedChecks,
// which can also include neutral and skipped runs. CheckRuns are the view's newest run of each
// check name by each App, each with its App and failed by its own conclusion
// (windowPullRequestCheckRuns).
// ApprovalCheck is the reconcile's last read of the approval check, and ApprovalCheckAnswered
// is the greatest run id of that check a read has answered. windowApprovalCheck reads them with
// CheckRuns, the check runs of the view ChecksHead's checks are read from. ReviewDecision is
// GitHub's review decision as the reconcile's last read answered it at the head row's head, ""
// where no read at that head answered it.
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

// WindowRepository is a repository's row of merge_window_repositories: its default branch and
// that branch's head, the names its rulesets require (status-check contexts and code-scanning
// tools), what else the reconcile's last complete read found of those rules (Rules, unread where a
// read of an earlier release recorded the row), what their pull_request rules require of reviews,
// whether a complete read of this release wrote those (ReviewsRead: false on a row an older
// release wrote, whose review rules the columns' defaults hold), whether that read found the
// repository private (Private: false where it found it public or no read recorded it), and when
// that read began.
type WindowRepository struct {
	Repo, DefaultBranch, BaseSHA string
	RequiredChecks               []string
	Rules                        mergewindow.BranchRules
	Reviews                      mergewindow.ReviewRules
	ReviewsRead, Private         bool
	ReadAt                       time.Time
	GitHubReadinessCompleteAt    *time.Time
}

// WindowPullRequest is one open pull request as the window reads it: its head row, read whole in
// one row, so its IssueKey, CheckedAt and LinkReadOwed are of one write of it; its facts (nil while
// none is recorded, unless its reviews hold an approval no writers-only read has returned: then
// facts with nothing read but that, its state and its reviews unread); and its reviewers' latest
// opinions, without such an approval. LinkReadOwed is whether an issue link
// changed since the read that decided IssueKey and the read it owes the window has not answered it
// (pull_request_link_reads, Attributor.QueueLinkedReads): IssueKey is
// then the issue of a read the links have overtaken, which the results and the timeline keep and
// the window takes as not read. SelectedLayer is whether it is the one pull request ReadWindow's
// chains step onto for its head branch (windowLayers): a stack layer is its head branch, and of
// several open pull requests with that branch only the chosen one is that layer, so a reader that
// walks chains of base branches walks onto this one alone. Cross is whether its head branch is a
// fork's, nil while no event or read has said, which only that choice reads. ClosedRead is whether
// the window's last read of GitHub answered it closed or merged at the head its facts hold
// (pull_request_window_facts.closed_head), though its head row is open: a close event lost, and a
// read through the App that has not closed the row (WindowReconcile.headRow). Only that choice
// reads it too: no chain steps onto such a pull request. LinkedFrom is the issue whose external
// link is its own URL, read only where its head row names no issue, in the statement that reads
// the head row (windowLinkedFrom): only Attributor.LoadWindowSnapshot's read reads it, which ranks
// the pull request by that issue where a read decided the row names none and no link's read is
// owed (windowIssueKey), and ReadWindow's leaves it nil. Files are its changed files as the
// reconcile last read them at its head row's head and base, FilesRead whether such a read is
// recorded, and FilesUnread why it is no read of them, "" where it is one (readWindowCodeOwners).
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

// WindowRead is ReadWindow's answer: the repository's row (nil before the reconcile's first
// complete read), the pull requests, the heads of the merge groups GitHub has open, and the merge
// queue as the last read of it found it, front first, with when that read began (QueueReadAt, nil
// before the first read recorded one). ApprovalCheck is the deployment's approval check the read
// took the pull requests' approval evidence by (Attributor.LoadWindowSnapshot), Name "" where it
// took none, as ReadWindow does. CodeOwners is the reconcile's last read of the repository's code
// owners, nil where none is recorded.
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

// WindowCodeOwners is the reconcile's last read of a repository's code owners
// (merge_window_code_owners): the CODEOWNERS file it found at the base's head, Path "" and Content
// "" where none exists. Unread says why it is no read, "" where it is one.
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
