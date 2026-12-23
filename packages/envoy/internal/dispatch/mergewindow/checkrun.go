package mergewindow

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const (
	heldPrefix      = "Held by "
	notJudgedPrefix = "Not judged: "
	gaveWayPrefix   = "Could not judge, holds nothing: "
	queueCapPrefix  = "Waiting for the queue cap: "
	layerWaitPrefix = "Waiting for #"
	mergeGroupTitle = "Merge group: the queued pull requests land"
)

// MaxSummaryBytes bounds a check run's summary, below GitHub's 65,535 characters.
const MaxSummaryBytes = 60_000

const maxTitleBytes = 255

const maxCauseRunes = 200

func headTitle(verdicts []PullRequestVerdict, defaultBranch string, tops []int) string {
	var holders []int
	for _, v := range verdicts {
		if v.Kind != Held {
			continue
		}
		for _, h := range v.Holders {
			if !slices.Contains(holders, h.Number) {
				holders = append(holders, h.Number)
			}
		}
	}
	if len(holders) > 0 {
		slices.Sort(holders)
		return clipTitle(heldPrefix, pullNames(holders, nil))
	}
	for _, v := range verdicts {
		var prefix string
		switch v.Kind {
		case NotJudged:
			prefix = notJudgedPrefix
		case GivesWay:
			prefix = gaveWayPrefix
		default:
			continue
		}
		if len(v.Unread) > 0 {
			title, _ := text.HeadBytes(prefix+v.Unread[0], maxTitleBytes)
			return title
		}
	}
	for _, v := range verdicts {
		switch v.Kind {
		case WaitsForLayer:
			return fmt.Sprintf("%s%d, a layer below it, to enter first", layerWaitPrefix, v.LowerLayer)
		case WaitsForCap:
			return fmt.Sprintf("%s#%d waits for a place in a queue capped at %d", queueCapPrefix, v.Number, v.Wait.Cap)
		}
	}
	for _, kind := range []VerdictKind{ConflictsWithBase, Free} {
		chosen := -1
		for k, v := range verdicts {
			if v.Kind == kind && (chosen < 0 || slices.Contains(tops, v.Number) && !slices.Contains(tops, verdicts[chosen].Number)) {
				chosen = k
			}
		}
		if chosen < 0 {
			continue
		}
		n := verdicts[chosen].Number
		switch kind {
		case ConflictsWithBase:
			return fmt.Sprintf("#%d conflicts with %s: GitHub holds it until %s is merged in", n, defaultBranch, defaultBranch)
		}
		return fmt.Sprintf("No ready pull request of higher delivery rank conflicts with #%d", n)
	}
	return ""
}

func clipTitle(prefix string, names []string) string {
	title := prefix + strings.Join(names, ", ")
	if len(title) <= maxTitleBytes {
		return title
	}
	for kept := len(names) - 1; kept > 0; kept-- {
		title = fmt.Sprintf("%s%s and %d more", prefix, strings.Join(names[:kept], ", "), len(names)-kept)
		if len(title) <= maxTitleBytes {
			return title
		}
	}
	title, _ = text.HeadBytes(title, maxTitleBytes)
	return title
}

func pullNames(numbers []int, prs []PullRequest) []string {
	names := make([]string, len(numbers))
	for k, n := range numbers {
		if prs != nil {
			n = prs[n].Number
		}
		names[k] = fmt.Sprintf("#%d", n)
	}
	return names
}

func entriesText(n int) string {
	if n == 1 {
		return "1 entry"
	}
	return fmt.Sprintf("%d entries", n)
}

func placesText(n int) string {
	if n == 1 {
		return "1 place"
	}
	return fmt.Sprintf("%d places", n)
}

func aboveText(n int) string {
	switch n {
	case 0:
		return "no pull request waits"
	case 1:
		return "1 pull request waits"
	}
	return fmt.Sprintf("%d pull requests wait", n)
}

func capWaitText(w CapWait) string {
	takenBy := ""
	if len(w.Taken) > 0 {
		takenBy = " (by " + strings.Join(pullNames(w.Taken, nil), ", ") + ")"
	}
	return fmt.Sprintf("the queue holds %s and its cap is %d, with %s taken first%s and %s given to heads above it in this pass. Its head needs %s, and %s above it",
		entriesText(w.Length), w.Cap, placesText(len(w.Taken)), takenBy, placesText(w.Given), placesText(w.Needed), aboveText(w.Above))
}

func layerWaitText(below int) string {
	return fmt.Sprintf("#%d, a layer below it, to enter first: that layer of its stack is neither in the merge queue nor freed, and it cannot enter the merge queue before that layer", below)
}

func summary(verdicts []PullRequestVerdict) string {
	var b strings.Builder
	for k, v := range verdicts {
		line := v.Line
		if k > 0 {
			line = "\n\n" + line
		}
		left := len(verdicts) - k
		note := fmt.Sprintf("\n\nThe lines of %d more pull requests at this head are left out: a summary holds %d bytes at most.", left, MaxSummaryBytes)
		if b.Len()+len(line) > MaxSummaryBytes-len(note) && k < len(verdicts)-1 || b.Len()+len(line) > MaxSummaryBytes {
			if b.Len() == 0 {
				head, _ := text.HeadBytes(v.Line, MaxSummaryBytes-len(note))
				return head + note
			}
			b.WriteString(note)
			return b.String()
		}
		b.WriteString(line)
	}
	return b.String()
}

func queueStaySummary(v HeadVerdict, stays []int) string {
	who := strings.Join(pullNames(stays, nil), " and ")
	head := fmt.Sprintf("The merge queue could not be read again, and its last read found %s queued at this commit, with no queue move recorded since. "+
		"This check keeps the result it was given at this commit until a read of the queue says whether %s is still queued. "+
		"Judged without that queue place:", who, who)
	result, _ := text.HeadBytes(head+"\n\n"+v.Summary, MaxSummaryBytes)
	return result
}

func rankText(r DeliveryRank, private bool) string {
	if readsAsNoPublicIssue(r, private) {
		return noPublicIssue
	}
	return rankWords(r, func(b deliveryrank.Base) (string, bool) { return "board rank " + b.Board, !b.Private })
}

const noPublicIssue = "no public Dispatch issue"

func readsAsNoPublicIssue(r DeliveryRank, private bool) bool {
	return !private && r.Known && (!r.HasIssue || r.Ranked.Own.Private)
}

func rankWords(r DeliveryRank, place func(deliveryrank.Base) (string, bool)) string {
	switch {
	case !r.Known:
		return r.Unread + " not read"
	case !r.HasIssue:
		return "no Dispatch issue"
	}
	words := "an issue of a private project"
	if at, named := place(r.Ranked.Own); named {
		words = r.IssueKey + " at " + at
	}
	if !r.Ranked.Inherits() {
		return words
	}
	source := r.Ranked.Effective
	if at, named := place(source); named {
		return words + fmt.Sprintf(", inheriting the rank of %s at %s, which waits on it through blocked_by", source.Issue, at)
	}
	return words + ", inheriting a higher rank from an unfinished issue that waits on it through blocked_by"
}

func (w *window) effectiveRankText(i int, ranks []int) string {
	text := rankText(w.prs[i].Rank, w.s.Private)
	lenders := ranks[1:]
	if len(lenders) == 0 {
		return text
	}
	names := pullNames(lenders, w.prs)
	return text + ", at the rank of " + strings.Join(names, " and ") + " above it"
}

func (w *window) admissionRank(i int) string {
	place := func(b deliveryrank.Base) (string, bool) {
		return "board rank " + b.Board + " made " + b.CreatedAt.UTC().Format(time.RFC3339), true
	}
	ranks := make([]string, len(w.sources[i].holds))
	for k, s := range w.sources[i].holds {
		ranks[k] = rankWords(w.prs[s].Rank, place)
		if k > 0 {
			ranks[k] = fmt.Sprintf("at the rank of #%d above it, %s", w.prs[s].Number, ranks[k])
		}
	}
	return strings.Join(ranks, "; ")
}

func basisText(r Readiness) string {
	switch {
	case r.Ready:
		return r.Basis
	case r.Unread != "":
		return r.Unread + " not read"
	case r.Reason != "":
		return "not ready: " + r.Reason
	}
	return "not ready"
}

func unreadText(v PullRequestVerdict) string {
	named := make([]string, len(v.Unread))
	for k, fact := range v.Unread {
		named[k] = fact
		cause := strings.Map(func(r rune) rune {
			if r == '\n' || r == '\r' || r == '\t' {
				return ' '
			}
			return r
		}, v.Causes[fact])
		if cause == "" {
			continue
		}
		if head := text.HeadRunes(cause, maxCauseRunes); head != cause {
			cause = head + "…"
		}
		named[k] += " (" + cause + ")"
	}
	return strings.Join(named, "; ")
}

func (w *window) line(i int, v PullRequestVerdict, tops []int) string {
	p := w.prs[i]
	name := fmt.Sprintf("#%d (%s; %s)", p.Number, w.effectiveRankText(i, w.sources[i].judged), basisText(w.readiness[i]))
	if v.Kind == Queued {
		return name + " is in the merge queue and lands."
	}
	notes := ""
	if len(tops) > 0 && !slices.Contains(tops, p.Number) {
		others := pullNames(tops, nil)
		notes = fmt.Sprintf(" It shares its head with %s, so the head is judged at that rank.", strings.Join(others, " and "))
	}
	if p.Rank.Known && !p.Rank.HasIssue || readsAsNoPublicIssue(p.Rank, w.s.Private) {
		notes += fmt.Sprintf(" If the issue belongs to a repository other than %s, add #%d's URL as an external link on the Dispatch issue. "+
			"Use `dispatch issue-update --issue KEY --external-link URL`.", w.s.Repo, p.Number)
	}
	switch v.Kind {
	case ConflictsWithBase:
		return fmt.Sprintf("%s conflicts with %s: GitHub holds it until %s is merged into it, and the window judges it then.%s", name, w.s.DefaultBranch, w.s.DefaultBranch, notes)
	case Held:
		var b strings.Builder
		for k, h := range v.Holders {
			if k > 0 {
				b.WriteString(" ")
			}
			b.WriteString(w.heldSentence(p, h))
		}
		return name + ": " + b.String() + notes
	case NotJudged:
		return fmt.Sprintf("%s is not judged. Not read: %s.%s", name, unreadText(v), notes)
	case GivesWay:
		return fmt.Sprintf("%s: the window could not judge it, and holds nothing until it can. Not read: %s.%s", name, unreadText(v), notes)
	case WaitsForCap:
		return fmt.Sprintf("%s waits for the queue cap: %s.%s", name, capWaitText(v.Wait), notes)
	case WaitsForLayer:
		return fmt.Sprintf("%s waits for %s.%s", name, layerWaitText(v.LowerLayer), notes)
	}
	return name + ": no ready pull request of higher delivery rank conflicts with it." + notes
}

func (w *window) heldSentence(p PullRequest, h Holder) string {
	files := "files git does not name"
	if len(h.Files) > 0 {
		var paths strings.Builder
		for k, path := range h.Files {
			if k > 0 {
				paths.WriteString(", ")
			}
			paths.WriteString(pathCode(path))
		}
		files = paths.String()
	}
	q := w.byNumber(h.Number)
	basis := basisText(w.readiness[q])
	if w.inFlight(q) {
		basis = "in a group the merge bot tests or merges"
	}
	holder := fmt.Sprintf("#%d (%s; %s)", h.Number, w.effectiveRankText(q, w.sources[q].holds), basis)
	change := fmt.Sprintf("#%d would add a conflict to %s in %s.", p.Number, holder, files)
	if w.headOfNumber(h.Layer) != p.Head {
		change = fmt.Sprintf("its merge lands #%d, whose change would add a conflict to %s in %s.", h.Layer, holder, files)
	}
	return fmt.Sprintf("%s #%d merges first: wait for it to merge, then merge %s into this branch and resolve the conflict there.", change, h.Number, w.s.DefaultBranch)
}

func pathCode(path string) string {
	path = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' {
			return ' '
		}
		return r
	}, path)
	longest, run := 0, 0
	for _, r := range path {
		if r == '`' {
			run++
			longest = max(longest, run)
		} else {
			run = 0
		}
	}
	delimiter := strings.Repeat("`", longest+1)
	if strings.HasPrefix(path, "`") || strings.HasSuffix(path, "`") || strings.HasPrefix(path, " ") && strings.HasSuffix(path, " ") {
		path = " " + path + " "
	}
	return delimiter + path + delimiter
}

func (w *window) byNumber(n int) int {
	k, ok := slices.BinarySearchFunc(w.prs, n, func(p PullRequest, n int) int { return p.Number - n })
	if !ok {
		return -1
	}
	return k
}

func (w *window) headOfNumber(n int) string {
	if k := w.byNumber(n); k >= 0 {
		return w.prs[k].Head
	}
	return ""
}

func mergeGroupVerdict(head string) HeadVerdict {
	return HeadVerdict{
		Head: head, Conclusion: "success", Title: mergeGroupTitle,
		Summary:      "This commit is a merge group of the merge queue: the pull requests queued in it land.",
		PullRequests: []PullRequestVerdict{{Kind: MergeGroup}},
	}
}
