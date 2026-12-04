package replay

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// The two rules by which R4 picks the default branch's head before a merge (BrokenMerge.BaseFrom).
const (
	BaseFromMergeCommit       = "merge commit"
	BaseFromDefaultBranchPush = "default branch push"
)

// BrokenMerge is one merge R4 of dispatch://INFRA-7584/spec lists: pull request Merged moved the
// default branch from Base at At (BaseFrom says how R4 found that moment: BaseFromMergeCommit
// where the default branch moved to Merged's merge commit by mergeCommitSlack after the merged
// event, or BaseFromDefaultBranchPush where it did not, as for an earlier member of a merge group
// or a merge commit pushed later than that, and R4 took the newest default-branch push at or
// before the merged event, or the merged event itself where the record holds no push by then),
// and its head MergedHead adds a conflict to the head BrokenHead of the ready pull request Broken,
// which ranked above it (MergedRank, BrokenRank) and was ready from ReadySince through the merge,
// at or before Merged's last entry to the merge queue (Entered; At itself where Queued is false,
// for a merge with no queue stay). Files are the files the record's answer names. Post is the
// place in Result.Posts of the newest post with a structured verdict at MergedHead before that
// entry, the window's verdict when it entered, and Verdict Merged's line of it; -1 and nil where
// none was posted. Unchecked says what the record lacks where it cannot decide whether the pair
// belongs on the list ("" where it decides it does), and Unread the Unread of the record it stems
// from: the one that holds unread the readiness or the rank of a pull request of the pair at a
// moment R4 reads (Record.Unread's own entry), nil where Unchecked is "" or no Unread of the
// record explains it, as for an answer the record lacks. A pair whose Unchecked names no Unread
// fails the replay (Report.Reasons).
type BrokenMerge struct {
	Merged, Broken         int
	At                     time.Time
	Base                   string
	BaseFrom               string
	MergedHead, BrokenHead string
	Entered                time.Time
	Queued                 bool
	ReadySince             time.Time
	MergedRank, BrokenRank string
	Files                  []string
	Post                   int
	Verdict                *mergewindow.PullRequestVerdict
	Unchecked              string
	Unread                 *Unread
}

// VerdictText is the window's verdict on Merged when it entered, in words: Held with its holders,
// Not judged with its unread facts, another kind by its name (kindName), or no verdict posted.
// Where none was posted and Merged's queue entry came before from, the record's From, the window's
// facts at that entry are not in the record, so it is Not judged naming that fact (R4).
func (b BrokenMerge) VerdictText(from time.Time) string {
	v := b.Verdict
	if v == nil {
		if b.Queued && b.Entered.Before(from) {
			return fmt.Sprintf("Not judged: the entry at %s came before the record's start at %s", stamp(b.Entered), stamp(from))
		}
		return "no verdict posted"
	}
	switch v.Kind {
	case mergewindow.Held:
		holders := make([]string, len(v.Holders))
		for i, h := range v.Holders {
			holders[i] = fmt.Sprintf("#%d", h.Number)
		}
		return "Held by " + strings.Join(holders, ", ")
	case mergewindow.NotJudged:
		return "Not judged: " + strings.Join(v.Unread, "; ")
	}
	return kindName(v.Kind)
}

// Merges lists each merge of rec's window [From, To) that turned a ready pull request's clean
// head into a conflict, where the merged pull request had lower delivery rank and entered the
// queue after the broken one became ready (R4), with the verdict res posted on the merged pull
// request at that entry. For a pull request m merged into the default branch, the merge's moment
// tm is when the default branch moved to carry it: the earliest Main entry whose SHA is m's merge
// commit at or before m's merged event plus 10 minutes (GitHub marks merged after pushing), or,
// where Main holds no such entry (a merge group whose head is a later commit, or a merge commit
// pushed later than that), the newest default-branch push at or before m's merged event, or the
// merged event itself where the record holds no push by then. The facts are those just before tm,
// when the default branch's head was B: each other pull request r based on the default branch,
// open and ready then, whose delivery rank is above m's, ready from a time at or before m's last
// queue entry before tm through tm, and to whose head the record answers that landing m's head on
// B adds a conflict. A pair whose facts the record leaves open, and none decided against it, is
// listed with Unchecked set, naming the Unread of the record it stems from where one does.
func Merges(rec *Record, res *Result) []BrokenMerge { return merges(rec, res, nil) }

// merges is Merges, telling needed, where set (Collect), each conflict question and forward-merge
// pair it looks up at a base the record holds no answer for.
func merges(rec *Record, res *Result, needed *neededBuilder) []BrokenMerge {
	var list []BrokenMerge
	for i := range rec.Pulls {
		p := &rec.Pulls[i]
		for _, state := range p.States {
			if state.State == "merged" && !state.At.Before(rec.From) && state.At.Before(rec.To) {
				list = append(list, brokenBy(rec, res, p, state.At, needed)...)
			}
		}
	}
	slices.SortStableFunc(list, func(a, b BrokenMerge) int {
		return cmp.Or(a.At.Compare(b.At), cmp.Compare(a.Merged, b.Merged), cmp.Compare(a.Broken, b.Broken))
	})
	return list
}

// mergeCommitSlack is how long after a pull request's merged event a matching Main entry for its
// merge commit still counts as the push that carried it.
const mergeCommitSlack = 10 * time.Minute

// mergeMoment is when the default branch moved to carry p's merge at mergedAt, and which rule
// gave the base (BaseFromMergeCommit or BaseFromDefaultBranchPush). Where Main holds p.MergeCommit
// at or before mergedAt plus mergeCommitSlack, that earliest entry's time is used (capped at
// mergedAt so p is still open just before it); else the newest default-branch push at or before
// mergedAt (or mergedAt itself where the record holds no push by then).
func mergeMoment(rec *Record, p *Pull, mergedAt time.Time) (time.Time, string) {
	if p.MergeCommit != "" {
		limit := mergedAt.Add(mergeCommitSlack)
		for _, m := range rec.Main {
			if m.At.After(limit) {
				break
			}
			if m.SHA != p.MergeCommit {
				continue
			}
			return earliest(mergedAt, m.At), BaseFromMergeCommit
		}
	}
	if len(rec.Main) > 1 {
		if m, ok := last(rec.Main[1:], func(m MainAt) time.Time { return m.At }, mergedAt); ok {
			return m.At, BaseFromDefaultBranchPush
		}
	}
	return mergedAt, BaseFromDefaultBranchPush
}

// brokenBy is every pair R4 lists for the merge of p whose merged event is at mergedAt, its
// lookups told to needed.
func brokenBy(rec *Record, res *Result, p *Pull, mergedAt time.Time, needed *neededBuilder) []BrokenMerge {
	at, baseFrom := mergeMoment(rec, p, mergedAt)
	before := at.Add(-time.Nanosecond)
	m := newMoment(rec, before, needed)
	merged := m.pull(p.Number)
	if merged == nil || !merged.open || merged.s.Base != rec.DefaultBranch {
		return nil
	}
	entered, queued := at, false
	for _, stay := range p.Queue {
		if stay.Entered.Before(at) {
			entered, queued = stay.Entered, true
		}
	}
	post, verdict := verdictBefore(res, merged.s.Head, p.Number, entered)
	var list []BrokenMerge
	for _, r := range m.open() {
		if r.n == merged.n || r.s.Base != rec.DefaultBranch {
			continue
		}
		var c cond
		c.need(r.ready, r.readyUnread, "")
		above, rankUnread := aboveAny(r, []*pullFacts{merged})
		c.need(above, rankUnread, "")
		conflict, _, answerUnread := m.conflict(merged.s.Head, r.s.Head)
		c.need(conflict, answerUnread, "")
		if len(c.failed) > 0 {
			continue
		}
		since, sinceUnread := m.readySince(r.n, entered)
		c.need(!since.IsZero() && !since.After(entered), sinceUnread, "")
		if len(c.failed) > 0 {
			continue
		}
		var files []string
		if conflict {
			answer, _ := m.answerAt(conflicts.Question{Head: merged.s.Head, Protected: r.s.Head})
			files = answer.Files
		}
		why := joined(c.open)
		list = append(list, BrokenMerge{Merged: merged.n, Broken: r.n, At: at, Base: m.base, BaseFrom: baseFrom, MergedHead: merged.s.Head, BrokenHead: r.s.Head,
			Entered: entered, Queued: queued, ReadySince: since, MergedRank: rankText(merged.rank), BrokenRank: rankText(r.rank),
			Files: files, Post: post, Verdict: verdict, Unchecked: why.fact, Unread: why.unread})
	}
	return list
}

// readySince is the start of pull request n's last span of readiness up to m, walking back from m
// over the times its readiness can change; the zero time where it is not ready at m. Where the
// walk meets a readiness the record leaves unread while the span still starts after entered, it
// answers what the record lacks, with the Unread that holds it unread then where one does. Its
// moments' lookups are told to m.needed.
func (m *moment) readySince(n int, entered time.Time) (time.Time, lack) {
	var since time.Time
	for _, at := range readinessChanges(m.rec, n, m.at) {
		f := newMoment(m.rec, at, m.needed).pull(n)
		switch {
		case f == nil || !f.open || !f.ready && f.readyUnread.fact == "":
			return since, lack{}
		case f.readyUnread.fact != "":
			if !since.IsZero() && !since.After(entered) {
				return since, lack{}
			}
			return since, f.readyUnread.saying(fmt.Sprintf("whether #%d was ready at %s: %s", n, stamp(at), f.readyUnread.fact))
		}
		since = at
	}
	return since, lack{}
}

// readinessChanges is every time at or before before that pull request n's readiness can change
// at, latest first: its own facts' changes, the default branch's moves (which change the
// forward-merge answers) and the bounds of the record's unread spans.
func readinessChanges(rec *Record, n int, before time.Time) []time.Time {
	p, ok := rec.Pull(n)
	if !ok {
		return nil
	}
	times := []time.Time{p.Opened}
	for _, s := range p.States {
		times = append(times, s.At)
	}
	for _, h := range p.Heads {
		times = append(times, h.At)
	}
	for _, b := range p.Bases {
		times = append(times, b.At)
	}
	for _, d := range p.Drafts {
		times = append(times, d.At)
	}
	for _, v := range p.Reviews {
		times = append(times, v.SubmittedAt)
		if v.DismissedAt != nil {
			times = append(times, *v.DismissedAt)
		}
	}
	for _, c := range p.Checks {
		times = append(times, c.StartedAt)
		if c.CompletedAt != nil {
			times = append(times, *c.CompletedAt)
		}
	}
	for _, q := range p.Queue {
		times = append(times, q.Entered)
		if q.Left != nil {
			times = append(times, *q.Left)
		}
	}
	for _, main := range rec.Main {
		times = append(times, main.At)
	}
	for _, u := range rec.Unread {
		times = append(times, u.From, u.To)
	}
	times = slices.DeleteFunc(times, func(t time.Time) bool { return t.After(before) || t.Before(p.Opened) })
	slices.SortFunc(times, func(a, b time.Time) int { return b.Compare(a) })
	return slices.CompactFunc(times, time.Time.Equal)
}

// verdictBefore is the place of the newest post with a structured verdict at head before at, and
// pull request n's line of it; -1 and nil for none.
func verdictBefore(res *Result, head string, n int, at time.Time) (int, *mergewindow.PullRequestVerdict) {
	for k := len(res.Posts) - 1; k >= 0; k-- {
		post := &res.Posts[k]
		if post.Head != head || !post.At.Before(at) || post.Verdict == nil {
			continue
		}
		for i := range post.Verdict.PullRequests {
			if line := &post.Verdict.PullRequests[i]; line.Number == n {
				return k, line
			}
		}
		return k, nil
	}
	return -1, nil
}
