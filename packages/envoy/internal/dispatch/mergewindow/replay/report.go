package replay

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// Report is what one replay found, as its command prints it: the record's answer sets (naming
// each folded set's build commit, conflict method, shard and base count), how many posts the
// replay made and how many matched no structured verdict, the verdict lines of the matched posts
// by kind, the judge's Judgement, how many distinct questions the record held no answer for and
// how many times they were asked, every request a client tried to send to a host but the fakes
// and every request the fake GitHub did not know, each unread fact of the record with the number
// of posts that named it, and the merges R4 lists.
type Report struct {
	Repo                string
	From, To            time.Time
	AnswerSets          []AnswerSet
	Posts               int
	Unmatched           int
	Verdicts            map[mergewindow.VerdictKind]int
	Judgement           Judgement
	Unanswered          int
	UnansweredQuestions []string
	Foreign             []Request
	Unexpected          []Request
	Unread              []UnreadNamed
	Merges              []BrokenMerge
}

// UnreadNamed is one Unread of the record and the number of posts that named its fact: a line of
// the post's structured verdict names it as unread, or, for a post with none, its title or
// summary names it whole (namesFact).
type UnreadNamed struct {
	Unread
	Posts int
}

// NewReport is the report of res, a replay of rec, with the judge's judgement and R4's merges.
func NewReport(rec *Record, res *Result, judgement Judgement, merges []BrokenMerge) Report {
	var answerSets []AnswerSet
	if len(rec.AnswerSets) > 0 {
		answerSets = make([]AnswerSet, len(rec.AnswerSets))
		for i, s := range rec.AnswerSets {
			s.Bases = slices.Clone(s.Bases)
			answerSets[i] = s
		}
	}
	r := Report{Repo: rec.Repo, From: rec.From, To: rec.To, AnswerSets: answerSets, Posts: len(res.Posts), Unmatched: len(res.Unmatched),
		Verdicts: map[mergewindow.VerdictKind]int{}, Judgement: judgement, Unanswered: res.Unanswered,
		UnansweredQuestions: res.UnansweredQuestions, Foreign: res.Foreign, Unexpected: res.Unexpected, Merges: merges}
	unreadCounts := map[string]int{}
	var unmatched []*Post
	seen := map[string]bool{}
	for i := range res.Posts {
		post := &res.Posts[i]
		if post.Verdict == nil {
			unmatched = append(unmatched, post)
			continue
		}
		clear(seen)
		for _, line := range post.Verdict.PullRequests {
			r.Verdicts[line.Kind]++
			for _, fact := range line.Unread {
				if !seen[fact] {
					seen[fact] = true
					unreadCounts[fact]++
				}
			}
		}
	}
	for _, u := range rec.Unread {
		fact := factOf(u)
		named := unreadCounts[fact]
		for _, post := range unmatched {
			if namesFact(post.Title, fact) || namesFact(post.Summary, fact) {
				named++
			}
		}
		r.Unread = append(r.Unread, UnreadNamed{Unread: u, Posts: named})
	}
	return r
}

// namesFact is whether text names fact whole: at an occurrence of fact that no letter, digit or
// "_" runs on into, before it or after it, where fact itself begins or ends with one. So "the
// state of #12" does not name "the state of #1".
func namesFact(text, fact string) bool {
	first, _ := utf8.DecodeRuneInString(fact)
	last, _ := utf8.DecodeLastRuneInString(fact)
	for from := 0; ; {
		k := strings.Index(text[from:], fact)
		if k < 0 {
			return false
		}
		start, end := from+k, from+k+len(fact)
		before, _ := utf8.DecodeLastRuneInString(text[:start])
		after, _ := utf8.DecodeRuneInString(text[end:])
		if !(wordRune(first) && wordRune(before) || wordRune(last) && wordRune(after)) {
			return true
		}
		from = start + 1
	}
}

// wordRune is whether c is a letter, a digit or "_".
func wordRune(c rune) bool { return c == '_' || unicode.IsLetter(c) || unicode.IsDigit(c) }

// Unchecked is the number of unchecked items: the judge's checks the record could not decide,
// and the pairs of the merge list whose place on it the record could not decide.
func (r Report) Unchecked() int {
	n := len(r.Judgement.Unchecked)
	for _, m := range r.Merges {
		if m.Unchecked != "" {
			n++
		}
	}
	return n
}

// UncheckedNamingNoUnread is the number of unchecked items that name no unread fact of the
// record: no Unread of the record explains why they are open.
func (r Report) UncheckedNamingNoUnread() int {
	n := 0
	for _, u := range r.Judgement.Unchecked {
		if u.Unread == nil {
			n++
		}
	}
	for _, m := range r.Merges {
		if m.Unchecked != "" && m.Unread == nil {
			n++
		}
	}
	return n
}

// UncheckedOnNewSuccess is the number of the judge's unchecked items whose verdict posts a new
// success, whatever fact they name.
func (r Report) UncheckedOnNewSuccess() int {
	n := 0
	for _, u := range r.Judgement.Unchecked {
		if u.NewSuccess {
			n++
		}
	}
	return n
}

// Reasons is why r is not Ok, one reason for each kind of failure it holds, in words; none where
// it is Ok. An unchecked item that names an unread fact of the record is no reason (R3): one that
// names none is, and so is one whose verdict posts a new success, whatever fact it names.
func (r Report) Reasons() []string {
	var reasons []string
	if len(r.Judgement.Breaks) > 0 {
		reasons = append(reasons, fmt.Sprintf("%d rule breaks", len(r.Judgement.Breaks)))
	}
	if n := r.UncheckedNamingNoUnread(); n > 0 {
		reasons = append(reasons, fmt.Sprintf("%d unchecked items that name no unread fact of the record", n))
	}
	if n := r.UncheckedOnNewSuccess(); n > 0 {
		reasons = append(reasons, fmt.Sprintf("%d unchecked items whose verdict posts a new success", n))
	}
	if r.Unanswered > 0 {
		reasons = append(reasons, fmt.Sprintf("%d unanswered questions", r.Unanswered))
	}
	if len(r.Foreign) > 0 {
		reasons = append(reasons, fmt.Sprintf("%d requests to hosts outside the fakes", len(r.Foreign)))
	}
	if len(r.Unexpected) > 0 {
		reasons = append(reasons, fmt.Sprintf("%d unexpected requests to fake GitHub", len(r.Unexpected)))
	}
	return reasons
}

// Ok is whether the replay proved the window on its record: no verdict broke a rule, every
// unchecked item names an unread fact of the record and none is on a verdict that posts a new
// success, the record answered every question, and no client asked a host but the fakes or asked
// the fake GitHub what it does not know; that is, Reasons holds none.
func (r Report) Ok() bool { return len(r.Reasons()) == 0 }

// ExitCode is the exit status of the command that printed r: 0 where r is Ok, else 1. So the
// replay exits non-zero where a verdict breaks a rule or an unchecked item names no unread fact
// of the record (R3), and on each other reason Reasons gives.
func ExitCode(r Report) int {
	if r.Ok() {
		return 0
	}
	return 1
}

// verdictKinds is every kind of verdict line, in the order a report counts them.
var verdictKinds = []mergewindow.VerdictKind{mergewindow.Free, mergewindow.Queued, mergewindow.ConflictsWithBase,
	mergewindow.MergeGroup, mergewindow.Held, mergewindow.NotJudged}

// kindName is a verdict kind in words.
func kindName(k mergewindow.VerdictKind) string {
	switch k {
	case mergewindow.Free:
		return "Free"
	case mergewindow.Queued:
		return "Queued"
	case mergewindow.ConflictsWithBase:
		return "Conflicts with the base"
	case mergewindow.MergeGroup:
		return "Merge group"
	case mergewindow.Held:
		return "Held"
	case mergewindow.NotJudged:
		return "Not judged"
	}
	return fmt.Sprintf("kind %d", int(k))
}

// String is the report as the command prints it.
func (r Report) String() string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	result := "OK"
	if !r.Ok() {
		result = "NOT OK"
	}
	line("Merge window replay of %s, from %s to %s: %s", r.Repo, stamp(r.From), stamp(r.To), result)
	for _, s := range r.AnswerSets {
		shard := s.Shard
		if shard == "" {
			shard = "all"
		}
		line("answers: %s method %d shard %s at %d bases", s.Commit, s.Method, shard, len(s.Bases))
	}
	line("Posts: %d, of which %d matched no structured verdict", r.Posts, r.Unmatched)
	counts := make([]string, len(verdictKinds))
	for i, k := range verdictKinds {
		counts[i] = fmt.Sprintf("%s %d", kindName(k), r.Verdicts[k])
	}
	line("Verdict lines by kind: %s", strings.Join(counts, ", "))
	line("Rule checks the record decided: %d; breaks: %d; unchecked items: %d, of which %d name no unread fact of the record and %d are on a verdict that posts a new success",
		r.Judgement.Checked, len(r.Judgement.Breaks), r.Unchecked(), r.UncheckedNamingNoUnread(), r.UncheckedOnNewSuccess())
	line("Questions the record held no answer for: %d distinct, asked %d times", len(r.UnansweredQuestions), r.Unanswered)
	line("Requests to a host but the fakes: %d; requests the fake GitHub did not know: %d", len(r.Foreign), len(r.Unexpected))

	line("\nBreaks (%d):", len(r.Judgement.Breaks))
	for _, br := range r.Judgement.Breaks {
		line("- (%s) %s, at %s on %s, #%d: %s %q", br.Rule, br.Rule.Text(), stamp(br.At), short(br.Head), br.Pull, br.Conclusion, br.Title)
		for _, fact := range br.Facts {
			line("    %s", fact)
		}
	}
	line("\nUnchecked (%d, of which %d name no unread fact of the record):", r.Unchecked(), r.UncheckedNamingNoUnread())
	for _, u := range r.Judgement.Unchecked {
		rule := "every rule"
		if u.Rule != "" {
			rule = fmt.Sprintf("(%s) %s", u.Rule, u.Rule.Text())
		}
		conclusion := u.Conclusion
		if u.NewSuccess {
			conclusion = "new success"
		}
		line("- %s, at %s on %s, #%d, its post a %s: %s", rule, stamp(u.At), short(u.Head), u.Pull, conclusion, u.Reason)
		line("    %s", unreadText(u.Unread))
	}
	for _, m := range r.Merges {
		if m.Unchecked != "" {
			line("- R4, the merge of #%d at %s against #%d: %s", m.Merged, stamp(m.At), m.Broken, m.Unchecked)
			line("    %s", unreadText(m.Unread))
		}
	}
	if len(r.UnansweredQuestions) > 0 {
		line("\nUnanswered questions (%d distinct):", len(r.UnansweredQuestions))
		for _, q := range r.UnansweredQuestions {
			line("- %s", q)
		}
	}
	line("\nUnread facts of the record (%d):", len(r.Unread))
	for _, u := range r.Unread {
		line("- %s (%s, from %s to %s): posts that name it: %d", factOf(u.Unread), u.Kind, stamp(u.From), stamp(u.To), u.Posts)
	}
	line("\nMerges that turned ready work of higher rank into a conflict (R4) (%d):", len(r.Merges))
	for _, m := range r.Merges {
		entry := fmt.Sprintf("entered the merge queue at %s", stamp(m.Entered))
		if !m.Queued {
			entry = "merged with no stay in the merge queue"
		}
		undecided := ""
		if m.Unchecked != "" {
			undecided = " (unchecked: " + m.Unchecked + ")"
		}
		baseFrom := " (base from " + m.BaseFrom + ")"
		line("- #%d (%s) merged at %s onto %s%s and %s; it adds a conflict in %s to #%d at %s (%s), ready from %s; the window's verdict on #%d then: %s%s",
			m.Merged, m.MergedRank, stamp(m.At), short(m.Base), baseFrom, entry, strings.Join(m.Files, ", "), m.Broken, short(m.BrokenHead), m.BrokenRank,
			stamp(m.ReadySince), m.Merged, m.VerdictText(r.From), undecided)
	}
	return b.String()
}

// unreadText is the unread fact of the record an unchecked item names, in words: its fact, kind
// and span; or that it names none.
func unreadText(u *Unread) string {
	if u == nil {
		return "names no unread fact of the record"
	}
	return fmt.Sprintf("unread fact: %s (%s, from %s to %s)", factOf(*u), u.Kind, stamp(u.From), stamp(u.To))
}
