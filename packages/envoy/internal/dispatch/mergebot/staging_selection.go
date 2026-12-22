package mergebot

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
)

var ErrStagingHalfSelectionBudget = errors.New("staging half selection reached its per-step limit")

type StagingSelection struct {
	Matched     bool
	Members     []Member
	ReadHeads   []int
	CoolingDown bool // only active cooldowns, not durable stored filters, empty this selection
	// Drops is each candidate the selection left out of Members, with its cause (StagingDrop). A
	// beyond-size candidate it keeps, to read its head again, is no drop.
	Drops []StagingDrop
}

// StagingDrop is one member of a split's half that a half's selection, or a read of its head, left
// out of the half's staging, with its cause. When the half is consumed (its child starts, or it is
// retired with none), the drop is a departure of the split, not_ready with the cause as its Test,
// in the consume's transaction (Left), and its issue is told (R8).
type StagingDrop struct {
	Member Member
	Cause  string
}

// Left is d as a departure of split, the staging of repo whose half d's member left.
func (d StagingDrop) Left(repo string, split uuid.UUID) StagingLeft {
	return StagingLeft{Repo: repo, Staging: split, Number: d.Member.Number, Head: d.Member.Head, IssueKey: d.Member.Rank.IssueKey, Reason: LeftNotReady, Test: d.Cause}
}

// movedCause is the cause of a member whose head moved from old to now.
func movedCause(old, now string) string { return fmt.Sprintf("its head moved from %s to %s", old, now) }

// leftOutCause is a left-out row's reason with the fact it names, if any.
func leftOutCause(l LeftOut) string {
	switch {
	case l.Check != "":
		return string(l.Reason) + ": " + l.Check
	case l.Fact != "":
		return string(l.Reason) + ": " + l.Fact
	case l.Behind != 0:
		return fmt.Sprintf("%s: #%d", l.Reason, l.Behind)
	}
	return string(l.Reason)
}

// omittedCause is why group does not hold m at its head: its left-out row at that head; else a
// new head, at which the group leaves it out or the window judged it; else the window's evidence
// at that head (evidenceCause); else that the window's read behind the group did not include it.
func omittedCause(group Group, m Member) string {
	if i := slices.IndexFunc(group.LeftOut, func(l LeftOut) bool { return l.Number == m.Number && l.Head == m.Head }); i >= 0 {
		return leftOutCause(group.LeftOut[i])
	}
	if i := slices.IndexFunc(group.LeftOut, func(l LeftOut) bool { return l.Number == m.Number && l.Head != "" }); i >= 0 {
		return movedCause(m.Head, group.LeftOut[i].Head)
	}
	if i := slices.IndexFunc(group.Verdicts, func(v WindowVerdict) bool { return v.Number == m.Number && v.Head == m.Head }); i >= 0 {
		return evidenceCause(group, group.Verdicts[i])
	}
	if i := slices.IndexFunc(group.Verdicts, func(v WindowVerdict) bool { return v.Number == m.Number }); i >= 0 {
		return movedCause(m.Head, group.Verdicts[i].Head)
	}
	return fmt.Sprintf("the merge window's read behind group %s did not include #%d", group.ID, m.Number)
}

// evidenceCause is the cause v gives: the window's line, or the words for its snapshot fact,
// which name group for a pull request the window read and gave no verdict.
func evidenceCause(group Group, v WindowVerdict) string {
	switch v.Fact {
	case "":
		return v.Line
	case WindowFactDraft:
		return fmt.Sprintf("the merge window did not judge #%d: it is a draft", v.Number)
	case WindowFactOtherTrunk:
		return fmt.Sprintf("the merge window did not judge #%d: it lands on %s, not %s", v.Number, v.Trunk, v.DefaultBranch)
	}
	return fmt.Sprintf("the merge window's read behind group %s held #%d but gave it no verdict", group.ID, v.Number)
}

// holdCause is why hold h keeps its members out of a staging on base.
func holdCause(h StagingMemberHold, base string) string {
	if h.History.Holds(base) {
		return fmt.Sprintf("held: %d unknown result(s) of these exact heads, the last on base %s", h.History.Count, h.History.BaseSHA)
	}
	return "held: cooling down until " + h.Cooldown.Until.UTC().Format(time.RFC3339)
}

// SelectStagingCandidates owns stored admission, exclusions, stack closure and
// holds. Matched distinguishes obsolete heads from a matching but emptied half.
// It does not mutate the candidates or the recorded group. Each candidate it leaves
// out is a drop, with its cause (StagingSelection.Drops).
func SelectStagingCandidates(candidates []Member, group Group, excluded map[int][]string, holds []StagingMemberHold) StagingSelection {
	var out StagingSelection
	for _, m := range candidates {
		current, known := memberNumber(group.Members, m.Number)
		if known {
			if current.Head != m.Head {
				out.Drops = append(out.Drops, StagingDrop{Member: m, Cause: movedCause(m.Head, current.Head)})
				continue
			}
			m = current
		} else if !slices.ContainsFunc(group.LeftOut, func(l LeftOut) bool { return l.Number == m.Number && l.Reason == LeftOutBeyondSize }) {
			out.Drops = append(out.Drops, StagingDrop{Member: m, Cause: omittedCause(group, m)})
			continue
		}
		out.Matched = true
		if slices.Contains(excluded[m.Number], m.Head) {
			out.Drops = append(out.Drops, StagingDrop{Member: m, Cause: string(LeftOutLeftStaging)})
			continue
		}
		out.Members = append(out.Members, m)
		if !known {
			out.ReadHeads = append(out.ReadHeads, m.Number)
		}
	}
	kept := out.Members[:0]
	for _, m := range out.Members {
		if m.Lower != 0 && !slices.ContainsFunc(kept, func(lower Member) bool { return lower.Number == m.Lower }) {
			out.Drops = append(out.Drops, StagingDrop{Member: m, Cause: leftOutCause(LeftOut{Reason: LeftOutWaitsForLayer, Behind: m.Lower})})
			continue
		}
		kept = append(kept, m)
	}
	eligible, blocked := stagingHoldsBlock(kept, group.BaseSHA, holds, true)
	for _, m := range kept {
		if h, held := blocked[m.Number]; held {
			out.Drops = append(out.Drops, StagingDrop{Member: m, Cause: holdCause(h, group.BaseSHA)})
		}
	}
	out.Members = eligible
	if len(out.Members) == 0 && len(kept) > 0 {
		out.CoolingDown = len(eligibleAfterStagingHolds(kept, group.BaseSHA, holds, false)) > 0
	}
	out.ReadHeads = slices.DeleteFunc(out.ReadHeads, func(number int) bool {
		return !slices.ContainsFunc(out.Members, func(m Member) bool { return m.Number == number })
	})
	return out
}

type StagingSelectionReader interface {
	StagingHoldReader
	ExcludedHeads(context.Context, string, []Member) (map[int][]string, error)
}

// ReadStagingSelection prepares keyed reads from current matching candidates.
// The same pure selector runs before and after those reads in both consumers; the answer's drops
// are both runs'.
func ReadStagingSelection(ctx context.Context, source StagingSelectionReader, repo string, candidates []Member, group Group) (StagingSelection, error) {
	preview := SelectStagingCandidates(candidates, group, nil, nil)
	if len(preview.Members) == 0 {
		return preview, nil
	}
	excluded, err := source.ExcludedHeads(ctx, repo, preview.Members)
	if err != nil {
		return StagingSelection{}, err
	}
	holds, err := ReadStagingHolds(ctx, source, repo, preview.Members)
	if err != nil {
		return StagingSelection{}, err
	}
	out := SelectStagingCandidates(preview.Members, group, excluded, holds)
	out.Drops = append(preview.Drops, out.Drops...)
	return out, nil
}

// OpenStagingDrops is drops less each whose member's fact shows it closed or merged: it left no
// staging of the bot's to tell of. A member with no known fact stays.
func OpenStagingDrops(drops []StagingDrop, facts []StagingPullFact) []StagingDrop {
	return slices.DeleteFunc(slices.Clone(drops), func(d StagingDrop) bool {
		i := slices.IndexFunc(facts, func(f StagingPullFact) bool { return f.Number == d.Member.Number })
		return i >= 0 && facts[i].Known && (facts[i].State.Closed || facts[i].State.Merged)
	})
}

func StagingHalfMembers(members []Member, numbers []int) []Member {
	out := make([]Member, 0, len(numbers))
	for _, m := range members {
		if slices.Contains(numbers, m.Number) {
			out = append(out, m)
		}
	}
	return out
}
