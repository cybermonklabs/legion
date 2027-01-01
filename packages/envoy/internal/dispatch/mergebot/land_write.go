package mergebot

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

var ErrCheckWriteBudget = errors.New("merge bot check-write budget exhausted")

type LandWrites interface {
	PostCheck(ctx context.Context, repo string, post githubapp.CheckRunPost, beforeSend func(context.Context) error) (int64, error)
	PrepareMerge(ctx context.Context, repo string, workflows bool) (context.Context, error)
	SquashMerge(ctx context.Context, repo string, number int, head, message string, workflows bool) (string, error)
	MergeStack(ctx context.Context, repo string, top int, head, message string, workflows bool) (string, error)
	StackMerge(ctx context.Context, repo string, top int, request string) (StackMerge, error)
}

type MergeRefusal struct{ Reason string }

func (e *MergeRefusal) Error() string { return e.Reason }

type MergeNotSent struct{ Reason string }

func (e *MergeNotSent) Error() string { return "the merge call did not reach GitHub: " + e.Reason }

// MergeNotApplied means GitHub answered the merge call without acting on it, as for bad
// credentials, a missing permission, a rate limit, or a stack call while another asynchronous
// merge request of the pull request is pending.
type MergeNotApplied struct{ Reason string }

func (e *MergeNotApplied) Error() string { return "GitHub did not act on the merge call: " + e.Reason }

// CheckPostNotSent means the failure occurred before the check-create request reached GitHub.
type CheckPostNotSent struct{ Cause error }

func (e *CheckPostNotSent) Error() string { return e.Cause.Error() }
func (e *CheckPostNotSent) Unwrap() error { return e.Cause }

type StackMerge struct {
	Status, Message, Commit string
}

const (
	StackMergePending = "pending"
	StackMergeMerged  = "merged"
	StackMergeFailed  = "failed"
)

type LandReads interface {
	PullRequest(ctx context.Context, repo string, number int) (PullRequestState, error)
	OpenPullRequests(ctx context.Context, repo string) ([]HeadCheck, error)
	BranchHead(ctx context.Context, repo, branch string) (string, error)
	Commit(ctx context.Context, repo, sha string) (Commit, error)
	MergeBotCheck(ctx context.Context, repo, head string) (string, error)
	CheckRunForPost(ctx context.Context, repo string, post githubapp.CheckRunPost) (int64, error)
	// ChecksAt reads, at the commit sha, the newest check run of each of names from each App, and
	// the newest status of each context, for the GitHub tester's landing proof.
	ChecksAt(ctx context.Context, repo, sha string, names []string) ([]mergewindow.CheckRun, []mergewindow.CommitStatus, error)
}

type HeadCheck struct {
	Number int
	Head   string
	Check  string
	Read   bool
}

type Commit struct {
	Tree        string
	Parents     []string
	CommittedAt time.Time
	Message     string
}

const (
	MergeIntended      = "merge"
	MergeSuccessPosted = "success_posted"
	MergeFailurePosted = "failure_posted"
	MergeFoundDone     = "found_done"
	MergeDrained       = "drained"
)

// KnownMergeAction reports whether action is one that the merge journal writes.
func KnownMergeAction(action string) bool {
	switch action {
	case MergeIntended, MergeSuccessPosted, MergeFailurePosted, MergeFoundDone, MergeDrained:
		return true
	}
	return false
}

const (
	RefusedByGitHub         = "github_refused"
	RefusedStackMergeFailed = "stack_merge_failed"
	RefusedMergedOutside    = "merged_outside_landing"
	RefusedAnotherBranch    = "merged_into_another_branch"
)

var Refusals = []struct{ Kind, Meaning string }{
	{RefusedByGitHub, "GitHub refused the bot's merge call"},
	{RefusedStackMergeFailed, "GitHub failed the merge of the unit's stack"},
	{RefusedMergedOutside, "every layer merged, but not as the bot's merge lands it, so the merge is none of the bot's"},
	{RefusedAnotherBranch, "the pull request merged into another branch than the landing's, or into one the bot could not read, so the merge is none of the bot's and lands nothing on the landing's branch"},
}

var RefusalKinds = func() []string {
	kinds := make([]string, len(Refusals))
	for i, refusal := range Refusals {
		kinds[i] = refusal.Kind
	}
	return kinds
}()

type MergeLayer struct {
	Number         int       `json:"number"`
	Head           string    `json:"head"`
	Commit         string    `json:"commit"`
	DirectReply    string    `json:"direct_reply,omitempty"`
	DirectPending  bool      `json:"direct_pending,omitempty"`
	Parent         string    `json:"parent,omitempty"`
	Tree           string    `json:"tree,omitempty"`
	LandedAt       time.Time `json:"landed_at,omitzero"`
	ObservedMerged bool      `json:"observed_merged,omitempty"`
}

// MergeFailurePlan records each planned head and its progress. Posted counts resolved entries, including merged heads with no failure run ID.
// CallEndedAt is the database time at which the merge call that failed returned. CallKind is the
// kind of a failed merge call that GitHub cannot run later and that the bot calls again after its
// wait: not_sent where the call never reached GitHub, not_applied where GitHub answered without
// acting on it, and empty for any other failure. A plan written before CallKind holds only Reason.
type MergeFailurePlan struct {
	Heads       []string      `json:"heads,omitempty"`
	Reason      string        `json:"reason,omitempty"`
	Posted      int           `json:"posted,omitempty"`
	AttemptedAt *time.Time    `json:"attempted_at,omitempty"`
	RunIDs      map[int]int64 `json:"run_ids,omitempty"`
	CallEndedAt *time.Time    `json:"call_ended_at,omitempty"`
	CallKind    string        `json:"call_kind,omitempty"`
}

func (p MergeFailurePlan) callNotTaken() bool {
	switch p.CallKind {
	case callNotSent, callNotApplied:
		return true
	case "":
		return p.Reason == mergeCallNotSent || p.Reason == mergeCallNotApplied
	}
	return false
}

type MergeAction struct {
	ID                                int64
	Staging                           uuid.UUID
	Action                            string
	Main                              string
	IntendedAt, PostedAt, ConfirmedAt time.Time
	RefusedAt, FailurePostedAt        time.Time
	RefusedKind, Refused, Request     string
	DrainID                           string
	StackCall                         bool
	FailurePlan                       MergeFailurePlan
	Layers                            []MergeLayer
}

func (a MergeAction) settled() bool {
	return !a.ConfirmedAt.IsZero() || a.Action == MergeFailurePosted || a.Action == MergeDrained
}

func (a MergeAction) top() MergeLayer { return a.Layers[len(a.Layers)-1] }

func inDoubt(a MergeAction) bool {
	return a.Request == "" && a.StackCall && a.Refused == "" && !a.settled()
}

func (a MergeAction) landingStop() string {
	switch {
	case a.RefusedKind == RefusedStackMergeFailed:
		return a.Refused
	case a.RefusedKind == RefusedByGitHub && slices.ContainsFunc(a.Layers, func(l MergeLayer) bool { return !l.ObservedMerged && l.Commit == "" }):
		return fmt.Sprintf("GitHub refused the merge of #%d: %s", a.top().Number, a.Refused)
	}
	return ""
}

// leavesAtOnce holds for a stack merge that GitHub refused or failed with a layer unmerged: a layer
// leaves the landing at once (LeftRefused), with the layers above it. That is the top where no
// layer merged, else the first layer that did not merge (refusedLayer). A direct merge that GitHub
// refused is called once more instead (directRefusalLimit).
func (a MergeAction) leavesAtOnce() bool {
	return len(a.Layers) > 1 && a.landingStop() != ""
}

// directRefusal holds for a direct merge call, of one pull request, that GitHub refused. The bot
// waits, as after a failed call, and calls it once more (directRefusalLimit).
func (a MergeAction) directRefusal() bool {
	return len(a.Layers) == 1 && a.RefusedKind == RefusedByGitHub
}

func (a MergeAction) refusedByGitHub() bool {
	return a.RefusedKind == RefusedByGitHub || a.RefusedKind == RefusedStackMergeFailed
}

func (a MergeAction) mergedOutside() bool {
	return a.RefusedKind == RefusedMergedOutside || a.RefusedKind == RefusedAnotherBranch
}

func (a MergeAction) of(unit []Member) bool {
	return slices.EqualFunc(a.Layers, unit, func(l MergeLayer, m Member) bool { return l.Number == m.Number && l.Head == m.Head })
}

// LandingObservation is the current evidence on one open head. IssueKey is
// empty only when the current claim was read and named no issue.
type LandingObservation struct {
	GitHub            *mergewindow.GitHubReadiness
	IssueKey, HeadRef string
}

type LandStore interface {
	mainFailureRecords
	LandingObservations(ctx context.Context, repo string, numbers []int) (map[int]LandingObservation, error)
	IssueRevisions(ctx context.Context, repo string, issues []string) (map[string]string, error)
	CIRecordRevisions(ctx context.Context, repo string, heads []string) (map[string]string, error)
	Merges(ctx context.Context, repo string, staging uuid.UUID) ([]MergeAction, error)
	UnsettledMerges(ctx context.Context, repo string) ([]MergeAction, error)
	JournalHeads(ctx context.Context, repo string) ([]MergeLayer, error)
	MergedHeads(ctx context.Context, repo string, heads []string) ([]string, error)
	TopHeadMovedAfter(ctx context.Context, repo string, number int, currentHead string, cutoff time.Time) (bool, error)
	IntendMerge(ctx context.Context, repo string, staging uuid.UUID, unit []Member, main string) (int64, error)
	IntendRefusedMerge(ctx context.Context, repo string, staging uuid.UUID, unit []Member, main, kind, reason string) error
	IntentStands(ctx context.Context, id int64) error
	LeaseStands(ctx context.Context) error
	PostedSuccess(ctx context.Context, id int64) error
	SetDirectMergePending(ctx context.Context, id int64, pending bool) error
	RecordDirectMerge(ctx context.Context, id int64, commit string) error
	MarkStackCall(ctx context.Context, id int64) error
	RecordStackMerge(ctx context.Context, id int64, request string) error
	RecordMergeCallEnd(ctx context.Context, id int64) error
	RecordMergeCallNotTaken(ctx context.Context, id int64) error
	ConfirmMerge(ctx context.Context, id int64, layers []MergeLayer, found bool) error
	RefuseMerge(ctx context.Context, id int64, kind, reason string) error
	RecordLayerMerges(ctx context.Context, id int64, layers []MergeLayer) error
	PlanFailure(ctx context.Context, id int64, layers []MergeLayer, reason, call string) (MergeAction, error)
	SetFailurePostAttempt(ctx context.Context, id int64, index int, at *time.Time) error
	AcknowledgeFailurePost(ctx context.Context, id int64, index int, runID int64) error
	SkipMergedFailurePost(ctx context.Context, id int64, index int) error
	PostedFailure(ctx context.Context, id int64, layers []MergeLayer) error
	Drained(ctx context.Context, repo, drainID string) (bool, error)
	JournalDrained(ctx context.Context, repo, drainID string) error
	LandingFailure(context.Context, string, uuid.UUID) (string, error)
	// FailLanding stops a landing and records the departures that end it in one durable write.
	FailLanding(context.Context, string, uuid.UUID, string, ...StagingLeft) error
	FinishLanding(context.Context, string, uuid.UUID) (bool, error)
	NextMainBuild(context.Context, string) (BuildEvent, bool, error)
	DiscardStaging(context.Context, string, uuid.UUID, string) (bool, error)
	PauseLanding(context.Context, string, uuid.UUID, string) error
	// RecordLandingDeparture records each departure from a landing in one transaction, so a
	// member and the stack layers above it leave together or not at all.
	RecordLandingDeparture(context.Context, ...StagingLeft) error
	// LandingDepartures is, by number, the head of each member that left staging's landing, also
	// after the landing fails.
	LandingDepartures(ctx context.Context, repo string, staging uuid.UUID) (map[int]string, error)
	BindLandingTargetChecks(ctx context.Context, staging Staging, push int, checks map[int][]GroupTargetCheck, first bool) (bool, error)
}
