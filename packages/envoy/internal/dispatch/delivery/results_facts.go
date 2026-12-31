package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/metrics"
)

// ResultsFactKind is the kind of a fact a results answer rests on that a results read may find
// missing and read from GitHub (INFRA-8661 rule 18558ccf).
type ResultsFactKind string

const (
	// FactComparison is a comparison of two fixed commits: a result's commit against a head.
	FactComparison ResultsFactKind = "comparison"
	// FactCommitPulls is a commit's pull requests.
	FactCommitPulls ResultsFactKind = "commit_pulls"
	// FactDefaultBranch is a repository's default branch.
	FactDefaultBranch ResultsFactKind = "default_branch"
	// FactBranchMembership is whether a commit is on a branch.
	FactBranchMembership ResultsFactKind = "branch_membership"
	// FactMergeState is a pull request's merge state.
	FactMergeState ResultsFactKind = "merge_state"
	// factOther is a send no fact read made, such as a token request before the first fact.
	factOther ResultsFactKind = "other"
)

var (
	// ErrResultsTimeLimit ends a results read's GitHub calls at ResultsFactStop. The read keeps what
	// it stored and answers each fact it could not read as not known.
	ErrResultsTimeLimit = errors.New("the results read's GitHub reads reached their time limit")
	// ErrInstallationFloor refuses a results read's send once the installation has fewer than
	// ResultsInstallationFloor core requests left: below it, only a close may ask.
	ErrInstallationFloor = errors.New("the installation has fewer GitHub requests left than the results reads' floor")
	// ErrFactNotRead is the outcome ReadFact's caller gives a read whose answer is not known.
	ErrFactNotRead = errors.New("the fact was not read")
)

// ResultsFactStop bounds a results read's GitHub calls: every call ends ResultsFactStop after the
// read began, since `dispatch results` gives up at 60 s. The read's database reads and writes go
// on, so what arrived is stored. A var so a test can change it; nothing outside a test writes it.
var ResultsFactStop = 40 * time.Second

// ResultsInstallationFloor is the installation's remaining core requests below which a results
// read sends nothing (rule 18558ccf: below 2,000 of 15,000, only a close may ask).
const ResultsInstallationFloor = 2000

const (
	// ResultsFactReadsMetric counts the missing-fact reads that sent at least one request.
	ResultsFactReadsMetric = "envoy_dispatch_results_fact_reads_total"
	// ResultsFactSendsMetric counts the sends a results read's permit let through.
	ResultsFactSendsMetric = "envoy_dispatch_results_fact_sends_total"
	// ResultsFactReadMessage is the one log line of each missing-fact read that sent.
	ResultsFactReadMessage = "dispatch: a results read asked GitHub for a missing fact"
)

// ResultsFactMeters is the process's record of the results reads' missing-fact reads: the two
// counters on /metrics, and the fact reads that failed, so the next read of the same fact is
// logged as after a failed read. A nil *ResultsFactMeters counts nothing.
type ResultsFactMeters struct {
	Reads *metrics.Counter
	Sends *metrics.Counter

	mu     sync.Mutex
	failed map[string]string
}

// failedFactsBound bounds the in-process record of failed fact reads; at the bound it starts over.
const failedFactsBound = 4096

// RegisterResultsFactMeters adds the two counters to registry. A nil registry gives meters with no
// counters, which still keep the record of failed reads.
func RegisterResultsFactMeters(registry *metrics.Registry) *ResultsFactMeters {
	meters := &ResultsFactMeters{}
	if registry == nil {
		return meters
	}
	meters.Reads = registry.NewCounter(ResultsFactReadsMetric,
		"Results reads' reads of a missing fact that sent at least one GitHub request or that a limit kept from GitHub, by fact kind, the asker's kind, read-only or not, how the last read of the same fact in this process ended (attempt: first, after_failure, after_limit) and outcome (read, read_failed, or the limit: send_limit, time_limit, installation_floor) (INFRA-3663, INFRA-8661).")
	meters.Sends = registry.NewCounter(ResultsFactSendsMetric,
		"GitHub requests results reads sent for missing facts, by share (results-comparisons or results-facts), fact kind and read-only or not: every REST attempt, retry, redirect and token request, and every GraphQL request (INFRA-3663).")
	return meters
}

// attemptOf is how the last read of key in this process ended: first where none is recorded or
// the last was read, after_failure after a read GitHub did not answer, and after_limit after a
// read a limit kept from GitHub. It records how this one ended: ended is "" for a read.
func (m *ResultsFactMeters) attemptOf(key, ended string) string {
	if m == nil {
		return attemptFirst
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	before, held := m.failed[key]
	switch {
	case ended != "":
		if m.failed == nil || len(m.failed) >= failedFactsBound {
			m.failed = map[string]string{}
		}
		m.failed[key] = ended
	case held:
		delete(m.failed, key)
	}
	switch {
	case !held:
		return attemptFirst
	case before == outcomeReadFailed:
		return "after_failure"
	}
	return "after_limit"
}

const attemptFirst = "first"

// The outcomes of a missing-fact read, the outcome field of its line and the label of
// ResultsFactReadsMetric: read, GitHub not answering, or the name of the limit that kept the read
// from GitHub.
const (
	outcomeRead           = "read"
	outcomeReadFailed     = "read_failed"
	outcomeSendLimit      = "send_limit"
	outcomeTimeLimit      = "time_limit"
	outcomeInstallFloor   = "installation_floor"
	outcomeRefusedOtherly = "refused"
)

// ResultsLimitKept says whether err is a results read's limit that kept a send from GitHub: a
// share spent, the read's time limit, or the installation's floor. Such a read learned nothing,
// so it is not a failed GitHub read: its fact's line (ReadFact) is its only line, and nothing
// keeps the next read from asking again.
func ResultsLimitKept(err error) bool {
	return limitOf(err) != outcomeRefusedOtherly
}

// limitOf names the limit err is: the hour's share (send_limit), the read's time limit
// (time_limit) or the installation's floor (installation_floor).
func limitOf(err error) string {
	switch {
	case errors.Is(err, ErrSendAllowanceSpent):
		return outcomeSendLimit
	case errors.Is(err, ErrResultsTimeLimit):
		return outcomeTimeLimit
	case errors.Is(err, ErrInstallationFloor):
		return outcomeInstallFloor
	}
	return outcomeRefusedOtherly
}

// ResultsRead is one results read that may ask GitHub for the facts it finds missing: the issue it
// answers, who asked, and whether its answers are stored (a read-only read stores nothing).
type ResultsRead struct {
	Issue     string
	AskerKind string
	Asker     string
	ReadOnly  bool
	Log       *slog.Logger
	Meters    *ResultsFactMeters

	stop    context.Context
	sharing *FactSharing
}

type resultsReadKey struct{}

type factReadKey struct{}

// factRead is one read of one fact, on the context its GitHub calls run on.
type factRead struct {
	kind    ResultsFactKind
	repo    string
	subject string
	sends   atomic.Int64
	refused atomic.Pointer[error]
}

// keptBy records err as the limit that kept a send of the fact from GitHub; the first is kept.
func (f *factRead) keptBy(err error) {
	f.refused.CompareAndSwap(nil, &err)
}

// WithResultsRead is ctx whose missing-fact reads are read's: each send asks permit first, every
// GitHub call ends at stop, and ReadFact counts and logs each fact read that sent.
func WithResultsRead(ctx context.Context, read *ResultsRead, permit *ResultsPermit) context.Context {
	read.stop = permit.Stop
	if read.sharing == nil {
		read.sharing = permit.Sharing
	}
	ctx = context.WithValue(ctx, resultsReadKey{}, read)
	ctx = githubapp.WithSharedLookups(githubapp.WithRESTRequestPermit(ctx, permit.Permit))
	return githubapp.WithSendStop(ctx, permit.Stop, func(call context.Context) {
		if fact, _ := call.Value(factReadKey{}).(*factRead); fact != nil {
			fact.keptBy(context.Cause(permit.Stop))
		}
	})
}

// WithoutResultsRead is ctx with no results read and no permit: a read made under ctx is the
// caller's as main makes it, such as the CI evidence a results read lists, which no share counts.
func WithoutResultsRead(ctx context.Context) context.Context {
	ctx = context.WithValue(ctx, resultsReadKey{}, (*ResultsRead)(nil))
	ctx = githubapp.WithRESTRequestPermit(ctx, nil)
	return githubapp.WithSendStop(ctx, nil, nil)
}

func resultsReadOf(ctx context.Context) *ResultsRead {
	read, _ := ctx.Value(resultsReadKey{}).(*ResultsRead)
	return read
}

// ReadFact runs ask as one read of the fact of kind about subject in repo. Under a results read
// (WithResultsRead), its sends are charged to kind, and a read that sent at least one request, or
// that a limit kept from GitHub, adds one to ResultsFactReadsMetric and writes one
// ResultsFactReadMessage line, whose outcome is read, read_failed, or the name of the limit. A
// fact the read found stored writes nothing. err is what ask's caller makes of the read: nil when
// the fact was read.
func ReadFact(ctx context.Context, kind ResultsFactKind, repo, subject string, ask func(context.Context) error) error {
	read := resultsReadOf(ctx)
	if read == nil {
		return ask(ctx)
	}
	fact := &factRead{kind: kind, repo: strings.ToLower(repo), subject: subject}
	err := ask(context.WithValue(ctx, factReadKey{}, fact))
	read.finish(fact, err)
	return err
}

func factKey(kind ResultsFactKind, repo, subject string) string {
	return string(kind) + "\x00" + repo + "\x00" + subject
}

func (r *ResultsRead) finish(fact *factRead, err error) {
	sends := fact.sends.Load()
	outcome := outcomeRead
	refused := fact.refused.Load()
	switch {
	case refused != nil && (err != nil || sends == 0):
		outcome, err = limitOf(*refused), *refused
	case err != nil:
		outcome = outcomeReadFailed
	}
	if sends == 0 && refused == nil {
		return
	}
	ended := ""
	if outcome != outcomeRead {
		ended = outcome
	}
	attempt := r.Meters.attemptOf(factKey(fact.kind, fact.repo, fact.subject), ended)
	readOnly := strconv.FormatBool(r.ReadOnly)
	if r.Meters != nil {
		r.Meters.Reads.Inc([2]string{"kind", string(fact.kind)}, [2]string{"asker", r.AskerKind},
			[2]string{"read_only", readOnly}, [2]string{"attempt", attempt}, [2]string{"outcome", outcome})
	}
	log := r.Log
	if log == nil {
		log = slog.Default()
	}
	fields := []any{"kind", string(fact.kind), "repo", fact.repo, "subject", fact.subject,
		"issue", r.Issue, "asker_kind", r.AskerKind, "asker", r.Asker, "attempt", attempt,
		"read_only", readOnly, "sends", sends, "outcome", outcome}
	if err != nil {
		// The error's types and sentinels, never its text: a failed read's text can hold what GitHub
		// sent back (apirefusal.LogFields).
		fields = append(fields, apirefusal.LogFields(err)...)
	}
	log.Info(ResultsFactReadMessage, fields...)
}

// ResultsPermit decides each send of a results read: none once Stop ended, none while the
// installation the send's token belongs to has fewer than ResultsInstallationFloor requests
// left, and otherwise one permit of the comparisons' share for a comparison's send and of the
// facts' share for every other send.
type ResultsPermit struct {
	Comparisons ResultsShare
	Facts       ResultsShare
	// Remaining is the installation's core requests left, as the process last saw them
	// (githubapp.Client.InstallationRemaining); known false lets the send through the floor.
	Remaining func(installation int64) (left int, known bool)
	Stop      context.Context
	Sharing   *FactSharing
}

// ResultsShare is one of the hour's shares of results sends (SendAllowance): Permit takes one
// send of it, or answers why not (ErrSendAllowanceSpent once the hour's are spent).
type ResultsShare interface {
	Permit(ctx context.Context) error
}

// NewResultsPermit is the permit of a results read that began now: its GitHub calls stop
// ResultsFactStop later. The caller calls done once the read ends.
func NewResultsPermit(comparisons, facts ResultsShare, remaining func(int64) (int, bool), sharing *FactSharing) (permit *ResultsPermit, done func()) {
	stop, cancel := context.WithTimeoutCause(context.Background(), ResultsFactStop, ErrResultsTimeLimit)
	return &ResultsPermit{Comparisons: comparisons, Facts: facts, Remaining: remaining, Stop: stop, Sharing: sharing}, cancel
}

// Permit is the permit githubapp asks before each send (githubapp.WithRESTRequestPermit).
func (p *ResultsPermit) Permit(ctx context.Context) error {
	fact, _ := ctx.Value(factReadKey{}).(*factRead)
	refuse := func(err error) error {
		if fact != nil {
			fact.keptBy(err)
		}
		return err
	}
	if p.Stop != nil && p.Stop.Err() != nil {
		return refuse(context.Cause(p.Stop))
	}
	if id, installation := githubapp.PermitInstallation(ctx); installation && p.Remaining != nil {
		if left, known := p.Remaining(id); known && left < ResultsInstallationFloor {
			return refuse(fmt.Errorf("installation %d has %d GitHub requests left: %w", id, left, ErrInstallationFloor))
		}
	}
	kind := factOther
	if fact != nil {
		kind = fact.kind
	}
	share, name := p.Facts, ResultsFactShare
	if kind == FactComparison {
		share, name = p.Comparisons, ResultsComparisonShare
	}
	if share != nil {
		if err := share.Permit(ctx); err != nil {
			if p.Stop != nil && p.Stop.Err() != nil {
				// The stop ended the permit's own statement: the time limit kept the send.
				err = context.Cause(p.Stop)
			}
			return refuse(err)
		}
	}
	if fact != nil {
		fact.sends.Add(1)
	}
	read := resultsReadOf(ctx)
	if read != nil && read.Meters != nil {
		read.Meters.Sends.Inc([2]string{"share", name}, [2]string{"kind", string(kind)},
			[2]string{"read_only", strconv.FormatBool(read.ReadOnly)})
	}
	return nil
}

// FactSharing is the process's reads of missing facts in flight: a results read that needs a fact
// another results read of the process is reading waits for that read's answer and sends nothing.
type FactSharing struct {
	flights factFlights
}

type factFlights struct {
	mu    sync.Mutex
	calls map[any]*factFlight
}

type factFlight struct {
	done  chan struct{}
	value any
	err   error
	// own is that the read that led the flight ended it for a cause of its own, its context's end
	// or its time limit, which is not the fact's: each read that waited on it asks again.
	own bool
}

// sharedAsk is the key of one ask of GitHub that the results reads of a process share
// (shareFact): the client, which in a test process is one of many, what is asked, and of what.
type sharedAsk struct {
	client  *githubapp.Client
	what    string
	repo    string
	subject string
}

// ShareFact is shareFact for a package that reads a fact of its own: what names the ask, and
// client, repo and subject what it is asked of.
func ShareFact[T any](ctx context.Context, client *githubapp.Client, what, repo, subject string, ask func(context.Context) (T, error)) (T, error) {
	return shareFact(ctx, sharedAsk{client: client, what: what, repo: strings.ToLower(repo), subject: subject}, ask)
}

// errFlightLeaderPanicked ends the flight of a read whose ask panicked; each waiter asks again.
var errFlightLeaderPanicked = errors.New("the results read that led the shared ask panicked")

// shareFact runs ask once for every results read of the process that asks for key while it runs:
// the first runs ask on its own context, and each other waits for its answer on its own context,
// up to its own time limit. A flight its leader ended for a cause of its own (its context's end,
// its time limit or a panic) answers no waiter: each asks again. Outside a results read, or where
// the process shares nothing, ask runs as it is.
func shareFact[T any](ctx context.Context, key any, ask func(context.Context) (T, error)) (T, error) {
	read := resultsReadOf(ctx)
	if read == nil || read.sharing == nil {
		return ask(ctx)
	}
	flights := &read.sharing.flights
	var zero T
	for {
		flights.mu.Lock()
		if flights.calls == nil {
			flights.calls = map[any]*factFlight{}
		}
		flight, running := flights.calls[key]
		if !running {
			flight = &factFlight{done: make(chan struct{})}
			flights.calls[key] = flight
			flights.mu.Unlock()
			return leadFact(ctx, read, flights, key, flight, ask)
		}
		flights.mu.Unlock()
		var stopped <-chan struct{}
		if read.stop != nil {
			stopped = read.stop.Done()
		}
		select {
		case <-flight.done:
			if flight.own {
				continue
			}
			value, _ := flight.value.(T)
			return value, flight.err
		case <-ctx.Done():
			return zero, context.Cause(ctx)
		case <-stopped:
			cause := context.Cause(read.stop)
			if fact, _ := ctx.Value(factReadKey{}).(*factRead); fact != nil {
				fact.keptBy(cause)
			}
			return zero, cause
		}
	}
}

// leadFact runs ask for the flight's waiters and ends the flight, also where ask panics.
func leadFact[T any](ctx context.Context, read *ResultsRead, flights *factFlights, key any, flight *factFlight, ask func(context.Context) (T, error)) (value T, err error) {
	ended := false
	defer func() {
		flight.value, flight.err = value, err
		switch {
		case !ended:
			flight.err, flight.own = errFlightLeaderPanicked, true
		case err != nil:
			stopped := read.stop != nil && read.stop.Err() != nil && errors.Is(err, context.Cause(read.stop))
			flight.own = ctx.Err() != nil || stopped
		}
		flights.mu.Lock()
		delete(flights.calls, key)
		flights.mu.Unlock()
		close(flight.done)
	}()
	value, err = ask(ctx)
	ended = true
	return value, err
}
