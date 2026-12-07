// Package mergebot is Dispatch's merge bot of cybermonklabs/legion (dispatch://INFRA-7964): at each
// pass of the merge window that judges a repository it chooses the group of ready pull requests it
// would build, in the window's admission order, and it records each queue read's entries by merge
// group and each pull-request head's outcome, so the day's groups can be read beside GitHub's
// merge-group runs. This file holds the types those records are written in and the Store they are
// kept in; mergebotstore holds the Postgres Store.
//
// The package imports mergewindow and nothing of delivery, and neither of those imports this
// package: the window reaches the bot through mergewindow.Evaluator.OnEvaluation alone.
package mergebot

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// The modes of the merge bot of one repository: off, which records nothing, and print, which
// records the group it would build at each pass that judges and acts on none of it. Group.Mode
// holds the mode the bot recorded the group in.
const (
	ModeOff   = "off"
	ModePrint = "print"
)

// The kinds of an Outcome.
const (
	// OutcomeLanded is a pull-request head that merged.
	OutcomeLanded = "landed"
	// OutcomeLeftOwnFailure is a head that left the merge queue because the cause of the failed
	// run that removed it names this pull request.
	OutcomeLeftOwnFailure = "left_own_failure"
	// OutcomeLeftOther is a head that left the merge queue for any other reason.
	OutcomeLeftOther = "left_other"
)

// Group is the group of ready pull requests the bot chose for Repo at one pass of the merge
// window that judged it, recorded once (Store.RecordGroup). ID is the group's own id, a UUIDv7,
// and PassAt the time of that pass. BaseSHA is the head of the default branch the group is built
// on, the snapshot's base. Members are the pull requests the group holds, in the order the group
// applies them, the window's admission order. Size is the group size the rule gave at that pass
// (N), FailureRate the share of own failures it read (p), and Sample how many ended pull-request
// heads FailureRate was read over. LeftOut are the pull requests of the window's admission list
// the group does not hold, each with why. Mode is the bot's mode when it recorded the group
// (ModePrint).
type Group struct {
	Repo        string
	ID          uuid.UUID
	PassAt      time.Time
	BaseSHA     string
	Members     []Member
	Size        int
	FailureRate float64
	Sample      int
	LeftOut     []LeftOut
	Mode        string
}

// Member is one pull request of a Group: its number, the head the group holds it at, and its
// delivery rank as the window read it at that pass.
type Member struct {
	Number int
	Head   string
	Rank   mergewindow.DeliveryRank
}

// LeftOut is one pull request of the window's admission list that a Group does not hold, and the
// reason, in the words the bot's record gives it.
type LeftOut struct {
	Number int
	Reason string
}

// Outcome is how one pull-request head ended, recorded once when it ends: when it merged or left
// the merge queue. A run that was cancelled ends no head, so it records none. Kind is OutcomeLanded,
// OutcomeLeftOwnFailure or OutcomeLeftOther, and At when the head ended. GroupSHA is the head
// commit of GitHub's merge group the head ended in, empty for none. GroupID is the bot's Group that
// held it, uuid.Nil in print mode, where no group of the bot's is built. Run is the GitHub Actions
// run of that merge group that decided the outcome, zero for none, and Test the failed test whose
// cause names this pull request, empty for none: an OutcomeLeftOwnFailure names one.
type Outcome struct {
	Repo     string
	Number   int
	Head     string
	Kind     string
	At       time.Time
	GroupSHA string
	GroupID  uuid.UUID
	Run      int64
	Test     string
}

// QueueRead is one read of Repo's merge queue that the merge window's reconcile made, begun at
// ReadAt, with the entries it found grouped by the merge group GitHub builds for them. It keeps
// which pull requests each merge group held, which neither the window's one record of the queue
// (overwritten at each read) nor its record of merge groups keeps.
type QueueRead struct {
	Repo   string
	ReadAt time.Time
	Groups []QueueGroup
}

// QueueGroup is the entries of one QueueRead that GitHub's merge group with head commit GroupSHA
// holds, front first; GroupSHA is empty for the entries GitHub builds no merge group for.
type QueueGroup struct {
	GroupSHA string
	Entries  []QueueEntry
}

// QueueEntry is one entry of a merge queue: the pull request it names, at the head it names, and
// its place in the queue as GitHub numbers it.
type QueueEntry struct {
	Number   int
	Head     string
	Position int
}

// Store keeps the bot's records. Each day is a time.Time at the start of a UTC day (truncated to
// the UTC day), and a read of a day answers the records whose time falls in
// [day, day + 24 hours), oldest first.
type Store interface {
	// RecordGroup records g once on its repository and id, and answers whether this call recorded
	// it: false, and no change, where a group of that repository and id is already recorded.
	RecordGroup(ctx context.Context, g Group) (bool, error)
	// LastGroup answers repo's newest recorded group, by PassAt, and false where none is.
	LastGroup(ctx context.Context, repo string) (Group, bool, error)
	// DayGroups answers repo's groups whose PassAt falls in day.
	DayGroups(ctx context.Context, repo string, day time.Time) ([]Group, error)
	// RecordOutcomes records each outcome once on its repository, number and head: an outcome
	// already recorded for them stays as it was.
	RecordOutcomes(ctx context.Context, outcomes []Outcome) error
	// LastOutcomes answers the outcomes of the last n pull-request heads of repo that ended, by At,
	// newest first.
	LastOutcomes(ctx context.Context, repo string, n int) ([]Outcome, error)
	// DayQueueReads answers repo's queue reads whose ReadAt falls in day.
	DayQueueReads(ctx context.Context, repo string, day time.Time) ([]QueueRead, error)
}
