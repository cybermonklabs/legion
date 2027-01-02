package verification

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// KindMember is the kind of a merge group decision's missing item: a member that does not pass at
// the head the merge queue listed it at.
const KindMember = "member"

// GroupMember is one member of a merge group (spec R28 (4)): a pull request that the merge queue
// listed at or before the group's last entry when Dispatch first read the group there. Head is the
// head the queue listed it at then, the head the group commit merges; Current is the head Dispatch
// stores for the pull request now, "" where it stores none. NoIssue holds where no issue owns the
// pull request (verification_pr_issue answers none). Decisions holds the newest stored decision of
// the issue that owns the pull request, at Head.
type GroupMember struct {
	Number    int              `json:"number"`
	Head      string           `json:"head"`
	Position  int              `json:"position"`
	Current   string           `json:"current"`
	NoIssue   bool             `json:"no_issue,omitempty"`
	Decisions []MemberDecision `json:"decisions"`
}

// MemberDecision is one stored decision of a member at its queued head: the issue that decided it,
// the decision's revision and its answer.
type MemberDecision struct {
	Issue string `json:"issue"`
	// Private holds where the issue's project is private: the public run names neither the issue
	// nor the details of its missing items.
	Private  bool      `json:"private,omitempty"`
	Revision int64     `json:"revision"`
	Pass     bool      `json:"pass"`
	Missing  []Missing `json:"missing"`
}

// GroupInput is one read of a merge group commit. Live holds while the window records the group and
// no destroyed event or queue read ended it. Bound holds once a read of the merge queue listed the
// group with every entry up to its last one naming its pull request and head; Members are those
// entries, in any order.
type GroupInput struct {
	Repo, Head string
	Live       bool
	Bound      bool
	Members    []GroupMember
}

// GroupOutcome says what the writer does with a group's decision.
type GroupOutcome int

const (
	// GroupDecided: the writer publishes the decision's conclusion at the group commit.
	GroupDecided GroupOutcome = iota
	// GroupOwed: a record the decision needs is not there yet; the writer writes nothing and keeps
	// the group owed (spec R27, R28 (4)).
	GroupOwed
	// GroupEnded: the group was destroyed or is not recorded; the writer writes nothing and ends
	// the group's mark (spec R28 (4)).
	GroupEnded
)

// GroupDecision is the decision for a merge group commit. Pass holds when every member passes at
// its queued head: each issue that decides it passed it there, and the pull request still has that
// head. Missing names each member that does not pass; Waiting says why an owed group waits.
type GroupDecision struct {
	Outcome GroupOutcome  `json:"-"`
	Pass    bool          `json:"pass"`
	Members []GroupMember `json:"members"`
	Missing []Missing     `json:"missing"`
	Waiting string        `json:"-"`
}

// DecideGroup decides the merge group commit in.Head (spec R28 (4)).
// Its members are the entries of the merge queue up to the group's last entry, at the heads the
// queue listed them at when Dispatch first read the group.
// Each member must pass at that head: the stored decision of the issue that owns it passes there,
// and the pull request has not moved since.
// A record at any other commit, the group commit or a later head of the member among them, counts
// nothing.
// A member that fails, that moved or that no issue owns fails the group, whatever the others hold.
// Where no member fails but one has no stored decision at its queued head, or the queue has not
// listed the group with all of its members, the group is owed: Dispatch writes nothing there, since
// a failure makes GitHub drop the queue entry.
// A group that is not live has no decision.
func DecideGroup(in GroupInput) GroupDecision {
	if !in.Live {
		return GroupDecision{Outcome: GroupEnded}
	}
	if !in.Bound || len(in.Members) == 0 {
		return GroupDecision{Outcome: GroupOwed, Waiting: "no read of the merge queue has listed this group with each of its pull requests yet"}
	}
	members := slices.Clone(in.Members)
	slices.SortFunc(members, func(a, b GroupMember) int {
		return cmp.Or(cmp.Compare(a.Position, b.Position), cmp.Compare(a.Number, b.Number))
	})
	decision := GroupDecision{Members: members}
	var undecided []string
	for _, m := range members {
		switch {
		case m.Current != "" && m.Current != m.Head:
			decision.miss(m, fmt.Sprintf("#%d moved to %s after the merge queue listed it at %s", m.Number, short(m.Current), short(m.Head)))
		case m.NoIssue:
			decision.miss(m, fmt.Sprintf("#%d has no issue", m.Number))
		case len(m.Decisions) == 0:
			undecided = append(undecided, fmt.Sprintf("#%d at %s", m.Number, short(m.Head)))
		default:
			for _, d := range m.Decisions {
				switch {
				case d.Pass:
				case d.Private:
					decision.miss(m, fmt.Sprintf("#%d does not pass at %s for an issue of a private project (decision %d): %d missing items", m.Number, short(m.Head), d.Revision, len(d.Missing)))
				default:
					decision.miss(m, fmt.Sprintf("#%d does not pass at %s for %s (decision %d)%s", m.Number, short(m.Head), d.Issue, d.Revision, missingWords(d.Missing)))
				}
			}
		}
	}
	switch {
	case len(decision.Missing) > 0:
		decision.Outcome = GroupDecided
	case len(undecided) > 0:
		decision.Outcome = GroupOwed
		decision.Waiting = "no decision is stored yet for " + strings.Join(undecided, ", ")
	default:
		decision.Outcome, decision.Pass = GroupDecided, true
	}
	return decision
}

func (d *GroupDecision) miss(m GroupMember, detail string) {
	d.Missing = append(d.Missing, Missing{Kind: KindMember, Detail: detail})
}

func missingWords(missing []Missing) string {
	if len(missing) == 0 {
		return ""
	}
	words := make([]string, 0, min(len(missing), 3))
	for _, item := range missing[:min(len(missing), 3)] {
		words = append(words, item.Detail)
	}
	more := ""
	if len(missing) > 3 {
		more = fmt.Sprintf("; and %d more", len(missing)-3)
	}
	return ": " + strings.Join(words, "; ") + more
}

// Conclusion is the conclusion GitHub shows for a decided group.
func (d GroupDecision) Conclusion() string {
	if d.Pass {
		return "success"
	}
	return "failure"
}

// Title is the title of the group commit's Dispatch verification run.
func (d GroupDecision) Title() string {
	if d.Pass {
		return "Every pull request of this merge group passes"
	}
	failing := map[int]bool{}
	first := 0
	for _, m := range d.Members {
		for _, item := range d.Missing {
			if strings.HasPrefix(item.Detail, fmt.Sprintf("#%d ", m.Number)) && !failing[m.Number] {
				failing[m.Number] = true
				if first == 0 {
					first = m.Number
				}
			}
		}
	}
	if len(failing) == 1 {
		return fmt.Sprintf("#%d of this merge group does not pass", first)
	}
	return fmt.Sprintf("%d pull requests of this merge group do not pass", len(failing))
}

// Summary is the summary of the group commit's Dispatch verification run: each member in queue
// order with the head it is merged at and its answer, then each missing item.
func (d GroupDecision) Summary() string {
	var b strings.Builder
	b.WriteString("This commit is a merge group of the merge queue. Each pull request it merges must pass Dispatch verification at the head the queue listed it at.\n\n")
	for _, m := range d.Members {
		answer := "passes"
		for _, item := range d.Missing {
			if strings.HasPrefix(item.Detail, fmt.Sprintf("#%d ", m.Number)) {
				answer = "does not pass"
				break
			}
		}
		revisions := make([]string, 0, len(m.Decisions))
		for _, dec := range m.Decisions {
			if dec.Private {
				revisions = append(revisions, fmt.Sprintf("an issue of a private project, decision %d", dec.Revision))
				continue
			}
			revisions = append(revisions, fmt.Sprintf("%s decision %d", dec.Issue, dec.Revision))
		}
		fmt.Fprintf(&b, "- #%d at `%s`: %s", m.Number, m.Head, answer)
		if len(revisions) > 0 {
			fmt.Fprintf(&b, " (%s)", strings.Join(revisions, ", "))
		}
		b.WriteString("\n")
	}
	if len(d.Missing) > 0 {
		b.WriteString("\nMissing:\n\n")
		for _, item := range d.Missing {
			fmt.Fprintf(&b, "- %s\n", item.Detail)
		}
	}
	return boundSummary(b.String())
}

// boundSummary keeps summary within mergewindow.MaxSummaryBytes, in valid UTF-8. A longer one keeps
// its head and ends with a line that says the rest is left out.
func boundSummary(summary string) string {
	if len(summary) <= mergewindow.MaxSummaryBytes {
		return summary
	}
	// The note takes at most 100 bytes; the head keeps the rest of the bound.
	head, _ := text.HeadBytes(summary, mergewindow.MaxSummaryBytes-100)
	return head + fmt.Sprintf("\n\n%d bytes of this summary are left out: a summary holds %d bytes at most.", len(summary)-len(head), mergewindow.MaxSummaryBytes)
}
