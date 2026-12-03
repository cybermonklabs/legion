package replay

import (
	"fmt"
	"slices"
	"strings"
	"time"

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
// summary holds it.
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
	for _, post := range res.Posts {
		if post.Verdict == nil {
			continue
		}
		for _, line := range post.Verdict.PullRequests {
			r.Verdicts[line.Kind]++
		}
	}
	for _, u := range rec.Unread {
		fact, named := factOf(u), 0
		for _, post := range res.Posts {
			if names(post, fact) {
				named++
			}
		}
		r.Unread = append(r.Unread, UnreadNamed{Unread: u, Posts: named})
	}
	return r
}

// names is whether post names fact as unread.
func names(post Post, fact string) bool {
	if post.Verdict == nil {
		return strings.Contains(post.Title, fact) || strings.Contains(post.Summary, fact)
	}
	return slices.ContainsFunc(post.Verdict.PullRequests, func(line mergewindow.PullRequestVerdict) bool {
		return slices.Contains(line.Unread, fact)
	})
}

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

// Ok is whether the replay proved the window on its record: no verdict broke a rule, every check
// was decided, the record answered every question, and no client asked a host but the fakes or
// asked the fake GitHub what it does not know.
func (r Report) Ok() bool {
	return len(r.Judgement.Breaks) == 0 && r.Unchecked() == 0 && r.Unanswered == 0 && len(r.Foreign) == 0 && len(r.Unexpected) == 0
}

// ExitCode is the exit status of the command that printed r: 0 where r is Ok, else 1.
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
	line("Rule checks the record decided: %d; breaks: %d; unchecked items: %d", r.Judgement.Checked, len(r.Judgement.Breaks), r.Unchecked())
	line("Questions the record held no answer for: %d distinct, asked %d times", len(r.UnansweredQuestions), r.Unanswered)
	line("Requests to a host but the fakes: %d; requests the fake GitHub did not know: %d", len(r.Foreign), len(r.Unexpected))

	line("\nBreaks (%d):", len(r.Judgement.Breaks))
	for _, br := range r.Judgement.Breaks {
		line("- (%s) %s, at %s on %s, #%d: %s %q", br.Rule, br.Rule.Text(), stamp(br.At), short(br.Head), br.Pull, br.Conclusion, br.Title)
		for _, fact := range br.Facts {
			line("    %s", fact)
		}
	}
	line("\nUnchecked (%d):", r.Unchecked())
	for _, u := range r.Judgement.Unchecked {
		rule := "every rule"
		if u.Rule != "" {
			rule = "(" + string(u.Rule) + ")"
		}
		line("- %s at %s on %s, #%d: %s", rule, stamp(u.At), short(u.Head), u.Pull, u.Reason)
	}
	for _, m := range r.Merges {
		if m.Unchecked != "" {
			line("- R4, the merge of #%d at %s against #%d: %s", m.Merged, stamp(m.At), m.Broken, m.Unchecked)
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
		baseFrom := ""
		if m.BaseFrom != "" {
			baseFrom = " (base from " + m.BaseFrom + ")"
		}
		line("- #%d (%s) merged at %s onto %s%s and %s; it adds a conflict in %s to #%d at %s (%s), ready from %s; the window's verdict on #%d then: %s%s",
			m.Merged, m.MergedRank, stamp(m.At), short(m.Base), baseFrom, entry, strings.Join(m.Files, ", "), m.Broken, short(m.BrokenHead), m.BrokenRank,
			stamp(m.ReadySince), m.Merged, m.VerdictText(), undecided)
	}
	return b.String()
}
