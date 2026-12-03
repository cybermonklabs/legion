package mergewindow_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type closeNotifyBody struct {
	io.ReadCloser
	onClose func()
	once    sync.Once
}

func (b *closeNotifyBody) Close() error {
	err := b.ReadCloser.Close()
	b.once.Do(b.onClose)
	return err
}

type closeNotifyTransport struct {
	base     http.RoundTripper
	onFinish func()
}

func (rt *closeNotifyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	res, err := rt.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode == http.StatusOK {
		res.Body = &closeNotifyBody{ReadCloser: res.Body, onClose: rt.onFinish}
	}
	return res, nil
}

// coldConflictWorker is a stateless (uncached) fake conflict worker that answers at most
// passBudget batches in a pass and blocks every further batch until its request context ends.
type coldConflictWorker struct {
	t             *testing.T
	conflictPairs map[[2]string]bool
	stop          chan struct{}

	mu                     sync.Mutex
	passBudget             int
	expectedBlocked        int
	answeredThisPass       int
	clientFinishedThisPass int
	blockedThisPass        int
	passReady              chan struct{}
	blockedAny             chan struct{}

	totalRequests    int
	requestsThisPass int
	askedThisPass    map[mergewindow.ConflictKey]bool
	askedByBase      map[string]map[mergewindow.ConflictKey]bool
	answeredByBase   map[string]map[mergewindow.ConflictKey]bool
	repeatedAnswered []mergewindow.ConflictKey
	repeatedInPass   []mergewindow.ConflictKey
}

func newColdConflictWorker(t *testing.T, conflictPairs map[[2]string]bool) (*coldConflictWorker, *conflicts.Client) {
	t.Helper()
	cw := &coldConflictWorker{
		t:              t,
		conflictPairs:  conflictPairs,
		stop:           make(chan struct{}),
		askedByBase:    map[string]map[mergewindow.ConflictKey]bool{},
		answeredByBase: map[string]map[mergewindow.ConflictKey]bool{},
	}
	server := httptest.NewServer(http.HandlerFunc(cw.serve))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(cw.stop) })
	httpClient := &http.Client{
		Transport: &closeNotifyTransport{
			base:     server.Client().Transport,
			onFinish: cw.onClientFinish,
		},
	}
	return cw, conflicts.NewClient(server.URL, httpClient)
}

func (cw *coldConflictWorker) startPass(budget, expectedBlocked int) (ready, blockedAny <-chan struct{}) {
	cw.mu.Lock()
	defer cw.mu.Unlock()
	cw.passBudget = budget
	cw.expectedBlocked = expectedBlocked
	cw.answeredThisPass = 0
	cw.clientFinishedThisPass = 0
	cw.blockedThisPass = 0
	cw.requestsThisPass = 0
	cw.askedThisPass = map[mergewindow.ConflictKey]bool{}
	cw.passReady = make(chan struct{})
	cw.blockedAny = make(chan struct{})
	return cw.passReady, cw.blockedAny
}

func (cw *coldConflictWorker) checkPassReadyLocked() {
	if cw.expectedBlocked > 0 && cw.clientFinishedThisPass >= cw.passBudget && cw.blockedThisPass >= cw.expectedBlocked {
		select {
		case <-cw.passReady:
		default:
			close(cw.passReady)
		}
	}
}

func (cw *coldConflictWorker) onClientFinish() {
	cw.mu.Lock()
	defer cw.mu.Unlock()
	cw.clientFinishedThisPass++
	cw.checkPassReadyLocked()
}

func (cw *coldConflictWorker) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/v1/conflicts" {
		cw.t.Errorf("unexpected worker path %q", r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
		return
	}
	var req conflicts.Request
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		cw.t.Errorf("decode conflict request: %v", err)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	cw.mu.Lock()
	cw.totalRequests++
	cw.requestsThisPass++
	if cw.askedByBase[req.Base] == nil {
		cw.askedByBase[req.Base] = map[mergewindow.ConflictKey]bool{}
	}
	if cw.answeredByBase[req.Base] == nil {
		cw.answeredByBase[req.Base] = map[mergewindow.ConflictKey]bool{}
	}
	for _, q := range req.Questions {
		key := mergewindow.ConflictKey{Base: req.Base, Below: q.Below, Head: q.Head, Protected: q.Protected}
		if cw.answeredByBase[req.Base][key] {
			cw.repeatedAnswered = append(cw.repeatedAnswered, key)
		}
		if cw.askedThisPass[key] {
			cw.repeatedInPass = append(cw.repeatedInPass, key)
		}
		cw.askedThisPass[key] = true
		cw.askedByBase[req.Base][key] = true
	}
	if cw.answeredThisPass < cw.passBudget {
		cw.answeredThisPass++
		for _, q := range req.Questions {
			key := mergewindow.ConflictKey{Base: req.Base, Below: q.Below, Head: q.Head, Protected: q.Protected}
			cw.answeredByBase[req.Base][key] = true
		}
		cw.mu.Unlock()
		out := conflicts.Response{Answers: make([]conflicts.Answer, 0, len(req.Questions))}
		for _, q := range req.Questions {
			verdict, files := conflicts.VerdictClean, []string{}
			if cw.conflictPairs[[2]string{q.Head, q.Protected}] {
				verdict, files = conflicts.VerdictConflict, []string{"s.txt"}
			}
			out.Answers = append(out.Answers, conflicts.Answer{
				Question: q,
				Verdict:  verdict,
				Files:    files,
				Method:   conflicts.MethodVersion,
			})
		}
		_ = json.NewEncoder(w).Encode(out)
		return
	}
	cw.blockedThisPass++
	select {
	case <-cw.blockedAny:
	default:
		close(cw.blockedAny)
	}
	cw.checkPassReadyLocked()
	cw.mu.Unlock()
	select {
	case <-r.Context().Done():
	case <-cw.stop:
	}
}

func (cw *coldConflictWorker) stats(base string) (totalReqs, passReqs, passAnswered, distinctAsked, distinctAnswered int, repeatedAnswered, repeatedInPass []mergewindow.ConflictKey) {
	cw.mu.Lock()
	defer cw.mu.Unlock()
	return cw.totalRequests, cw.requestsThisPass, cw.answeredThisPass, len(cw.askedByBase[base]), len(cw.answeredByBase[base]),
		append([]mergewindow.ConflictKey(nil), cw.repeatedAnswered...), append([]mergewindow.ConflictKey(nil), cw.repeatedInPass...)
}

// A cold (uncached) conflict worker that answers only part of a base before the pass deadline
// still finishes the base in ceil(totalBatches / batchesPerPass) passes because the evaluator
// keeps the conflict answers it already got at that base across passes, never re-asks an
// already-answered question at the same base, sends nothing once the snapshot completes, and
// drops old-base answers when BaseSHA moves.
func TestAColdWorkerFinishesABaseInBoundedPasses(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)

	const (
		prCount           = 24
		questionsPerBatch = 64
		batchesPerPass    = 2
		requestsAtOnce    = 4
	)

	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	base1 := strings.Repeat("a", 40)
	base2 := strings.Repeat("b", 40)

	heads := make([]string, prCount+1)
	prs := make([]mergewindow.PullRequest, 0, prCount)
	for n := 1; n <= prCount; n++ {
		heads[n] = fmt.Sprintf("%040x", n)
		prs = append(prs, pull(n, issueRank(1, "ACME", fmt.Sprintf("%04d", n)), atHead(heads[n])))
	}

	makeSnapshot := func(base string) mergewindow.Snapshot {
		s := window(prs...)
		s.Repo = mergewindowtest.Repo
		s.BaseSHA = base
		return s
	}

	snap1 := makeSnapshot(base1)
	totalQuestions := len(mergewindow.Needed(snap1))
	wantQuestions := prCount * (prCount - 1) / 2
	if totalQuestions != wantQuestions {
		t.Fatalf("Needed(snap1) = %d questions, want %d", totalQuestions, wantQuestions)
	}
	totalBatches := (totalQuestions + questionsPerBatch - 1) / questionsPerBatch
	wantPasses := (totalBatches + batchesPerPass - 1) / batchesPerPass
	if totalBatches != 5 || wantPasses != 3 {
		t.Fatalf("totalBatches = %d, wantPasses = %d; want 5 and 3", totalBatches, wantPasses)
	}

	// Mark both an early-batch pair (#2 vs #1, question 0) and a final-batch pair (#24 vs #23,
	// question 275) as conflicting so the test exercises both clean and conflict answers kept
	// across passes while leaving at least one head Not judged until every batch is answered.
	conflictPairs := map[[2]string]bool{
		{heads[2], heads[1]}:   true,
		{heads[24], heads[23]}: true,
	}
	cw, client := newColdConflictWorker(t, conflictPairs)
	h.Evaluator.Worker = client

	var baseMu sync.Mutex
	currentBase := base1
	h.Evaluator.Load = func(_ context.Context, _ string, _ time.Time) (mergewindow.Snapshot, error) {
		baseMu.Lock()
		base := currentBase
		baseMu.Unlock()
		return makeSnapshot(base), nil
	}

	readPassRow := func() (completed string, hasRetry bool) {
		t.Helper()
		if err := h.Store.Pool.QueryRow(t.Context(),
			`select completed, retry_at is not null from merge_window_passes where repo = $1`,
			mergewindowtest.Repo).Scan(&completed, &hasRetry); err != nil {
			t.Fatalf("read merge_window_passes: %v", err)
		}
		return completed, hasRetry
	}

	countNotJudged := func() int {
		notJudged := 0
		for n := 1; n <= prCount; n++ {
			run, ok := h.GitHub.LatestCheckRun(heads[n])
			if !ok || (run.Conclusion == "failure" && strings.HasPrefix(run.Title, "Not judged:")) {
				notJudged++
			}
		}
		return notJudged
	}

	passesToFinish := 0
	for pass := 1; pass <= wantPasses; pass++ {
		_, _, _, _, answeredSoFar, _, _ := cw.stats(base1)
		remainingQuestions := totalQuestions - answeredSoFar
		remainingBatches := (remainingQuestions + questionsPerBatch - 1) / questionsPerBatch
		expectedBlocked := min(max(remainingBatches-batchesPerPass, 0), requestsAtOnce)
		ready, blockedAny := cw.startPass(batchesPerPass, expectedBlocked)

		done := make(chan time.Time, 1)
		go func() {
			done <- h.Pass()
		}()

		if expectedBlocked > 0 {
			select {
			case <-ready:
			case <-done:
				t.Fatalf("pass %d finished before %d batches answered and %d blocked", pass, batchesPerPass, expectedBlocked)
			case <-time.After(10 * time.Second):
				t.Fatalf("pass %d timed out waiting for %d answered and %d blocked batches", pass, batchesPerPass, expectedBlocked)
			}
			h.Clock.Advance(5 * time.Minute)
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatalf("pass %d did not end at askTimeout", pass)
			}
		} else {
			select {
			case <-done:
			case <-blockedAny:
				h.Clock.Advance(5 * time.Minute)
				select {
				case <-done:
				case <-time.After(10 * time.Second):
					t.Fatalf("pass %d did not end after blocking unexpectedly", pass)
				}
				t.Fatalf("pass %d blocked on the worker instead of finishing the remaining %d batch(es)", pass, remainingBatches)
			case <-time.After(10 * time.Second):
				t.Fatalf("pass %d did not finish", pass)
			}
		}

		_, _, passAnswered, distinctAsked, distinctAnswered, repeatedAnswered, repeatedInPass := cw.stats(base1)
		if len(repeatedAnswered) > 0 {
			t.Fatalf("pass %d repeated %d already-answered question(s), first: %+v", pass, len(repeatedAnswered), repeatedAnswered[0])
		}
		if len(repeatedInPass) > 0 {
			t.Fatalf("pass %d asked %d duplicate question(s) in one pass, first: %+v", pass, len(repeatedInPass), repeatedInPass[0])
		}

		completed, hasRetry := readPassRow()
		if pass < wantPasses {
			if passAnswered != batchesPerPass {
				t.Fatalf("pass %d answered %d batches, want %d", pass, passAnswered, batchesPerPass)
			}
			if completed != "" || !hasRetry {
				t.Fatalf("pass %d recorded completed=%q hasRetry=%t; want incomplete with retry scheduled", pass, completed, hasRetry)
			}
			if notJudged := countNotJudged(); notJudged == 0 {
				t.Fatalf("pass %d left 0 heads Not judged while %d/%d questions remain unanswered", pass, totalQuestions-distinctAnswered, totalQuestions)
			}
			h.Clock.Advance(time.Minute)
		} else {
			passesToFinish = pass
			if passAnswered != remainingBatches {
				t.Fatalf("final pass %d answered %d batches, want %d", pass, passAnswered, remainingBatches)
			}
			if completed == "" || hasRetry {
				t.Fatalf("final pass %d recorded completed=%q hasRetry=%t; want completed with no retry", pass, completed, hasRetry)
			}
			if distinctAsked != totalQuestions || distinctAnswered != totalQuestions {
				t.Fatalf("across %d passes at base1: distinct asked=%d answered=%d, want %d", pass, distinctAsked, distinctAnswered, totalQuestions)
			}
		}
	}

	if passesToFinish != wantPasses {
		t.Fatalf("finished in %d passes, want %d (ceil(%d/%d))", passesToFinish, wantPasses, totalBatches, batchesPerPass)
	}

	// All 24 heads must now have final non-"Not judged" verdicts matching the conflict answers
	// collected across passes 1..3.
	for n := 1; n <= prCount; n++ {
		run, ok := h.GitHub.LatestCheckRun(heads[n])
		if !ok {
			t.Fatalf("head #%d (%s) has no posted check run", n, heads[n])
		}
		if strings.HasPrefix(run.Title, "Not judged:") {
			t.Fatalf("head #%d (%s) still Not judged after final pass: %+v", n, heads[n], run)
		}
		switch n {
		case 2:
			if run.Conclusion != "failure" || run.Title != "Held by #1" {
				t.Fatalf("head #%d = %s %q, want failure %q", n, run.Conclusion, run.Title, "Held by #1")
			}
		case 24:
			if run.Conclusion != "failure" || run.Title != "Held by #23" {
				t.Fatalf("head #%d = %s %q, want failure %q", n, run.Conclusion, run.Title, "Held by #23")
			}
		default:
			if run.Conclusion != "success" || run.Title != freeTitle(n) {
				t.Fatalf("head #%d = %s %q, want success %q", n, run.Conclusion, run.Title, freeTitle(n))
			}
		}
	}

	// A subsequent pass at the same completed snapshot sends 0 worker requests.
	totalReqsBefore, _, _, _, _, _, _ := cw.stats(base1)
	cw.startPass(0, 0)
	h.Clock.Advance(mergewindow.PassInterval)
	h.Pass()
	totalReqsAfter, passReqs, _, _, _, _, _ := cw.stats(base1)
	if totalReqsAfter != totalReqsBefore || passReqs != 0 {
		t.Fatalf("completed snapshot sent %d worker requests (total %d -> %d), want 0", passReqs, totalReqsBefore, totalReqsAfter)
	}

	// Moving BaseSHA to a new base must not reuse old-base answers: every question at base2 is
	// asked of the worker anew.
	baseMu.Lock()
	currentBase = base2
	baseMu.Unlock()
	cw.startPass(totalBatches, 0)
	h.Pass()
	_, _, _, base2Asked, base2Answered, repeatedAnswered, repeatedInPass := cw.stats(base2)
	if len(repeatedAnswered) > 0 || len(repeatedInPass) > 0 {
		t.Fatalf("new base pass had repeated questions: answered=%d inPass=%d", len(repeatedAnswered), len(repeatedInPass))
	}
	if base2Asked != totalQuestions || base2Answered != totalQuestions {
		t.Fatalf("new base asked %d / answered %d questions, want %d (old-base answers must not be reused)", base2Asked, base2Answered, totalQuestions)
	}
	completed, hasRetry := readPassRow()
	if completed == "" || hasRetry {
		t.Fatalf("new base pass recorded completed=%q hasRetry=%t; want completed with no retry", completed, hasRetry)
	}
}
