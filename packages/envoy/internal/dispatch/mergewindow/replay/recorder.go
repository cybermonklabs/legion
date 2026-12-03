package replay

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"time"
)

// This file holds RecordWindow, the recorder of one past window: the two readers it reads GitHub
// and Dispatch through, its retries and its rate-limit reserve. recorder_github.go reads GitHub's
// history of the window's pull requests and of the default branch, recorder_dispatch.go reads
// Dispatch's attribution of them and its issues' fields over time from Dispatch's cheap routes
// alone: the event logs, the resolve and the projects. The recorder fills every field of the
// record but Commits, Paths, Answers and ForwardMerges: Collect finds the questions the replay
// asks, and Fold adds the worker's answers to them.

// GitHubReader sends one GraphQL query, or one REST GET, to GitHub and answers its JSON. The
// command's reader runs `gh api graphql --input -` and `gh api -i <path>`, so no token passes
// through it.
type GitHubReader interface {
	// GraphQL answers the "data" member of query's answer; an answer that carries GraphQL errors
	// is an error naming their messages.
	GraphQL(ctx context.Context, query string, variables map[string]any) (json.RawMessage, error)
	// REST answers the body of a GET of path (below the API's root, with its query string) and
	// the path of its Link rel="next" in the same form, "" for none.
	REST(ctx context.Context, path string) (body json.RawMessage, next string, err error)
}

// DispatchReader sends one GET under /api/v1 to Dispatch and answers its JSON. The command's
// reader runs `dispatch api --path`. The recorder sends it three routes and no other, none with
// as_of: GET /api/v1/issues/<KEY>/events, GET /api/v1/issues/resolve?ref=<repo>#<n> and
// GET /api/v1/projects. Where Dispatch answers 404 its error wraps ErrNotFound.
type DispatchReader interface {
	Get(ctx context.Context, path string) (json.RawMessage, error)
}

// ErrNotFound is what a DispatchReader's error wraps where Dispatch answers 404: an issue
// reference that names no issue, or an issue key that no issue holds.
var ErrNotFound = errors.New("not found")

// RecordOptions tunes RecordWindow.
type RecordOptions struct {
	// Reserve is the GraphQL rate-limit points the recorder leaves to the token's other readers:
	// where an answer's rateLimit.remaining is below it, the recorder waits until the answer's
	// rateLimit.resetAt before it reads on. 0 is 40% of the answer's limit.
	Reserve int
	// ReserveFraction, when Reserve <= 0 and ReserveFraction > 0, is the fraction of
	// rateLimit.limit left to the token's other readers (0 < ReserveFraction < 1).
	// When both Reserve and ReserveFraction are 0, 40% of the limit is reserved.
	ReserveFraction float64
	// Wait waits until a time: a rate limit's reset, or the backoff of a failed read. Nil waits on
	// the wall clock.
	Wait func(ctx context.Context, until time.Time) error
	// Now is the recorder's clock, which gives ReadAt and each backoff's start. Nil is time.Now.
	Now func() time.Time
	// Log logs each phase and wait; nil logs nothing.
	Log *slog.Logger
	// Concurrency is how many independent GitHub reads may run at once: per-pull-request queries
	// and their pages, and batched check runs. Population and activity walks, and the reads of a
	// break in a branch's activity (the default branch's history, a pull request's commits),
	// always run sequentially. <= 1 runs sequentially. The recorded output is the same whatever
	// Concurrency and DispatchConcurrency are. When either is > 1, Wait and Now may be called
	// concurrently.
	Concurrency int
	// DispatchConcurrency is how many Dispatch reads (the resolves and the issues' event logs)
	// may run at once; GitHub reads keep Concurrency. <= 1 runs them sequentially; the command's
	// default is 2. Dispatch reads go through DispatchReader from this many goroutines at once.
	DispatchConcurrency int
	// DispatchPace is the least time between the starts of two Dispatch reads, kept on Now and
	// Wait; each send of a read, a retry too, is one read. 0 is no pace; the command's default is
	// 250ms.
	DispatchPace time.Duration
}

const (
	// readAttempts is how many times the recorder sends a read before its fact is unread: the
	// first send and three more, each after a backoff twice the last, from firstBackoff.
	readAttempts = 4
	firstBackoff = time.Second
)

// recorder is one RecordWindow's state.
type recorder struct {
	gh          GitHubReader
	d           DispatchReader
	opt         RecordOptions
	owner, name string
	rec         *Record
	// defaultHead is the default branch's head as GitHub answered it at ReadAt.
	defaultHead string
	// pulls is the population, by number.
	pulls []*pullRead
	// activity is the repository activity of each ref, oldest first, and coverage the time of the
	// oldest item the walk read: before it the activity says nothing.
	activity map[string][]activityItem
	coverage time.Time
	// issues is each issue read with its ancestors, wanted the keys still to read, and named the
	// keys a pull request's resolve, an attribution move or an issue's parent names: of these
	// the record must hold an issue, where the keys only a branch, a title or a body trailer
	// names are dropped where Dispatch holds no issue of them.
	issues map[string]*issueRead
	wanted []string
	named  map[string]bool
	// pacer spaces the starts of the Dispatch reads (RecordOptions.DispatchPace).
	pacer *dispatchPacer
	// moves is each issue.pull_request_attribution_changed event of the issues read, by pull
	// request number.
	moves  map[int][]attributionMove
	notes  []string
	unread []Unread
	// phaseCounts holds counts reported by phases at their end (for progress logging only).
	activityItems   int
	checkHeads      int
	checkBatches    int
	resolveAttempts int
}

// dispatchPacer keeps the least time between the starts of the Dispatch reads, shared by every
// task of one recording.
type dispatchPacer struct {
	mu sync.Mutex
	// next is the earliest start of the next read.
	next time.Time
}

// RecordWindow records the window [from, to) of repo (owner/name) from GitHub's history and
// Dispatch's event logs: the pull requests open at some time in it with their heads, push times,
// reviews, required checks' runs, merge queue stays, base and draft and title changes, states and
// native stacks; the default branch's head over time; Dispatch's attribution of each pull request
// over time, and each attributed issue's fields over time with its ancestors'. Where GitHub's
// repository activity misses a move of the default branch, it fills the gap from the branch's
// first-parent history and the merged pull requests whose merge commits it holds; where it misses
// a move of a pull request's branch, it narrows the gap by the first pull_request check suite of
// the commit the branch moved to (reading it by oid where the pull request's commits no longer
// list it). It reads Dispatch by the event logs, the resolve of each pull
// request (once, as of now) and the projects, never by an issue's own route or as of a time. A
// read that fails is sent again three times, with backoff; then its fact is an Unread over the
// span it covers. An answer no retry mends (a stalled cursor, an activity page out of order, a
// search over its cap) is refused, and so is a failed read of the population or the default
// branch's activity, which no record can stand without. The record it answers passes Validate;
// its Commits, Paths, Answers and ForwardMerges are empty (Fold fills them).
func RecordWindow(ctx context.Context, gh GitHubReader, d DispatchReader, repo string, from, to time.Time, opt RecordOptions) (*Record, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return nil, fmt.Errorf("the repository %q is not owner/name", repo)
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.Wait == nil {
		opt.Wait = waitUntil
	}
	from, to = from.UTC(), to.UTC()
	readAt := opt.Now().UTC()
	switch {
	case !from.Before(to):
		return nil, fmt.Errorf("the window's start %s is not before its end %s", stamp(from), stamp(to))
	case to.After(readAt):
		return nil, fmt.Errorf("the window ends at %s, after the read at %s: a record holds a past window", stamp(to), stamp(readAt))
	case opt.ReserveFraction < 0 || opt.ReserveFraction >= 1 || math.IsNaN(opt.ReserveFraction):
		return nil, fmt.Errorf("the reserve fraction %v is outside [0, 1)", opt.ReserveFraction)
	}
	r := &recorder{
		gh: gh, d: d, opt: opt, owner: owner, name: name,
		rec:    &Record{Version: RecordVersion, Repo: repo, From: from, To: to, ReadAt: readAt},
		pacer:  &dispatchPacer{},
		issues: map[string]*issueRead{}, named: map[string]bool{}, moves: map[int][]attributionMove{},
	}
	steps := []struct {
		phase  string
		what   string
		read   func(context.Context) error
		counts func() []any
	}{
		{"population", "the pull requests", r.readPopulation, func() []any {
			return []any{"pulls", len(r.pulls)}
		}},
		{"pull requests", "the pull requests' histories", r.readPulls, func() []any {
			return []any{"pulls", len(r.pulls), "unread", len(r.unread)}
		}},
		{"rules", "the required checks", r.readRequiredChecks, func() []any {
			return []any{"required_checks", len(r.rec.RequiredChecks)}
		}},
		{"activity", "the repository activity", r.readActivity, func() []any {
			return []any{"items", r.activityItems, "main_heads", len(r.rec.Main)}
		}},
		{"checks", "the check runs", r.readCheckRuns, func() []any {
			return []any{"heads", r.checkHeads, "batches", r.checkBatches}
		}},
		{"attribution", "Dispatch's attribution", r.readAttribution, func() []any {
			return []any{"pulls", len(r.pulls), "resolves", r.resolveAttempts, "issues_wanted", len(r.wanted)}
		}},
		{"issues", "the Dispatch issues", r.readIssues, func() []any {
			return []any{"issues", len(r.issues), "unread", len(r.unread)}
		}},
		{"projects", "the Dispatch projects", r.readProjects, func() []any {
			return []any{"projects", len(r.rec.Projects)}
		}},
	}
	for _, step := range steps {
		started := time.Now()
		r.logInfo("recording phase started", "phase", step.phase)
		if err := step.read(ctx); err != nil {
			return nil, fmt.Errorf("record %s from %s to %s: read %s: %w", repo, stamp(from), stamp(to), step.what, err)
		}
		attrs := append([]any{"phase", step.phase, "seconds", roundSeconds(time.Since(started))}, step.counts()...)
		r.logInfo("recording phase finished", attrs...)
	}
	r.finish()
	if err := r.rec.Validate(); err != nil {
		return nil, fmt.Errorf("record %s from %s to %s: the record fails its own validation: %w", repo, stamp(from), stamp(to), err)
	}
	return r.rec, nil
}

// recordRefusal is an answer the recorder refuses outright: one no retry mends. RecordWindow
// answers it as its error.
type recordRefusal struct{ err error }

func (r recordRefusal) Error() string { return r.err.Error() }
func (r recordRefusal) Unwrap() error { return r.err }

// refuse is a recordRefusal saying what was refused.
func refuse(format string, args ...any) error { return recordRefusal{fmt.Errorf(format, args...)} }

// fatal is whether err ends the record: a recordRefusal, or the end of ctx.
func fatal(ctx context.Context, err error) bool {
	var refused recordRefusal
	return errors.As(err, &refused) || ctx.Err() != nil
}

// try sends read until it succeeds, readAttempts times at most, waiting a backoff between sends.
// An answer of ErrNotFound, a refusal and the end of ctx end it at once.
func (r *recorder) try(ctx context.Context, read func() error) error {
	backoff := firstBackoff
	for attempt := 1; ; attempt++ {
		err := read()
		if err == nil || errors.Is(err, ErrNotFound) || fatal(ctx, err) {
			return err
		}
		if attempt == readAttempts {
			return fmt.Errorf("%d reads failed, the last with: %w", readAttempts, err)
		}
		if err := r.wait(ctx, r.opt.Now().Add(backoff)); err != nil {
			return err
		}
		backoff *= 2
	}
}

// wait waits until until.
func (r *recorder) wait(ctx context.Context, until time.Time) error {
	return r.opt.Wait(ctx, until)
}

// waitUntil is the wall clock's wait.
func waitUntil(ctx context.Context, until time.Time) error {
	timer := time.NewTimer(time.Until(until))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// rateLimit is the rateLimit member every query of the recorder selects.
type rateLimit struct {
	Cost      int       `json:"cost"`
	Limit     int       `json:"limit"`
	Remaining int       `json:"remaining"`
	ResetAt   time.Time `json:"resetAt"`
}

// rateLimitSelection is the selection of rateLimit each query begins with.
const rateLimitSelection = `rateLimit{cost limit remaining resetAt} `

// graphQL sends query with variables (try) and decodes its data into out, then keeps the reserve:
// where the answer's remaining points are below it, it waits for the limit's reset.
func (r *recorder) graphQL(ctx context.Context, query string, variables map[string]any, out any) error {
	var limit struct {
		RateLimit *rateLimit `json:"rateLimit"`
	}
	err := r.try(ctx, func() error {
		data, err := r.gh.GraphQL(ctx, query, variables)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(data, &limit); err != nil {
			return fmt.Errorf("decode GitHub's answer: %w", err)
		}
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("decode GitHub's answer: %w", err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if limit.RateLimit == nil {
		return refuse("GitHub's answer holds no rateLimit")
	}
	return r.reserve(ctx, *limit.RateLimit)
}

// reserve waits for the rate limit's reset where its remaining points are below the reserve.
func (r *recorder) reserve(ctx context.Context, limit rateLimit) error {
	keep := r.opt.Reserve
	if keep <= 0 {
		if r.opt.ReserveFraction > 0 {
			keep = int(math.Round(float64(limit.Limit) * r.opt.ReserveFraction))
		} else {
			keep = limit.Limit * 2 / 5
		}
	}
	if limit.Remaining >= keep {
		return nil
	}
	if r.opt.Log != nil {
		r.opt.Log.Info("GitHub's rate limit is below the recorder's reserve: waiting for its reset",
			"remaining", limit.Remaining, "reserve", keep, "reset", limit.ResetAt)
	}
	return r.wait(ctx, limit.ResetAt)
}

// rest sends a GET of path (try) and decodes its body into out, answering its next page's path.
func (r *recorder) rest(ctx context.Context, path string, out any) (string, error) {
	var next string
	err := r.try(ctx, func() error {
		body, n, err := r.gh.REST(ctx, path)
		if err != nil {
			return err
		}
		next = n
		if err := json.Unmarshal(body, out); err != nil {
			return fmt.Errorf("decode GitHub's answer to %s: %w", path, err)
		}
		return nil
	})
	return next, err
}

// get sends a Dispatch GET of path (try, each send paced) and decodes its answer into out.
func (r *recorder) get(ctx context.Context, path string, out any) error {
	return r.try(ctx, func() error {
		if err := r.pace(ctx); err != nil {
			return err
		}
		body, err := r.d.Get(ctx, path)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(body, out); err != nil {
			return fmt.Errorf("decode Dispatch's answer to %s: %w", path, err)
		}
		return nil
	})
}

// pace waits, where DispatchPace is set, until the least time since the start of the read before
// has passed, and holds this read's start.
func (r *recorder) pace(ctx context.Context) error {
	if r.opt.DispatchPace <= 0 {
		return nil
	}
	now := r.opt.Now()
	r.pacer.mu.Lock()
	start := latest(now, r.pacer.next)
	r.pacer.next = start.Add(r.opt.DispatchPace)
	r.pacer.mu.Unlock()
	if !start.After(now) {
		return nil
	}
	return r.wait(ctx, start)
}

// logInfo emits an Info log line when opt.Log is set. Callers pass only phase names, counts, and
// elapsed durations: never commit SHAs, titles, bodies, or query text.
func (r *recorder) logInfo(msg string, args ...any) {
	if r.opt.Log != nil {
		r.opt.Log.Info(msg, args...)
	}
}

func roundSeconds(d time.Duration) float64 {
	return math.Round(d.Seconds()*100) / 100
}

// concurrency returns the bounded worker count for GitHub read phases, at least 1.
func (r *recorder) concurrency() int {
	if r.opt.Concurrency <= 1 {
		return 1
	}
	return r.opt.Concurrency
}

// dispatchConcurrency returns the bounded worker count for Dispatch read phases, at least 1.
func (r *recorder) dispatchConcurrency() int {
	if r.opt.DispatchConcurrency <= 1 {
		return 1
	}
	return r.opt.DispatchConcurrency
}

// task returns a shallow copy of r with empty notes and unread buffers so an independent read job
// can record findings without touching shared slices; join appends them back to r in order.
func (r *recorder) task() *recorder {
	sub := *r
	sub.notes = nil
	sub.unread = nil
	return &sub
}

func (r *recorder) join(sub *recorder) {
	r.notes = append(r.notes, sub.notes...)
	r.unread = append(r.unread, sub.unread...)
}

// runParallel runs fn(ctx, sub, i) for i in [0, n) with at most workers goroutines at once.
// Each job gets its own task recorder sub; after all jobs finish without error, their notes and
// unreads are joined onto r in index order 0..n-1 so output is independent of completion order.
// On the first non-nil error, the derived context is canceled and that first error is returned.
func (r *recorder) runParallel(ctx context.Context, workers, n int, fn func(ctx context.Context, sub *recorder, i int) error) error {
	if n == 0 {
		return nil
	}
	workers = min(workers, n)
	if workers <= 1 {
		for i := range n {
			sub := r.task()
			if err := fn(ctx, sub, i); err != nil {
				return err
			}
			r.join(sub)
		}
		return nil
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	subs := make([]*recorder, n)
	nextIdx := 0
	var mu sync.Mutex
	var firstErr error
	setErr := func(err error) {
		mu.Lock()
		if firstErr == nil {
			firstErr = err
			cancel()
		}
		mu.Unlock()
	}

	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				if ctx.Err() != nil {
					return
				}
				mu.Lock()
				if firstErr != nil || nextIdx >= n {
					mu.Unlock()
					return
				}
				i := nextIdx
				nextIdx++
				mu.Unlock()

				sub := r.task()
				subs[i] = sub
				if err := fn(ctx, sub, i); err != nil {
					setErr(err)
					return
				}
			}
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return firstErr
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, sub := range subs {
		if sub != nil {
			r.join(sub)
		}
	}
	return nil
}

// note records what the recorder found and holds as no fact.
func (r *recorder) note(format string, args ...any) {
	r.notes = append(r.notes, fmt.Sprintf(format, args...))
}

// addUnread records u, its span cut to the window; a span outside the window records nothing.
func (r *recorder) addUnread(u Unread) {
	u.From, u.To = latest(u.From, r.rec.From), earliest(u.To, r.rec.To)
	if u.From.Before(u.To) {
		r.unread = append(r.unread, u)
	}
}

// finish orders what the recorder read into the record and cuts each pull request's history at
// To.
func (r *recorder) finish() {
	rec := r.rec
	rec.Pulls = make([]Pull, 0, len(r.pulls))
	for _, p := range r.pulls {
		p.pull.clip(rec.To)
		rec.Pulls = append(rec.Pulls, p.pull)
	}
	for _, key := range sortedKeys(r.issues) {
		rec.Issues = append(rec.Issues, r.issues[key].issue)
	}
	slices.SortFunc(r.unread, func(a, b Unread) int {
		return cmp.Or(a.From.Compare(b.From), cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Pull, b.Pull),
			cmp.Compare(a.Issue, b.Issue), cmp.Compare(a.Head, b.Head), a.To.Compare(b.To), cmp.Compare(a.Fact, b.Fact))
	})
	rec.Unread = slices.Compact(r.unread)
	rec.Notes = r.notes
}

// clip cuts p's history at to: what happened at or after to is no part of the window. A queue
// stay or a review dismissal after it reads as still standing, and a check run completed after it
// as still in progress.
func (p *Pull) clip(to time.Time) {
	before := func(at time.Time) bool { return at.Before(to) }
	p.States = keepBefore(p.States, func(v StateAt) time.Time { return v.At }, to)
	p.Heads = keepBefore(p.Heads, func(v HeadAt) time.Time { return v.At }, to)
	p.Bases = keepBefore(p.Bases, func(v BaseAt) time.Time { return v.At }, to)
	p.Drafts = keepBefore(p.Drafts, func(v DraftAt) time.Time { return v.At }, to)
	p.Titles = keepBefore(p.Titles, func(v TextAt) time.Time { return v.At }, to)
	p.Bodies = keepBefore(p.Bodies, func(v TextAt) time.Time { return v.At }, to)
	p.Stacks = keepBefore(p.Stacks, func(v StackAt) time.Time { return v.At }, to)
	p.Attribution = keepBefore(p.Attribution, func(v AttributionAt) time.Time { return v.At }, to)
	p.Reviews = keepBefore(p.Reviews, func(v Review) time.Time { return v.SubmittedAt }, to)
	for k := range p.Reviews {
		if v := &p.Reviews[k]; v.DismissedAt != nil && !before(*v.DismissedAt) {
			v.DismissedAt = nil
		}
	}
	p.Queue = keepBefore(p.Queue, func(v QueueStay) time.Time { return v.Entered }, to)
	for k := range p.Queue {
		if q := &p.Queue[k]; q.Left != nil && !before(*q.Left) {
			q.Left, q.Reason = nil, ""
		}
	}
	p.Checks = keepBefore(p.Checks, func(v CheckRun) time.Time { return v.StartedAt }, to)
	for k := range p.Checks {
		if c := &p.Checks[k]; c.CompletedAt != nil && !before(*c.CompletedAt) {
			c.CompletedAt, c.Status, c.Conclusion = nil, "in_progress", ""
		}
	}
	if !slices.ContainsFunc(p.States, func(s StateAt) bool { return s.State == "merged" }) {
		p.MergeCommit = ""
	}
}

// keepBefore is items whose time is before to, nil for none.
func keepBefore[T any](items []T, at func(T) time.Time, to time.Time) []T {
	k := slices.IndexFunc(items, func(v T) bool { return !at(v).Before(to) })
	if k < 0 {
		return items
	}
	if k == 0 {
		return nil
	}
	return items[:k]
}

// latest and earliest are the later and the earlier of two times.
func latest(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func earliest(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// sortedKeys is m's keys in order.
func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}
