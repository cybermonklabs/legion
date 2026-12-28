package mergebot

import (
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
)

type StagingDrop struct {
	Member Member
	Cause  string
}

func (d StagingDrop) Left(repo string, split uuid.UUID) StagingLeft {
	return StagingLeft{Repo: repo, Staging: split, Number: d.Member.Number, Head: d.Member.Head, IssueKey: d.Member.Rank.IssueKey, Reason: LeftNotReady, Test: d.Cause}
}

func movedCause(old, now string) string { return fmt.Sprintf("its head moved from %s to %s", old, now) }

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

func holdCause(h StagingMemberHold, base string) string {
	if h.History.Holds(base) {
		return fmt.Sprintf("held: %d unknown result(s) of these exact heads, the last on base %s", h.History.Count, h.History.BaseSHA)
	}
	return "held: cooling down until " + h.Cooldown.Until.UTC().Format(time.RFC3339)
}

func OpenStagingDrops(drops []StagingDrop, facts []StagingPullFact) []StagingDrop {
	return slices.DeleteFunc(slices.Clone(drops), func(d StagingDrop) bool {
		i := slices.IndexFunc(facts, func(f StagingPullFact) bool { return f.Number == d.Member.Number })
		return i >= 0 && facts[i].Known && (facts[i].State.Closed || facts[i].State.Merged)
	})
}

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
