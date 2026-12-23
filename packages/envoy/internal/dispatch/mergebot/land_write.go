package mergebot

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

// ErrCheckWriteBudget is a definite refusal before a check write reaches GitHub.
var ErrCheckWriteBudget = errors.New("merge bot check-write budget exhausted")

// LandWrites are the bot's writes that land a tested group on the default branch, as its App and
// with no merge queue: merge-bot on a head, and the merge of one unit pinned to its tested head.
// GitHub refuses either merge of a head where merge-bot from the App does not pass, and of a stack
// where it does not pass at every layer (merge-queue-spike, arm a). workflows says a member of the
// unit changes a file under .github/workflows/, which GitHub refuses to merge without workflows
// write.
type LandWrites interface {
	PostCheck(ctx context.Context, repo string, post githubapp.CheckRunPost) (int64, error)
	PrepareMerge(ctx context.Context, repo string, workflows bool) (context.Context, error)
	SquashMerge(ctx context.Context, repo string, number int, head string, workflows bool) (string, error)
	MergeStack(ctx context.Context, repo string, top int, head string, workflows bool) (string, error)
	StackMerge(ctx context.Context, repo string, top int, request string) (StackMerge, error)
}

// MergeRefusal is GitHub's answer that it did not merge: the merge applied nothing. An error of
// any other kind leaves the merge's outcome unknown, and the next step reads the pull request.
type MergeRefusal struct{ Reason string }

func (e *MergeRefusal) Error() string { return e.Reason }

// MergeNotSent is a stack merge call the transport can prove never reached GitHub.
type MergeNotSent struct{ Reason string }

func (e *MergeNotSent) Error() string { return "the merge call did not reach GitHub: " + e.Reason }

// StackMerge is a stack merge request's state as GitHub answers it: pending, merged with Commit
// the top layer's squash commit, or failed with GitHub's Message.
type StackMerge struct {
	Status, Message, Commit string
}

const (
	StackMergePending = "pending"
	StackMergeMerged  = "merged"
	StackMergeFailed  = "failed"
)

// LandReads are the landing's reads of GitHub: a pull request as GitHub holds it now, every open
// pull request with the merge-bot check of the bot's own App at its head, the commit a branch
// points at, a commit's tree and parents, and the merge-bot check of the bot's own App at a head.
type LandReads interface {
	PullRequest(ctx context.Context, repo string, number int) (PullRequestState, error)
	OpenPullRequests(ctx context.Context, repo string) ([]HeadCheck, error)
	BranchHead(ctx context.Context, repo, branch string) (string, error)
	Commit(ctx context.Context, repo, sha string) (Commit, error)
	MergeBotCheck(ctx context.Context, repo, head string) (string, error)
}

// HeadCheck is pull request Number at Head with Check, the conclusion of the latest merge-bot
// check run the bot's App posted at Head ("" where it posted none), where Read. A read that did
// not cover every such run at Head leaves Read false, and the sweep reads that head alone
// (LandReads.MergeBotCheck).
type HeadCheck struct {
	Number int
	Head   string
	Check  string
	Read   bool
}

// Commit is a commit's root tree, its parents and its committer date (CommittedAt), zero where
// GitHub answered none.
type Commit struct {
	Tree        string
	Parents     []string
	CommittedAt time.Time
}

// The actions of the merge journal: each is the last step a unit's row records. A unit's row is
// written as merge before the bot posts anything, and moves to success_posted once merge-bot
// success went out on every layer's head, right before the merge call. Its merge is then confirmed
// (ConfirmedAt, each layer's Commit), as success_posted where the bot's own call answered merged,
// or as found_done where the bot found the unit merged as its own merge would be without that
// answer (a lost answer, GitHub's auto-merge on the post, a merge by another token, a restart). A
// unit that did not merge moves to failure_posted once merge-bot failure went out on every layer's
// head that did not merge. drained is a row of no staging and no layer: drain read no standing
// success of the bot's.
const (
	MergeIntended      = "merge"
	MergeSuccessPosted = "success_posted"
	MergeFailurePosted = "failure_posted"
	MergeFoundDone     = "found_done"
	MergeDrained       = "drained"
)

// MergeActions is every action a row of the merge journal holds.
var MergeActions = []string{MergeIntended, MergeSuccessPosted, MergeFailurePosted, MergeFoundDone, MergeDrained}

// The kinds of a refusal the merge journal records (MergeAction.RefusedKind): GitHub refused the
// bot's merge call (RefusedByGitHub); GitHub failed the asynchronous merge of the unit's stack
// (RefusedStackMergeFailed); or every layer of the unit merged, but not as the bot's merge lands
// it, so the merge is none of the bot's (RefusedMergedOutside, Bot.settleMerges).
const (
	RefusedByGitHub         = "github_refused"
	RefusedStackMergeFailed = "stack_merge_failed"
	RefusedMergedOutside    = "merged_outside_landing"
)

// RefusalKinds is every kind a refused row of the merge journal holds; a row no refusal stopped
// holds "".
var RefusalKinds = []string{RefusedByGitHub, RefusedStackMergeFailed, RefusedMergedOutside}

// MergeLayer is the pull request at its tested head, with its squash commit and landing time
// where it merged.
type MergeLayer struct {
	Number   int       `json:"number"`
	Head     string    `json:"head"`
	Commit   string    `json:"commit"`
	LandedAt time.Time `json:"landed_at,omitzero"`
}

// MergeAction is one row of the bot's merge journal: one unit of a staging, a pull request or a
// GitHub stack's unit, with its Layers bottom first, written before the bot posts merge-bot success
// on its heads. Main is the commit main stood at when the bot read it before the post: the first
// layer's squash commit has it as its parent, and each later layer's the layer below's. PostedAt is
// when the success went out, ConfirmedAt when every layer's merge was confirmed, RefusedKind the
// kind of the row's refusal, one of RefusalKinds or "" for none, Refused its words (GitHub's
// refusal of the merge, its failure of a stack merge, or why a merge the bot found is not its own),
// RefusedAt when the bot recorded the refusal, FailurePostedAt when it recorded merge-bot failure
// posted on each head that did not merge, and Request the stack merge request of a stack's unit. A
// time the row does not hold is zero, as are RefusedAt and FailurePostedAt of a row a release
// before them wrote. A drained row has no staging and no layer.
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

// LandStore is the landing's records: its merge journal and its end.
type LandStore interface {
	Merges(ctx context.Context, repo string, staging uuid.UUID) ([]MergeAction, error)
	UnsettledMerges(ctx context.Context, repo string) ([]MergeAction, error)
	JournalHeads(ctx context.Context, repo string) ([]MergeLayer, error)
	IntendMerge(ctx context.Context, repo string, staging uuid.UUID, unit []Member, main string) (int64, error)
	PostedSuccess(ctx context.Context, id int64) error
	RecordStackMerge(ctx context.Context, id int64, request string) error
	ConfirmMerge(ctx context.Context, id int64, layers []MergeLayer, found bool) error
	RefuseMerge(ctx context.Context, id int64, kind, reason string) error
	PostedFailure(ctx context.Context, id int64, layers []MergeLayer) error
	Drained(ctx context.Context, repo string) (bool, error)
	JournalDrained(ctx context.Context, repo string) error
	LandingFailure(context.Context, string, uuid.UUID) (string, error)
	FailLanding(context.Context, string, uuid.UUID, string) error
	FinishLanding(context.Context, string, uuid.UUID) (bool, error)
	DiscardStaging(context.Context, string, uuid.UUID, string) (bool, error)
	RecordLandingDeparture(context.Context, StagingLeft) error
}
