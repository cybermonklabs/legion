package mergebot

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

var ErrCheckWriteBudget = errors.New("merge bot check-write budget exhausted")

type LandWrites interface {
	PostCheck(ctx context.Context, repo string, post githubapp.CheckRunPost) (int64, error)
	PrepareMerge(ctx context.Context, repo string, workflows bool) (context.Context, error)
	SquashMerge(ctx context.Context, repo string, number int, head, message string, workflows bool) (string, error)
	MergeStack(ctx context.Context, repo string, top int, head, message string, workflows bool) (string, error)
	StackMerge(ctx context.Context, repo string, top int, request string) (StackMerge, error)
}

type MergeRefusal struct{ Reason string }

func (e *MergeRefusal) Error() string { return e.Reason }

type MergeNotSent struct{ Reason string }

func (e *MergeNotSent) Error() string { return "the merge call did not reach GitHub: " + e.Reason }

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
	Number        int       `json:"number"`
	Head          string    `json:"head"`
	Commit        string    `json:"commit"`
	DirectReply   string    `json:"direct_reply,omitempty"`
	DirectPending bool      `json:"direct_pending,omitempty"`
	Parent        string    `json:"parent,omitempty"`
	Tree          string    `json:"tree,omitempty"`
	LandedAt      time.Time `json:"landed_at,omitzero"`
}

type MergeAction struct {
	ID                                int64
	Staging                           uuid.UUID
	Action                            string
	Main                              string
	IntendedAt, PostedAt, ConfirmedAt time.Time
	RefusedAt, FailurePostedAt        time.Time
	RefusedKind, Refused, Request     string
	Layers                            []MergeLayer
}

func (a MergeAction) settled() bool {
	return !a.ConfirmedAt.IsZero() || a.Action == MergeFailurePosted || a.Action == MergeDrained
}

func (a MergeAction) top() MergeLayer { return a.Layers[len(a.Layers)-1] }

func (a MergeAction) of(unit []Member) bool {
	return slices.EqualFunc(a.Layers, unit, func(l MergeLayer, m Member) bool { return l.Number == m.Number && l.Head == m.Head })
}

type LandStore interface {
	mainFailureRecords
	Merges(ctx context.Context, repo string, staging uuid.UUID) ([]MergeAction, error)
	UnsettledMerges(ctx context.Context, repo string) ([]MergeAction, error)
	JournalHeads(ctx context.Context, repo string) ([]MergeLayer, error)
	IntendMerge(ctx context.Context, repo string, staging uuid.UUID, unit []Member, main string) (int64, error)
	IntendRefusedMerge(ctx context.Context, repo string, staging uuid.UUID, unit []Member, main, reason string) error
	PostedSuccess(ctx context.Context, id int64) error
	SetDirectMergePending(ctx context.Context, id int64, pending bool) error
	RecordDirectMerge(ctx context.Context, id int64, commit string) error
	RecordStackMerge(ctx context.Context, id int64, request string) error
	ConfirmMerge(ctx context.Context, id int64, layers []MergeLayer, found bool) error
	RefuseMerge(ctx context.Context, id int64, kind, reason string) error
	PostedFailure(ctx context.Context, id int64, layers []MergeLayer) error
	Drained(ctx context.Context, repo string) (bool, error)
	JournalDrained(ctx context.Context, repo string) error
	LandingFailure(context.Context, string, uuid.UUID) (string, error)
	FailLanding(context.Context, string, uuid.UUID, string) error
	FinishLanding(context.Context, string, uuid.UUID) (bool, error)
	NextMainBuild(context.Context, string) (BuildEvent, bool, error)
	DiscardStaging(context.Context, string, uuid.UUID, string) (bool, error)
	RecordLandingDeparture(context.Context, StagingLeft) error
	BindLandingTargetChecks(ctx context.Context, staging Staging, push int, checks map[int][]GroupTargetCheck, first bool) (bool, error)
}
