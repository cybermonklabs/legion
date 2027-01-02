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
	"syscall"
	"time"

	"github.com/sjawhar/envoy/commitid"
)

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

const DeadlineMargin = deadlineMargin

type Verdict string

const (
	VerdictClean               Verdict = "clean"
	VerdictConflict            Verdict = "conflict"
	VerdictChangeConflictsBase Verdict = "change_conflicts_base"
	VerdictError               Verdict = "error"
)

type Question struct {
	Below     string `json:"below"`
	Head      string `json:"head"`
	Protected string `json:"protected"`
}

// Request asks Questions about the repository Repo at Base, whose commits the worker fetches with
// FetchToken. Deadline, an RFC 3339 time in JSON and absent when zero, is the moment the caller
// stops waiting for the response, as ForwardMergeRequest's is: where it is later than the worker's
// clock when the request arrives, the worker answers by Deadline less deadlineMargin, and at once
// where that moment has passed, and each question it has not answered by then has an error answer
// that names the deadline (answerBy). The worker keeps no such answer, and the window keeps none
// either, so the next request asks the question again. A request with no deadline, or with one
// already past, is answered once every question is. The client sends Deadline as the caller sets
// it and reads no deadline of its context: the window sets the one its own clock gives its pass.
type Request struct {
	Repo       string     `json:"repo"`
	FetchToken string     `json:"fetch_token"`
	Base       string     `json:"base"`
	Questions  []Question `json:"questions"`
	Deadline   time.Time  `json:"deadline,omitzero"`
}

func (r Request) secrets() []string { return []string{r.FetchToken} }

type Answer struct {
	Question  Question `json:"question"`
	Verdict   Verdict  `json:"verdict"`
	Files     []string `json:"files"`
	FileCount int      `json:"file_count"`
	Error     string   `json:"error,omitempty"`
	Method    int      `json:"method"`
}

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
	Deadline   time.Time          `json:"deadline,omitzero"`
	Proxy      *Proxy             `json:"proxy,omitempty"`
}

func (r ForwardMergeRequest) secrets() []string { return r.remote().secrets() }

func (r ForwardMergeRequest) remote() remote { return remote{token: r.FetchToken, proxy: r.Proxy} }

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

type ForwardMergeAnswer struct {
	Pair                  ForwardMergePair `json:"pair"`
	ForwardMergeOnly      bool             `json:"forward_merge_only"`
	BaseMergesOnly        bool             `json:"base_merges_only"`
	ConflictMerges        []string         `json:"conflict_merges"`
	Error                 string           `json:"error,omitempty"`
	baseMergesOnlyMissing bool
}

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
	gitSpace       func() error
	subBatches     int
	unchanged      bool
	mux            *http.ServeMux
	slots          chan struct{}
	reviewSlots    chan struct{}
	reposMu        sync.Mutex
	repos          map[string]*repository
	cacheMu        sync.Mutex
	cache          map[cacheKey]*list.Element
	lru            list.List
	deadlineWork   sync.WaitGroup
	clock          deadlineClock
	stall          time.Duration
	relay          string
	maintenanceEnd context.Context
	endMaintenance context.CancelFunc
	maintenanceMu  sync.RWMutex
	workerHooks
}

type deadlineClock interface {
	Now() time.Time
	WithDeadline(ctx context.Context, at time.Time) (context.Context, context.CancelFunc)
}

// NewHandler serves the conflict worker's API over git repositories that it keeps in gitDir and
// fetches from origin. A parallel of 0 or less is GOMAXPROCS.
//
// Questions that need one result at one time share its computation, by a flight of its own
// (memoCache.get) and not by singleflight: the leader computes under the locks and the slot that its
// own goroutine holds, and a waiter leaves on its own context, or computes for itself once the
// leader's context ended. singleflight's Do would keep each waiter until the end, and its DoChan
// computes on a goroutine that can outlive what the leader holds.
func NewHandler(gitDir, origin string, parallel int, options ...Option) http.Handler {
	h := newHandler(gitDir, origin, parallel, false)
	for _, option := range options {
		option(h)
	}
	return h
}

// An Option changes a handler that NewHandler or NewDiskGuardedHandler makes.
type Option func(*handler)

// SubBatches has the handler split a request's conflict questions into at most n sub-batches
// instead of one per comparison slot. Each sub-batch holds one slot and starts its own git
// processes for the steps of all its questions, so fewer, larger sub-batches start fewer git
// processes per question; a client then keeps more requests in flight to fill the slots. n of 0
// or less keeps one sub-batch per slot.
func SubBatches(n int) Option {
	return func(h *handler) {
		if n > 0 {
			h.subBatches = n
		}
	}
}

func NewDiskGuardedHandler(gitDir, origin string, parallel int, options ...Option) http.Handler {
	h := newHandler(gitDir, origin, parallel, false)
	h.gitSpace = func() error { return checkGitVolume(h.gitDir, syscall.Statfs) }
	for _, option := range options {
		option(h)
	}
	return h
}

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
		gitDir:      dir,
		origin:      strings.TrimRight(origin, "/"),
		unchanged:   unchanged,
		slots:       make(chan struct{}, parallel),
		reviewSlots: make(chan struct{}, parallel),
		repos:       make(map[string]*repository),
		cache:       make(map[cacheKey]*list.Element),
		stall:       defaultStall,
		subBatches:  parallel,
	}
	h.maintenanceEnd, h.endMaintenance = context.WithCancel(context.Background())
	mux := http.NewServeMux()
	mux.HandleFunc("GET /livez", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("POST /v1/conflicts", h.conflicts)
	mux.HandleFunc("POST /v1/forward-merges", h.forwardMerges)
	mux.HandleFunc("POST /v1/file-list-bases", h.fileListBases)
	mux.HandleFunc("POST /v1/ancestry", h.ancestry)
	mux.HandleFunc("POST /v1/review-comparison", h.reviewComparison)
	mux.HandleFunc("POST /v1/staging", h.stage)
	mux.HandleFunc("POST /v1/staging-refs/delete", h.deleteStagingRefs)
	h.mux = mux
	return h
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mux.ServeHTTP(w, r)
}

const repoPattern = `^[A-Za-z0-9][A-Za-z0-9_-]{0,38}/[A-Za-z0-9_][A-Za-z0-9_.-]{0,99}$`

func CheckRepo(repo string) error {
	_, err := ParseRepo(repo)
	return err
}

func ParseRepo(repo string) (string, error) {
	if !regexp.MustCompile(repoPattern).MatchString(repo) {
		return "", errors.New("must be a GitHub owner/name (owner up to 39 characters, name up to 100), with neither part starting with '.' or '-'")
	}
	return repo, nil
}

func parseCommit(field, sha string) (string, error) {
	if !commitid.Valid(sha) {
		return "", fmt.Errorf("%s is not a whole commit id (%s)", field, commitid.Words)
	}
	return sha, nil
}

func parseConflicts(req Request) (Request, error) {
	if len(req.Questions) > maxQuestions {
		return Request{}, fmt.Errorf("a request carries at most %d questions, and this one carries %d", maxQuestions, len(req.Questions))
	}
	repo, err := ParseRepo(req.Repo)
	if err != nil {
		return Request{}, err
	}
	base, err := parseCommit("base", req.Base)
	if err != nil {
		return Request{}, err
	}
	checked := Request{Repo: repo, FetchToken: req.FetchToken, Base: base, Questions: make([]Question, len(req.Questions)), Deadline: req.Deadline}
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
	repo, err := ParseRepo(req.Repo)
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
	response := Response{Answers: answerBy(r.Context(), h, req.Deadline, len(req.Questions), "question",
		func(ctx context.Context, put func(k int, a Answer)) { h.answerAll(ctx, req, put) },
		func(k int, err error) Answer { return errorAnswer(req.Questions[k], err) })}
	failed := 0
	for _, a := range response.Answers {
		if a.Verdict == VerdictError {
			failed++
			slog.Warn("merge window: a conflict question has no answer", "repo", req.Repo, "base", req.Base, "below", a.Question.Below, "head", a.Question.Head, "protected", a.Question.Protected, "error", a.Error)
		}
	}
	slog.Info("merge window: answered conflict questions", "repo", req.Repo, "questions", len(req.Questions), "errors", failed, "duration", time.Since(started), "deadline", req.Deadline.UTC().Format(time.RFC3339Nano))
	respond(w, response)
}

func cacheKeyOf(req Request, q Question) cacheKey {
	return cacheKey{MethodVersion, req.Repo, req.Base, q.Below, q.Head, q.Protected}
}

type WorkerPhaseKey struct{}

func startWorkerPhase(ctx context.Context, phase string) func() {
	record, _ := ctx.Value(WorkerPhaseKey{}).(func(string, time.Duration))
	if record == nil {
		return func() {}
	}
	started := time.Now()
	return func() { record(phase, time.Since(started)) }
}

func (h *handler) answerAll(ctx context.Context, req Request, put func(k int, a Answer)) {
	defer startWorkerPhase(ctx, "answer")()
	pending := make([]int, 0, len(req.Questions))
	groups := make([][]string, 0, len(req.Questions))
	for i, q := range req.Questions {
		if a, ok := h.cached(cacheKeyOf(req, q)); ok {
			put(i, a)
			continue
		}
		pending = append(pending, i)
		groups = append(groups, []string{req.Base, q.Below, q.Head, q.Protected})
	}
	if h.unchanged {
		h.eachPrepared(ctx, req.Repo, remote{token: req.FetchToken}, req.Base, groups, func(k int, err error) {
			put(pending[k], errorAnswer(req.Questions[pending[k]], err))
		}, func(k int, repo *repository) {
			put(pending[k], h.answer(ctx, repo, req, req.Questions[pending[k]]))
		})
		return
	}
	if len(pending) == 0 {
		return
	}
	prepare := startWorkerPhase(ctx, "prepare")
	repo, err := h.repository(req.Repo)
	if err != nil {
		prepare()
		for _, idx := range pending {
			put(idx, errorAnswer(req.Questions[idx], err))
		}
		return
	}
	prepared := make([]int, 0, len(pending))
	for k, err := range repo.prepareAll(ctx, remote{token: req.FetchToken}, groups) {
		if err != nil {
			put(pending[k], errorAnswer(req.Questions[pending[k]], err))
			continue
		}
		prepared = append(prepared, pending[k])
	}
	prepare()
	if len(prepared) == 0 {
		return
	}
	enter := startWorkerPhase(ctx, "enter")
	h.runBeforeBaseEntered(req)
	repo.enterBase(ctx, req.Base)
	enter()
	land := startWorkerPhase(ctx, "land")
	h.landAll(ctx, repo, req, prepared)
	land()
	defer startWorkerPhase(ctx, "judge")()
	subBatches := min(len(prepared), h.subBatches)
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
					put(idx, errorAnswer(req.Questions[idx], err))
				}
				return
			}
			defer h.release()
			h.answerBatch(ctx, repo, req, batch, put)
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

func (h *handler) answerBatch(ctx context.Context, repo *repository, req Request, batch []int, put func(k int, a Answer)) {
	toRunIdx := make([]int, 0, len(batch))
	toRunQ := make([]Question, 0, len(batch))
	for _, idx := range batch {
		q := req.Questions[idx]
		if a, ok := h.cached(cacheKeyOf(req, q)); ok {
			put(idx, a)
			continue
		}
		toRunIdx = append(toRunIdx, idx)
		toRunQ = append(toRunQ, q)
	}
	if len(toRunQ) == 0 {
		return
	}
	repo.judgeBatch(ctx, req.FetchToken, req.Base, toRunQ, req.Deadline.IsZero(), func(j int, res judgeResult) {
		q := toRunQ[j]
		put(toRunIdx[j], h.finalizeAnswer(cacheKeyOf(req, q), q, res))
	})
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
	response := ForwardMergeResponse{Answers: answerBy(r.Context(), h, req.Deadline, len(req.Pairs), "pair",
		func(ctx context.Context, put func(k int, a ForwardMergeAnswer)) { h.forwardAll(ctx, req, put) },
		func(k int, err error) ForwardMergeAnswer { return forwardErrorAnswer(req.Pairs[k], err) })}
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

func answerBy[A any](ctx context.Context, h *handler, deadline time.Time, n int, what string, all func(ctx context.Context, put func(k int, a A)), late func(k int, err error) A) []A {
	now, withDeadline := time.Now, context.WithDeadline
	if h.clock != nil {
		now, withDeadline = h.clock.Now, h.clock.WithDeadline
	}
	arrived := now()
	if deadline.IsZero() || !deadline.After(arrived) {
		answers := make([]A, n)
		all(ctx, func(k int, a A) { answers[k] = a })
		return answers
	}
	respondBy := deadline.Add(-deadlineMargin)
	answers := &deadlineAnswers[A]{hooks: h.workerHooks, answers: make([]A, n), answered: make([]bool, n)}
	if respondBy.After(arrived) {
		work, cancel := withDeadline(ctx, respondBy)
		defer cancel()
		answers.work = work
		done := make(chan struct{})
		h.deadlineWork.Go(func() {
			defer close(done)
			all(work, answers.put)
		})
		select {
		case <-done:
		case <-work.Done():
		}
	}
	return answers.take(deadline, what, late)
}

type deadlineAnswers[A any] struct {
	work     context.Context
	hooks    workerHooks
	mu       sync.Mutex
	answers  []A
	answered []bool
}

func (c *deadlineAnswers[A]) put(k int, a A) {
	c.mu.Lock()
	kept := c.work.Err() == nil
	if kept {
		c.answers[k], c.answered[k] = a, true
	}
	c.mu.Unlock()
	c.hooks.runAfterPut(k, kept)
}

func (c *deadlineAnswers[A]) take(deadline time.Time, what string, late func(k int, err error) A) []A {
	c.mu.Lock()
	defer c.mu.Unlock()
	var lateErr error
	for k, answered := range c.answered {
		if answered {
			continue
		}
		if lateErr == nil {
			lateErr = fmt.Errorf(LateAnswerPrefix+"%s by %s, %s before the request's deadline %s",
				what, deadline.Add(-deadlineMargin).Format(time.RFC3339Nano), deadlineMargin, deadline.Format(time.RFC3339Nano))
		}
		c.answers[k] = late(k, lateErr)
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
