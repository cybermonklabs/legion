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

// maxQuestions is the most questions one Request, and the most pairs one ForwardMergeRequest,
// may carry.
const maxQuestions = 64

// cacheSize is how many answers the worker keeps. An answer is a fact about four immutable
// commits, so it never goes stale; a restart costs one cold evaluation.
const cacheSize = 200_000

// An answer names at most maxAnswerFiles files, of at most maxAnswerFileBytes together, and
// carries at most maxAnswerErrorBytes of error text, so one pull request's thousand conflicting
// files cannot make a response too large for its batch to be read.
const (
	maxAnswerFiles      = 100
	maxAnswerFileBytes  = 8 << 10
	maxAnswerErrorBytes = 4 << 10
)

// maxResponseBytes bounds a response's JSON: JSON escapes a byte into at most six, and 4 KiB per
// answer covers the keys, the commits and the punctuation between files.
const maxResponseBytes = maxQuestions*(6*(maxAnswerFileBytes+maxAnswerErrorBytes)+4<<10) + 1<<10

// deadlineMargin is how long before a request's deadline the worker writes its response: the time
// the response has to reach a caller whose call ends at that deadline.
const deadlineMargin = 5 * time.Second

// DeadlineMargin is deadlineMargin, for a caller that sends a request with a deadline: a request
// that reaches the worker less than DeadlineMargin before its deadline is answered at once, every
// question or pair with the deadline's error, and none of it is worked on.
const DeadlineMargin = deadlineMargin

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
// that names the deadline (answerBy). A request with no deadline, or with one already past, is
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

// password is the proxy's password, "" for none or a URL that does not parse.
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

// secrets is every credential of r: its token and its proxy's password.
func (r remote) secrets() []string { return []string{r.token, r.proxy.password()} }

// parseProxy answers p when it is nil or one git can push through: an absolute http(s) URL with a
// host and a password, and at least one PEM certificate. A refusal names the field and never its
// value.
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
	// deadlineWork counts the goroutines that run the work of comparison and forward-merge requests
	// with a deadline, work that can outlive its request's response (answerBy).
	deadlineWork sync.WaitGroup
	// clock is what answerBy reads a request's arrival on and arms its work's deadline on, both: nil
	// in every handler NewHandler and NewUnchangedHandler make, for the time package's own clock,
	// and a test's clocktest.Fake in a handler export_test.go's NewHandlerOn makes. It is set before
	// the handler serves, and never after.
	clock deadlineClock
	// observePut is nil but in a handler NewHandlerOn makes, for a test: the put of a request with a
	// deadline (deadlineAnswers.put) tells it each pair or question it was handed an answer for and
	// whether it kept that answer.
	observePut func(k int, kept bool)
	// stall is how long a lazy fetch from the origin may move less than a byte a second before git
	// gives it up (execute): defaultStall, unless SetStallBound set another before the handler
	// served. Each repository takes it when the handler makes it.
	stall time.Duration
}

// deadlineClock is the part of internal/clock's Clock, with the same signatures, that answerBy
// reads (handler.clock), so clock.Real and a clocktest.Fake fit it. The worker builds from the
// standard library alone (docker/merge-window.Dockerfile), so it imports no clock package.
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
		stall:     defaultStall,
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

// An owner starts with a letter or digit and can include an underscore for a managed user.
// Neither part starts with '.' or '-', so a clone cannot meet the worker's own directories
// and neither part reads as a Git option.
var repoRule = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,38}/[A-Za-z0-9_][A-Za-z0-9_.-]{0,99}$`)

// A commit is its whole id in lowercase hex, 40 digits in a SHA-1 repository or 64 in a SHA-256
// one: no ref name, no abbreviation, nothing an option. The same rule reads the object ids git
// prints, since a clone takes its origin's object format (repository.objectFormat). It is
// packages/contracts' COMMIT_ID_PATTERN, the rule envoy's commitid holds every Dispatch route to,
// spelled here because this package depends on the standard library alone; a test holds the two
// equal (TestTheWorkersCommitRuleIsTheSharedOne).
var shaRule = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// CheckRepo checks GitHub's owner/name grammar and the conflict worker's clone path rules.
// The name must fit with any .git suffix it was supplied with, and callers keep that suffix as
// supplied.
func CheckRepo(repo string) error {
	_, err := parseRepo(repo)
	return err
}

// parseRepo answers repo when it is exactly <owner>/<name>, and an error naming what it is not.
// Every path and git argument the worker builds from a repository comes from its answer: the
// value repoRule matched whole, as parseCommit's is the value shaRule matched, so CodeQL's
// go/command-injection query reads it as checked where it reaches git's argv (the clone's
// remote.origin.url, execute). A match on a part of repo would check another value than the one
// that flows.
func parseRepo(repo string) (string, error) {
	if !repoRule.MatchString(repo) {
		return "", errors.New("must be a GitHub owner/name (owner up to 39 characters, name up to 100), with neither part starting with '.' or '-'")
	}
	return repo, nil
}

// parseCommit answers sha when it is a whole commit id, and an error naming field when it is not.
// Every git argument the worker builds from a commit comes from its answer.
func parseCommit(field, sha string) (string, error) {
	if !shaRule.MatchString(sha) {
		return "", fmt.Errorf("%s is not a whole commit id (40 lowercase hex digits, or 64 for a SHA-256 repository)", field)
	}
	return sha, nil
}

// parseConflicts answers req with every field checked, or the first field's error.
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

// parseForwardMerges answers req with every field checked, or the first field's error.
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

// clip cuts s to at most n bytes, at a character boundary.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "")
}

// capFiles answers the first of files, sorted, within an answer's bounds, and how many there are.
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

// answerAll hands put each question's answer, from several goroutines at once, cached answers
// first, before asking Git for the remaining questions. Once the clone holds the request's
// commits, it readies the repository's base for the request (enterBase). It then lands each
// distinct (below, head) of the prepared questions (landAll), each in a slot of its own and as
// many at once as there are slots, because a sub-batch lands its questions' heads one after
// another: left to the sub-batches, a request's heads would land serially, and a sub-batch whose
// head another sub-batch is landing would hold its slot while it waits for that landing. It then
// splits the questions into parallel sub-batches, each of which takes a slot as one frees: with as
// many sub-batches as slots, every request in flight has sub-batches waiting, so a slot whose
// sub-batch ends takes the next waiting one instead of idling while the request it served waits on
// its slowest sub-batch. Each sub-batch hands put its answers as it ends, so a request answered by
// its deadline (answerBy) keeps the answers of every sub-batch that ended by then.
func (h *handler) answerAll(ctx context.Context, req Request, put func(k int, a Answer)) {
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
	repo, err := h.repository(req.Repo)
	if err != nil {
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

// landAll keeps, in repo's kept landings, the landing of each prepared question that repo does
// not keep yet, each landing within a comparison slot of its own. A landing that fails is not
// kept, so the sub-batch that judges its question lands it again and answers its error.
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

// answerBatch judges one sub-batch of prepared questions within a held comparison slot, re-checking
// the answer cache first in case another request populated it while waiting for the slot, and hands
// put each answer the moment it is final (judgeBatch).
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
	repo.judgeBatch(ctx, req.FetchToken, req.Base, toRunQ, func(j int, res judgeResult) {
		q := toRunQ[j]
		put(toRunIdx[j], h.finalizeAnswer(cacheKeyOf(req, q), q, res))
	})
}

// finalizeAnswer converts a judge result into an Answer and caches definitive outcomes
// (including errStackNotUpToDate, which is a fact about the commits; transient errors are not cached).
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

// eachPrepared fetches, together, the commits of groups that the clone of name lacks. Where enter
// is not "" and the clone then holds some group's commits, it readies the repository's base for a
// request at enter (enterBase): a comparison request names its base there, and a forward-merge
// request names none, since its answers read no kept result. It then calls answer with each group
// whose commits the clone holds, all at once, each within a comparison slot. It calls fail with
// the error of each group it could not prepare or that found no slot. With no groups it makes no
// clone.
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

// answer judges q within the comparison slot eachPrepared holds, unless another request cached
// its answer while this one waited for the slot, and caches the answer. A stack that is not up to
// date is a fact about its commits, so its error is cached too; any other error is not, and the
// next request asks git again.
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

// forwardMerges answers a forward-merge request's pairs (answerBy), and logs each pair it has no
// answer for and how long the answers took, up to the moment the response is written.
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

// answerBy answers each of n pairs or questions, in the request's order, by deadline as Request and
// ForwardMergeRequest say: all hands put each one's index and answer once, from several goroutines
// at once, and late makes the error answer of each one that has none by then. It reads the moment
// the request arrived, and makes the context that ends at the moment to answer by, on h.clock.
// Where it has a moment to answer by still ahead, the work, prepareAll's fetch included, runs on a
// goroutine of its own (h.deadlineWork), under that context: work that still waits for the fetch
// lock, the store, a comparison slot, another request's landing, merge or re-merge of the same
// commits, or a git, is off the response's path, and stops at its next point of cancellation. The
// answers are taken (deadlineAnswers) once every one has an answer or that context has ended,
// whichever comes first. what names one of them, "pair" or "question", in late's error.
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
	answers := &deadlineAnswers[A]{observe: h.observePut, answers: make([]A, n), answered: make([]bool, n)}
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

// deadlineAnswers collects the answers of a request's pairs or questions from its work, which runs
// under work and can go on after the response is written (answerBy). An answer counts only where
// put has it while work is live: once work has ended, an answer comes too late, the error of the
// work that end stopped among them, and its pair or question has the error answer that names the
// deadline (take).
type deadlineAnswers[A any] struct {
	// work is the work's context, nil where no work runs, and then nothing puts.
	work context.Context
	// observe is the handler's observePut, nil in production.
	observe  func(k int, kept bool)
	mu       sync.Mutex
	answers  []A
	answered []bool
}

// put keeps a, the answer of pair or question k, unless work has ended. It reads work's end under
// the lock take holds, and work that work's end stopped answers that end only once work.Err()
// reports it, so put drops such an answer whether it comes before take or after. Once it has let
// the lock go, it tells observe, where set, whether it kept a: what observe does decides nothing
// put keeps, and holds up neither take nor another put.
func (c *deadlineAnswers[A]) put(k int, a A) {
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

// take answers each answer, in order, with late's error answer for each pair or question that has
// none, naming deadline, the request's, and the moment the worker answers by; it makes that error
// once, at the first such one, naming it as what. Its caller calls it once the work has returned or
// work has ended, so put writes nothing after it, and that caller reads the answers with no lock.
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

// forwardAll answers each pair of req at req.Base, handing put each pair's index and answer once,
// from several goroutines at once. It fetches the commits of each pair and of the base, and
// moves no recorded base (enterBase): a forward-merge answer reads req.Base alone, and its
// re-merge verdicts are kept by merge SHA, so it needs no kept result of a base. The evaluator
// asks a stacked layer's pairs at the head of the layer below it, which need not descend from the
// recorded base: a move there would clear every comparison's kept results, and the next
// comparison would move the base back.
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
