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

// LandWrites is the landing's GitHub writes. StackOf reads the GitHub stack that holds pull
// request number, CreateStack makes a GitHub stack of pull requests numbers, bottom first, and
// AddToStack puts numbers, lowest first, on top of stack: the landing makes a chain made by hand a
// GitHub stack with these in a step of its own, before the window reads the stack and the unit
// merges as a GitHub stack's unit does (makeStack). CreateStack and AddToStack answer a
// *MergeNotSent for a call that never reached GitHub and a *MergeRefusal for one GitHub refused,
// as the merge calls do. OweWindowReads makes the merge window owe a read of each of numbers, for
// reason, such as WindowReadStackSeen.
type LandWrites interface {
	PostCheck(ctx context.Context, repo string, post githubapp.CheckRunPost, beforeSend func(context.Context) error) (int64, error)
	PrepareMerge(ctx context.Context, repo string, workflows bool) (context.Context, error)
	SquashMerge(ctx context.Context, repo string, number int, head, message string, workflows bool) (string, error)
	MergeStack(ctx context.Context, repo string, top int, head, message string, workflows bool) (string, error)
	StackMerge(ctx context.Context, repo string, top int, request string) (StackMerge, error)
	StackOf(ctx context.Context, repo string, number int) (GitHubStack, error)
	CreateStack(ctx context.Context, repo string, numbers []int, workflows bool) (int, error)
	AddToStack(ctx context.Context, repo string, stack int, numbers []int, workflows bool) error
	OweWindowReads(ctx context.Context, repo string, numbers []int, reason string) error
}

// WindowReadStackSeen is the reason the landing makes the merge window owe a read of a pull
// request that GitHub holds in a stack the window has not read (delivery.WindowRepairStackSeen).
const WindowReadStackSeen = "stack_seen"

// GitHubStack is the open GitHub stack that holds a pull request: its number, 0 where no open
// stack holds it, its trunk, its open layers that have not merged, bottom first, and its layers
// that merged.
type GitHubStack struct {
	Number int
	Trunk  string
	Open   []int
	Merged []int
}

type MergeRefusal struct{ Reason string }

func (e *MergeRefusal) Error() string { return e.Reason }

type MergeNotSent struct{ Reason string }

func (e *MergeNotSent) Error() string { return "the merge call did not reach GitHub: " + e.Reason }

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

var MergeActions = []string{MergeIntended, MergeSuccessPosted, MergeFailurePosted, MergeFoundDone, MergeDrained}

const (
	RefusedByGitHub         = "github_refused"
	RefusedStackMergeFailed = "stack_merge_failed"
	RefusedMergedOutside    = "merged_outside_landing"
)

var Refusals = []struct{ Kind, Meaning string }{
	{RefusedByGitHub, "GitHub refused the bot's merge call"},
	{RefusedStackMergeFailed, "GitHub failed the merge of the unit's stack"},
	{RefusedMergedOutside, "every layer merged, but not as the bot's merge lands it, so the merge is none of the bot's"},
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
type MergeFailurePlan struct {
	Heads       []string      `json:"heads,omitempty"`
	Reason      string        `json:"reason,omitempty"`
	Posted      int           `json:"posted,omitempty"`
	AttemptedAt *time.Time    `json:"attempted_at,omitempty"`
	RunIDs      map[int]int64 `json:"run_ids,omitempty"`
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
	IntendRefusedMerge(ctx context.Context, repo string, staging uuid.UUID, unit []Member, main, reason string) error
	IntentStands(ctx context.Context, id int64) error
	LeaseStands(ctx context.Context) error
	PostedSuccess(ctx context.Context, id int64) error
	SetDirectMergePending(ctx context.Context, id int64, pending bool) error
	RecordDirectMerge(ctx context.Context, id int64, commit string) error
	MarkStackCall(ctx context.Context, id int64, call bool) error
	RecordStackMerge(ctx context.Context, id int64, request string) error
	ConfirmMerge(ctx context.Context, id int64, layers []MergeLayer, found bool) error
	ConfirmMergeAndStop(ctx context.Context, repo string, staging uuid.UUID, id int64, layers []MergeLayer, reason string) error
	RefuseMerge(ctx context.Context, id int64, kind, reason string) error
	RecordLayerMerges(ctx context.Context, id int64, layers []MergeLayer) error
	PlanFailure(ctx context.Context, id int64, layers []MergeLayer, reason string) (MergeAction, error)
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
	// LandingDepartures is, by number, the head of each member that left staging's landing alone
	// (proveGroupTargets), also after the landing fails.
	LandingDepartures(ctx context.Context, repo string, staging uuid.UUID) (map[int]string, error)
	BindLandingTargetChecks(ctx context.Context, staging Staging, push int, checks map[int][]GroupTargetCheck, first bool) (bool, error)
	// RecordStackConversion records that the bot made a GitHub stack of chain, bottom first at its
	// heads, before any group held its upper layers (convertChains); StackConversions is each chain
	// it recorded whose bottom layer is bottom at its head, so that the bot makes no stack again of
	// a chain a person unstacked until one of its heads changes (unstackedChain).
	RecordStackConversion(ctx context.Context, repo string, chain []Member) error
	StackConversions(ctx context.Context, repo string, bottom Member) ([][]Member, error)
	// RecordLandingStack records that the landing of staging made a GitHub stack of chain, bottom
	// first at its heads, right before its merge (makeStack); LandingStacks is each chain that
	// landing recorded whose bottom layer is bottom at its head, so that the landing stops, and
	// makes no stack again, where a person unstacks a stack it made.
	RecordLandingStack(ctx context.Context, repo string, staging uuid.UUID, chain []Member) error
	LandingStacks(ctx context.Context, repo string, staging uuid.UUID, bottom Member) ([][]Member, error)
}
