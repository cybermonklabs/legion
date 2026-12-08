// Package mergewindowreplay hands the facts of a recorded merge window to the window's own rules,
// for a caller outside this module: a run over a stored record of a past window, which asks a git
// engine of its own the window's conflict questions and reads the window's verdict of each head,
// with no request to GitHub.
//
// The rules are the window's own. Questions and Judge build the window's snapshot with
// mergewindow.BuildSnapshot, give it the repository's queue cap with mergewindow.QueueCaps, and
// read it with mergewindow.Needed and mergewindow.Evaluate, the functions the evaluator's pass
// calls, and every type here is an alias of a type of mergewindow or of its conflict worker
// (conflicts), so a record is read as the window reads Dispatch's facts, and no copy of a rule can
// drift from it. Those packages are internal, unreachable from another module; this package is the
// one public door onto them, which is why it exists at all.
//
// No package of the envoy module imports this one: an envoy package that needs the window reads
// internal/dispatch/mergewindow directly.
package mergewindowreplay

import (
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// The facts of one repository's window, as Dispatch's loader gives them to BuildSnapshot
// (mergewindow.SnapshotInput), and the types they hold. Judge refuses an Approval and a delivery
// rank in a record (Refusal).
type (
	SnapshotInput       = mergewindow.SnapshotInput
	SnapshotPullRequest = mergewindow.SnapshotPullRequest
	IssueFacts          = mergewindow.IssueFacts
	PullRequest         = mergewindow.PullRequest
	StackPlace          = mergewindow.StackPlace
	QueueEntry          = mergewindow.QueueEntry
	ApprovalCheck       = mergewindow.ApprovalCheck
	ApprovalCheckRun    = mergewindow.ApprovalCheckRun
	Approval            = mergewindow.Approval
	DeliveryRank        = mergewindow.DeliveryRank
)

// The facts a pull request's Unread can name, each one whose last read failed
// (mergewindow.UnreadState and the others).
const (
	UnreadState         = mergewindow.UnreadState
	UnreadReviews       = mergewindow.UnreadReviews
	UnreadChecks        = mergewindow.UnreadChecks
	UnreadStack         = mergewindow.UnreadStack
	UnreadQueue         = mergewindow.UnreadQueue
	UnreadApprovalCheck = mergewindow.UnreadApprovalCheck
)

// The conflict questions the window asks and the answers it reads: a Question asks whether landing
// Head, on top of Below landed on the base ("" for nothing below), adds a conflict to Protected,
// and Answers holds each Answer by its ConflictKey, the question with its base.
type (
	Question    = conflicts.Question
	Answer      = conflicts.Answer
	Verdict     = conflicts.Verdict
	ConflictKey = mergewindow.ConflictKey
	Answers     = mergewindow.Answers
)

// The verdicts of an Answer (conflicts.VerdictClean and the others). Evaluate reads clean,
// conflict and change_conflicts_base as answers; an error is no answer.
const (
	VerdictClean               = conflicts.VerdictClean
	VerdictConflict            = conflicts.VerdictConflict
	VerdictChangeConflictsBase = conflicts.VerdictChangeConflictsBase
	VerdictError               = conflicts.VerdictError
)

// StackNotUpToDatePrefix starts the Error of a VerdictError answer whose Head does not contain its
// Below: the window reads it as the layer's stack not up to date, not as a conflict not read
// (conflicts.StackNotUpToDatePrefix).
const StackNotUpToDatePrefix = conflicts.StackNotUpToDatePrefix

// The window's verdicts, as Evaluate answers them (mergewindow.Evaluation and the types it holds).
type (
	Evaluation         = mergewindow.Evaluation
	HeadVerdict        = mergewindow.HeadVerdict
	PullRequestVerdict = mergewindow.PullRequestVerdict
	Holder             = mergewindow.Holder
	CapWait            = mergewindow.CapWait
	Admission          = mergewindow.Admission
	VerdictKind        = mergewindow.VerdictKind
)

// The kinds of a pull request's verdict (mergewindow.Free and the others).
const (
	Free              = mergewindow.Free
	Queued            = mergewindow.Queued
	ConflictsWithBase = mergewindow.ConflictsWithBase
	MergeGroup        = mergewindow.MergeGroup
	Held              = mergewindow.Held
	NotJudged         = mergewindow.NotJudged
	GivesWay          = mergewindow.GivesWay
	WaitsForCap       = mergewindow.WaitsForCap
	WaitsForLayer     = mergewindow.WaitsForLayer
)

// kindNames is the name of each verdict kind: the word the merge window's model gives each kind it
// knows (tests/models/merge-window/merge_window.qnt), and a word of the same form for the two it
// does not, ConflictsWithBase and MergeGroup.
var kindNames = map[VerdictKind]string{
	Free:              "free",
	Queued:            "queued",
	ConflictsWithBase: "conflicts-with-base",
	MergeGroup:        "merge-group",
	Held:              "held",
	NotJudged:         "not-judged",
	GivesWay:          "gives-way",
	WaitsForCap:       "waits-for-cap",
	WaitsForLayer:     "waits-for-layer",
}

// Name is kind's name, as a record or a report writes it: "free", "queued", "held", "not-judged",
// "gives-way", "waits-for-cap", "waits-for-layer", "conflicts-with-base" or "merge-group". It is
// "" for a value that is no kind.
func Name(kind VerdictKind) string {
	return kindNames[kind]
}

// Questions is every conflict question the window's verdicts of in at now read, under the queue
// cap queueCap, each once, in the order mergewindow.Needed gives them for that snapshot (snapshot).
// Each is asked at in.BaseSHA, and its answer goes in Answers under ConflictKey{Base: in.BaseSHA,
// Below: q.Below, Head: q.Head, Protected: q.Protected}, the key the evaluator gives its worker's
// answers. Questions lists them also where the repository is unread as a whole (ReadAt nil, or
// older than mergewindow.GitHubReadBound at now), where the evaluator's pass asks none, since each
// pull request not queued is then Not judged or gives way, whatever an answer says.
func Questions(in SnapshotInput, queueCap uint, now time.Time) []Question {
	return mergewindow.Needed(snapshot(in, queueCap, now))
}

// snapshot is the snapshot of in at now under the queue cap queueCap, built as the evaluator's
// pass builds its own (Evaluator.snapshot): mergewindow.BuildSnapshot, then the cap through
// mergewindow.QueueCaps.Apply, the one place a cap enters a snapshot. A queueCap of 0 is no cap,
// and a positive one is the repository's cap.
func snapshot(in SnapshotInput, queueCap uint, now time.Time) mergewindow.Snapshot {
	s := mergewindow.BuildSnapshot(in, now)
	return mergewindow.QueueCaps{s.Repo: int(queueCap)}.Apply(s)
}

// Judge is the window's verdict of each head of in at now, under the queue cap queueCap (0 for
// none, else the repository's cap), with answers in place of the conflict worker:
// mergewindow.Evaluate of that snapshot (snapshot).
//
// A question that Questions lists and answers does not answer, or answers with neither clean,
// conflict nor change_conflicts_base, stays unanswered, and Judge never reads it as clean.
// Evaluate's rule of one pull request (judge, in mergewindow's window.go) adds it to that pull
// request's unread facts: "the stack of #<layer>, not up to date" for an error that starts with
// StackNotUpToDatePrefix, "the state of #<other>" where the state of the pull request it asks
// about was not read, and "the conflict of #<layer> with #<other>" otherwise. The pull request is
// then NotJudged, unless an answered question holds it (Held).
//
// Judge adds to the snapshot nothing that in and queueCap do not hold. The evaluator's pass adds
// two more things, which Judge leaves out (Evaluator.classify). One is the time the window began
// to watch a repository never read (mergewindow.GiveWayUnreadSince), so with ReadAt nil each pull
// request not queued is NotJudged, "GitHub not read yet", and never gives way. The other is the
// runs published at heads (Snapshot.Published), which only a cap reads: under a cap the pass keeps
// the run published at the head of a pull request the recorded queue names whose queue move waits
// for a read, where the cap alone decides that head's verdict (keptAsRecorded, kept in
// queuecap.go), and Judge, which knows of no published run, keeps none and gives each such head the
// window's own verdict.
//
// Judge refuses in, with a *Refusal that names the first pull request and field, where a pull
// request sets, to any value but the zero value, a field the window would not read as recorded:
//   - Approvals, ApprovalReads or FirstApproved, the approval evidence of review mode, in either
//     mode. An approval counts only with its Proof (mergewindow.Approval), which the live evaluator
//     derives (Evaluator.carry, proveApprovals) from the conflict worker's forward-merge answers
//     and GitHub's current account links, and which is never a loader fact. Evaluate reads Proof
//     as given (reviewApproval), and a zero Proof is a settled refusal with no fact unread: the
//     pull request would be not ready and hold nothing, so a pull request of lower rank whose
//     change conflicts with it would read Free. A record carries a pull request's approvals as
//     reviews not read (UnreadReviews) instead: it is then NotJudged on its reviews, and each pull
//     request of lower rank whose change conflicts with it is NotJudged on its state.
//   - Rank, which BuildSnapshot derives from IssueKey, CheckedAt, LinkReadOwed and Issues, over
//     any rank the record gives.
func Judge(in SnapshotInput, queueCap uint, answers Answers, now time.Time) (Evaluation, error) {
	for _, p := range in.PullRequests {
		if field := refusedField(p.PullRequest); field != "" {
			return Evaluation{}, &Refusal{Number: p.Number, Field: field}
		}
	}
	return mergewindow.Evaluate(snapshot(in, queueCap, now), answers), nil
}

// refusedField is the first field of p that Judge refuses, or "".
func refusedField(p PullRequest) string {
	switch {
	case p.Approvals != nil:
		return "Approvals"
	case p.ApprovalReads != nil:
		return "ApprovalReads"
	case p.FirstApproved != "":
		return "FirstApproved"
	case p.Rank != (DeliveryRank{}):
		return "Rank"
	}
	return ""
}

// Refusal is Judge's refusal of a record: the pull request (Number) that sets a field Judge does
// not take (Field: "Approvals", "ApprovalReads", "FirstApproved" or "Rank").
type Refusal struct {
	Number int
	Field  string
}

func (r *Refusal) Error() string {
	if r.Field == "Rank" {
		return fmt.Sprintf("pull request #%d sets Rank: the snapshot derives the delivery rank from IssueKey, CheckedAt, LinkReadOwed and Issues", r.Number)
	}
	return fmt.Sprintf("pull request #%d sets %s: an approval counts only with the proof the live evaluator derives, which no record holds; mark its reviews unread (UnreadReviews)", r.Number, r.Field)
}
