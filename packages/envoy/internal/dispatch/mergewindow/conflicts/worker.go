// Package conflicts implements the merge window's versioned Git conflict method.
// It depends on the standard library alone and never checks out a branch's tree.
package conflicts

import (
	"container/list"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
)

// MethodVersion names the method's steps. Raise it on any change to them: every answer carries
// it, and the worker's cache is keyed by it.
const MethodVersion = 1

// maxQuestions is the most questions one Request may carry.
const maxQuestions = 64

// cacheSize is how many answers the worker keeps. An answer is a fact about four immutable
// commits, so it never goes stale; a restart costs one cold evaluation.
const cacheSize = 200_000

// Question asks whether landing Head, on top of Below landed on the request's Base ("" means
// nothing below), adds a conflict to Protected.
type Question struct {
	Below     string `json:"below"`
	Head      string `json:"head"`
	Protected string `json:"protected"`
}

type Request struct {
	Repo       string     `json:"repo"`
	FetchToken string     `json:"fetch_token"`
	Base       string     `json:"base"`
	Questions  []Question `json:"questions"`
}

// Answer is one question's verdict: "clean", "conflict", "change_conflicts_base" or "error",
// with the files git names for a conflict and the reason for an error.
type Answer struct {
	Question Question `json:"question"`
	Verdict  string   `json:"verdict"`
	Files    []string `json:"files"`
	Error    string   `json:"error,omitempty"`
	Method   int      `json:"method"`
}

// Response holds one answer per question, in the request's order.
type Response struct {
	Answers []Answer `json:"answers"`
}

type ForwardMergePair struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type ForwardMergeRequest struct {
	Repo       string             `json:"repo"`
	FetchToken string             `json:"fetch_token"`
	Base       string             `json:"base"`
	Pairs      []ForwardMergePair `json:"pairs"`
}

// ForwardMergeAnswer says whether every commit of From..To that Base does not hold is a merge.
type ForwardMergeAnswer struct {
	Pair             ForwardMergePair `json:"pair"`
	ForwardMergeOnly bool             `json:"forward_merge_only"`
	Error            string           `json:"error,omitempty"`
}

type ForwardMergeResponse struct {
	Answers []ForwardMergeAnswer `json:"answers"`
}

type cacheKey struct {
	method                             int
	repo, base, below, head, protected string
}

type cacheEntry struct {
	key    cacheKey
	answer Answer
}

type handler struct {
	gitDir, origin string
	slots          chan struct{}
	reposMu        sync.Mutex
	repos          map[string]*repository
	cacheMu        sync.Mutex
	cache          map[cacheKey]*list.Element
	lru            list.List
}

// NewHandler serves the worker's API: POST /v1/conflicts, POST /v1/forward-merges and GET
// /livez. It has no authentication of its own, so its deployment admits Dispatch's pods alone.
// gitDir holds a bare, blobless clone per repository; origin is the server the clones fetch
// from; at most parallel comparisons run at once (runtime.NumCPU() when parallel is 0 or less).
func NewHandler(gitDir, origin string, parallel int) http.Handler {
	if parallel <= 0 {
		parallel = runtime.NumCPU()
	}
	dir, err := filepath.Abs(gitDir)
	if err != nil {
		dir = gitDir
	}
	h := &handler{gitDir: dir, origin: strings.TrimRight(origin, "/"), slots: make(chan struct{}, parallel), repos: make(map[string]*repository), cache: make(map[cacheKey]*list.Element)}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /livez", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("POST /v1/conflicts", h.conflicts)
	mux.HandleFunc("POST /v1/forward-merges", h.forwardMerges)
	return mux
}

// A GitHub owner is letters, digits and inner hyphens; a repository name is letters, digits,
// '.', '-' and '_', and never "." or "..". Neither starts with a dot, so a clone's directory
// never meets the worker's own .home and .comparisons.
var repoRule = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9_-][A-Za-z0-9_.-]*$`)
var shaRule = regexp.MustCompile(`^[0-9a-f]{40}$`)

func validRequest(repo, base string) bool {
	return repoRule.MatchString(repo) && shaRule.MatchString(base)
}

func decode(w http.ResponseWriter, r *http.Request, value any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	decoder := json.NewDecoder(r.Body)
	if err := decoder.Decode(value); err != nil {
		http.Error(w, "invalid request JSON", http.StatusBadRequest)
		return false
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		http.Error(w, "expected one JSON request", http.StatusBadRequest)
		return false
	}
	return true
}

func respond(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}

func (h *handler) conflicts(w http.ResponseWriter, r *http.Request) {
	var req Request
	if !decode(w, r, &req) {
		return
	}
	if !validRequest(req.Repo, req.Base) {
		http.Error(w, "expected repo as owner/name and base as a full commit SHA", http.StatusBadRequest)
		return
	}
	if len(req.Questions) > maxQuestions {
		http.Error(w, fmt.Sprintf("a request carries at most %d questions, and this one carries %d", maxQuestions, len(req.Questions)), http.StatusBadRequest)
		return
	}
	for _, q := range req.Questions {
		if !shaRule.MatchString(q.Head) || !shaRule.MatchString(q.Protected) || (q.Below != "" && !shaRule.MatchString(q.Below)) {
			http.Error(w, "expected each question's head, protected and any below as full commit SHAs", http.StatusBadRequest)
			return
		}
	}
	started := time.Now()
	response := Response{Answers: make([]Answer, len(req.Questions))}
	var wg sync.WaitGroup
	for i, q := range req.Questions {
		wg.Go(func() { response.Answers[i] = h.answer(r.Context(), req, q) })
	}
	wg.Wait()
	failed := 0
	for _, a := range response.Answers {
		if a.Verdict == "error" {
			failed++
			slog.Warn("merge window: a conflict question has no answer", "repo", req.Repo, "base", req.Base, "below", a.Question.Below, "head", a.Question.Head, "protected", a.Question.Protected, "error", a.Error)
		}
	}
	slog.Info("merge window: answered conflict questions", "repo", req.Repo, "questions", len(req.Questions), "errors", failed, "duration", time.Since(started))
	respond(w, response)
}

// answer gives q's cached answer, or judges it and caches the verdict. An error is never cached:
// the next request asks git again.
func (h *handler) answer(ctx context.Context, req Request, q Question) Answer {
	key := cacheKey{MethodVersion, req.Repo, req.Base, q.Below, q.Head, q.Protected}
	if a, ok := h.cached(key); ok {
		return a
	}
	answer := Answer{Question: q, Verdict: "error", Files: []string{}, Method: MethodVersion}
	if err := h.acquire(ctx); err != nil {
		answer.Error = err.Error()
		return answer
	}
	defer h.release()
	if a, ok := h.cached(key); ok {
		return a
	}
	repo := h.repository(req.Repo)
	if err := repo.prepare(ctx, req.FetchToken, req.Base, q.Below, q.Head, q.Protected); err != nil {
		answer.Error = err.Error()
		return answer
	}
	verdict, files, err := repo.judge(ctx, req.FetchToken, req.Base, q)
	if err != nil {
		answer.Error = err.Error()
		return answer
	}
	answer.Verdict = verdict
	if files != nil {
		answer.Files = files
	}
	h.remember(key, answer)
	return answer
}

func (h *handler) acquire(ctx context.Context) error {
	select {
	case h.slots <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (h *handler) release() { <-h.slots }

func (h *handler) cached(key cacheKey) (Answer, bool) {
	h.cacheMu.Lock()
	defer h.cacheMu.Unlock()
	e := h.cache[key]
	if e == nil {
		return Answer{}, false
	}
	h.lru.MoveToFront(e)
	return e.Value.(cacheEntry).answer, true
}

func (h *handler) remember(key cacheKey, answer Answer) {
	h.cacheMu.Lock()
	defer h.cacheMu.Unlock()
	if e := h.cache[key]; e != nil {
		h.lru.MoveToFront(e)
		return
	}
	h.cache[key] = h.lru.PushFront(cacheEntry{key, answer})
	if len(h.cache) > cacheSize {
		old := h.lru.Back()
		delete(h.cache, old.Value.(cacheEntry).key)
		h.lru.Remove(old)
	}
}

func (h *handler) forwardMerges(w http.ResponseWriter, r *http.Request) {
	var req ForwardMergeRequest
	if !decode(w, r, &req) {
		return
	}
	if !validRequest(req.Repo, req.Base) {
		http.Error(w, "expected repo as owner/name and base as a full commit SHA", http.StatusBadRequest)
		return
	}
	for _, p := range req.Pairs {
		if !shaRule.MatchString(p.From) || !shaRule.MatchString(p.To) {
			http.Error(w, "expected each pair's from and to as full commit SHAs", http.StatusBadRequest)
			return
		}
	}
	started := time.Now()
	response := ForwardMergeResponse{Answers: make([]ForwardMergeAnswer, len(req.Pairs))}
	var wg sync.WaitGroup
	for i, pair := range req.Pairs {
		wg.Go(func() {
			a := ForwardMergeAnswer{Pair: pair}
			forward, err := h.forward(r.Context(), req, pair)
			a.ForwardMergeOnly = forward
			if err != nil {
				a.Error = err.Error()
			}
			response.Answers[i] = a
		})
	}
	wg.Wait()
	failed := 0
	for _, a := range response.Answers {
		if a.Error != "" {
			failed++
			slog.Warn("merge window: a forward-merge question has no answer", "repo", req.Repo, "base", req.Base, "from", a.Pair.From, "to", a.Pair.To, "error", a.Error)
		}
	}
	slog.Info("merge window: answered forward-merge questions", "repo", req.Repo, "pairs", len(req.Pairs), "errors", failed, "duration", time.Since(started))
	respond(w, response)
}

// forward answers whether To is From plus merges alone: From is an ancestor of To, and every
// commit of From..To that Base does not hold is a merge.
func (h *handler) forward(ctx context.Context, req ForwardMergeRequest, pair ForwardMergePair) (bool, error) {
	if err := h.acquire(ctx); err != nil {
		return false, err
	}
	defer h.release()
	repo := h.repository(req.Repo)
	if err := repo.prepare(ctx, req.FetchToken, req.Base, pair.From, pair.To); err != nil {
		return false, err
	}
	repo.objects.RLock()
	defer repo.objects.RUnlock()
	g := gitRunner{repo: repo, dir: repo.dir, token: req.FetchToken}
	if _, err := g.run(ctx, nil, "merge-base", "--is-ancestor", pair.From, pair.To); err != nil {
		if exitOne(err) {
			return false, nil
		}
		return false, err
	}
	nonmerges, err := g.run(ctx, nil, "rev-list", "--no-merges", pair.From+".."+pair.To, "--not", req.Base)
	if err != nil {
		return false, fmt.Errorf("read forward-merge commits: %w", err)
	}
	return len(nonmerges) == 0, nil
}
