package mergebot

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

// ErrCheckWriteBudget is a definite refusal before a check write reaches GitHub.
var ErrCheckWriteBudget = errors.New("merge bot check-write budget exhausted")

// LandWrites are the bot's writes that land a tested group on the default branch, as its App and
// with no merge queue: merge-bot on a head, and the merge of one unit pinned to its tested head.
// GitHub refuses either merge of a head where merge-bot from the App does not pass, and of a stack
// where it does not pass at every layer (merge-queue-spike, arm a).
type LandWrites interface {
	PostCheck(ctx context.Context, repo string, post githubapp.CheckRunPost) (int64, error)
	// SquashMerge squash-merges pull request number at head (PUT /pulls/{n}/merge, merge_method
	// squash, sha head) and answers the commit GitHub made on the base branch.
	SquashMerge(ctx context.Context, repo string, number int, head string) (string, error)
	// MergeStack asks GitHub to squash-merge the GitHub stack whose top layer is top at head
	// (PUT /pulls/{top}/merge-async, merge_method squash, sha head, no merge_action), each layer
	// one squash commit in stack order, and answers the request's id. Its 202 merges nothing yet.
	MergeStack(ctx context.Context, repo string, top int, head string) (string, error)
	// StackMerge reads the request MergeStack answered.
	StackMerge(ctx context.Context, repo string, top int, request string) (StackMerge, error)
}

// MergeRefusal is GitHub's answer that it did not merge: the merge applied nothing. An error of
// any other kind leaves the merge's outcome unknown, and the next step reads the pull request.
type MergeRefusal struct{ Reason string }

func (e *MergeRefusal) Error() string { return e.Reason }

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

// LandReads are the landing's reads of GitHub: a pull request as GitHub holds it now, the commit
// a branch points at, a commit's tree and parents, and the merge-bot check of the bot's own App at
// a head.
type LandReads interface {
	PullRequest(ctx context.Context, repo string, number int) (PullRequestState, error)
	BranchHead(ctx context.Context, repo, branch string) (string, error)
	Commit(ctx context.Context, repo, sha string) (Commit, error)
	// MergeBotCheck is the conclusion of the latest merge-bot check run that the bot's App posted
	// at head, "" where it posted none.
	MergeBotCheck(ctx context.Context, repo, head string) (string, error)
}

// Commit is a commit's root tree and parents.
type Commit struct {
	Tree    string
	Parents []string
}

// MergeAction is one row of the bot's merge journal: the merge of member Number at Head of a
// staging, written before the bot posts merge-bot success on that head. Main is the commit main
// stood at when the bot read it before the post; Commit is the commit the merge made, once
// confirmed; Request the stack merge request it rides in, with Top its top layer; Failure GitHub's
// refusal; RevokedAt when merge-bot went back to failure on the head.
type MergeAction struct {
	ID                                 int64
	Staging                            uuid.UUID
	Number                             int
	Head                               string
	IntendedAt, ConfirmedAt, RevokedAt time.Time
	Main, Commit, Request, Failure     string
	Top                                int
}

// settled is whether the row needs nothing more: its merge is confirmed, or merge-bot went back
// to failure on its head.
func (a MergeAction) settled() bool { return !a.ConfirmedAt.IsZero() || !a.RevokedAt.IsZero() }

// LandStore is the landing's records: its merge journal and its end.
type LandStore interface {
	// Merges is every row of staging's journal, oldest first.
	Merges(ctx context.Context, repo string, staging uuid.UUID) ([]MergeAction, error)
	// UnsettledMerges is every row of repo's journal, of any staging, that is neither confirmed
	// nor revoked.
	UnsettledMerges(ctx context.Context, repo string) ([]MergeAction, error)
	// MergesOf is every row of repo's journal, of any staging, for the pull requests numbers.
	MergesOf(ctx context.Context, repo string, numbers []int) ([]MergeAction, error)
	// IntendMerge journals the merge of a member of a passed staging in flight, on main at main,
	// before merge-bot is posted on its head.
	IntendMerge(ctx context.Context, repo string, staging uuid.UUID, number int, head, main string) (int64, error)
	RecordStackMerge(ctx context.Context, id int64, top int, request string) error
	ConfirmMerge(ctx context.Context, id int64, commit string) error
	RefuseMerge(ctx context.Context, id int64, reason string) error
	RevokeMerge(ctx context.Context, id int64) error
	LandingFailure(context.Context, string, uuid.UUID) (string, error)
	FailLanding(context.Context, string, uuid.UUID, string) error
	FinishLanding(context.Context, string, uuid.UUID) (bool, error)
	DiscardStaging(context.Context, string, uuid.UUID, string) (bool, error)
	RecordLandingDeparture(context.Context, StagingLeft) error
}
