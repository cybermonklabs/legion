// Package conflicts implements the merge window's versioned Git conflict method.
// It depends on the standard library alone and never checks out a branch's tree.
package conflicts

import (
	"container/list"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

// MethodVersion names the method's steps. Raise it on any change to them: every answer carries
// it, and the worker's cache is keyed by it.
const MethodVersion = 1

const maxQuestions = 64

const cacheSize = 200_000

const (
	maxAnswerFiles      = 100
	maxAnswerFileBytes  = 8 << 10
	maxAnswerErrorBytes = 4 << 10
)

const maxResponseBytes = maxQuestions*(6*(maxAnswerFileBytes+maxAnswerErrorBytes)+4<<10) + 1<<10

const deadlineMargin = 5 * time.Second

// Verdict is one question's answer.
type Verdict string

const (
	// VerdictClean: landing Head adds no conflict to Protected.
	VerdictClean Verdict = "clean"
	// VerdictConflict: landing Head adds a conflict to Protected, in Answer.Files.
	VerdictConflict Verdict = "conflict"
	// VerdictChangeConflictsBase: Head, or the layer below it, cannot land on Base cleanly.
	VerdictChangeConflictsBase Verdict = "change_conflicts_base"
	// VerdictError: the worker could not judge the question, for the reason in Answer.Error. Only
	// a stack that is not up to date is cached as an error; a failed read of git is not.
	VerdictError Verdict = "error"
)

// Question asks whether landing Head, on top of Below landed on the request's Base ("" means
// nothing below), adds a conflict to Protected. Below must be an ancestor of Head: a stack that is
// not up to date is not judged.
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

func (r Request) secrets() []string { return []string{r.FetchToken} }

// Answer is one question's verdict, with the files git names for a conflict and the reason for
// an error. Files holds the first of them, sorted, within the answer's bounds; FileCount counts
// them all.
type Answer struct {
	Question  Question `json:"question"`
	Verdict   Verdict  `json:"verdict"`
	Files     []string `json:"files"`
	FileCount int      `json:"file_count"`
	Error     string   `json:"error,omitempty"`
	Method    int      `json:"method"`
}

// Response holds one answer per question, in the request's order.
type Response struct {
	Answers []Answer `json:"answers"`
}

type ForwardMergePair struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// ForwardMergeRequest asks, for each of Pairs, whether To only merges Base into From
// (ForwardMergeAnswer), in the repository Repo, whose commits the worker fetches with FetchToken,
// through Proxy where it is set.
// Deadline, an RFC 3339 time in JSON and absent when zero, is the moment the caller stops waiting
// for the response. Where it is later than the worker's clock when the request arrives, the worker
// answers by Deadline less deadlineMargin, the time the response has to reach the caller, and at
// once where that moment has passed; each pair it has not finished by then has an error answer
// that names the deadline (forwardBy). A request with no deadline, or with one already past, is
// answered once every pair is: an older client sends none, and a deadline already past says only
// that the two clocks differ. A worker that reads no deadline ignores the field, since decode
// refuses no field it does not know.
type ForwardMergeRequest struct {
	Repo       string             `json:"repo"`
	FetchToken string             `json:"fetch_token"`
	Base       string             `json:"base"`
	Pairs      []ForwardMergePair `json:"pairs"`
	Deadline   time.Time          `json:"deadline,omitzero"`
	Proxy      *Proxy             `json:"proxy,omitempty"`
}

func (r ForwardMergeRequest) secrets() []string { return r.remote().secrets() }

func (r ForwardMergeRequest) remote() remote { return remote{token: r.FetchToken, proxy: r.Proxy} }

// Proxy is the HTTPS proxy a request's git reaches the origin through, where the token is a
// placeholder the proxy swaps for a credential it holds: the secrets broker's airlock. URL carries
// the proxy's password, which is a credential, so no refusal or log names it; CA is the PEM
// certificate of the authority the proxy's certificate for the origin chains to, which git then
// trusts alone.
type Proxy struct {
	URL string `json:"url"`
	CA  string `json:"ca"`
}

func (p *Proxy) password() string {
	if p == nil {
		return ""
	}
	parsed, err := url.Parse(p.URL)
	if err != nil || parsed.User == nil {
		return ""
	}
	password, _ := parsed.User.Password()
	return password
}

func (r remote) secrets() []string { return []string{r.token, r.proxy.password()} }

func parseProxy(p *Proxy) (*Proxy, error) {
	if p == nil {
		return nil, nil
	}
	parsed, err := url.Parse(p.URL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User == nil {
		return nil, errors.New("proxy.url is no absolute http(s) URL with a host and a user (not echoed)")
	}
	if password, set := parsed.User.Password(); !set || password == "" {
		return nil, errors.New("proxy.url names no password (not echoed)")
	}
	if !x509.NewCertPool().AppendCertsFromPEM([]byte(p.CA)) {
		return nil, errors.New("proxy.ca holds no PEM certificate")
	}
	return p, nil
}

// ForwardMergeAnswer says whether From is an ancestor of To and every commit of From..To that
// Base does not hold merges Base into the branch: a two-parent merge, one parent held by Base in
// either position. BaseMergesOnly accepts each such merge whatever tree it records, so a merge
// that resolves a conflict or adds an edit counts too, but never a merge with three or more
// parents. A commit beside a Base commit its other parent already holds brings no Base commit in:
// it counts only where it records that other parent's tree, so it hides no edit.
// ForwardMergeOnly also requires each such merge's tree to be the tree a clean re-merge writes.
// ForwardMergeOnly implies BaseMergesOnly. A reader that carries an owner's acceptance across
// merges of the base can use either while a worker built before BaseMergesOnly was added still
// serves clean-merge answers.
// ConflictMerges lists every merge among From..To that Base lacks, of whose parents Base holds at
// least one, the first or a later one, and whose re-merge conflicts, writes another tree, or has
// more than two parents.
// It is read even when From is not an ancestor of To. For a conflict merge in Base..To,
// absence from this complete list proves From already contains that merge.
// Every successful answer carries a non-nil slice, so a reader can distinguish an older worker.
type ForwardMergeAnswer struct {
	Pair                  ForwardMergePair `json:"pair"`
	ForwardMergeOnly      bool             `json:"forward_merge_only"`
	BaseMergesOnly        bool             `json:"base_merges_only"`
	ConflictMerges        []string         `json:"conflict_merges"`
	Error                 string           `json:"error,omitempty"`
	baseMergesOnlyMissing bool
}

// DecidesBaseMergesOnly distinguishes an explicit answer from a worker that predates the field.
// Callers still check Error before using an answer.
func (a ForwardMergeAnswer) DecidesBaseMergesOnly() bool {
	return !a.baseMergesOnlyMissing
}

func (a *ForwardMergeAnswer) UnmarshalJSON(data []byte) error {
	type wire ForwardMergeAnswer
	var raw struct {
		wire
		BaseMergesOnly *bool `json:"base_merges_only"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*a = ForwardMergeAnswer(raw.wire)
	if raw.BaseMergesOnly == nil {
		a.baseMergesOnlyMissing = true
	} else {
		a.BaseMergesOnly = *raw.BaseMergesOnly
	}
	return nil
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
	parallel       int
	unchanged      bool
	mux            *http.ServeMux
	slots          chan struct{}
	reposMu        sync.Mutex
	repos          map[string]*repository
	cacheMu        sync.Mutex
	cache          map[cacheKey]*list.Element
	lru            list.List
	forwarding     sync.WaitGroup
	clock          deadlineClock
	observePut     func(k int, kept bool)
}

type deadlineClock interface {
	Now() time.Time
	WithDeadline(ctx context.Context, at time.Time) (context.Context, context.CancelFunc)
}

// NewHandler serves POST /v1/conflicts, /v1/forward-merges, /v1/staging and
// /v1/staging-refs/delete, and GET /livez. It has no authentication of its own, so its deployment
// admits Dispatch's pods alone.
// gitDir holds a bare, blobless clone per repository; origin is the server the clones fetch
// from; at most parallel comparisons run at once (runtime.GOMAXPROCS(0), which follows the
// container's CPU limit, when parallel is 0 or less).
func NewHandler(gitDir, origin string, parallel int) http.Handler {
	return newHandler(gitDir, origin, parallel, false)
}

// NewUnchangedHandler serves the worker's API using the original per-question conflict method
// without kept landings, kept step-2 base merges, pooled comparison directories, or batched
// merge-tree checks.
func NewUnchangedHandler(gitDir, origin string, parallel int) http.Handler {
	return newHandler(gitDir, origin, parallel, true)
}

func newHandler(gitDir, origin string, parallel int, unchanged bool) *handler {
	if parallel <= 0 {
		parallel = runtime.GOMAXPROCS(0)
	}
	dir, err := filepath.Abs(gitDir)
	if err != nil {
		dir = gitDir
	}
	h := &handler{
		gitDir:    dir,
		origin:    strings.TrimRight(origin, "/"),
		parallel:  parallel,
		unchanged: unchanged,
		slots:     make(chan struct{}, parallel),
		repos:     make(map[string]*repository),
		cache:     make(map[cacheKey]*list.Element),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /livez", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("POST /v1/conflicts", h.conflicts)
	mux.HandleFunc("POST /v1/forward-merges", h.forwardMerges)
	mux.HandleFunc("POST /v1/staging", h.stage)
	mux.HandleFunc("POST /v1/staging-refs/delete", h.deleteStagingRefs)
	h.mux = mux
	return h
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mux.ServeHTTP(w, r)
}

var repoRule = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,38}/[A-Za-z0-9_][A-Za-z0-9_.-]{0,99}$`)

var shaRule = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// CheckRepo checks GitHub's owner/name grammar and the conflict worker's clone path rules.
// The name must fit with any .git suffix it was supplied with, and callers keep that suffix as
// supplied.
func CheckRepo(repo string) error {
	_, err := parseRepo(repo)
	return err
}

func parseRepo(repo string) (string, error) {
	if !repoRule.MatchString(repo) {
		return "", errors.New("must be a GitHub owner/name (owner up to 39 characters, name up to 100), with neither part starting with '.' or '-'")
	}
	return repo, nil
}

func parseCommit(field, sha string) (string, error) {
	if !shaRule.MatchString(sha) {
		return "", fmt.Errorf("%s is not a whole commit id (40 lowercase hex digits, or 64 for a SHA-256 repository)", field)
	}
	return sha, nil
}

func parseConflicts(req Request) (Request, error) {
	if len(req.Questions) > maxQuestions {
		return Request{}, fmt.Errorf("a request carries at most %d questions, and this one carries %d", maxQuestions, len(req.Questions))
	}
	repo, err := parseRepo(req.Repo)
	if err != nil {
		return Request{}, err
	}
	base, err := parseCommit("base", req.Base)
	if err != nil {
		return Request{}, err
	}
	checked := Request{Repo: repo, FetchToken: req.FetchToken, Base: base, Questions: make([]Question, len(req.Questions))}
	for i, q := range req.Questions {
		var c Question
		if c.Head, err = parseCommit(fmt.Sprintf("questions[%d].head", i), q.Head); err != nil {
			return Request{}, err
		}
		if c.Protected, err = parseCommit(fmt.Sprintf("questions[%d].protected", i), q.Protected); err != nil {
			return Request{}, err
		}
		if q.Below != "" {
			if c.Below, err = parseCommit(fmt.Sprintf("questions[%d].below", i), q.Below); err != nil {
				return Request{}, err
			}
		}
		checked.Questions[i] = c
	}
	return checked, nil
}

func parseForwardMerges(req ForwardMergeRequest) (ForwardMergeRequest, error) {
	if len(req.Pairs) > maxQuestions {
		return ForwardMergeRequest{}, fmt.Errorf("a request carries at most %d pairs, and this one carries %d", maxQuestions, len(req.Pairs))
	}
	repo, err := parseRepo(req.Repo)
	if err != nil {
		return ForwardMergeRequest{}, err
	}
	base, err := parseCommit("base", req.Base)
	if err != nil {
		return ForwardMergeRequest{}, err
	}
	proxy, err := parseProxy(req.Proxy)
	if err != nil {
		return ForwardMergeRequest{}, err
	}
	checked := ForwardMergeRequest{Repo: repo, FetchToken: req.FetchToken, Base: base, Pairs: make([]ForwardMergePair, len(req.Pairs)), Deadline: req.Deadline, Proxy: proxy}
	for i, p := range req.Pairs {
		var c ForwardMergePair
		if c.From, err = parseCommit(fmt.Sprintf("pairs[%d].from", i), p.From); err != nil {
			return ForwardMergeRequest{}, err
		}
		if c.To, err = parseCommit(fmt.Sprintf("pairs[%d].to", i), p.To); err != nil {
			return ForwardMergeRequest{}, err
		}
		checked.Pairs[i] = c
	}
	return checked, nil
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

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "")
}

func capFiles(files []string) ([]string, int) {
	kept := make([]string, 0, min(len(files), maxAnswerFiles))
	size := 0
	for _, file := range files {
		if len(kept) == maxAnswerFiles || size+len(file) > maxAnswerFileBytes {
			break
		}
		kept = append(kept, file)
		size += len(file)
	}
	return kept, len(files)
}

func errorAnswer(q Question, err error) Answer {
	return Answer{Question: q, Verdict: VerdictError, Files: []string{}, Error: clip(err.Error(), maxAnswerErrorBytes), Method: MethodVersion}
}

func forwardErrorAnswer(pair ForwardMergePair, err error) ForwardMergeAnswer {
	return ForwardMergeAnswer{Pair: pair, Error: clip(err.Error(), maxAnswerErrorBytes)}
}

func (h *handler) conflicts(w http.ResponseWriter, r *http.Request) {
	var raw Request
	if !decode(w, r, &raw) {
		return
	}
	req, err := parseConflicts(raw)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	started := time.Now()
	response := Response{Answers: make([]Answer, len(req.Questions))}
	h.answerAll(r.Context(), req, response.Answers)
	failed := 0
	for _, a := range response.Answers {
		if a.Verdict == VerdictError {
			failed++
			slog.Warn("merge window: a conflict question has no answer", "repo", req.Repo, "base", req.Base, "below", a.Question.Below, "head", a.Question.Head, "protected", a.Question.Protected, "error", a.Error)
		}
	}
	slog.Info("merge window: answered conflict questions", "repo", req.Repo, "questions", len(req.Questions), "errors", failed, "duration", time.Since(started))
	respond(w, response)
}

func cacheKeyOf(req Request, q Question) cacheKey {
	return cacheKey{MethodVersion, req.Repo, req.Base, q.Below, q.Head, q.Protected}
}

func (h *handler) answerAll(ctx context.Context, req Request, answers []Answer) {
	pending := make([]int, 0, len(req.Questions))
	groups := make([][]string, 0, len(req.Questions))
	for i, q := range req.Questions {
		if a, ok := h.cached(cacheKeyOf(req, q)); ok {
			answers[i] = a
			continue
		}
		pending = append(pending, i)
		groups = append(groups, []string{req.Base, q.Below, q.Head, q.Protected})
	}
	if h.unchanged {
		h.eachPrepared(ctx, req.Repo, remote{token: req.FetchToken}, req.Base, groups, func(k int, err error) {
			answers[pending[k]] = errorAnswer(req.Questions[pending[k]], err)
		}, func(k int, repo *repository) {
			answers[pending[k]] = h.answer(ctx, repo, req, req.Questions[pending[k]])
		})
		return
	}
	if len(pending) == 0 {
		return
	}
	repo, err := h.repository(req.Repo)
	if err != nil {
		for _, idx := range pending {
			answers[idx] = errorAnswer(req.Questions[idx], err)
		}
		return
	}
	prepared := make([]int, 0, len(pending))
	for k, err := range repo.prepareAll(ctx, remote{token: req.FetchToken}, groups) {
		if err != nil {
			answers[pending[k]] = errorAnswer(req.Questions[pending[k]], err)
			continue
		}
		prepared = append(prepared, pending[k])
	}
	if len(prepared) == 0 {
		return
	}
	repo.enterBase(ctx, req.Base)
	h.landAll(ctx, repo, req, prepared)
	subBatches := min(len(prepared), h.parallel)
	baseSize := len(prepared) / subBatches
	extra := len(prepared) % subBatches
	var wg sync.WaitGroup
	start := 0
	for b := range subBatches {
		size := baseSize
		if b < extra {
			size++
		}
		batch := prepared[start : start+size]
		start += size
		wg.Go(func() {
			if err := h.acquire(ctx); err != nil {
				for _, idx := range batch {
					answers[idx] = errorAnswer(req.Questions[idx], err)
				}
				return
			}
			defer h.release()
			h.answerBatch(ctx, repo, req, batch, answers)
		})
	}
	wg.Wait()
}

func (h *handler) landAll(ctx context.Context, repo *repository, req Request, prepared []int) {
	keys := make([]landingKey, len(prepared))
	for k, idx := range prepared {
		q := req.Questions[idx]
		keys[k] = landingKey{base: req.Base, below: q.Below, head: q.Head}
	}
	_, missing := repo.landings.lookupBatch(keys)
	var wg sync.WaitGroup
	for _, key := range missing {
		wg.Go(func() {
			if h.acquire(ctx) != nil {
				return
			}
			defer h.release()
			repo.landOne(ctx, req.FetchToken, key)
		})
	}
	wg.Wait()
}

func (h *handler) answerBatch(ctx context.Context, repo *repository, req Request, batch []int, answers []Answer) {
	toRunIdx := make([]int, 0, len(batch))
	toRunQ := make([]Question, 0, len(batch))
	for _, idx := range batch {
		q := req.Questions[idx]
		if a, ok := h.cached(cacheKeyOf(req, q)); ok {
			answers[idx] = a
			continue
		}
		toRunIdx = append(toRunIdx, idx)
		toRunQ = append(toRunQ, q)
	}
	if len(toRunQ) == 0 {
		return
	}
	results := repo.judgeBatch(ctx, req.FetchToken, req.Base, toRunQ)
	for j, res := range results {
		q := toRunQ[j]
		answers[toRunIdx[j]] = h.finalizeAnswer(cacheKeyOf(req, q), q, res)
	}
}

func (h *handler) finalizeAnswer(key cacheKey, q Question, res judgeResult) Answer {
	if errors.Is(res.err, errStackNotUpToDate) {
		a := errorAnswer(q, res.err)
		h.remember(key, a)
		return a
	}
	if res.err != nil {
		return errorAnswer(q, res.err)
	}
	a := Answer{Question: q, Verdict: res.verdict, Method: MethodVersion}
	a.Files, a.FileCount = capFiles(res.files)
	h.remember(key, a)
	return a
}

func (h *handler) eachPrepared(ctx context.Context, name string, via remote, enter string, groups [][]string, fail func(k int, err error), answer func(k int, repo *repository)) {
	if len(groups) == 0 {
		return
	}
	repo, err := h.repository(name)
	if err != nil {
		for k := range groups {
			fail(k, err)
		}
		return
	}
	errs := repo.prepareAll(ctx, via, groups)
	if enter != "" && slices.Contains(errs, nil) {
		repo.enterBase(ctx, enter)
	}
	var wg sync.WaitGroup
	for k, err := range errs {
		if err != nil {
			fail(k, err)
			continue
		}
		wg.Go(func() {
			if err := h.acquire(ctx); err != nil {
				fail(k, err)
				return
			}
			defer h.release()
			answer(k, repo)
		})
	}
	wg.Wait()
}

func (h *handler) answer(ctx context.Context, repo *repository, req Request, q Question) Answer {
	key := cacheKeyOf(req, q)
	if a, ok := h.cached(key); ok {
		return a
	}
	verdict, files, err := repo.judgeUnchanged(ctx, req.FetchToken, req.Base, q)
	return h.finalizeAnswer(key, q, judgeResult{verdict: verdict, files: files, err: err})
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
	var raw ForwardMergeRequest
	if !decode(w, r, &raw) {
		return
	}
	req, err := parseForwardMerges(raw)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	started := time.Now()
	response := ForwardMergeResponse{Answers: h.forwardBy(r.Context(), req)}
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

func (h *handler) forwardBy(ctx context.Context, req ForwardMergeRequest) []ForwardMergeAnswer {
	now, withDeadline := time.Now, context.WithDeadline
	if h.clock != nil {
		now, withDeadline = h.clock.Now, h.clock.WithDeadline
	}
	arrived := now()
	if req.Deadline.IsZero() || !req.Deadline.After(arrived) {
		answers := make([]ForwardMergeAnswer, len(req.Pairs))
		h.forwardAll(ctx, req, func(k int, a ForwardMergeAnswer) { answers[k] = a })
		return answers
	}
	respondBy := req.Deadline.Add(-deadlineMargin)
	answers := &forwardAnswers{observe: h.observePut, answers: make([]ForwardMergeAnswer, len(req.Pairs)), answered: make([]bool, len(req.Pairs))}
	if respondBy.After(arrived) {
		work, cancel := withDeadline(ctx, respondBy)
		defer cancel()
		answers.work = work
		done := make(chan struct{})
		h.forwarding.Go(func() {
			defer close(done)
			h.forwardAll(work, req, answers.put)
		})
		select {
		case <-done:
		case <-work.Done():
		}
	}
	return answers.take(req.Pairs, req.Deadline)
}

type forwardAnswers struct {
	work     context.Context
	observe  func(k int, kept bool)
	mu       sync.Mutex
	answers  []ForwardMergeAnswer
	answered []bool
}

func (c *forwardAnswers) put(k int, a ForwardMergeAnswer) {
	c.mu.Lock()
	kept := c.work.Err() == nil
	if kept {
		c.answers[k], c.answered[k] = a, true
	}
	c.mu.Unlock()
	if c.observe != nil {
		c.observe(k, kept)
	}
}

func (c *forwardAnswers) take(pairs []ForwardMergePair, deadline time.Time) []ForwardMergeAnswer {
	c.mu.Lock()
	defer c.mu.Unlock()
	var late error
	for k, answered := range c.answered {
		if answered {
			continue
		}
		if late == nil {
			late = fmt.Errorf("the worker had not answered this pair by %s, %s before the request's deadline %s",
				deadline.Add(-deadlineMargin).Format(time.RFC3339Nano), deadlineMargin, deadline.Format(time.RFC3339Nano))
		}
		c.answers[k] = forwardErrorAnswer(pairs[k], late)
	}
	return c.answers
}

func (h *handler) forwardAll(ctx context.Context, req ForwardMergeRequest, put func(k int, a ForwardMergeAnswer)) {
	groups := make([][]string, len(req.Pairs))
	for k, pair := range req.Pairs {
		groups[k] = []string{req.Base, pair.From, pair.To}
	}
	h.eachPrepared(ctx, req.Repo, req.remote(), "", groups, func(k int, err error) {
		put(k, forwardErrorAnswer(req.Pairs[k], err))
	}, func(k int, repo *repository) {
		put(k, h.forward(ctx, repo, req, req.Pairs[k]))
	})
}

func (h *handler) forward(ctx context.Context, repo *repository, req ForwardMergeRequest, pair ForwardMergePair) ForwardMergeAnswer {
	answer, err := repo.forwardMergeOnly(ctx, req.remote(), req.Base, pair)
	if err != nil {
		return forwardErrorAnswer(pair, err)
	}
	return answer
}
