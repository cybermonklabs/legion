package mergebot

import (
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
)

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

// evidenceCause is the cause v gives: the window's line, or the words for its snapshot fact. The
// words for an unjudged pull request name group.
func evidenceCause(group Group, v WindowVerdict) string {
	switch v.Fact {
	case "":
		return v.Line
	case WindowFactDraft:
		return fmt.Sprintf("the merge window did not judge #%d: it is a draft", v.Number)
	case WindowFactOtherTrunk:
		return fmt.Sprintf("the merge window did not judge #%d: it lands on %s, not %s", v.Number, v.Trunk, v.DefaultBranch)
	case WindowFactUnjudged:
		return fmt.Sprintf("the merge window's read behind group %s held #%d but gave it no verdict", group.ID, v.Number)
	}
	return fmt.Sprintf("the merge window's evidence for #%d names a fact this bot does not know: %s", v.Number, v.Fact)
}

// holdCause is why hold h keeps its members out of a staging on base.
func holdCause(h StagingMemberHold, base string) string {
	if h.History.Holds(base) {
		return fmt.Sprintf("held: %d unknown result(s) of these exact heads, the last on base %s", h.History.Count, h.History.BaseSHA)
	}
	return "held: cooling down until " + h.Cooldown.Until.UTC().Format(time.RFC3339)
}

// OpenStagingDrops is drops less each whose member's fact shows it closed or merged: it left no
// staging of the bot's to tell of. A member with no known fact stays.
func OpenStagingDrops(drops []StagingDrop, facts []StagingPullFact) []StagingDrop {
	return slices.DeleteFunc(slices.Clone(drops), func(d StagingDrop) bool {
		i := slices.IndexFunc(facts, func(f StagingPullFact) bool { return f.Number == d.Member.Number })
		return i >= 0 && facts[i].Known && (facts[i].State.Closed || facts[i].State.Merged)
	})
}

// RetiredStagingHalfDrops is the drop of each member of an obsolete half (StagingHalfObsolete)
// whose fact shows a new head, with its old and new heads. A member that closed or merged left no
// staging of the bot's to tell of (OpenStagingDrops).
func RetiredStagingHalfDrops(members []Member, facts []StagingPullFact) []StagingDrop {
	var drops []StagingDrop
	for _, m := range members {
		i := slices.IndexFunc(facts, func(f StagingPullFact) bool { return f.Number == m.Number })
		if i < 0 {
			continue
		}
		if f := facts[i]; f.Known && !f.State.Closed && !f.State.Merged && f.State.Head != "" && f.State.Head != m.Head {
			drops = append(drops, StagingDrop{Member: m, Cause: movedCause(m.Head, f.State.Head)})
		}
	}
	return drops
}

// freshHeadDrop is the drop a fresh read of m's pull request, current or err, makes of a half's
// beyond-size member it does not keep. A failed read, or one that found no head, gives a plain
// cause; the reader logs the error itself (stagingHalfPullReaders), so the issue's tell carries no
// raw error. A new head gives the old and new heads. One that closed or merged makes no drop.
func freshHeadDrop(m Member, current StagingPullFact, err error) (StagingDrop, bool) {
	switch {
	case err != nil:
		return StagingDrop{Member: m, Cause: fmt.Sprintf("the merge bot could not read #%d from GitHub", m.Number)}, true
	case !current.Known:
		return StagingDrop{Member: m, Cause: fmt.Sprintf("the merge bot's read of #%d found no head", m.Number)}, true
	case current.State.Closed || current.State.Merged:
		return StagingDrop{}, false
	}
	return StagingDrop{Member: m, Cause: movedCause(m.Head, current.State.Head)}, true
}
