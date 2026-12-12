// Package reads is webhook intake's processor's answers to the CI store's reads: once the
// hand-over lets it and its read grant is served, it answers the verify requests and the read
// requests of envoy_ci_state (cistore's verify.<key> and read.<key>), as Dispatch's verify loop
// answers them, for any head of a repository the processor covers, open, closed or merged, at any
// age. It reads the head whole from GitHub, its check runs, its check suites and its commit
// statuses, each list to its last page, and writes what it read through the fold (HeadReader). A
// verify answer writes the request's revision as the record's verified revision
// (cistore.Writer.MarkVerified) and deletes the request (DoneVerifying); a read answer deletes it
// (DoneReading).
//
// A verify request whose head GitHub still runs a check suite of is held, with one exception that
// only the verify answer makes: where each such suite is GitHub Actions', the quiet comparison
// (compareActions) reads the suite's workflow run and every job of its current attempt, reads the
// head whole again, and answers the request where the check runs and jobs are the same, each
// concluded, and GitHub's newest change is at least ActionsQuiet old. The read answers, the
// reconcile and Restore call no Actions route.
//
// Its verify answer keeps repair C of Dispatch's verify loop: a request held because GitHub still
// runs a check suite of its head is a candidate for retirement only where the processor's own
// record holds a readable row of its pull request (PullRecord); its pull request is read by number
// at most once each 30 minutes for one request in this process; only a 200 that names the same
// number, a state and a head SHA, closed or open at another commit, makes it obsolete; its episode
// then ends with one cistore.Writer.RetireVerify, and the request is deleted only after that
// answered stopped or ended. The restore of a stopped head whose pull request is current again is
// Restore, which the reconcile calls after its whole read. It imports no internal/dispatch
// package: the read of the pull request, the memo and the schedule are its own.
//
// The requests of open heads are answered before those of closed and merged heads (Pulls), and no
// single serial line answers them: at most MaxReads heads are read at once, one of them kept for a
// closed or merged head, and a slow or failed read of one head holds back no other. Each call goes
// through the processor's Budget, which keeps the reads to ReadsPerSecond and the processor's own
// calls to half of each installation's hourly limit, and one process at a time answers, under the
// lease LeaseName.
package reads

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/lease"
)

const (
	// VerifyInterval is how often the reads list the verify requests, as Dispatch's verify loop
	// does: a head a listener holds waits about this long, and its GitHub read, before its
	// settlement is published.
	VerifyInterval = 5 * time.Second
	// ReadRequestInterval is how often at most the reads list the read requests: each listing makes
	// a watch of the read keys of its own (cistore.Writer.ReadRequests).
	ReadRequestInterval = time.Minute
	// MaxReads is the most heads the reads read at once; one of them is kept for a closed or merged
	// head.
	MaxReads = 8
	// LeaseName is the lease (lease.Key) that keeps the reads to one process, and LeaseTerm its
	// term.
	LeaseName = "reads"
	LeaseTerm = time.Minute
)

// Writer is the fold's writer the reads write through: *cistore.Writer, bound to envoy_ci_state
// with the processor's mark, satisfies it. It is an interface so that a test may put its own writer
// in the way, as Dispatch's verify loop allows.
type Writer interface {
	RecordRuns(context.Context, []contracts.CIObservation) (bool, error)
	RecordSuite(context.Context, contracts.CIObservation) (bool, error)
	RecordStatus(context.Context, contracts.StatusObservation) (bool, error)
	EvidenceSeq(context.Context, cievidence.Head) (uint64, error)
	RecordAnswer(context.Context, cievidence.ReadAnswer) (uint64, bool, error)
	RecordPartialAnswer(context.Context, cievidence.ReadAnswer, string) (uint64, error)
	CarriesHead(owner, repo, number, sha string) (cistore.Carriage, error)
	VerifyRequests(context.Context) ([]contracts.CIVerifyRequest, error)
	MarkVerified(context.Context, contracts.CIHead, uint64, int64) (bool, error)
	MarkVerifyComparison(context.Context, contracts.CIVerifyRequest) (cistore.VerifyComparison, error)
	DoneVerifying(context.Context, contracts.CIHead, uint64) error
	RetireVerify(context.Context, contracts.CIVerifyRequest) (cistore.Retirement, uint64, error)
	ClearVerifyStop(context.Context, contracts.CIHead, cistore.VerifyStop, int64) (bool, error)
	ReadRequests(context.Context) ([]contracts.CIReadRequest, error)
	DoneReading(context.Context, contracts.CIHead, uint64) error
}

// Config is one process's reads.
type Config struct {
	// Open binds the fold's writer, as each pass begins.
	Open func() (Writer, error)
	// GitHub is the reads' way to GitHub, its call github.CallRead and its loop LoopReads.
	GitHub *Caller
	// Pulls is the processor's record of pull requests: which heads are open, and the row a
	// retirement needs (PullRecord). Open tells the order of the reads.
	Pulls interface {
		PullRecord
		Open(contracts.CIHead) bool
	}
	// Covers reports whether the processor covers owner/repo (the reconcile's coverage): the reads
	// answer the requests of a covered repository's heads alone, and leave every other request to
	// Dispatch. Nil covers every repository, as a test's.
	Covers func(owner, repo string) bool
	// VerdictAppID is the listener's ENVOY_VERDICT_APP_ID.
	VerdictAppID string
	// Lease keeps the reads to one process (LeaseName); nil answers with no lease, as a test does.
	Lease *lease.Lease
	// Budget is the process's budget, whose reads' counts the holder of the lease keeps.
	Budget *Budget
	Clock  clock.Clock
	Logger *slog.Logger
}

// Reads is one process's answers to the CI store's reads.
type Reads struct {
	config Config
	heads  HeadReader

	mu sync.Mutex
	// verifyFailed and readFailed are the heads this process could not answer, by head; currentness
	// is each held request's currentness read, by request (currentnessKey).
	verifyFailed map[string]verifyFailure
	readFailed   map[string]verifyFailure
	currentness  map[currentnessKey]currentness
	// answered is each verify request this process deleted (doneVerifying). The verify requests are
	// listed from the watch's copy of the bucket, which takes a delete in some time after it lands,
	// so a listing in between would read an answered head from GitHub again. forgetCurrentness bounds
	// it by the requests the copy still holds.
	answered map[currentnessKey]struct{}
	// readsListedAt is when the read requests were last listed.
	readsListedAt time.Time

	pool *pool
}

// New is the reads config describes.
func New(config Config) (*Reads, error) {
	if config.Open == nil || config.GitHub == nil || config.Pulls == nil || config.Budget == nil {
		return nil, errors.New("intake reads: the reads need the fold's writer, their caller, the record of pull requests and the budget")
	}
	if config.Clock == nil {
		config.Clock = clock.Real()
	}
	if config.Logger == nil {
		config.Logger = slog.Default()
	}
	r := &Reads{
		config:       config,
		heads:        HeadReader{VerdictAppID: config.VerdictAppID, Logger: config.Logger},
		verifyFailed: map[string]verifyFailure{},
		readFailed:   map[string]verifyFailure{},
		currentness:  map[currentnessKey]currentness{},
		answered:     map[currentnessKey]struct{}{},
	}
	r.pool = newPool(r)
	return r, nil
}

// Run answers the requests until ctx ends: under the lease it takes the reads' counts (Budget.Take),
// keeps them (Budget.Keep), and lists the requests each VerifyInterval, starting the read of each
// head not read already as a place of MaxReads comes free (Pass). A lease another process holds
// leaves this one waiting for its deadline. It then releases the lease.
func (r *Reads) Run(ctx context.Context) {
	if r.config.Lease == nil {
		_ = r.serve(ctx, time.Time{})
		return
	}
	defer r.release()
	for {
		before, err := r.config.Budget.LeaseDeadline(lease.Key(LeaseName))
		if err == nil {
			var leased bool
			leased, err = r.config.Lease.Run(ctx, func(ctx context.Context) error { return r.serve(ctx, before) })
			if leased && err == nil {
				continue
			}
		}
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			r.config.Logger.Warn("intake reads: the lease could not be held; the reads wait for it", "error", err.Error())
		}
		if r.config.Clock.Sleep(ctx, LeaseTerm/3) != nil {
			return
		}
	}
}

// serve answers under the lease until ctx ends.
func (r *Reads) serve(ctx context.Context, before time.Time) error {
	if err := r.config.Budget.Take(LoopReads, before); err != nil {
		return err
	}
	defer r.config.Budget.Release(LoopReads)
	var running sync.WaitGroup
	defer running.Wait()
	running.Go(func() { r.config.Budget.Keep(ctx, LoopReads) })
	running.Go(func() { r.pool.dispatch(ctx) })
	for {
		r.pass(ctx, false)
		if r.config.Clock.Sleep(ctx, VerifyInterval) != nil {
			return nil
		}
	}
}

// releaseWait bounds the release of the lease once Run's context has ended.
const releaseWait = 5 * time.Second

func (r *Reads) release() {
	ctx, cancel := context.WithTimeout(context.Background(), releaseWait)
	defer cancel()
	if err := r.config.Lease.Release(ctx); err != nil {
		r.config.Logger.Warn("intake reads: the lease not released; another process takes it at its deadline", "error", err.Error())
	}
}

// Pass is one pass of the reads with no lease, as a test runs one: it lists the requests and
// answers each, open heads first, at most MaxReads at once, and returns once each read it started
// has ended.
func (r *Reads) Pass(ctx context.Context) {
	dispatching, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.pool.dispatch(dispatching)
	}()
	r.pass(ctx, true)
	stop()
	<-done
}

// pass lists the verify requests, and the read requests at most once each ReadRequestInterval, of
// the heads of the repositories the processor covers, and hands the read of each head to the pool,
// waiting for each to end where wait says so. A pass that cannot bind the writer or list the verify
// requests reads nothing.
func (r *Reads) pass(ctx context.Context, wait bool) {
	writer, err := r.config.Open()
	if err != nil {
		return
	}
	requests, err := writer.VerifyRequests(ctx)
	if err != nil {
		if ctx.Err() == nil {
			r.config.Logger.Warn("intake reads did not list the verify requests", "error", err.Error())
		}
		return
	}
	var reads []contracts.CIReadRequest
	r.mu.Lock()
	now := r.config.Clock.Now()
	listReads := r.readsListedAt.IsZero() || now.Sub(r.readsListedAt) >= ReadRequestInterval
	if listReads {
		r.readsListedAt = now
	}
	r.mu.Unlock()
	if listReads {
		if reads, err = writer.ReadRequests(ctx); err != nil {
			r.config.Logger.Warn("intake reads did not list the read requests", "error", err.Error())
			reads = nil
		}
	}
	r.forgetFailures(now)
	r.forgetCurrentness(requests)
	jobs := map[contracts.CIHead]*job{}
	var order []contracts.CIHead
	take := func(head contracts.CIHead, revision uint64) *job {
		if r.config.Covers != nil && !r.config.Covers(head.Owner, head.Repo) {
			return nil
		}
		j, ok := jobs[head]
		if !ok {
			j = &job{head: head, writer: writer, order: revision, open: r.config.Pulls.Open(head)}
			jobs[head] = j
			order = append(order, head)
		}
		j.order = min(j.order, revision)
		return j
	}
	for _, request := range requests {
		if r.answeredBefore(request) {
			continue
		}
		if j := take(request.Head, request.Revision); j != nil {
			j.verify = &request
		}
	}
	for _, request := range reads {
		if j := take(request.Head, request.Revision); j != nil {
			j.read = &request
		}
	}
	queued := make([]*job, 0, len(order))
	for _, head := range order {
		queued = append(queued, jobs[head])
	}
	r.pool.add(ctx, queued, wait)
}

// job is the read of one head a pass hands the pool: its verify request and its read request,
// either nil, the writer of the pass that listed them, whether the head counts as open, and its
// age, the lowest revision of its requests.
type job struct {
	head   contracts.CIHead
	writer Writer
	verify *contracts.CIVerifyRequest
	read   *contracts.CIReadRequest
	open   bool
	order  uint64
	// started is closed once the read's first GitHub call went or was held, or the read ended;
	// done once the read ended.
	started, done chan struct{}
}

// answer answers j's requests: the verify request first, since a listener holds a settlement on it.
func (r *Reads) answer(ctx context.Context, j *job) {
	if j.verify != nil {
		r.verify(ctx, j.writer, *j.verify)
	}
	if j.read != nil && ctx.Err() == nil {
		r.read(ctx, j.writer, *j.read)
	}
}

// pool starts the reads of the heads a pass hands it, at most MaxReads at once and at most
// MaxReads-1 of open heads, the waiting reads of open heads first and the oldest first, then those
// of closed and merged heads, and each only once the read started before it has made its first
// call, so the reads reach GitHub in that order.
type pool struct {
	reads *Reads

	mu sync.Mutex
	// waiting is each read not started, by its head; running each head being read, and open and
	// all how many of those are of open heads and in all.
	waiting   map[contracts.CIHead]*job
	running   map[contracts.CIHead]bool
	open, all int
	// kick wakes the dispatcher: a read was added or ended.
	kick chan struct{}
	// dispatching says a dispatcher runs, so a second waits for it.
	dispatching sync.Mutex
}

func newPool(r *Reads) *pool {
	return &pool{reads: r, waiting: map[contracts.CIHead]*job{}, running: map[contracts.CIHead]bool{}, kick: make(chan struct{}, 1)}
}

// add hands the pool jobs, each read of a head not read already: a waiting read of the head takes
// the new requests, and a head being read is left to the next pass. With wait it returns once each
// read it handed has ended, or ctx has.
func (p *pool) add(ctx context.Context, jobs []*job, wait bool) {
	var added []*job
	p.mu.Lock()
	for _, j := range jobs {
		if p.running[j.head] {
			continue
		}
		if queued, ok := p.waiting[j.head]; ok {
			queued.verify, queued.read, queued.writer, queued.open = j.verify, j.read, j.writer, j.open
			queued.order = min(queued.order, j.order)
			added = append(added, queued)
			continue
		}
		j.started, j.done = make(chan struct{}), make(chan struct{})
		p.waiting[j.head] = j
		added = append(added, j)
	}
	p.mu.Unlock()
	p.wake()
	if !wait {
		return
	}
	for _, j := range added {
		select {
		case <-j.done:
		case <-ctx.Done():
			return
		}
	}
}

func (p *pool) wake() {
	select {
	case p.kick <- struct{}{}:
	default:
	}
}

// next is the waiting read to start now, nil where none may: an open head's while fewer than
// MaxReads-1 open heads are read, the oldest first, else a closed or merged head's while fewer than
// MaxReads heads are read. The caller holds p.mu.
func (p *pool) next() *job {
	if p.all >= MaxReads {
		return nil
	}
	var best *job
	for _, j := range p.waiting {
		if j.open && p.open >= MaxReads-1 {
			continue
		}
		if best == nil || before(j, best) {
			best = j
		}
	}
	return best
}

// before reports whether a starts before b: an open head before a closed or merged one, then the
// older first, then by the head, so the order is the same for the same reads.
func before(a, b *job) bool {
	if a.open != b.open {
		return a.open
	}
	if a.order != b.order {
		return a.order < b.order
	}
	return slices.Compare([]string{a.head.Owner, a.head.Repo, a.head.Number, a.head.SHA},
		[]string{b.head.Owner, b.head.Repo, b.head.Number, b.head.SHA}) < 0
}

// dispatch starts the waiting reads as places come free (next), each under ctx, until ctx ends.
func (p *pool) dispatch(ctx context.Context) {
	p.dispatching.Lock()
	defer p.dispatching.Unlock()
	var running sync.WaitGroup
	defer running.Wait()
	for {
		p.mu.Lock()
		j := p.next()
		if j != nil {
			delete(p.waiting, j.head)
			p.running[j.head] = true
			p.all++
			if j.open {
				p.open++
			}
		}
		p.mu.Unlock()
		if j == nil {
			select {
			case <-ctx.Done():
				return
			case <-p.kick:
				continue
			}
		}
		started := sync.OnceFunc(func() { close(j.started) })
		running.Go(func() {
			defer p.end(j)
			defer started()
			p.reads.answer(withStarted(ctx, started), j)
		})
		select {
		case <-j.started:
		case <-ctx.Done():
			return
		}
	}
}

// end marks j's read ended and frees its place.
func (p *pool) end(j *job) {
	p.mu.Lock()
	delete(p.running, j.head)
	p.all--
	if j.open {
		p.open--
	}
	p.mu.Unlock()
	close(j.done)
	p.wake()
}
