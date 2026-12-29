package mergebot

import (
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
)

// StagingDrop is a member that a half of its split was consumed without. Named is each other pull
// request that Cause may name, and nil where that is not known (StagingLeft.Named).
type StagingDrop struct {
	Member Member
	Cause  string
	Named  []int
}

func ownDrop(m Member, cause string) StagingDrop {
	return StagingDrop{Member: m, Cause: cause, Named: []int{}}
}

func (d StagingDrop) Left(repo string, split uuid.UUID) StagingLeft {
	return StagingLeft{Repo: repo, Staging: split, Number: d.Member.Number, Head: d.Member.Head, IssueKey: d.Member.Rank.IssueKey, Reason: LeftNotReady, Test: d.Cause, Named: d.Named}
}

func movedCause(old, now string) string { return fmt.Sprintf("its head moved from %s to %s", old, now) }

func leftOutDrop(m Member, l LeftOut) StagingDrop {
	if l.Check == "" && l.Fact == "" && l.Behind != 0 {
		return StagingDrop{Member: m, Cause: fmt.Sprintf("%s: #%d", l.Reason, l.Behind), Named: []int{l.Behind}}
	}
	cause, named := readinessFact(Readiness{Reason: l.Reason, Check: l.Check, Fact: l.Fact,
		Copied: l.Check != "" || l.Reason == LeftOutCIOKNotPassed})
	return StagingDrop{Member: m, Cause: cause, Named: named}
}

func omittedDrop(group Group, m Member) StagingDrop {
	if i := slices.IndexFunc(group.LeftOut, func(l LeftOut) bool { return l.Number == m.Number && l.Head == m.Head }); i >= 0 {
		return leftOutDrop(m, group.LeftOut[i])
	}
	if i := slices.IndexFunc(group.LeftOut, func(l LeftOut) bool { return l.Number == m.Number && l.Head != "" }); i >= 0 {
		return ownDrop(m, movedCause(m.Head, group.LeftOut[i].Head))
	}
	if i := slices.IndexFunc(group.Verdicts, func(v WindowVerdict) bool { return v.Number == m.Number && v.Head == m.Head }); i >= 0 {
		return evidenceDrop(group, m, group.Verdicts[i])
	}
	if i := slices.IndexFunc(group.Verdicts, func(v WindowVerdict) bool { return v.Number == m.Number }); i >= 0 {
		return ownDrop(m, movedCause(m.Head, group.Verdicts[i].Head))
	}
	return ownDrop(m, fmt.Sprintf("the merge window's read behind group %s did not include #%d", group.ID, m.Number))
}

func evidenceDrop(group Group, m Member, v WindowVerdict) StagingDrop {
	switch v.Fact {
	case "":
		return StagingDrop{Member: m, Cause: v.Line, Named: v.Named}
	case WindowFactDraft:
		return ownDrop(m, fmt.Sprintf("the merge window did not judge #%d: it is a draft", v.Number))
	case WindowFactOtherTrunk:
		return StagingDrop{Member: m, Cause: fmt.Sprintf("the merge window did not judge #%d: it lands on %s, not %s", v.Number, v.Trunk, v.DefaultBranch)}
	case WindowFactUnjudged:
		return ownDrop(m, fmt.Sprintf("the merge window's read behind group %s held #%d but gave it no verdict", group.ID, v.Number))
	}
	return ownDrop(m, fmt.Sprintf("the merge window's evidence for #%d names a fact this bot does not know: %s", v.Number, v.Fact))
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
			drops = append(drops, ownDrop(m, movedCause(m.Head, f.State.Head)))
		}
	}
	return drops
}

func freshHeadDrop(m Member, current StagingPullFact, err error) (StagingDrop, bool) {
	switch {
	case err != nil:
		return ownDrop(m, fmt.Sprintf("the merge bot could not read #%d", m.Number)), true
	case !current.Known:
		return ownDrop(m, fmt.Sprintf("the merge bot's read of #%d found no head", m.Number)), true
	case current.State.Closed || current.State.Merged:
		return StagingDrop{}, false
	}
	return ownDrop(m, movedCause(m.Head, current.State.Head)), true
}
