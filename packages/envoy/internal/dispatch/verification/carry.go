package verification

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// The answers a carried record names as its source (Carry.Answer).
const (
	// CarryForwardMergeOnly is the conflict worker's ForwardMergeOnly answer for the range.
	CarryForwardMergeOnly = "forward_merge_only"
	// CarryBaseMergesOnly is the conflict worker's BaseMergesOnly answer, where ForwardMergeOnly is false.
	CarryBaseMergesOnly = "base_merges_only"
	// CarryAgent is a check result an agent recorded at the head with dispatch result --carried-from.
	CarryAgent = "agent"
)

// Base is the commit that a carry to a pull request's head is read against (spec R41: main, or,
// for a pull request whose base is another branch, that branch), as the one base lookup of such a
// carry reads it (workflowstore.ReadCarryBase).
type Base = workflowstore.CarryBase

// CarryAnswer is the conflict worker's answer for the range from an earlier commit to the head.
// Unread says why no answer decides the range: the base is unread, the call failed or was refused,
// or the answer holds an error, no conflict_merges list or, where it is not forward-merge-only, no
// base_merges_only key. Retry marks an Unread that a later read can answer: the contents token or
// the worker's call failed, the worker answered the range with an error, answered another range or
// left it out, or the base is unread for now (Base.Retry). No worker, and an older worker's answer
// that lacks a list or a key, are not such reads.
type CarryAnswer struct {
	ForwardMergeOnly bool
	BaseMergesOnly   bool
	Unread           string
	Retry            bool
}

// Carries reports whether the range carries a record from its earlier commit to the head: the
// worker read every commit of it as a merge of the base (spec R41).
func (a CarryAnswer) Carries() bool {
	return a.Unread == "" && (a.ForwardMergeOnly || a.BaseMergesOnly)
}

// Name is the answer that a record a carries names as its source.
func (a CarryAnswer) Name() string {
	if a.ForwardMergeOnly {
		return CarryForwardMergeOnly
	}
	return CarryBaseMergesOnly
}

// AnswerOf reads the conflict worker's answer got for pair as the merge gate's acceptance carry
// reads it, with #7549's guard: an answer for another range, with an error or with no
// conflict_merges list is unread, and a missing base_merges_only key reads BaseMergesOnly false,
// which, where the answer is not forward-merge-only, names the resolution unread. An answer for
// another range or with an error is a read that failed for now; the worker that gives an answer
// with no list or key gives it again until it changes.
func AnswerOf(pair conflicts.ForwardMergePair, got conflicts.ForwardMergeAnswer) CarryAnswer {
	switch {
	case got.Pair != pair:
		return CarryAnswer{Unread: "the conflict worker answered another range", Retry: true}
	case got.Error != "":
		return CarryAnswer{Unread: "the conflict worker answered " + got.Error, Retry: true}
	case got.ConflictMerges == nil:
		return CarryAnswer{Unread: "the conflict worker's answer has no conflict_merges list"}
	case !got.ForwardMergeOnly && !got.DecidesBaseMergesOnly():
		return CarryAnswer{Unread: "the conflict worker's answer has no base_merges_only"}
	}
	return CarryAnswer{ForwardMergeOnly: got.ForwardMergeOnly, BaseMergesOnly: got.BaseMergesOnly}
}

func (d *decider) carryPair(from string) conflicts.ForwardMergePair {
	return conflicts.ForwardMergePair{From: from, To: d.pr.Head}
}

// readBase reads the pull request's base once. A base whose commit is not a full commit, or is the
// all-zero commit that a push deleting the branch writes, is unread.
func (d *decider) readBase() (Base, error) {
	if d.base != nil {
		return *d.base, nil
	}
	base, err := d.r.CarryBase(d.ctx, d.pr)
	if err != nil {
		return Base{}, err
	}
	if base.Unread == "" && (!commitid.Valid(base.SHA) || commitid.Zero(base.SHA)) {
		base.Unread = fmt.Sprintf("Dispatch holds no commit of %s", orNone(base.Ref))
	}
	d.base = &base
	return base, nil
}

// ask reads the conflict worker's answer for every range of pairs, each from an earlier commit to
// the head, in one Carries call in the order of their commits' text, so one decision always makes
// the same request, and records each answer. A pair the reader leaves out is unread, as a read that
// failed for now. Where the base is unread, every pair is unread, for now where the base is, and
// the worker is not asked.
func (d *decider) ask(pairs []conflicts.ForwardMergePair) error {
	if d.answers == nil {
		d.answers = make(map[conflicts.ForwardMergePair]CarryAnswer, len(pairs))
	}
	if len(pairs) == 0 {
		return nil
	}
	base, err := d.readBase()
	if err != nil {
		return err
	}
	if base.Unread != "" {
		for _, pair := range pairs {
			d.answers[pair] = CarryAnswer{Unread: "the base " + orNone(base.Ref) + " is unread: " + base.Unread, Retry: base.Retry}
		}
		return nil
	}
	pairs = slices.Clone(pairs)
	slices.SortFunc(pairs, func(a, b conflicts.ForwardMergePair) int {
		return cmp.Or(cmp.Compare(a.From, b.From), cmp.Compare(a.To, b.To))
	})
	answers, err := d.r.Carries(d.ctx, d.pr.Repo, base.SHA, pairs)
	if err != nil {
		return err
	}
	for _, pair := range pairs {
		answer, ok := answers[pair]
		if !ok {
			answer = CarryAnswer{Unread: "the conflict worker left the range unanswered", Retry: true}
		}
		d.answers[pair] = answer
	}
	return nil
}

// carry answers whether a record at commit counts at the head: at the head it does, and at an
// earlier commit only where the worker's answer for the range carries it. A commit that is not a
// full commit is never asked about and counts nothing.
func (d *decider) carry(commit string) (*Carry, bool) {
	if commit == d.pr.Head {
		return nil, true
	}
	answer, asked := d.answers[d.carryPair(commit)]
	if !asked || !answer.Carries() {
		return nil, false
	}
	return &Carry{From: commit, Answer: answer.Name()}, true
}

// noCarry names why what, a record at commit, does not count at the head. Each caller lists what it
// names as a missing item, so where a read that failed for now is why, noCarry keeps the first such
// item as the decision's Retry (spec R27).
func (d *decider) noCarry(what, commit string) string {
	answer, asked := d.answers[d.carryPair(commit)]
	switch {
	case !asked:
		return fmt.Sprintf("%s is at %s, not at %s", what, short(commit), d.head10())
	case answer.Unread != "":
		detail := fmt.Sprintf("the carry of %s from %s to %s is unread: %s", what, short(commit), d.head10(), answer.Unread)
		if answer.Retry && d.decision.Retry == "" {
			d.decision.Retry = detail
		}
		return detail
	}
	ref := ""
	if d.base != nil {
		ref = d.base.Ref
	}
	return fmt.Sprintf("%s at %s does not reach %s by merges of %s alone", what, short(commit), d.head10(), orNone(ref))
}

// addPair adds the range from commit to the head to pairs where commit is an earlier full commit.
func (d *decider) addPair(pairs []conflicts.ForwardMergePair, commit string) []conflicts.ForwardMergePair {
	if commit == d.pr.Head || !commitid.Valid(commit) {
		return pairs
	}
	if pair := d.carryPair(commit); !slices.Contains(pairs, pair) {
		pairs = append(pairs, pair)
	}
	return pairs
}

// taskReads answers TaskWorkflow.MergeEvidence's revision reads for Decide with the carry of spec
// R41 alone: a report at an earlier commit counts at the head only where the conflict worker's answer
// for the range from its commit to the head carries it, a joined component's report included. It
// makes none of the merge gate's GitHub reads of the joined head and its merge candidate (spec R32),
// so it answers no joined tree, and Decide does not ask for one (taskEvidence). It is EachItemReads,
// so a delivery report that does not reach the head does not hide the other items (spec R25). With
// record set, it answers each carry read true and records its range, so a first pass of
// MergeEvidence names every range the decision can ask, for one Carries call.
type taskReads struct {
	d      *decider
	record bool
	pairs  []conflicts.ForwardMergePair
}

func (t *taskReads) Carries(_ context.Context, from, head string) (bool, error) {
	if head != t.d.pr.Head {
		return false, fmt.Errorf("the task evidence asked a carry to %s, not to the head %s", short(head), t.d.head10())
	}
	return t.carries(from), nil
}

func (t *taskReads) JoinedContains(_ context.Context, _, _, commit string) (bool, error) {
	return t.carries(commit), nil
}

func (t *taskReads) JoinedTree(context.Context, string, string, []workflowstore.JoinedContentScope) (string, error) {
	return "", nil
}

func (t *taskReads) EachItem() {}

func (t *taskReads) carries(commit string) bool {
	if t.record {
		t.pairs = t.d.addPair(t.pairs, commit)
		return true
	}
	_, carries := t.d.carry(commit)
	return carries
}
