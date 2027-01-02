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
	// CarryJoinedInput is a joined component's report that the merge gate's joined reads hold.
	CarryJoinedInput = "joined_input"
	// CarryAgent is a check result an agent recorded at the head with dispatch result --carried-from.
	CarryAgent = "agent"
)

// Base is the commit that a carry to a pull request's head is read against (spec R41: main, or,
// for a pull request whose base is another branch, that branch). Ref is the base branch that the
// stored head row names, SHA the commit of that branch that the reader found, and Unread says why
// the reader found none.
type Base struct {
	Ref    string
	SHA    string
	Unread string
}

// CarryAnswer is the conflict worker's answer for the range from an earlier commit to the head.
// Unread says why no answer decides the range: the base is unread, the call failed or was refused,
// or the answer holds an error, no conflict_merges list or, where it is not forward-merge-only, no
// base_merges_only key.
type CarryAnswer struct {
	ForwardMergeOnly bool
	BaseMergesOnly   bool
	Unread           string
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
// which, where the answer is not forward-merge-only, names the resolution unread.
func AnswerOf(pair conflicts.ForwardMergePair, got conflicts.ForwardMergeAnswer) CarryAnswer {
	switch {
	case got.Pair != pair:
		return CarryAnswer{Unread: "the conflict worker answered another range"}
	case got.Error != "":
		return CarryAnswer{Unread: "the conflict worker answered " + got.Error}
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
// the head, in one Carries call in commit order, so one decision always asks the same request, and
// records each answer. A pair the reader leaves out is unread.
// Where the base is unread, every pair is unread and the worker is not asked.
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
			d.answers[pair] = CarryAnswer{Unread: "the base " + orNone(base.Ref) + " is unread: " + base.Unread}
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
			answer = CarryAnswer{Unread: "the conflict worker left the range unanswered"}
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

// noCarry names why what, a record at commit, does not count at the head.
func (d *decider) noCarry(what, commit string) string {
	answer, asked := d.answers[d.carryPair(commit)]
	switch {
	case !asked:
		return fmt.Sprintf("%s is at %s, not at %s", what, short(commit), d.head10())
	case answer.Unread != "":
		return fmt.Sprintf("the carry of %s from %s to %s is unread: %s", what, short(commit), d.head10(), answer.Unread)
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

// taskReads answers TaskWorkflow.MergeEvidence's revision reads for Decide with the merge gate's
// rules: a report at an earlier commit carries to the head where the conflict worker's answer for
// the range carries it, asked in one Carries call for every standing report of the workflow at
// another commit; a joined component's report counts where the reader's joined reads, the merge
// gate's own, hold it.
type taskReads struct {
	d      *decider
	asked  bool
	joined map[string]bool
}

func (t *taskReads) Carries(_ context.Context, from, head string) (bool, error) {
	if head != t.d.pr.Head {
		return false, fmt.Errorf("the task evidence asked a carry to %s, not to the head %s", short(head), t.d.head10())
	}
	if !t.asked {
		t.asked = true
		var pairs []conflicts.ForwardMergePair
		for i := range t.d.workflow.Attempts {
			a := &t.d.workflow.Attempts[i]
			if a.PassStands && a.Report != nil {
				pairs = t.d.addPair(pairs, a.Report.Commit)
			}
		}
		if err := t.d.ask(pairs); err != nil {
			return false, err
		}
	}
	_, carries := t.d.carry(from)
	return carries, nil
}

func (t *taskReads) JoinedContains(ctx context.Context, base, joinedHead, commit string) (bool, error) {
	holds, err := t.d.r.JoinedContains(ctx, t.d.pr.Repo, base, joinedHead, commit)
	if err == nil && holds {
		if t.joined == nil {
			t.joined = map[string]bool{}
		}
		t.joined[commit] = true
	}
	return holds, err
}

func (t *taskReads) JoinedTree(ctx context.Context, _, joinedHead string, scopes []workflowstore.JoinedContentScope) (string, error) {
	base, err := t.d.readBase()
	if err != nil || base.Unread != "" {
		return "", err
	}
	return t.d.r.JoinedTree(ctx, t.d.pr, base.SHA, joinedHead, scopes)
}

// carriedReport names how a deciding report at commit counts at the head: through the worker's
// carry, or as a joined component that the joined reads hold.
func (t *taskReads) carriedReport(commit string) *Carry {
	if carried, ok := t.d.carry(commit); ok {
		return carried
	}
	if t.joined[commit] {
		return &Carry{From: commit, Answer: CarryJoinedInput}
	}
	return nil
}
