// Package mergewindowreplay applies the merge window's own rules to recorded facts.
// Prepare builds one snapshot and plans exactly the live evaluator's carry questions.
// Prepared.ProveCarry derives approval proofs with the same prover, then Window
// plans complete or movable directional questions and judges their answers with Evaluate.
//
// Planning and evaluation do no I/O. NewLocalExecutor is the explicit local Git
// boundary: it asks the canonical worker directly using private scratch and a
// temporary file:// origin over a captured clone, without changing the source or
// falling back to GitHub. Missing recorded facts and missing Git objects stay unread.
package mergewindowreplay

import (
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// SnapshotInput holds recorded source facts, before delivery rank or approval carry is derived.
// Issues must include the relevant raw dependency closure, including closed pull requests' issues.
type SnapshotInput struct {
	Repo                   string
	ReadAt                 *time.Time
	DefaultBranch, BaseSHA string
	RequiredChecks         []string // nil means the recorded requirement is unknown
	ApprovalCheck          ApprovalCheck
	MergeGroups            []string
	Queue                  []QueueEntry
	QueueReadAt            *time.Time
	PullRequests           []SnapshotPullRequest
	Issues                 map[string]IssueFacts
}

// IssueFacts is one raw issue record, not a deliveryrank.Ranked. Rank is its own board place,
// CreatedAt its immutable creation time, and Status its recorded Dispatch status.
// Nil BlockedBy means unknown links; an empty non-nil slice means known empty links.
// Nil Private means unknown visibility and is kept private in rank explanations.
// Priority is optional metadata and is not part of delivery rank.
type IssueFacts struct {
	Project   string
	Rank      string
	CreatedAt time.Time
	Status    string
	BlockedBy []string
	Private   *bool
	Priority  *int
	Unread    string
}

// The remaining types are the production window's pull request and queue facts.
type (
	SnapshotPullRequest = mergewindow.SnapshotPullRequest
	PullRequest         = mergewindow.PullRequest
	StackPlace          = mergewindow.StackPlace
	QueueEntry          = mergewindow.QueueEntry
	ApprovalCheck       = mergewindow.ApprovalCheck
	ApprovalCheckRun    = mergewindow.ApprovalCheckRun
	Approval            = mergewindow.Approval
	DeliveryRank        = mergewindow.DeliveryRank
)

// CarryLookups supplies recorded forward-merge answers to the window's own approval prover.
// A missing answer, including a nil lookup, is unread, never clean.
// ForwardMergePair and ForwardMergeAnswer are the conflict worker's carry question and answer.
type (
	CarryLookups       = mergewindow.CarryLookups
	CarryQuestion      = mergewindow.CarryQuestion
	ForwardMergePair   = conflicts.ForwardMergePair
	ForwardMergeAnswer = conflicts.ForwardMergeAnswer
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

// ConflictKeyOf names q at base.
func ConflictKeyOf(base string, q Question) ConflictKey {
	return mergewindow.ConflictKeyOf(base, q)
}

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

// Prepared holds one snapshot before approval proofs have been derived.
// Its methods do no I/O. Callers keep the recorded input intact while using it.
// A Prepared has no usable zero value.
type Prepared struct {
	snapshot  mergewindow.Snapshot
	questions []CarryQuestion
}

// Prepare derives canonical delivery ranks from raw issue records, then builds the production
// snapshot once with BuildSnapshot and QueueCaps.Apply. queueCap 0 means no cap. A recorded
// pull-request Rank is refused because the snapshot derives it.
func Prepare(in SnapshotInput, queueCap uint, now time.Time) (*Prepared, error) {
	for _, p := range in.PullRequests {
		if p.Rank != (DeliveryRank{}) {
			return nil, &Refusal{Number: p.Number, Field: "Rank"}
		}
	}
	input, err := productionInput(in)
	if err != nil {
		return nil, err
	}
	s := mergewindow.QueueCaps{in.Repo: int(queueCap)}.Apply(mergewindow.BuildSnapshot(input, now))
	return &Prepared{snapshot: s, questions: mergewindow.CarryQuestions(s)}, nil
}

// productionInput maps raw records to the production snapshot input. An absent referenced
// source remains present as unknown. Unknown required checks keep checks unread and, where
// those requirements select approval mode, keep approval uncertain rather than choosing review mode.
func productionInput(in SnapshotInput) (mergewindow.SnapshotInput, error) {
	keys := mergewindow.IssueKeys(in.PullRequests)
	var ranks deliveryrank.Each
	var priorities map[string]*int
	if len(keys) > 0 && len(keys) <= deliveryrank.MaxCandidates {
		facts := make(map[string]deliveryrank.Fact, len(in.Issues))
		for key, issue := range in.Issues {
			private := true
			if issue.Private != nil {
				private = *issue.Private
			}
			facts[key] = deliveryrank.Fact{
				Own:    deliveryrank.Base{Issue: key, Project: issue.Project, Board: issue.Rank, CreatedAt: issue.CreatedAt, Private: private},
				Status: issue.Status, BlockedBy: issue.BlockedBy, Unread: issue.Unread,
			}
		}
		for _, issue := range in.Issues {
			for _, key := range issue.BlockedBy {
				if _, held := facts[key]; !held {
					facts[key] = deliveryrank.Fact{Own: deliveryrank.Base{Issue: key, Private: true}, Unread: "the referenced issue was not recorded"}
				}
			}
		}
		var err error
		ranks, err = deliveryrank.RankEach(keys, facts, func(string, bool) bool { return true })
		if err != nil {
			return mergewindow.SnapshotInput{}, err
		}
		priorities = make(map[string]*int, len(ranks.Ranked))
		for key := range ranks.Ranked {
			priorities[key] = in.Issues[key].Priority
		}
	}
	pulls := in.PullRequests
	if in.RequiredChecks == nil {
		pulls = slices.Clone(in.PullRequests)
		for i := range pulls {
			checksUnread := slices.Contains(pulls[i].Unread, mergewindow.UnreadChecks)
			reviewsUnread := in.ApprovalCheck.Name == "" || slices.Contains(pulls[i].Unread, mergewindow.UnreadReviews)
			if checksUnread && reviewsUnread {
				continue
			}
			pulls[i].Unread = slices.Clone(pulls[i].Unread)
			if !checksUnread {
				pulls[i].Unread = append(pulls[i].Unread, mergewindow.UnreadChecks)
			}
			if !reviewsUnread {
				pulls[i].Unread = append(pulls[i].Unread, mergewindow.UnreadReviews)
			}
		}
	}
	return mergewindow.SnapshotInput{
		Repo: in.Repo, ReadAt: in.ReadAt, DefaultBranch: in.DefaultBranch, BaseSHA: in.BaseSHA,
		RequiredChecks: in.RequiredChecks, ApprovalCheck: in.ApprovalCheck, MergeGroups: in.MergeGroups,
		Queue: in.Queue, QueueReadAt: in.QueueReadAt, PullRequests: pulls,
		Issues: mergewindow.RankedIssues(keys, ranks, priorities),
	}, nil
}

// CarryQuestions returns the live evaluator's ordered, deduplicated selection,
// including each stacked layer's own base. It is the set before memo lookup, not
// arbitrary additional pairs a Git engine could answer.
func (p *Prepared) CarryQuestions() []CarryQuestion {
	return slices.Clone(p.questions)
}

// ProveCarry derives approval proofs with the live prover and returns the window
// whose conflict questions depend on those proofs. Extra answers outside this
// pass's carry selection cannot supply information the live evaluator would lack.
// Missing, misidentified and error answers supply no proof.
func (p *Prepared) ProveCarry(carry CarryLookups) *Window {
	return &Window{snapshot: mergewindow.ProveCarry(p.snapshot, carry)}
}

// Window holds the snapshot after the canonical approval proof derivation.
// Questions, MovableQuestions and Judge therefore read the same proofs, without rebuilding a snapshot.
// A Window has no usable zero value.
type Window struct {
	snapshot mergewindow.Snapshot
}

// Questions lists Needed's directional conflicts in its order, after carry proof.
// Each question is asked at the recorded BaseSHA; Answers uses that same base in
// its ConflictKey. Like Needed, this also lists questions for an unread repository,
// where the live pass need not ask Git because no answer changes the unread verdict.
func (w *Window) Questions() []Question {
	return mergewindow.Needed(w.snapshot)
}

// MovableQuestions lists the post-carry directional questions that can change a verdict kind,
// using the canonical window's strict filter. Unread and giving-way repositories ask nothing.
// A subject whose own rank or readiness is unread, or whose questions include a peer with no
// head, keeps only questions that can confirm a holder. Every other subject keeps all questions.
// Order, deduplication, Below and the recorded BaseSHA are unchanged. Omitted answers stay unread.
// Questions remains the complete selection; Judge and the live evaluator do not use this filter.
func (w *Window) MovableQuestions() []Question {
	return mergewindow.MovableQuestions(w.snapshot)
}

// Judge evaluates this prepared window with the canonical Evaluate function.
// A missing or error answer stays unread, including the stack-not-up-to-date
// distinction. Unknown review, check, draft, stack and queue facts stay unknown.
// In check mode reviews and their proofs do not affect readiness.
//
// No recorded watch-start or published-run facts are added: a never-read repository
// remains NotJudged rather than giving way, and a cap keeps no published run.
func (w *Window) Judge(answers Answers) Evaluation {
	return mergewindow.Evaluate(w.snapshot, answers)
}

// Refusal is Prepare's refusal of a record: the pull request (Number) that sets
// Rank, which BuildSnapshot derives from the issue facts.
type Refusal struct {
	Number int
	Field  string
}

func (r *Refusal) Error() string {
	return fmt.Sprintf("pull request #%d sets %s: the snapshot derives the delivery rank from IssueKey, CheckedAt, LinkReadOwed and Issues", r.Number, r.Field)
}
