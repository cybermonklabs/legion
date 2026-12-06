package replay

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// fakeWorker is the replay's conflict worker: an http.Handler answering POST /v1/conflicts and
// POST /v1/forward-merges as conflicts.NewHandler does, by method conflicts.MethodVersion, from the
// record's answers at the request's base (Record.AnswerAt, Record.ForwardMergeAt). A question or
// a pair the record holds no answer for is counted, and answered as miss answers it where miss is
// set (Collect), else as the worker answers one it could not judge, with the error noAnswer. It
// logs every request it serves; another route is answered 404.
type fakeWorker struct {
	rec   *Record
	clock clock.Clock
	miss  *workerMiss

	mu                  sync.Mutex
	requests            []Request
	unanswered          int
	unansweredSeen      map[string]bool
	unansweredQuestions []string
}

// workerMiss replaces the fake worker's missing-answer behavior for Collect: conflict and
// forwardMerge answer and record missed questions/pairs served over HTTP, while judgeConflict and
// judgeForward answer the replay's post-matching rebuild without recording them again.
type workerMiss struct {
	conflict      func(base string, q conflicts.Question) conflicts.Answer
	forwardMerge  func(base string, pair conflicts.ForwardMergePair) conflicts.ForwardMergeAnswer
	judgeConflict func(base string, q conflicts.Question) (conflicts.Answer, bool)
	judgeForward  func(base string, pair conflicts.ForwardMergePair) (conflicts.ForwardMergeAnswer, bool)
}

func newFakeWorker(rec *Record, c clock.Clock) *fakeWorker {
	return &fakeWorker{rec: rec, clock: c}
}

// ServeHTTP answers one request and logs it.
func (w *fakeWorker) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	request := Request{At: w.clock.Now(), Method: r.Method, Host: r.Host, Path: r.URL.Path}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	var status int
	var answer any
	switch {
	case r.Method != http.MethodPost || (r.URL.Path != "/v1/conflicts" && r.URL.Path != "/v1/forward-merges"):
		status, answer = http.StatusNotFound, map[string]any{"message": "Not Found"}
	case err != nil:
		status, answer = http.StatusBadRequest, map[string]any{"message": "invalid request JSON"}
	case r.URL.Path == "/v1/conflicts":
		status, answer = w.conflicts(body)
	default:
		status, answer = w.forwardMerges(body)
	}
	w.mu.Lock()
	w.requests = append(w.requests, request)
	w.mu.Unlock()
	rw.Header().Set("Content-Type", "application/json")
	rw.WriteHeader(status)
	_ = json.NewEncoder(rw).Encode(answer)
}

// conflicts answers each question of a conflicts request, in order.
func (w *fakeWorker) conflicts(body []byte) (int, any) {
	var req conflicts.Request
	if err := json.Unmarshal(body, &req); err != nil {
		return http.StatusBadRequest, map[string]any{"message": "invalid request JSON"}
	}
	response := conflicts.Response{Answers: make([]conflicts.Answer, len(req.Questions))}
	var missed []string
	missedCount := 0
	for k, q := range req.Questions {
		a, ok := w.rec.AnswerAt(req.Base, q)
		if !ok {
			if w.miss != nil {
				a = w.miss.conflict(req.Base, q)
				missedCount++
			} else {
				a = conflicts.Answer{Question: q, Verdict: conflicts.VerdictError, Files: []string{}, Error: noAnswer, Method: conflicts.MethodVersion}
				missed = append(missed, describeConflictQuestion(req.Base, q))
			}
		}
		response.Answers[k] = a
	}
	w.count(missedCount, missed)
	return http.StatusOK, response
}

// forwardMerges answers each pair of a forward-merge request, in order.
func (w *fakeWorker) forwardMerges(body []byte) (int, any) {
	var req conflicts.ForwardMergeRequest
	if err := json.Unmarshal(body, &req); err != nil {
		return http.StatusBadRequest, map[string]any{"message": "invalid request JSON"}
	}
	response := conflicts.ForwardMergeResponse{Answers: make([]conflicts.ForwardMergeAnswer, len(req.Pairs))}
	var missed []string
	missedCount := 0
	for k, pair := range req.Pairs {
		a, ok := w.rec.ForwardMergeAt(req.Base, pair)
		if !ok {
			if w.miss != nil {
				a = w.miss.forwardMerge(req.Base, pair)
				missedCount++
			} else {
				a = conflicts.ForwardMergeAnswer{Pair: pair, Error: noAnswer}
				missed = append(missed, describeForwardMergePair(req.Base, pair))
			}
		}
		response.Answers[k] = a
	}
	w.count(missedCount, missed)
	return http.StatusOK, response
}

// answerAt is the answer the worker gives q at base, for the replay's post-matching rebuild.
func (w *fakeWorker) answerAt(base string, q conflicts.Question) (conflicts.Answer, bool) {
	if a, ok := w.rec.AnswerAt(base, q); ok {
		return a, true
	}
	if w.miss != nil {
		return w.miss.judgeConflict(base, q)
	}
	return conflicts.Answer{}, false
}

// forwardMergeAt is the answer the worker gives pair at base, for the replay's post-matching rebuild.
func (w *fakeWorker) forwardMergeAt(base string, pair conflicts.ForwardMergePair) (conflicts.ForwardMergeAnswer, bool) {
	if a, ok := w.rec.ForwardMergeAt(base, pair); ok {
		return a, true
	}
	if w.miss != nil {
		return w.miss.judgeForward(base, pair)
	}
	return conflicts.ForwardMergeAnswer{}, false
}

// describeConflictQuestion names a conflict question at base using short SHAs: Head lands on
// Below, where it is set, against Protected.
func describeConflictQuestion(base string, q conflicts.Question) string {
	if q.Below != "" {
		return fmt.Sprintf("at %s: landing %s on %s against %s", short(base), short(q.Head), short(q.Below), short(q.Protected))
	}
	return fmt.Sprintf("at %s: landing %s against %s", short(base), short(q.Head), short(q.Protected))
}

// describeForwardMergePair names a forward-merge pair at base using short SHAs.
func describeForwardMergePair(base string, pair conflicts.ForwardMergePair) string {
	return fmt.Sprintf("at %s: forward-merge %s to %s", short(base), short(pair.From), short(pair.To))
}

// count adds missed questions to the count and, where texts are given (non-Collect runs), to the
// deduplicated list of unanswered questions.
func (w *fakeWorker) count(onlyCount int, missed []string) {
	if onlyCount == 0 && len(missed) == 0 {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.unanswered += onlyCount + len(missed)
	if len(missed) == 0 {
		return
	}
	if w.unansweredSeen == nil {
		w.unansweredSeen = map[string]bool{}
	}
	for _, q := range missed {
		if !w.unansweredSeen[q] {
			w.unansweredSeen[q] = true
			w.unansweredQuestions = append(w.unansweredQuestions, q)
		}
	}
}

// served is every request the worker served, in order, and the questions it found no answer for.
func (w *fakeWorker) served() ([]Request, int, []string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.requests), w.unanswered, slices.Clone(w.unansweredQuestions)
}
