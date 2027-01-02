package mergewindow

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// The copy of the merge-window check run: its titles, and each pull request's line of its
// summary. skills and role prompts read the titles' prefixes (heldPrefix, notJudgedPrefix,
// queueCapPrefix, layerWaitPrefix and gaveWayPrefix, action_required as notJudgedPrefix is).
const (
	heldPrefix      = "Held by "
	notJudgedPrefix = "Not judged: "
	gaveWayPrefix   = "Could not judge: "
	queueCapPrefix  = "Waiting for the queue cap: "
	layerWaitPrefix = "Waiting for #"
	mergeGroupTitle = "Merge group: the queued pull requests land"
)

const (
	unreadConclusion = string(cievidence.ConclusionActionRequired)
	settlementNotice = "The GitHub REST API returns the latest run by default for `check_name=merge-window`. Add `filter=all` to see prior settlements.\n\n"
)

// MaxSummaryBytes bounds a check run's summary, below GitHub's 65,535 characters.
const MaxSummaryBytes = 60_000

// maxTitleBytes bounds a check run's title, which GitHub shows on one line.
const maxTitleBytes = 255

// maxCauseRunes bounds the answer a line names for an unread fact (unreadText): the reconcile's
// log line holds it whole.
const maxCauseRunes = 200

// headTitle is the title for a head with no queued pull request: a hold names every holder, also
// where the pull request may have more of them (PullRequestVerdict.confirmed);
// else the first pull request Not judged with an unread fact names itself and then one fact it
// waits for, a fact of its own before a fact of another pull request (waitFact), and the pull
// request whose hold that fact decides where a judgement recorded one (holderWords); else a
// give-way names its first unread fact; else the first pull request that waits
// gives the title, naming the layer below it in its stack where it waits for that layer, and itself
// and the cap where it waits for the queue cap; else a pass names a pull request, preferring a top
// one. No wait's title names anything that moves as the queue does, so while a head's conclusion
// and title stay the same, a change to any figure of its wait (CapWait) patches only the summary
// and creates no run that wakes a merger. A change of the pull requests at the head can change
// both its places needed and its title; a new title with the same conclusion patches a confirmed
// run too (planPosts), so it creates no run either.
func headTitle(verdicts []PullRequestVerdict, defaultBranch string, tops []int) string {
	var holders []int
	for _, v := range verdicts {
		for _, h := range slices.Concat(v.Holders, v.confirmed) {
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
		if len(v.Unread) == 0 {
			continue
		}
		switch v.Kind {
		case NotJudged:
			fact := waitFact(v)
			lead := fmt.Sprintf("%s#%d waits for %s", notJudgedPrefix, v.Number, holderWords(verdicts, v, fact))
			return fitTitle(lead, factAbout(fact, v.Number))
		case GivesWay:
			return fitTitle(gaveWayPrefix, v.Unread[0])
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
			if title := fmt.Sprintf("#%d conflicts with %s: GitHub holds it until %s is merged in", n, defaultBranch, defaultBranch); len(title) <= maxTitleBytes {
				return title
			}
			return fmt.Sprintf("#%d conflicts with its base branch: GitHub holds it until that branch is merged in", n)
		}
		return fmt.Sprintf("No ready pull request of higher delivery rank conflicts with #%d", n)
	}
	return ""
}

func waitFact(v PullRequestVerdict) string {
	if k := slices.IndexFunc(v.Unread, func(f string) bool { return v.pulls[f] == v.Number }); k >= 0 {
		return v.Unread[k]
	}
	return v.Unread[0]
}

func holderWords(verdicts []PullRequestVerdict, v PullRequestVerdict, fact string) string {
	if n, asked := v.Asked[fact]; asked {
		return fmt.Sprintf("whether #%d holds it; ", n)
	}
	for _, other := range verdicts {
		if n, asked := other.Asked[fact]; asked {
			return fmt.Sprintf("whether #%d holds #%d; ", n, other.Number)
		}
	}
	return ""
}

func pullAt(fact string, n int) int {
	ref := "#" + strconv.Itoa(n)
	if _, owner, owners := ownersPath(fact); owners {
		if owner == ref {
			return len(fact) - len(ref)
		}
		return -1
	}
	for from := 0; ; {
		k := strings.Index(fact[from:], " "+ref)
		if k < 0 {
			return -1
		}
		at := from + k + len(" ")
		end := at + len(ref)
		if rest := fact[end:]; rest == "" || strings.IndexByte(" ,)", rest[0]) >= 0 || rest == "'s" || strings.HasPrefix(rest, "'s ") {
			return at
		}
		from = end
	}
}

func factAbout(fact string, n int) string {
	if fact == notReadYet {
		return "a complete read of GitHub"
	}
	k := pullAt(fact, n)
	if k < 0 {
		return fact
	}
	before, rest := fact[:k], fact[k+len("#")+len(strconv.Itoa(n)):]
	head, of := strings.CutSuffix(before, " of ")
	if after, possessive := strings.CutPrefix(rest, "'s"); of && possessive {
		return before + "its" + after
	}
	the := strings.LastIndex(" "+head, " the ")
	if !of || the < 0 {
		return before + "it" + rest
	}
	return head[:the] + "its " + head[the+len("the "):] + rest
}

func fitTitle(lead, fact string) string {
	if path, ref, owners := ownersPath(fact); owners {
		head, tail := lead+ownersOf+`"`, ownersIn+ref
		if whole, fits := keepShown(path, maxTitleBytes-len(head)-len(`"`)-len(tail), quotedSegment, false); fits {
			return head + whole + `"` + tail
		}
		cut, _ := keepShown(path, maxTitleBytes-len(head)-len(`"…`)-len(tail), quotedSegment, true)
		return head + cut + `"…` + tail
	}
	if whole, fits := keepShown(fact, maxTitleBytes-len(lead), titleSegment, false); fits {
		return lead + whole
	}
	cut, _ := keepShown(fact, maxTitleBytes-len(lead)-len("…"), titleSegment, false)
	return strings.TrimRight(lead+cut, " ") + "…"
}

const (
	ownersOf = "the owners of "
	ownersIn = " in "
)

func ownersPath(fact string) (path, ref string, owners bool) {
	rest, owners := strings.CutPrefix(fact, ownersOf)
	at := strings.LastIndex(rest, ownersIn)
	if !owners || at < 0 {
		return "", "", false
	}
	return rest[:at], rest[at+len(ownersIn):], true
}

func keepShown(s string, budget int, show func(string) string, stopAtHash bool) (string, bool) {
	var kept strings.Builder
	for s != "" {
		_, size := utf8.DecodeRuneInString(s)
		shown := show(s[:size])
		if stopAtHash && s[0] == '#' || kept.Len()+len(shown) > budget {
			return kept.String(), false
		}
		kept.WriteString(shown)
		s = s[size:]
	}
	return kept.String(), true
}

func titleSegment(segment string) string {
	r, _ := utf8.DecodeRuneInString(segment)
	if strconv.IsPrint(r) {
		return string(r)
	}
	quoted := strconv.QuoteRune(r)
	return quoted[1 : len(quoted)-1]
}

func quotedSegment(segment string) string {
	quoted := strconv.Quote(segment)
	return quoted[1 : len(quoted)-1]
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
	title, _ = text.HeadBytes(title, maxTitleBytes)
	return title
}

// pullNames formats pull request numbers, mapping window places to numbers when prs is set.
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

// entriesText is n queue entries in words.
func entriesText(n int) string {
	if n == 1 {
		return "1 entry"
	}
	return fmt.Sprintf("%d entries", n)
}

// placesText is n queue places in words.
func placesText(n int) string {
	if n == 1 {
		return "1 place"
	}
	return fmt.Sprintf("%d places", n)
}

// aboveText is how many pull requests wait above one for the queue cap, as the subject and verb
// of a clause.
func aboveText(n int) string {
	switch n {
	case 0:
		return "no pull request waits"
	case 1:
		return "1 pull request waits"
	}
	return fmt.Sprintf("%d pull requests wait", n)
}

// capWaitText names the queue's length and cap, the places taken first and their pull requests,
// the places given to earlier heads in this pass, the places this head needs, and the waits above.
func capWaitText(w CapWait) string {
	takenBy := ""
	if len(w.Taken) > 0 {
		takenBy = " (by " + strings.Join(pullNames(w.Taken, nil), ", ") + ")"
	}
	return fmt.Sprintf("the queue holds %s and its cap is %d, with %s taken first%s and %s given to heads above it in this pass. Its head needs %s, and %s above it",
		entriesText(w.Length), w.Cap, placesText(len(w.Taken)), takenBy, placesText(w.Given), placesText(w.Needed), aboveText(w.Above))
}

// layerWaitText is what a pull request that waits for below, a layer below it in its stack, waits
// for, as its line and its admission say it after "waits for ": that layer, and that it cannot
// enter the merge queue before that layer. It names no queue length, cap or count above: the wait
// is not for the cap, and a line with no number that moves is never patched as the queue moves.
func layerWaitText(below int) string {
	return fmt.Sprintf("#%d, a layer below it, to enter first: that layer of its stack is neither in the merge queue nor freed, and it cannot enter the merge queue before that layer", below)
}

// summary is the lines of a head's pull requests, one each, within MaxSummaryBytes. Where every
// line fits, each pull request's information (PullRequestVerdict.Information) follows its line as
// far as room is left: in full, else in brief, else not at all, so information never pushes a line
// out. Otherwise it is the lines that fit whole, then how many were left out.
func summary(verdicts []PullRequestVerdict) string {
	return summaryWithin(verdicts, MaxSummaryBytes)
}

func summaryWithin(verdicts []PullRequestVerdict, limit int) string {
	room := limit - len(settlementNotice)
	for k, v := range verdicts {
		room -= len(v.Line) + min(k, 1)*len("\n\n")
	}
	var b strings.Builder
	b.WriteString(settlementNotice)
	if room >= 0 {
		for k, v := range verdicts {
			if k > 0 {
				b.WriteString("\n\n")
			}
			b.WriteString(v.Line)
			for _, information := range []string{v.information, v.informationBrief} {
				if information != "" && len(" ")+len(information) <= room {
					b.WriteString(" " + information)
					room -= len(" ") + len(information)
					break
				}
			}
		}
		return b.String()
	}
	for k, v := range verdicts {
		line := v.Line
		if k > 0 {
			line = "\n\n" + line
		}
		left := len(verdicts) - k
		note := fmt.Sprintf("\n\nThe lines of %d more pull requests at this head are left out: a summary holds %d bytes at most.", left, MaxSummaryBytes)
		if b.Len()+len(line) > limit-len(note) && k < len(verdicts)-1 || b.Len()+len(line) > limit {
			if b.Len() == len(settlementNotice) {
				head, _ := text.HeadBytes(v.Line, max(0, limit-b.Len()-len(note)))
				b.WriteString(head)
			}
			b.WriteString(note)
			break
		}
		b.WriteString(line)
	}
	return b.String()
}

// queueStaySummary is the summary of the run a head keeps while the queue place of each pull
// request of stays, queued at the head when the queue was last read, is not read again
// (PullRequest.QueueStay): why the run stays as it was published, then v's lines, the verdict as
// judged with those queue places unread, within MaxSummaryBytes.
func queueStaySummary(v HeadVerdict, stays []int) string {
	who := strings.Join(pullNames(stays, nil), " and ")
	head := fmt.Sprintf("The merge queue could not be read again, and its last read found %s queued at this commit, with no queue move recorded since. "+
		"This check keeps the result it was given at this commit until a read of the queue says whether %s is still queued. "+
		"Judged without that queue place:", who, who)
	body := v.Summary
	if len(v.PullRequests) > 0 && body == summary(v.PullRequests) {
		body = summaryWithin(v.PullRequests, MaxSummaryBytes-len(head)-len("\n\n"))
	}
	result, _ := text.HeadBytes(settlementNotice+head+"\n\n"+strings.TrimPrefix(body, settlementNotice), MaxSummaryBytes)
	return result
}

// rankText is a rank as a line prints it, private saying whether the repository is private: its
// issue at its board rank, and, where the issue inherits a higher rank from an unfinished issue
// that waits on it through blocked_by, that issue at its board rank, as in "ACME-3 at board rank V,
// inheriting the rank of ACME-1 at board rank A, which waits on it through blocked_by"; "no
// Dispatch issue"; or the fact not read. GitHub shows the run to every reader of the repository,
// so it names nothing of an issue of a private project, neither its key nor its board rank: "an
// issue of a private project, inheriting the rank of ACME-1 at board rank A, which waits on it
// through blocked_by" where the pull request's own issue is of one, and "ACME-3 at board rank V,
// inheriting a higher rank from an unfinished issue that waits on it through blocked_by" where the
// issue it inherits from is. On a public repository, whose run anyone may read, a pull request
// whose own issue is of a private project and one with no Dispatch issue both print
// noPublicIssue, true of both and the same bytes for both; the pass's log names the issue
// (admissionRank).
func rankText(r DeliveryRank, private bool) string {
	if readsAsNoPublicIssue(r, private) {
		return noPublicIssue
	}
	return rankWords(r, func(b deliveryrank.Base) (string, bool) { return "board rank " + b.Board, !b.Private })
}

// noPublicIssue is the rank text of a public repository's pull request that has no Dispatch issue
// a reader of the repository may see (rankText).
const noPublicIssue = "no public Dispatch issue"

// readsAsNoPublicIssue says whether rankText writes r as noPublicIssue: on a public repository, a
// rank read with no issue or with an own issue of a private project.
func readsAsNoPublicIssue(r DeliveryRank, private bool) bool {
	return !private && r.Known && (!r.HasIssue || r.Ranked.Own.Private)
}

// rankWords is rankText with each place written by place, which answers false for an issue whose
// place the text must not name, and the text then names nothing of that issue.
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

// effectiveRankText is pull request i's rank as a line prints it: its own (rankText), then each
// ready layer above it in its stack whose rank it also counts at, as in "ACME-3 at board rank V,
// at the rank of #2 above it".
func (w *window) effectiveRankText(i int, ranks []int) string {
	text := rankText(w.prs[i].Rank, w.s.Private)
	lenders := ranks[1:]
	if len(lenders) == 0 {
		return text
	}
	names := pullNames(lenders, w.prs)
	return text + ", at the rank of " + strings.Join(names, " and ") + " above it"
}

// admissionRank is pull request i's effective rank as the pass's log carries it: each rank it
// counts at (sources), its own first, each place with its board rank and its issue's creation
// time, so the log alone orders two of them. Only operators read the log, so it names every issue.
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

// basisText is a pull request's readiness as a line prints it: the basis it holds others on
// ("approved at <sha7>", "queued"), the fact its readiness could not read, or why it is not ready.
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

const lostMessages = "CI messages "

// LostMessagesCause is why the checks of a commit are unread after CI messages were lost: until is the
// end of the loss, open whether more can still be lost, and over whether Dispatch stopped asking GitHub
// about the commit. While more can be lost the text names no time: each further loss moves the end, and
// a time would write the check of every such commit again.
func LostMessagesCause(until time.Time, open, over bool) string {
	ended := lostMessages + "were lost until " + until.UTC().Format(time.RFC3339)
	switch {
	case over:
		return ended + ", and GitHub gave no complete answer about this commit in 24 hours. A new commit or a full backfill of CI ends this"
	case open:
		return lostMessages + "are being lost. Dispatch reads this commit again when that has ended. No push is needed"
	}
	return ended + ". Dispatch is reading this commit again from GitHub. No push is needed"
}

// unreadText is v's unread facts as its line names them, in order, each followed by the answer
// of the read that left it unread where one is recorded (PullRequestVerdict.Causes), on one line
// and cut at maxCauseRunes.
func unreadText(v PullRequestVerdict) string {
	named := make([]string, len(v.Unread))
	var lost []string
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
		if strings.HasPrefix(cause, lostMessages) {
			if slices.Contains(lost, cause) {
				continue
			}
			lost = append(lost, cause)
		}
		if head := text.HeadRunes(cause, maxCauseRunes); head != cause {
			cause = head + "…"
		}
		named[k] += " (" + cause + ")"
	}
	return strings.Join(named, "; ")
}

type lineNames struct {
	numbers []int
	copied  bool
}

func (n *lineNames) add(numbers ...int) { n.numbers = append(n.numbers, numbers...) }

func (n *lineNames) besides(own int) []int {
	if n.copied || slices.Contains(n.numbers, 0) {
		return nil
	}
	named := append([]int{}, n.numbers...)
	slices.Sort(named)
	return slices.DeleteFunc(slices.Compact(named), func(number int) bool { return number == own })
}

// line is pull request i's line of its head's summary, for its verdict v; tops are the numbers of
// the head's top ready pull requests, at whose rank the head is judged.
func (w *window) line(i int, v PullRequestVerdict, tops []int, names *lineNames) string {
	p := w.prs[i]
	name := fmt.Sprintf("#%d (%s; %s)", p.Number, w.effectiveRankText(i, w.sources[i].judged), basisText(w.readiness[i]))
	names.copied = !p.Rank.Known || w.readiness[i].Copied
	for _, lender := range w.sources[i].judged[1:] {
		names.add(w.prs[lender].Number)
	}
	if v.Kind == Queued {
		return name + " is in the merge queue and lands."
	}
	notes := ""
	if len(tops) > 0 && !slices.Contains(tops, p.Number) {
		others := pullNames(tops, nil)
		names.add(tops...)
		notes = fmt.Sprintf(" It shares its head with %s, so the head is judged at that rank.", strings.Join(others, " and "))
	}
	// Naming no issue here keeps the check from disclosing a foreign issue that did not supply a rank.
	// A line whose rank reads noPublicIssue gets the advice too, so on a public repository a pull
	// request whose own issue is of a private project reads the same, byte for byte, as one with no
	// issue, and the check does not tell a reader which of the two it is.
	if p.Rank.Known && !p.Rank.HasIssue || readsAsNoPublicIssue(p.Rank, w.s.Private) {
		notes += fmt.Sprintf(" If the issue belongs to a repository other than %s, add #%d's URL as an external link on the Dispatch issue. "+
			"Use `dispatch issue-update --issue KEY --external-link URL`.", w.s.Repo, p.Number)
	}
	switch v.Kind {
	case ConflictsWithBase:
		names.copied = true
		return fmt.Sprintf("%s conflicts with %s: GitHub holds it until %s is merged into it, and the window judges it then.%s", name, w.s.DefaultBranch, w.s.DefaultBranch, notes)
	case Held:
		names.copied = true
		return name + ": " + w.heldSentences(p, v.Holders) + notes
	case NotJudged:
		names.copied = true
		if len(v.confirmed) > 0 {
			return fmt.Sprintf("%s: %s%s Not read yet: %s.%s", name, w.heldSentences(p, v.confirmed), alsoAskedText(v), unreadText(v), notes)
		}
		return fmt.Sprintf("%s is not judged%s. Not read: %s.%s", name, askedText(v), unreadText(v), notes)
	case GivesWay:
		names.copied = true
		return fmt.Sprintf("%s: the window could not judge it. Not read: %s.%s", name, unreadText(v), notes)
	case WaitsForCap:
		names.add(v.Wait.Taken...)
		names.add(v.Wait.counted...)
		return fmt.Sprintf("%s waits for the queue cap: %s.%s", name, capWaitText(v.Wait), notes)
	case WaitsForLayer:
		names.add(v.LowerLayer)
		return fmt.Sprintf("%s waits for %s.%s", name, layerWaitText(v.LowerLayer), notes)
	}
	return name + ": no ready pull request of higher delivery rank conflicts with it." + notes
}

func askedNumbers(v PullRequestVerdict) []int {
	var numbers []int
	for _, fact := range v.Unread {
		if n, asked := v.Asked[fact]; asked && !slices.Contains(numbers, n) {
			numbers = append(numbers, n)
		}
	}
	slices.Sort(numbers)
	return numbers
}

func askedText(v PullRequestVerdict) string {
	numbers := askedNumbers(v)
	if len(numbers) == 0 {
		return ""
	}
	return ": the window cannot tell whether " + strings.Join(pullNames(numbers, nil), " or ") + " holds it"
}

func alsoAskedText(v PullRequestVerdict) string {
	numbers := slices.DeleteFunc(askedNumbers(v), func(n int) bool {
		return slices.ContainsFunc(v.confirmed, func(h Holder) bool { return h.Number == n })
	})
	if len(numbers) == 0 {
		return ""
	}
	return " The window cannot tell whether " + strings.Join(pullNames(numbers, nil), " or ") + " holds it too."
}

func (w *window) heldSentences(p PullRequest, holders []Holder) string {
	sentences := make([]string, len(holders))
	for k, h := range holders {
		sentences[k] = w.heldSentence(p, h)
	}
	return strings.Join(sentences, " ")
}

// heldSentence is the sentences of one holder h in a held line of p.
func (w *window) heldSentence(p PullRequest, h Holder) string {
	q := w.byNumber(h.Number)
	basis := basisText(w.readiness[q])
	if w.inFlight(q) {
		basis = "in a group the merge bot tests or merges"
	}
	holder := w.otherName(q, basis)
	sentence := fmt.Sprintf("%s. #%d merges first: wait for it to merge, then merge %s into this branch and resolve the conflict there.",
		w.conflictClause(p, h.Layer, filesText(h.Files, max(h.FileCount, len(h.Files))), holder, w.headOfNumber(h.Layer) == p.Head), h.Number, w.s.DefaultBranch)
	if w.runningHolder(q) {
		sentence += " " + w.runningSentence(q)
	}
	return sentence
}

const (
	informationNamed = 5
	informationFiles = 3
)

func (w *window) informationSentences(p PullRequest, infos []InformationConflict) string {
	named := infos[:min(len(infos), informationNamed)]
	sentences := make([]string, len(named), len(named)+1)
	for k, c := range named {
		q := w.byNumber(c.Number)
		basis := basisText(w.readiness[q])
		if w.readiness[q].Ready && !w.botTakes(q) {
			basis = "the merge bot does not take it at its head"
		}
		other := w.otherName(q, basis)
		files := filesText(c.Files[:min(len(c.Files), informationFiles)], max(c.FileCount, len(c.Files)))
		sentences[k] = fmt.Sprintf("As information only: %s. #%d does not hold #%d.",
			w.conflictClause(p, c.Layer, files, other, c.Layer == p.Number), c.Number, p.Number)
	}
	if more := len(infos) - len(named); more == 1 {
		sentences = append(sentences, fmt.Sprintf("As information only: its run would add 1 more conflict to a pull request of higher rank that does not hold #%d.", p.Number))
	} else if more > 1 {
		sentences = append(sentences, fmt.Sprintf("As information only: its run would add %d more conflicts to pull requests of higher rank that do not hold #%d.", more, p.Number))
	}
	return strings.Join(sentences, " ")
}

func informationBrief(number int, infos []InformationConflict) string {
	var others []int
	for _, c := range infos {
		if !slices.Contains(others, c.Number) {
			others = append(others, c.Number)
		}
	}
	named := others[:min(len(others), informationNamed)]
	names := strings.Join(pullNames(named, nil), ", ")
	if more := len(others) - len(named); more > 0 {
		names += fmt.Sprintf(" and %d more", more)
	}
	return fmt.Sprintf("As information only: its run would add conflicts to %s, of higher rank, which do not hold #%d. This summary has no room for their files.", names, number)
}

func (w *window) otherName(q int, basis string) string {
	return fmt.Sprintf("#%d (%s; %s)", w.prs[q].Number, w.effectiveRankText(q, w.sources[q].holds), basis)
}

func filesText(files []string, count int) string {
	switch {
	case len(files) == 0 && count == 1:
		return "1 file that git does not name here"
	case len(files) == 0 && count > 1:
		return fmt.Sprintf("%d files that git does not name here", count)
	case len(files) == 0:
		return "files git does not name"
	}
	var paths strings.Builder
	for k, path := range files {
		if k > 0 {
			paths.WriteString(", ")
		}
		paths.WriteString(pathCode(path))
	}
	if more := count - len(files); more == 1 {
		paths.WriteString(" and 1 more file")
	} else if more > 1 {
		fmt.Fprintf(&paths, " and %d more files", more)
	}
	return paths.String()
}

func (w *window) conflictClause(p PullRequest, layer int, files, other string, own bool) string {
	if !own {
		return fmt.Sprintf("its merge lands #%d, whose change would add a conflict to %s in %s", layer, other, files)
	}
	return fmt.Sprintf("#%d would add a conflict to %s in %s", p.Number, other, files)
}

func (w *window) runningSentence(q int) string {
	n := w.prs[q].Number
	var shown []string
	show := func(check RunningCheck) {
		if check.Evidence == "" {
			shown = append(shown, check.Name+" shows it")
		} else {
			shown = append(shown, fmt.Sprintf("%s has no run yet, and %s shows it", check.Name, check.Evidence))
		}
	}
	for _, check := range w.running[q].checks {
		show(check)
	}
	if w.s.Bot != nil {
		take, _ := w.botTake(q)
		if take.OwnCI.Name != "" {
			show(take.OwnCI)
		}
		hidden := readsAsNoPublicIssue(w.prs[q].Rank, w.s.Private)
		for _, check := range take.Checks {
			if hidden {
				shown = append(shown, check+" shows it")
				continue
			}
			shown = append(shown, fmt.Sprintf("%s shows it, and a before_merge result of its issue waits for it", check))
		}
		switch {
		case len(shown) > 0 || !take.Running:
		case hidden:
			shown = append(shown, "a check it needs shows it")
		default:
			shown = append(shown, "a before_merge result of its issue waits for it")
		}
	}
	return fmt.Sprintf("#%d's CI still runs at its head: %s. #%d holds as a running holder until its limit ends at %s, and the first window pass after then ends that hold.",
		n, strings.Join(shown, "; "), n, w.running[q].ends.UTC().Format(time.RFC3339))
}

// pathCode makes author-controlled paths inert Markdown. A delimiter longer than any run of
// backticks preserves the literal path; whitespace cannot escape onto another summary line.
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
// every required check, and queued work lands, so it passes with no read of anything.
func mergeGroupVerdict(head string) HeadVerdict {
	return HeadVerdict{
		Head: head, Conclusion: "success", Title: mergeGroupTitle,
		Summary:      settlementNotice + "This commit is a merge group of the merge queue: the pull requests queued in it land.",
		PullRequests: []PullRequestVerdict{{Kind: MergeGroup}},
	}
}
