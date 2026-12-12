// Package reconcile is webhook intake's processor's CI reconcile (R10 and R11 of
// dispatch://INFRA-8421): it reads the repositories Dispatch covers from Dispatch's
// covered-repositories route (Dispatch), paged to its total, and reconciles each that a live read
// grant names. For each it lists from GitHub the open pull requests and those closed in the last 7
// days, the CI record's expiry, and takes up each of their heads: a head whose record carries it on
// by itself (cistore.Writer.CarriesHead) costs no GitHub call; any other is read whole, its check
// runs, check suites and commit statuses each to its last page, and written through the fold
// (reads.HeadReader), so each check the record lacks is repaired and each commit status recorded.
// A stopped record whose pull request is open at its head again is restored (reads.Reads.Restore).
// A head whose read leaves a record that still carries nothing is read again after a wait that
// doubles from UnrecordedRetry to UnrecordedRetryMax, and one whose read failed after the reads'
// own wait.
//
// One process at a time reconciles, under the lease LeaseName of internal/intake/lease; its
// progress through each repository is the key ProgressKey of envoy_intake_state, its pace and its
// budget the process's reads.Budget (reads.ReconcilePerSecond, a fifth of each installation's
// hourly limit), and a limit any caller of the installation met holds it (reads.BackoffKey). Each
// finished reconcile of a repository under its live grant makes the repository covered, for as
// long as the grant stays live (Coverage), which the hand-over's answerer reads while this process
// holds the lease (Holds).
package reconcile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/github"
	"github.com/sjawhar/envoy/internal/intake/lease"
	"github.com/sjawhar/envoy/internal/intake/reads"
)

const (
	// Interval is how long the reconcile waits after a pass before the next.
	Interval = 5 * time.Minute
	// ClosedReach is how long after a pull request closed the reconcile still reads its heads:
	// the CI record's expiry.
	ClosedReach = 7 * 24 * time.Hour
	// UnrecordedRetry is how long the reconcile waits before it reads again, the first time, a
	// head whose read left a record that carries nothing; UnrecordedRetryMax the longest wait, to
	// which each wait after doubles.
	UnrecordedRetry    = 10 * time.Minute
	UnrecordedRetryMax = 6 * time.Hour
	// LeaseName is the lease (lease.Key) that keeps the reconcile to one process, and LeaseTerm its
	// term.
	LeaseName = "reconcile"
	LeaseTerm = time.Minute
	// failedRetry and failedRetryMax bound the wait after a failed read of a head, which doubles at
	// each failure in a row, as the reads' wait.
	failedRetry    = time.Minute
	failedRetryMax = 8 * time.Minute
	// pullsRoute is the route of a repository's pull requests (github.Template).
	pullsRoute = "/repos/{owner}/{repo}/pulls"
	// GitHub's owner and repository name limits bound every repository's state key.
	ownerLimit = 39
	nameLimit  = 100
)

// ProgressKey is the reconcile's progress through owner/repo in envoy_intake_state.
// Like cistore's key segments, dots are spelled '=' so leading, trailing and consecutive dots
// remain valid and distinct from underscores. GitHub names contain no '=', so this is lossless.
// Only the state key uses this spelling; GitHub requests keep the original identity.
func ProgressKey(owner, repo string) string {
	return "reconcile." + strings.ReplaceAll(strings.ToLower(owner), ".", "=") + "." + strings.ReplaceAll(strings.ToLower(repo), ".", "=")
}

// Config is one process's reconcile.
type Config struct {
	// Covered reads Dispatch's covered-repositories list, each "<owner>/<name>" (Dispatch.Covered).
	Covered func(ctx context.Context) ([]string, error)
	// Grants reports whether a live read grant names a repository (github.ReadGrants.Covers); nil
	// takes every repository as named, as a test's stand-in grant does.
	Grants func(repository string) bool
	// GitHub is the reconcile's way to GitHub, its call github.CallReconcile and its loop
	// reads.LoopReconcile.
	GitHub *reads.Caller
	// Reads restores a stopped head (reads.Reads.Restore), its pull request read through the reads'
	// own caller.
	Reads *reads.Reads
	// Open binds the fold's writer, as each pass begins.
	Open func() (reads.Writer, error)
	// Pulls is the processor's record of pull requests, which each listing replaces.
	Pulls *reads.Pulls
	// State is envoy_intake_state, which holds the progress of each repository (ProgressKey).
	State bus.KeyValue
	// Lease keeps the reconcile to one process; nil reconciles with no lease, as a test does.
	Lease *lease.Lease
	// Budget is the process's budget, whose reconcile's counts the holder of the lease keeps.
	Budget       *reads.Budget
	VerdictAppID string
	Clock        clock.Clock
	Logger       *slog.Logger
}

// Reconciler is one process's reconcile.
type Reconciler struct {
	config Config
	heads  reads.HeadReader

	mu sync.Mutex
	// waits is each head the reconcile reads again later, by head.
	waits map[contracts.CIHead]headWait
	// covered is each repository a finished reconcile covers, lower-cased, with its name; ended
	// each whose coverage ended, with when.
	covered map[string]string
	ended   map[string]endedAt
	// holding says this process holds the lease and reconciles under it now.
	holding atomic.Bool
}

// endedAt is a repository whose coverage ended, and when.
type endedAt struct {
	name string
	at   time.Time
}

// headWait is what the reconcile remembers of one head it reads again later: how many reads in a
// row failed, how many in a row left a record that carries nothing, when it last read it, and when
// it reads a failed one again. gaveUp is a head whose read no later read mends, which it does not
// read again at that commit.
type headWait struct {
	failures   int
	unrecorded int
	readAt     time.Time
	retryAt    time.Time
	gaveUp     bool
}

// dueAt is when the reconcile reads the head again.
func (w headWait) dueAt() time.Time {
	if w.failures > 0 {
		return w.retryAt
	}
	return w.readAt.Add(unrecordedRetryAfter(w.unrecorded))
}

// unrecordedRetryAfter is the wait after the reads-th read in a row of a head that left a record
// that carries nothing: UnrecordedRetry, doubled at each read after the first, up to
// UnrecordedRetryMax.
func unrecordedRetryAfter(reads int) time.Duration {
	wait := UnrecordedRetry
	for i := 1; i < reads && wait < UnrecordedRetryMax; i++ {
		wait *= 2
	}
	return min(wait, UnrecordedRetryMax)
}

// failedRetryAfter is the wait after the failures-th failed read in a row of a head.
func failedRetryAfter(failures int) time.Duration {
	wait := failedRetry
	for i := 1; i < failures && wait < failedRetryMax; i++ {
		wait *= 2
	}
	return min(wait, failedRetryMax)
}

// New is the reconcile config describes.
func New(config Config) (*Reconciler, error) {
	if config.Covered == nil || config.GitHub == nil || config.Reads == nil || config.Open == nil || config.Pulls == nil ||
		config.Budget == nil || !config.State.Opened() {
		return nil, errors.New("intake reconcile: the reconcile needs the covered list, its caller, the reads, the fold's writer, the record of pull requests, the budget and envoy_intake_state")
	}
	if config.Clock == nil {
		config.Clock = clock.Real()
	}
	if config.Logger == nil {
		config.Logger = slog.Default()
	}
	return &Reconciler{
		config:  config,
		heads:   reads.HeadReader{VerdictAppID: config.VerdictAppID, Logger: config.Logger},
		waits:   map[contracts.CIHead]headWait{},
		covered: map[string]string{},
		ended:   map[string]endedAt{},
	}, nil
}

// Holds reports whether this process holds the reconcile's lease and reconciles under it now: only
// its holder answers the hand-over's coverage asks (handover.LeaseHolder).
func (r *Reconciler) Holds() bool { return r.holding.Load() }

// grantNames reports whether a live read grant names repository.
func (r *Reconciler) grantNames(repository string) bool {
	return r.config.Grants == nil || r.config.Grants(repository)
}

// Covers reports whether the processor covers owner/repo now: a finished reconcile of it under its
// live grant, and that grant still live. The reads answer the requests of its heads alone.
func (r *Reconciler) Covers(owner, repo string) bool {
	r.mu.Lock()
	_, covered := r.covered[strings.ToLower(owner+"/"+repo)]
	r.mu.Unlock()
	return covered && r.grantNames(owner+"/"+repo)
}

// Coverage answers the repositories covered at now and those whose coverage ended after since
// (handover.Coverage). A covered repository whose grant is no longer live ends at now.
func (r *Reconciler) Coverage(now, since time.Time) (covered, ended []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for key, name := range r.covered {
		if !r.grantNames(name) {
			delete(r.covered, key)
			r.ended[key] = endedAt{name: name, at: now}
			continue
		}
		covered = append(covered, name)
	}
	for key, end := range r.ended {
		switch {
		case end.at.After(since):
			ended = append(ended, end.name)
		default:
			delete(r.ended, key)
		}
	}
	slices.Sort(covered)
	slices.Sort(ended)
	return covered, ended
}

// cover marks repository covered, after a finished reconcile of it under its live grant.
func (r *Reconciler) cover(repository string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := strings.ToLower(repository)
	r.covered[key] = repository
	delete(r.ended, key)
}

// uncover ends repository's coverage at now, where it had any.
func (r *Reconciler) uncover(repository string, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := strings.ToLower(repository)
	if _, ok := r.covered[key]; ok {
		delete(r.covered, key)
		r.ended[key] = endedAt{name: repository, at: now}
	}
}

// Run reconciles until ctx ends: under the lease it takes the reconcile's counts (Budget.Take),
// keeps them (Budget.Keep), and passes each Interval. A lease another process holds leaves this
// one waiting for its deadline. It then releases the lease.
func (r *Reconciler) Run(ctx context.Context) {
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
			r.config.Logger.Warn("intake reconcile: the lease could not be held; the reconcile waits for it", "error", err.Error())
		}
		if r.config.Clock.Sleep(ctx, LeaseTerm/3) != nil {
			return
		}
	}
}

// serve reconciles under the lease until ctx ends.
func (r *Reconciler) serve(ctx context.Context, before time.Time) error {
	if err := r.config.Budget.Take(reads.LoopReconcile, before); err != nil {
		return err
	}
	defer r.config.Budget.Release(reads.LoopReconcile)
	r.holding.Store(true)
	defer r.holding.Store(false)
	var keeping sync.WaitGroup
	defer keeping.Wait()
	keeping.Go(func() { r.config.Budget.Keep(ctx, reads.LoopReconcile) })
	for {
		r.Pass(ctx)
		if r.config.Clock.Sleep(ctx, Interval) != nil {
			return nil
		}
	}
}

// releaseWait bounds the release of the lease once Run's context has ended.
const releaseWait = 5 * time.Second

func (r *Reconciler) release() {
	ctx, cancel := context.WithTimeout(context.Background(), releaseWait)
	defer cancel()
	if err := r.config.Lease.Release(ctx); err != nil {
		r.config.Logger.Warn("intake reconcile: the lease not released; another process takes it at its deadline", "error", err.Error())
	}
}

// Pass is one pass: it reads the covered list and reconciles each repository a live grant names,
// ending the coverage of each the list or its grant no longer names. A list that cannot be read
// leaves the coverage as it was, and the pass reconciles nothing.
// An owner over 39 bytes or a name over 100 bytes is logged at ERROR and writes no state key.
func (r *Reconciler) Pass(ctx context.Context) {
	listed, err := r.config.Covered(ctx)
	if err != nil {
		if ctx.Err() == nil {
			r.config.Logger.Warn("intake reconcile: the covered repositories could not be read; the pass reconciles nothing", "error", err.Error())
		}
		return
	}
	writer, err := r.config.Open()
	if err != nil {
		return
	}
	now := r.config.Clock.Now()
	named := map[string]bool{}
	for _, repository := range listed {
		named[strings.ToLower(repository)] = true
	}
	r.mu.Lock()
	var dropped []string
	for key, name := range r.covered {
		if !named[key] {
			dropped = append(dropped, name)
		}
	}
	r.mu.Unlock()
	for _, repository := range dropped {
		r.uncover(repository, now)
	}
	for _, repository := range listed {
		if ctx.Err() != nil {
			return
		}
		owner, name, ok := strings.Cut(repository, "/")
		if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
			r.config.Logger.Warn("intake reconcile: the covered list names no repository GitHub allows", "repository", repository)
			continue
		}
		if len(owner) > ownerLimit || len(name) > nameLimit {
			r.config.Logger.Error("intake reconcile: the covered repository exceeds GitHub's owner or name byte limit", "owner", owner, "name", name)
			r.uncover(repository, now)
			continue
		}
		if !r.grantNames(repository) {
			r.uncover(repository, r.config.Clock.Now())
			continue
		}
		finished, err := r.repository(ctx, writer, owner, name)
		if err != nil && ctx.Err() == nil {
			if held, ok := reads.Held(err); ok {
				r.config.Logger.Info("intake reconcile: a repository waits for its installation's budget", "repository", repository,
					"until", held.Until.UTC().Format(time.RFC3339), "reason", held.Reason)
			} else {
				r.config.Logger.Warn("intake reconcile: a repository was not reconciled", "repository", repository, "error", err.Error())
			}
		}
		if finished && r.grantNames(repository) {
			r.cover(repository)
		}
	}
}

// progress is the value of ProgressKey: when the pass through the repository started and finished,
// and the last pull request the pass that has not finished took up, which the next pass resumes
// after.
type progress struct {
	Started  time.Time `json:"started_at"`
	Finished time.Time `json:"finished_at,omitzero"`
	After    string    `json:"after,omitempty"`
}

// repository reconciles owner/repo: it lists its pull requests, open ones and those closed in the
// last ClosedReach, writes the listing into the record of pull requests, and takes up each head,
// resuming after the last one a pass cut short took up. It answers whether the pass finished, and
// the limit or the error that ended it.
func (r *Reconciler) repository(ctx context.Context, writer reads.Writer, owner, repo string) (bool, error) {
	client, _, err := r.config.GitHub.Client(owner, repo)
	if err != nil {
		return false, err
	}
	pulls, err := r.listPulls(ctx, client, owner, repo)
	if err != nil {
		return false, err
	}
	r.config.Pulls.Listed(owner, repo, pulls)
	r.forgetUnlisted(owner, repo, pulls)
	key := ProgressKey(owner, repo)
	record, err := r.readProgress(key)
	if err != nil {
		return false, err
	}
	resume := ""
	if record.Finished.IsZero() && !record.Started.IsZero() {
		resume = record.After
	} else {
		record = progress{Started: r.config.Clock.Now().UTC()}
	}
	skipping := resume != "" && slices.ContainsFunc(pulls, func(pull reads.Pull) bool { return pull.Number == resume })
	for _, pull := range pulls {
		if skipping {
			skipping = pull.Number != resume
			continue
		}
		if err := r.takeUp(ctx, writer, client, owner, repo, pull); err != nil {
			r.writeProgress(key, record)
			return false, err
		}
		record.After = pull.Number
	}
	record.Finished, record.After = r.config.Clock.Now().UTC(), ""
	r.writeProgress(key, record)
	return true, nil
}

// readProgress reads the progress key, the zero progress where it holds none or none that reads.
func (r *Reconciler) readProgress(key string) (progress, error) {
	entry, err := r.config.State.Get(key)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return progress{}, nil
	}
	if err != nil {
		return progress{}, fmt.Errorf("intake reconcile: read %s: %w", key, err)
	}
	var record progress
	if err := json.Unmarshal(entry.Value(), &record); err != nil {
		r.config.Logger.Warn("intake reconcile: a repository's progress does not read; the pass starts afresh", "key", key, "error", err.Error())
		return progress{}, nil
	}
	return record, nil
}

// writeProgress writes the progress key; a write that fails is logged, and the next pass starts
// where the last progress written stands.
func (r *Reconciler) writeProgress(key string, record progress) {
	data, err := json.Marshal(record)
	if err == nil {
		_, err = r.config.State.Put(key, data)
	}
	if err != nil {
		r.config.Logger.Warn("intake reconcile: a repository's progress not written", "key", key, "error", err.Error())
	}
}

// listedPull is one pull request of a listing, decoded with this struct of its own.
type listedPull struct {
	Number    int64     `json:"number"`
	State     string    `json:"state"`
	UpdatedAt time.Time `json:"updated_at"`
	ClosedAt  time.Time `json:"closed_at"`
	Head      struct {
		SHA string `json:"sha"`
	} `json:"head"`
}

// errListedEnough ends the listing of closed pull requests at the first one updated before
// ClosedReach.
var errListedEnough = errors.New("listed every pull request closed within reach")

// listPulls lists owner/repo's open pull requests and those closed in the last ClosedReach, each
// list to its last page, the closed ones newest first and only down to the first older, each in the
// order GitHub listed it.
func (r *Reconciler) listPulls(ctx context.Context, client *github.Client, owner, repo string) ([]reads.Pull, error) {
	base := fmt.Sprintf("/repos/%s/%s/pulls?per_page=100", url.PathEscape(owner), url.PathEscape(repo))
	var pulls []reads.Pull
	seen := map[string]bool{}
	add := func(listed listedPull) {
		number := strconv.FormatInt(listed.Number, 10)
		if listed.Number <= 0 || listed.Head.SHA == "" || seen[number] {
			return
		}
		seen[number] = true
		pulls = append(pulls, reads.Pull{Number: number, Open: listed.State == "open", SHA: listed.Head.SHA})
	}
	err := client.Pages(ctx, pullsRoute, owner, base+"&state=open", func(page github.Answer) error {
		var listed []listedPull
		if err := json.Unmarshal(page.Body, &listed); err != nil {
			return fmt.Errorf("decode the open pull requests: %w", err)
		}
		for _, pull := range listed {
			add(pull)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	reach := r.config.Clock.Now().Add(-ClosedReach)
	err = client.Pages(ctx, pullsRoute, owner, base+"&state=closed&sort=updated&direction=desc", func(page github.Answer) error {
		var listed []listedPull
		if err := json.Unmarshal(page.Body, &listed); err != nil {
			return fmt.Errorf("decode the closed pull requests: %w", err)
		}
		for _, pull := range listed {
			if pull.UpdatedAt.Before(reach) {
				return errListedEnough
			}
			if !pull.ClosedAt.Before(reach) {
				add(pull)
			}
		}
		return nil
	})
	if err != nil && !errors.Is(err, errListedEnough) {
		return nil, err
	}
	return pulls, nil
}

// forgetUnlisted forgets the wait of each head of owner/repo the listing no longer names.
func (r *Reconciler) forgetUnlisted(owner, repo string, pulls []reads.Pull) {
	listed := map[contracts.CIHead]bool{}
	for _, pull := range pulls {
		listed[contracts.CIHead{Owner: owner, Repo: repo, Number: pull.Number, SHA: pull.SHA}] = true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for head := range r.waits {
		if strings.EqualFold(head.Owner, owner) && strings.EqualFold(head.Repo, repo) && !listed[head] {
			delete(r.waits, head)
		}
	}
}

// takeUp takes up one head: it reads nothing of a head whose record carries it on by itself, nor of
// one it waits on; it reads any other whole and writes what it read, restores a stopped record
// whose pull request the listing names open at the head, and leaves a head whose record still
// carries nothing to read again after its wait, or at the next pass after a clear another write or
// a changed stream refused. It answers a limit or the reconcile's end, which leave the head as it
// was, and nil for every other outcome.
func (r *Reconciler) takeUp(ctx context.Context, writer reads.Writer, client *github.Client, owner, repo string, pull reads.Pull) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	head := contracts.CIHead{Owner: owner, Repo: repo, Number: pull.Number, SHA: pull.SHA}
	now := r.config.Clock.Now()
	r.mu.Lock()
	wait, waiting := r.waits[head]
	r.mu.Unlock()
	if waiting && (wait.gaveUp || now.Before(wait.dueAt())) {
		return nil
	}
	line := []any{"repository", owner + "/" + repo, "pr", pull.Number, "sha", pull.SHA}
	carriage, err := writer.CarriesHead(owner, repo, pull.Number, pull.SHA)
	if err != nil {
		r.failed(head, now)
		r.config.Logger.Warn("intake reconcile did not read whether a head's CI record carries it", append(line, "error", err.Error())...)
		return nil
	}
	if carriage.Carried {
		r.forget(head)
		return nil
	}
	answer, err := r.heads.ReadWhole(ctx, client, head, writer, r.config.Clock.Now)
	if err != nil {
		if _, held := reads.Held(err); held || ctx.Err() != nil {
			return err
		}
		if permanentRead(err) {
			r.mu.Lock()
			r.waits[head] = headWait{gaveUp: true, readAt: now}
			r.mu.Unlock()
			r.config.Logger.Warn("intake reconcile gave up a head: no later read of it mends its failure", append(line, "error", err.Error())...)
			return nil
		}
		retry := r.failed(head, now)
		r.config.Logger.Warn("intake reconcile did not read a head", append(line, "retry_in", retry.String(), "error", err.Error())...)
		return nil
	}
	if _, ok := r.heads.Record(ctx, writer, head, answer); !ok {
		r.failed(head, now)
		return nil
	}
	var clearRefused bool
	if carriage.Stopped && pull.Open {
		refused, err := r.config.Reads.Restore(ctx, writer, head, carriage)
		if _, held := reads.Held(err); held || ctx.Err() != nil {
			return err
		}
		clearRefused = refused
	}
	carriage, err = writer.CarriesHead(owner, repo, pull.Number, pull.SHA)
	if err != nil {
		r.failed(head, now)
		r.config.Logger.Warn("intake reconcile did not read whether a head's CI record carries it", append(line, "error", err.Error())...)
		return nil
	}
	if carriage.Carried {
		r.forget(head)
		return nil
	}
	if clearRefused {
		r.forget(head)
		return nil
	}
	r.mu.Lock()
	wait = r.waits[head]
	wait.failures, wait.gaveUp = 0, false
	wait.unrecorded++
	wait.readAt = now
	r.waits[head] = wait
	r.mu.Unlock()
	r.config.Logger.Info("intake reconcile reads a head again later: its record carries nothing on by itself",
		append(line, "retry_in", unrecordedRetryAfter(wait.unrecorded).String())...)
	return nil
}

// failed remembers a failed read of head at now, and answers how long the reconcile waits before it
// reads the head again.
func (r *Reconciler) failed(head contracts.CIHead, now time.Time) time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	wait := r.waits[head]
	wait.failures++
	retry := failedRetryAfter(wait.failures)
	wait.readAt, wait.retryAt = now, now.Add(retry)
	r.waits[head] = wait
	return retry
}

// forget forgets head's wait.
func (r *Reconciler) forget(head contracts.CIHead) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.waits, head)
}

// permanentRead reports whether a head's failed read is one no later read mends: GitHub answers a
// listing 404 or 410.
func permanentRead(err error) bool {
	var status *github.StatusError
	return errors.As(err, &status) && (status.Status == 404 || status.Status == 410)
}
