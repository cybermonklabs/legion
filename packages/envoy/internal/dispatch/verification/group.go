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
// stores for the pull request now, "" where it stores none. Decisions holds one entry for each pull
// request that decides the run of Dispatch verification at Head (decidingPulls), in number order.
type GroupMember struct {
	Number    int              `json:"number"`
	Head      string           `json:"head"`
	Position  int              `json:"position"`
	Current   string           `json:"current"`
	Decisions []MemberDecision `json:"decisions"`
}

// MemberDecision is one pull request that decides the run at a member's queued head, with the issue
// that owns it, whether that issue is owed a new decision, and the issue's newest stored decision
// of the pull request there.
type MemberDecision struct {
	Number   int       `json:"number"`
	Issue    string    `json:"issue"`
	Private  bool      `json:"private,omitempty"`
	Owed     bool      `json:"owed,omitempty"`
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
// Each member must pass at that head as its own run of Dispatch verification does: every pull
// request that decides there passes, by the newest stored decision of the issue that owns it, and
// the member has not moved since.
// A record at any other commit, the group commit or a later head of the member among them, counts
// nothing.
// A member that fails or moved, or where a deciding pull request has no issue, fails the group,
// whatever the others hold.
// Where no member fails but one waits for a record, the group is owed: Dispatch writes nothing
// there, since a failure makes GitHub drop the queue entry.
// A member waits where Dispatch stores no head for it, where an issue that decides it is owed a new
// decision, or where a deciding pull request has no stored decision at its head.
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
	var waits []string
	for _, m := range members {
		misses, wait := judgeMember(m)
		for _, detail := range misses {
			decision.Missing = append(decision.Missing, Missing{Kind: KindMember, Detail: detail})
		}
		if wait != "" {
			waits = append(waits, wait)
		}
	}
	switch {
	case len(decision.Missing) > 0:
		decision.Outcome = GroupDecided
	case len(waits) > 0:
		decision.Outcome = GroupOwed
		decision.Waiting = strings.Join(waits, "; ")
	default:
		decision.Outcome, decision.Pass = GroupDecided, true
	}
	return decision
}

func judgeMember(m GroupMember) (misses []string, wait string) {
	switch {
	case m.Current == "":
		return nil, fmt.Sprintf("Dispatch stores no head yet for #%d", m.Number)
	case m.Current != m.Head:
		return []string{fmt.Sprintf("#%d moved to %s after the merge queue listed it at %s", m.Number, short(m.Current), short(m.Head))}, ""
	case len(m.Decisions) == 0:
		return nil, fmt.Sprintf("no decision is stored yet for #%d at %s", m.Number, short(m.Head))
	}
	var waits []string
	for _, d := range m.Decisions {
		other := d.Number != 0 && d.Number != m.Number
		of := ""
		if other {
			of = fmt.Sprintf("#%d, ", d.Number)
		}
		issue := d.Issue
		if d.Private {
			issue = "an issue of a private project"
		}
		switch {
		case d.Issue == "" && other:
			misses = append(misses, fmt.Sprintf("#%d does not pass at %s: #%d decides there too and has no issue", m.Number, short(m.Head), d.Number))
		case d.Issue == "":
			misses = append(misses, fmt.Sprintf("#%d has no issue", m.Number))
		case d.Owed:
			waits = append(waits, fmt.Sprintf("a new decision of %s for #%d at %s", issue, m.Number, short(m.Head)))
		case d.Revision == 0:
			waits = append(waits, fmt.Sprintf("no decision is stored yet for #%d at %s", m.Number, short(m.Head)))
		case d.Pass:
		case d.Private:
			misses = append(misses, fmt.Sprintf("#%d does not pass at %s for an issue of a private project (%sdecision %d): %d missing items", m.Number, short(m.Head), of, d.Revision, len(d.Missing)))
		default:
			misses = append(misses, fmt.Sprintf("#%d does not pass at %s for %s (%sdecision %d)%s", m.Number, short(m.Head), d.Issue, of, d.Revision, missingWords(d.Missing)))
		}
	}
	if len(misses) > 0 {
		return misses, ""
	}
	return nil, strings.Join(waits, "; ")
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
		switch misses, wait := judgeMember(m); {
		case len(misses) > 0:
			answer = "does not pass"
		case wait != "":
			answer = "is not decided yet"
		}
		revisions := make([]string, 0, len(m.Decisions))
		for _, dec := range m.Decisions {
			if dec.Revision == 0 {
				continue
			}
			of := ""
			if dec.Number != 0 && dec.Number != m.Number {
				of = fmt.Sprintf("#%d, ", dec.Number)
			}
			if dec.Private {
				revisions = append(revisions, fmt.Sprintf("%san issue of a private project, decision %d", of, dec.Revision))
				continue
			}
			revisions = append(revisions, fmt.Sprintf("%s%s decision %d", of, dec.Issue, dec.Revision))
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

func boundSummary(summary string) string {
	if len(summary) <= mergewindow.MaxSummaryBytes {
		return summary
	}
	head, _ := text.HeadBytes(summary, mergewindow.MaxSummaryBytes-100)
	return head + fmt.Sprintf("\n\n%d bytes of this summary are left out: a summary holds %d bytes at most.", len(summary)-len(head), mergewindow.MaxSummaryBytes)
}
