package mergewindow

import (
	"cmp"
	"context"
	"iter"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

type informState struct {
	mu                    sync.Mutex
	answers               map[conflicts.Question]informAnswer
	from, refreshFrom     informCursor
	misses, refreshMisses int
}

type informAnswer struct {
	base   string
	answer conflicts.Answer
}

func (e *Evaluator) informStateOf(repo string) *informState {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.informs == nil {
		e.informs = map[string]*informState{}
	}
	st := e.informs[repo]
	if st == nil {
		st = &informState{answers: map[conflicts.Question]informAnswer{}}
		e.informs[repo] = st
	}
	return st
}

func (st *informState) shown(base string) Answers {
	out := make(Answers, len(st.answers))
	for q, a := range st.answers {
		out[ConflictKey{Base: base, Below: q.Below, Head: q.Head, Protected: q.Protected}] = a.answer
	}
	return out
}

func (st *informState) keep(w *window) {
	heads := make(map[string]bool, len(w.prs))
	for _, p := range w.prs {
		heads[p.Head] = true
	}
	maps.DeleteFunc(st.answers, func(q conflicts.Question, _ informAnswer) bool {
		return !heads[q.Head] || !heads[q.Protected] || q.Below != "" && !heads[q.Below]
	})
}

func (e *Evaluator) inform(ctx context.Context, repo, token string, by time.Time, w *window, cost *passCost, refresh bool) (Answers, time.Time) {
	s := w.s
	if s.Unread != "" || s.BaseSHA == "" {
		return nil, time.Time{}
	}
	st := e.informStateOf(repo)
	st.mu.Lock()
	defer st.mu.Unlock()
	st.keep(w)
	if e.Worker == nil {
		return st.shown(s.BaseSHA), time.Time{}
	}
	cursor, misses := &st.from, &st.misses
	want := func(q conflicts.Question) bool {
		_, ok := st.answers[q]
		return !ok
	}
	if refresh {
		cursor, misses = &st.refreshFrom, &st.refreshMisses
		want = func(q conflicts.Question) bool {
			a, ok := st.answers[q]
			return ok && a.base != s.BaseSHA
		}
	}
	now := e.clock().Now()
	informBy := now.Add(informTimeout)
	if by.Before(informBy) {
		informBy = by
	}
	if end, ok := ctx.Deadline(); ok && end.Before(informBy) {
		informBy = end
	}
	stop := informBy.Add(-conflicts.DeadlineMargin)
	walkStop := now.Add(stop.Sub(now) / 2)
	retry := func(failed bool) (Answers, time.Time) {
		wait := passRetryAfter(0)
		if failed {
			wait = passRetryAfter(*misses)
			*misses++
		} else {
			*misses = 0
		}
		return st.shown(s.BaseSHA), e.clock().Now().Add(wait)
	}
	if ctx.Err() != nil || !now.Before(walkStop) {
		return retry(true)
	}
	needed, next, whole := w.informationWave(*cursor, want, requestsAtOnce*questionsPerRequest, func() bool {
		return ctx.Err() == nil && e.clock().Now().Before(walkStop)
	})
	switch {
	case len(needed) == 0 && whole:
		*misses = 0
		return st.shown(s.BaseSHA), time.Time{}
	case token == "":
		return retry(true)
	case len(needed) == 0:
		*cursor = next
		return retry(false)
	case ctx.Err() != nil || !e.clock().Now().Before(stop):
		return retry(true)
	}
	*cursor = next
	if refresh {
		cost.refreshing, cost.refreshBy = len(needed), informBy
	} else {
		cost.informing, cost.informBy = len(needed), informBy
	}
	ctx, cancel := e.clock().WithDeadline(ctx, informBy)
	defer cancel()
	var mu sync.Mutex
	var wg sync.WaitGroup
	got, changed := 0, false
	for batch := range slices.Chunk(needed, questionsPerRequest) {
		wg.Go(func() {
			answers, err := e.conflictAnswers(ctx, repo, token, s.BaseSHA, batch, informBy)
			if err != nil {
				e.log().Warn("dispatch: merge window: ask the conflict worker about conflicts named as information", "repository", repo, "questions", len(batch), "error", err)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			for _, a := range answers {
				if !answered(a) && !staleStack(a) {
					continue
				}
				changed = changed || !sameInformation(st.answers[a.Question].answer, a)
				st.answers[a.Question] = informAnswer{base: s.BaseSHA, answer: a}
				got++
			}
		})
	}
	wg.Wait()
	if refresh {
		cost.refreshed = got
	} else {
		cost.informed = got
	}
	if !whole || got < len(needed) {
		return retry(got < len(needed))
	}
	*misses = 0
	if refresh && changed {
		return st.shown(s.BaseSHA), e.clock().Now().Add(passRetryAfter(0))
	}
	return st.shown(s.BaseSHA), time.Time{}
}

func sameInformation(a, b conflicts.Answer) bool {
	if (a.Verdict == conflicts.VerdictConflict) != (b.Verdict == conflicts.VerdictConflict) {
		return false
	}
	return a.Verdict != conflicts.VerdictConflict || slices.Equal(a.Files, b.Files) && a.FileCount == b.FileCount
}

func (w *window) informs(i, x, q int, ranks []int) bool {
	p := &w.prs[q]
	switch {
	case p.Head == "" || w.prs[x].Head == "" || !w.pairs(i, x, q) || w.peer[q] && w.mayHold(q):
		return false
	case !w.trunkKnown[q] || w.trunk[q] != w.s.DefaultBranch || !p.Draft && (w.queued(q) || QueuePlaceUnread(*p)):
		return false
	case !publicIssue(p.Rank) || !w.informationOutranks(q, ranks):
		return false
	}
	return !w.landsThroughHead(i, q)
}

func publicIssue(r DeliveryRank) bool {
	return r.Known && r.HasIssue && !r.Ranked.Own.Private
}

func (w *window) informationRank(j int) DeliveryRank {
	r := w.prs[j].Rank
	switch {
	case w.s.Private || !r.Known || !r.HasIssue:
		return r
	case r.Ranked.Own.Private:
		return DeliveryRank{Known: true}
	case r.Ranked.Effective.Private:
		r.Ranked.Effective = r.Ranked.Own
	}
	return r
}

func (w *window) informationOutranks(q int, places []int) bool {
	return slices.ContainsFunc(w.sources[q].holds, func(s int) bool {
		above := w.informationRank(s)
		return above.Known && !slices.ContainsFunc(places, func(r int) bool {
			place := w.informationRank(r)
			return !place.Known || compareEffective(above, place) != Above
		})
	})
}

func (w *window) eachInformation(i int) iter.Seq[question] {
	return func(yield func(question) bool) {
		if w.s.Unread != "" || w.s.GiveWay || w.s.Bot != nil && w.s.Bot.Unread != "" ||
			!w.subject(i) || w.queued(i) || w.inFlight(i) || !w.trunkKnown[i] || w.trunk[i] != w.s.DefaultBranch {
			return
		}
		below := ""
		for _, x := range w.stackRun(i) {
			ranks := w.layerRanks(x, w.runSources[i])
			for q := range w.prs {
				if !w.informs(i, x, q, ranks) {
					continue
				}
				if !yield(question{x: x, q: q, key: ConflictKey{Base: w.s.BaseSHA, Below: below, Head: w.prs[x].Head, Protected: w.prs[q].Head}}) {
					return
				}
			}
			below = w.prs[x].Head
		}
	}
}

type informCursor struct {
	number, skip int
}

func (w *window) informationWave(from informCursor, want func(conflicts.Question) bool, limit int, more func() bool) ([]conflicts.Question, informCursor, bool) {
	n := len(w.prs)
	start := slices.IndexFunc(w.prs, func(p PullRequest) bool { return p.Number >= from.number })
	if start < 0 || w.prs[start].Number != from.number {
		from.skip = 0
	}
	start = max(start, 0)
	var needed []conflicts.Question
	seen := map[conflicts.Question]bool{}
	for step := range n + 1 {
		if step == n && from.skip == 0 {
			break
		}
		if !more() {
			if step == 0 {
				return needed, from, false
			}
			return needed, informCursor{number: w.prs[(start+step)%n].Number}, false
		}
		i := (start + step) % n
		k := -1
		for q := range w.eachInformation(i) {
			k++
			if step == 0 && k < from.skip {
				continue
			}
			if step == n && k >= from.skip {
				break
			}
			c := conflicts.Question{Below: q.key.Below, Head: q.key.Head, Protected: q.key.Protected}
			if !want(c) || seen[c] {
				continue
			}
			seen[c] = true
			if needed = append(needed, c); len(needed) == limit {
				return needed, informCursor{number: w.prs[i].Number, skip: k + 1}, false
			}
		}
	}
	return needed, from, true
}

func (w *window) information(i int) []InformationConflict {
	if w.informedHeads == nil {
		w.informedHeads = map[string]bool{}
		for key, a := range w.informed {
			if a.Verdict == conflicts.VerdictConflict {
				w.informedHeads[key.Head] = true
			}
		}
	}
	if !slices.ContainsFunc(w.stackRun(i), func(x int) bool { return w.informedHeads[w.prs[x].Head] }) {
		return nil
	}
	var out []InformationConflict
	for q := range w.eachInformation(i) {
		a, ok := w.informed[q.key]
		n := w.prs[q.q].Number
		if !ok || a.Verdict != conflicts.VerdictConflict {
			continue
		}
		out = append(out, InformationConflict{Number: n, Layer: w.prs[q.x].Number, Files: slices.Clone(a.Files), FileCount: max(a.FileCount, len(a.Files))})
	}
	slices.SortStableFunc(out, func(a, b InformationConflict) int { return cmp.Compare(a.Number, b.Number) })
	return out
}
