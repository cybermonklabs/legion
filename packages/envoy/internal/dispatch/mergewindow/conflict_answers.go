package mergewindow

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

func (e *Evaluator) ask(ctx context.Context, repo, token string, by time.Time, w *window, cost *passCost) (Answers, bool) {
	answers := Answers{}
	s := w.s
	if s.Unread != "" {
		return answers, true
	}
	groups := w.subjectSets()
	if len(groups) == 0 {
		return answers, true
	}
	memo := e.memo(repo, s.BaseSHA)
	total := 0
	counted := map[conflicts.Question]bool{}
	for _, g := range groups {
		for _, q := range g.questions {
			if !counted[q] {
				counted[q] = true
				total++
			}
			key := ConflictKey{Base: s.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}
			if a, ok := memo.answers[key]; ok {
				answers[key] = a
			}
		}
	}
	needed := e.askSequence(repo, groups, func(q conflicts.Question) bool {
		_, ok := memo.answers[ConflictKey{Base: s.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}]
		return ok
	})
	cost.questions = len(needed)
	cost.askBy = by
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, requestsAtOnce)
	var sent []conflicts.Question
	passDeadline := func() bool { return errors.Is(context.Cause(ctx), errPassDeadline) }
	sendStop, requestCut := false, false
	for batch := range slices.Chunk(needed, questionsPerRequest) {
		if e.Worker == nil || token == "" {
			break
		}
		if ctx.Err() != nil {
			sendStop = passDeadline()
			break
		}
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			sendStop = passDeadline()
			break
		}
		if !e.clock().Now().Before(by.Add(-conflicts.DeadlineMargin)) {
			sendStop = true
			break
		}
		sent = append(sent, batch...)
		wg.Go(func() {
			defer func() { <-slots }()
			got, err := e.conflictAnswers(ctx, repo, token, s.BaseSHA, batch, by)
			cut := errors.Is(err, context.DeadlineExceeded) && passDeadline()
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				requestCut = requestCut || cut
				e.log().Warn("dispatch: merge window: ask the conflict worker", "repository", repo, "questions", len(batch), "error", err)
				return
			}
			for _, a := range got {
				answers[ConflictKey{Base: s.BaseSHA, Below: a.Question.Below, Head: a.Question.Head, Protected: a.Question.Protected}] = a
			}
		})
	}
	wg.Wait()
	memo.answers = Answers{}
	cost.failed = total
	for key, a := range answers {
		if answered(a) || staleStack(a) {
			memo.answers[key] = a
			cost.answered++
			cost.failed--
		}
	}
	e.served(repo, s.BaseSHA, groups, answers, sent, sendStop || requestCut)
	return answers, cost.failed == 0
}

// conflictAnswers asks the conflict worker batch at base, by deadline, and answers each answer
// that answers a question of batch, in its place, by the method this window reads; it logs the
// answers of another method, which it leaves out.
func (e *Evaluator) conflictAnswers(ctx context.Context, repo, token, base string, batch []conflicts.Question, deadline time.Time) ([]conflicts.Answer, error) {
	response, err := e.Worker.Conflicts(ctx, conflicts.Request{Repo: repo, FetchToken: token, Base: base, Questions: batch, Deadline: deadline})
	if err != nil {
		return nil, err
	}
	var answers []conflicts.Answer
	method, other := 0, 0
	for k, a := range response.Answers {
		if k >= len(batch) || a.Question != batch[k] {
			continue
		}
		if a.Method != conflicts.MethodVersion {
			method, other = a.Method, other+1
			continue
		}
		answers = append(answers, a)
	}
	if other > 0 {
		e.log().Warn("dispatch: merge window: the conflict worker answered by another method", "repository", repo,
			"answers", other, "worker_method", method, "method", conflicts.MethodVersion)
	}
	return answers, nil
}

type askState struct {
	pass       int
	lastServed map[int]int
	offset     map[int]int
	budget     int
	paced      bool
	head       int
	planned    map[int][]conflicts.Question
	turns      map[int]bool
}

func (e *Evaluator) askStateOf(repo string) *askState {
	if e.asks == nil {
		e.asks = map[string]*askState{}
	}
	st := e.asks[repo]
	if st == nil {
		st = &askState{lastServed: map[int]int{}, offset: map[int]int{}}
		e.asks[repo] = st
	}
	return st
}

func (e *Evaluator) askSequence(repo string, sets []subjectQuestions, known func(conflicts.Question) bool) []conflicts.Question {
	e.mu.Lock()
	defer e.mu.Unlock()
	st := e.askStateOf(repo)
	st.head, st.planned, st.turns = 0, map[int][]conflicts.Question{}, map[int]bool{}
	budget := questionsPerRequest
	if st.paced {
		budget = st.budget
	}
	left := budget
	var questions []conflicts.Question
	planned := map[conflicts.Question]bool{}
	add := func(number int, qs []conflicts.Question) {
		for _, q := range qs {
			if !planned[q] {
				planned[q] = true
				questions = append(questions, q)
				st.planned[number] = append(st.planned[number], q)
			}
		}
	}
	fresh := func(g subjectQuestions) []conflicts.Question {
		start := st.offset[g.number] % len(g.questions)
		var out []conflicts.Question
		for _, part := range [2][]conflicts.Question{g.questions[start:], g.questions[:start]} {
			for _, q := range part {
				if !planned[q] && !known(q) {
					out = append(out, q)
				}
			}
		}
		return out
	}
	var waited, rest []subjectQuestions
	for _, g := range sets {
		if !g.first || len(g.questions) > budget {
			rest = append(rest, g)
			continue
		}
		switch qs := fresh(g); {
		case len(qs) == 0:
		case len(qs) <= left:
			add(g.number, qs)
			st.turns[g.number] = true
			left -= len(qs)
		default:
			waited = append(waited, g)
		}
	}
	slices.SortStableFunc(rest, func(a, b subjectQuestions) int {
		return cmp.Compare(st.lastServed[a.number], st.lastServed[b.number])
	})
	room := left
	for _, g := range rest {
		qs := fresh(g)
		if len(qs) == 0 {
			continue
		}
		if st.head == 0 {
			st.head = g.number
		}
		switch {
		case len(qs) <= left:
			add(g.number, qs)
			st.turns[g.number] = true
			left -= len(qs)
		case len(qs) > room && room > 0 && g.number == st.head:
			add(g.number, qs)
			st.turns[g.number] = true
			left = 0
		default:
			waited = append(waited, g)
		}
	}
	for _, g := range waited {
		add(g.number, fresh(g))
	}
	return questions
}

func (e *Evaluator) served(repo, base string, sets []subjectQuestions, answers Answers, sent []conflicts.Question, deadline bool) {
	answeredAt := func(q conflicts.Question) bool {
		a, ok := answers[ConflictKey{Base: base, Below: q.Below, Head: q.Head, Protected: q.Protected}]
		return ok && !(a.Verdict == conflicts.VerdictError && strings.HasPrefix(a.Error, conflicts.LateAnswerPrefix))
	}
	wasSent := make(map[conflicts.Question]bool, len(sent))
	got := 0
	for _, q := range sent {
		wasSent[q] = true
		if a, ok := answers[ConflictKey{Base: base, Below: q.Below, Head: q.Head, Protected: q.Protected}]; ok && answered(a) {
			got++
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	st := e.askStateOf(repo)
	st.pass++
	for _, g := range sets {
		brought := st.planned[g.number]
		sentOf := 0
		lastSent := conflicts.Question{}
		for _, q := range brought {
			if wasSent[q] {
				sentOf, lastSent = sentOf+1, q
			}
		}
		var turn bool
		switch {
		case !st.turns[g.number]:
			turn = !slices.ContainsFunc(g.questions, func(q conflicts.Question) bool { return !answeredAt(q) })
		case g.number == st.head:
			turn = sentOf > 0
		default:
			turn = sentOf == len(brought)
		}
		if turn {
			st.lastServed[g.number] = st.pass
		}
		if sentOf > 0 {
			st.offset[g.number] = (slices.Index(g.questions, lastSent) + 1) % len(g.questions)
		}
	}
	cut := deadline || slices.ContainsFunc(sent, func(q conflicts.Question) bool {
		a, ok := answers[ConflictKey{Base: base, Below: q.Below, Head: q.Head, Protected: q.Protected}]
		return ok && a.Verdict == conflicts.VerdictError && strings.HasPrefix(a.Error, conflicts.LateAnswerPrefix)
	})
	if cut {
		st.budget, st.paced = max(got, 1), true
	}
}
func (e *Evaluator) published(ctx context.Context, lease *pgxpool.Conn, repo string, s Snapshot) ([]string, error) {
	if s.QueueCap == 0 {
		return nil, nil
	}
	var heads []string
	for _, p := range s.PullRequests {
		if QueuePlaceUnread(p) {
			heads = append(heads, p.Head)
		}
	}
	if len(heads) == 0 {
		return nil, nil
	}
	// An older publisher could change a success to an unread title in an output patch.
	// Wait for journal recovery before using a success whose patch went unanswered.
	rows, err := lease.Query(ctx, `
		select v.head_sha from check_run_verdicts v
		where v.repo = $1 and v.check_name = $4 and v.head_sha = any($2::text[]) and v.confirmed and v.conclusion = 'success'
			and not starts_with(v.title, $3)
			and not exists (
				select 1 from check_run_post_attempts a
				where a.repo = v.repo and a.head_sha = v.head_sha and a.check_name = v.check_name and a.unresolved)
		order by v.head_sha`, repo, heads, legacyGiveWayPrefix, windowJournal.checkName)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
