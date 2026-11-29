package mergewindow

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

// The copy of the merge-window check run: its titles, and each pull request's line of its
// summary. skills and role prompts read the titles' prefixes (heldPrefix, notJudgedPrefix).
const (
	heldPrefix      = "Held by "
	notJudgedPrefix = "Not judged: "
	mergeGroupTitle = "Merge group: the queued pull requests land"
)

// MaxSummaryBytes bounds a check run's summary, below GitHub's 65,535 characters.
const MaxSummaryBytes = 60_000

// maxTitleBytes bounds a check run's title, which GitHub shows on one line.
const maxTitleBytes = 255

// headTitle is the title of a head whose pull requests' verdicts are verdicts: a hold names every
// holder, in number order; else an unread fact names the first; else a pass names its pull
// request, a top one first (tops, the numbers of the head's top ready pull requests).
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
		names := make([]string, len(holders))
		for k, n := range holders {
			names[k] = fmt.Sprintf("#%d", n)
		}
		return clipTitle(heldPrefix, names)
	}
	for _, v := range verdicts {
		if v.Kind == NotJudged && len(v.Unread) > 0 {
			return clip(notJudgedPrefix+v.Unread[0], maxTitleBytes)
		}
	}
	for _, kind := range []VerdictKind{Queued, ConflictsWithBase, Free} {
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
		case Queued:
			return fmt.Sprintf("In the merge queue: #%d lands", n)
		case ConflictsWithBase:
			return fmt.Sprintf("#%d conflicts with %s: GitHub holds it until %s is merged in", n, defaultBranch, defaultBranch)
		}
		return fmt.Sprintf("No ready pull request of higher delivery rank conflicts with #%d", n)
	}
	return ""
}

// clipTitle is prefix and names joined, within maxTitleBytes: the names that fit, then how many
// more there are.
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
	return clip(title, maxTitleBytes)
}

// clip cuts s to at most n bytes, at a character boundary.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// summary is the lines of a head's pull requests, one each, within MaxSummaryBytes: the lines
// that fit whole, then how many were left out.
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
				return clip(v.Line, MaxSummaryBytes-len(note)) + note
			}
			b.WriteString(note)
			return b.String()
		}
		b.WriteString(line)
	}
	return b.String()
}

// rankText is a rank as a line prints it: "P1, INFRA-123", "no priority, INFRA-9", "no Dispatch
// issue", or the fact not read.
func rankText(r DeliveryRank) string {
	switch {
	case !r.Known:
		return r.Unread + " not read"
	case !r.HasIssue:
		return "no Dispatch issue"
	case r.Priority == nil:
		return "no priority, " + r.IssueKey
	}
	return fmt.Sprintf("P%d, %s", *r.Priority, r.IssueKey)
}

// basisText is a pull request's readiness as a line prints it: the basis it holds others on
// ("approved at <sha7>", "queued"), the fact its readiness could not read, or not ready.
func basisText(r Readiness) string {
	switch {
	case r.Ready:
		return r.Basis
	case r.Unread != "":
		return r.Unread + " not read"
	}
	return "not ready"
}

// line is pull request i's line of its head's summary, for its verdict v; tops are the numbers of
// the head's top ready pull requests, at whose rank the head is judged.
func (w *window) line(i int, v PullRequestVerdict, tops []int) string {
	p := w.prs[i]
	name := fmt.Sprintf("#%d (%s; %s)", p.Number, rankText(p.Rank), basisText(w.readiness[i]))
	shared := ""
	if len(tops) > 0 && !slices.Contains(tops, p.Number) && v.Kind != Queued {
		others := make([]string, len(tops))
		for k, n := range tops {
			others[k] = fmt.Sprintf("#%d", n)
		}
		shared = fmt.Sprintf(" It shares its head with %s, so the head is judged at that rank.", strings.Join(others, " and "))
	}
	switch v.Kind {
	case Queued:
		return name + " is in the merge queue and lands."
	case ConflictsWithBase:
		return fmt.Sprintf("%s conflicts with %s: GitHub holds it until %s is merged into it, and the window judges it then.%s", name, w.s.DefaultBranch, w.s.DefaultBranch, shared)
	case Held:
		var b strings.Builder
		for k, h := range v.Holders {
			if k > 0 {
				b.WriteString(" ")
			}
			b.WriteString(w.heldSentence(p, h))
		}
		return name + ": " + b.String() + shared
	case NotJudged:
		return fmt.Sprintf("%s is not judged. Not read: %s.%s", name, strings.Join(v.Unread, "; "), shared)
	}
	return name + ": no ready pull request of higher delivery rank conflicts with it." + shared
}

// heldSentence is the sentences of one holder h in a held line of p.
func (w *window) heldSentence(p PullRequest, h Holder) string {
	files := "files git does not name"
	if len(h.Files) > 0 {
		files = strings.Join(h.Files, ", ")
	}
	holder := fmt.Sprintf("#%d", h.Number)
	if q := w.byNumber(h.Number); q >= 0 {
		holder = fmt.Sprintf("#%d (%s; %s)", h.Number, rankText(w.prs[q].Rank), basisText(w.readiness[q]))
	}
	change := fmt.Sprintf("#%d would add a conflict to %s in %s.", p.Number, holder, files)
	if w.headOfNumber(h.Layer) != p.Head {
		change = fmt.Sprintf("its merge lands #%d, whose change would add a conflict to %s in %s.", h.Layer, holder, files)
	}
	return fmt.Sprintf("%s #%d merges first: wait for it to merge, then merge %s into this branch and resolve the conflict there.", change, h.Number, w.s.DefaultBranch)
}

// byNumber is the place of pull request n, or -1.
func (w *window) byNumber(n int) int {
	k, ok := slices.BinarySearchFunc(w.prs, n, func(p PullRequest, n int) int { return p.Number - n })
	if !ok {
		return -1
	}
	return k
}

// headOfNumber is pull request n's head, or "" where the snapshot holds no n.
func (w *window) headOfNumber(n int) string {
	if k := w.byNumber(n); k >= 0 {
		return w.prs[k].Head
	}
	return ""
}

// mergeGroupVerdict is a merge group's commit's verdict: GitHub holds each merge-group commit to
// every required check, and queued work lands (R4), so it passes with no read of anything.
func mergeGroupVerdict(head string) HeadVerdict {
	return HeadVerdict{
		Head: head, Conclusion: "success", Title: mergeGroupTitle,
		Summary:      "This commit is a merge group of the merge queue: the pull requests queued in it land.",
		PullRequests: []PullRequestVerdict{{Kind: MergeGroup}},
	}
}
