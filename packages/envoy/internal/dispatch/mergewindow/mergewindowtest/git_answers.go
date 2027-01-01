package mergewindowtest

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// gitAnswers stands in for the harness's conflict worker on the one question whose answer is a
// pull request's conflict with main (mergewindow.GitConflict): whether a head merges with the
// request's base, Protected being that base. It answers that question for each head it holds
// with the verdict it holds, and sends every other question to the real worker, next.
type gitAnswers struct {
	mu    sync.Mutex
	heads map[string]conflicts.Verdict
	// every is the verdict for the head of a question no entry of heads names, where a test set
	// one (AnswerGitForEveryHead): "" sends that question to next.
	every conflicts.Verdict
	next  http.Handler
}

// AnswerGit has the harness's conflict worker answer whether head merges with main with verdict:
// conflicts.VerdictChangeConflictsBase for a conflict, conflicts.VerdictError for no verdict, as
// where the worker could not merge it. A real repository gives a head one answer at one main, so a
// test that changes the answer for a head at the same main, as GitHub may change its own answer,
// stands in for a worker that answers otherwise. The evaluator keeps each verdict for the main it
// was given at, and asks again only where it has none.
func (h *Harness) AnswerGit(head string, verdict conflicts.Verdict) {
	h.gitAnswers.mu.Lock()
	defer h.gitAnswers.mu.Unlock()
	if h.gitAnswers.heads == nil {
		h.gitAnswers.heads = map[string]conflicts.Verdict{}
	}
	h.gitAnswers.heads[head] = verdict
}

// AnswerGitForEveryHead has the harness's conflict worker answer whether any head that AnswerGit
// does not name merges with main with verdict. It is for a test whose pull requests' heads are
// not commits of the origin, which the real worker cannot fetch: each such head would otherwise
// get no verdict, so its pull request would wait for the git worker's answer.
func (h *Harness) AnswerGitForEveryHead(verdict conflicts.Verdict) {
	h.gitAnswers.mu.Lock()
	defer h.gitAnswers.mu.Unlock()
	h.gitAnswers.every = verdict
}

// GitStandIn is next, a conflict worker a test serves in place of the harness's, with the answers
// AnswerGit gives standing in for next's.
func (h *Harness) GitStandIn(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.gitAnswers.serve(next, w, r) })
}

func (g *gitAnswers) ServeHTTP(w http.ResponseWriter, r *http.Request) { g.serve(g.next, w, r) }

func (g *gitAnswers) serve(next http.Handler, w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	heads, every := maps.Clone(g.heads), g.every
	g.mu.Unlock()
	if r.URL.Path != "/v1/conflicts" || len(heads) == 0 && every == "" {
		next.ServeHTTP(w, r)
		return
	}
	body, err := io.ReadAll(r.Body)
	var req conflicts.Request
	if err != nil || json.Unmarshal(body, &req) != nil {
		r.Body = io.NopCloser(bytes.NewReader(body))
		next.ServeHTTP(w, r)
		return
	}
	answers := make([]conflicts.Answer, len(req.Questions))
	var rest []conflicts.Question
	var restAt []int
	for k, q := range req.Questions {
		verdict, held := heads[q.Head]
		if !held && every != "" {
			verdict, held = every, true
		}
		if !held || q.Protected != req.Base {
			rest, restAt = append(rest, q), append(restAt, k)
			continue
		}
		a := conflicts.Answer{Question: q, Verdict: verdict, Files: []string{}, Method: conflicts.MethodVersion}
		switch verdict {
		case conflicts.VerdictChangeConflictsBase:
			a.Files, a.FileCount = []string{"stand-in.txt"}, 1
		case conflicts.VerdictError:
			a.Error = "the test withholds the git worker's verdict"
		}
		answers[k] = a
	}
	if len(rest) > 0 {
		sub := req
		sub.Questions = rest
		encoded, err := json.Marshal(sub)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		forwarded := r.Clone(r.Context())
		forwarded.Body, forwarded.ContentLength = io.NopCloser(bytes.NewReader(encoded)), int64(len(encoded))
		got := httptest.NewRecorder()
		next.ServeHTTP(got, forwarded)
		var res conflicts.Response
		if got.Code != http.StatusOK || json.Unmarshal(got.Body.Bytes(), &res) != nil || len(res.Answers) != len(rest) {
			w.WriteHeader(got.Code)
			_, _ = w.Write(got.Body.Bytes())
			return
		}
		for j, a := range res.Answers {
			answers[restAt[j]] = a
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(conflicts.Response{Answers: answers})
}
