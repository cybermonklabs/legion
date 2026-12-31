package cievents

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

// RepairCaller is the caller kind every GitHub call of the repair step counts under.
const RepairCaller = "ci_repair"

// CIRepairReadsPerPass is the most requests that one pass may send GitHub for one App installation,
// REST and GraphQL together, credentials and redirects included. GET /rate_limit draws on neither
// limit and is not among them.
const CIRepairReadsPerPass = 100

// CIRepairUsedCeiling is the share of a GitHub limit of an installation, REST core or GraphQL, in
// percent, at which the repair sends nothing more that draws on that limit: a request goes only
// while the highest count that an answer named in the last CIRepairQuotaFresh, with the repair's own
// requests not yet in it, is under it. What other callers send after that count was named shows in no
// count, so the rest of the limit is theirs.
const CIRepairUsedCeiling = 55

// CIRepairReadPace is the least time between two GitHub requests of one installation, token mints,
// lookups and redirects' follow-ups included, once the pass's first CIRepairReadWorkers have gone: at
// most 600 a minute, two thirds of the 900 points a minute GitHub's secondary limit allows REST
// endpoints.
const CIRepairReadPace = 100 * time.Millisecond

// CIRepairReadWorkers is how many object reads of one installation a pass has in flight at once. With
// one, a moment in which GitHub fails costs one claim, which holds its object for CIRepairClaimLease,
// and not one for each read in flight.
const CIRepairReadWorkers = 1

// CIRepairQuotaFresh is how old the highest count of an installation's limit may be when a request of
// the repair leaves. GitHub keeps two counters for one limit, and its answers can go on naming the
// lower one. Without a count of this age the limit is unknown, and its reads wait for the next pass.
const CIRepairQuotaFresh = 5 * time.Minute

// CIRepairQuotaAskAfter is the age of that count after which a pass asks GitHub for a new one
// (GET /rate_limit), once for each installation. The request goes out under the highest count known
// then, also where the reading failed.
const CIRepairQuotaAskAfter = time.Minute

// CIRepairCountRetryPace is how long after a failed reading of GitHub's counts a pass asks again.
const CIRepairCountRetryPace = 10 * time.Second

// CIRepairCountRetryFor is how long after its first try a pass goes on asking for an installation's
// counts. The delivery reconcile has other work after the repair.
const CIRepairCountRetryFor = time.Minute

// CIRepairClaimLease is how long a receipt's claim holds its object for a read the repair has not
// ended: the claim commits before the object request goes out, and a process that stops between
// the two, or before it stores the answer (ci_repair_outbox), ends nothing. Each pass first releases
// the claims older than this whose reads did not end, so their receipts are owed again. A read ends
// when the repair releases its claim or stores GitHub's answer; an answer GitHub gave with a server
// error is not stored. The claim of a stored answer stays, so an object GitHub answers with 404 is
// not read again every lease. The claims of a query or a list are written one lease back, so
// the next pass releases those of a process that stopped before the answer.
const CIRepairClaimLease = 30 * time.Minute

// Waits are the repair's waits: W between two reads of one need and before a quiet head is read, G
// after the event that proves an object missing, GJob the same after a job's.
type Waits struct{ W, G, GJob time.Duration }

// DefaultWaits are production's waits.
var DefaultWaits = Waits{W: 10 * time.Minute, G: 2 * time.Minute, GJob: 2 * time.Minute}

// RepairStep reads the objects that the record proves incomplete (ci_repair_needs), each by one read
// of that object, and the objects named by unapplied receipts whose raw copies are proved lost, up to 20
// commit statuses with one query and the other objects of a commit with GitHub's lists. Delivery
// reconciliation runs it under its existing lease; the CI intake applies the answers. Now is the clock
// that the needs are due by, the system's where nil.
type RepairStep struct {
	Pool           *store.Pool
	Publisher      *lanerepair.Publisher
	Waits          Waits
	ReadsPerPass   int
	ReadPace       time.Duration
	CountRetryPace time.Duration
	CountRetryFor  time.Duration
	ClaimLease     time.Duration
	Logger         *slog.Logger
	Now            func() time.Time

	answers *metrics.Counter

	mu                sync.Mutex
	seen              map[giveUpKey]bool
	primed            bool
	gaveUp            []metrics.GaugeSample
	owed              owedReport
	streamStops       streamStops
	needsReads        needsReads
	lastPass          time.Time
	staleHolds        staleHolds
	aloneNext         map[lanerepair.Object]bool
	stopAfterStore    func() bool
	turnTaken         func()
	stopBeforePublish func() bool
	publishRefused    func() error
	answerBytes       int
	needAnswerBytes   int
}

// NewRepairStep is a step that reads through publisher and whose needs wait by waits. On registry it
// keeps its gauges and counts a listing that no intake can count, as its publish failed: the objects
// that gave up (envoy_dispatch_ci_repair_gave_up_objects), and, from the last pass for up to twice that
// pass's interval, what each installation owes in proven loss ranges and how long that takes to read
// (envoy_dispatch_ci_repair_owed_objects, envoy_dispatch_ci_repair_drain_seconds_estimate), and which
// reads the last pass stopped for the fill of the answers' stream
// (envoy_dispatch_ci_repair_stream_stop). It also counts the reads of ci_repair_needs that ended at
// CIRepairNeedsReadLimit (envoy_dispatch_ci_repair_needs_read_timeouts_total).
func NewRepairStep(pool *store.Pool, publisher *lanerepair.Publisher, waits Waits, logger *slog.Logger,
	registry *metrics.Registry) *RepairStep {
	s := &RepairStep{Pool: pool, Publisher: publisher, Waits: waits, Logger: logger, answers: RepairAnswers(registry)}
	s.registerGaveUp(registry)
	s.registerOwed(registry)
	s.registerStreamStops(registry)
	s.registerNeedsReads(registry)
	return s
}

func (s *RepairStep) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func (s *RepairStep) log() *slog.Logger {
	if s.Logger != nil {
		return s.Logger
	}
	return slog.Default()
}

// Run runs one pass, whose reads end at deadline. The delivery reconcile passes one pass interval
// from the step's start, which Run also takes as the spacing of passes. Before its reads the pass
// publishes the answers that earlier reads stored in ci_repair_outbox and did not see the broker
// store, for a quarter of its time at most.
//
// Each installation has one loop, which sends one read after the other. On each of GitHub's two limits
// three kinds of read take turns (nextRead). Of ten requests, 4 are for the objects that the record
// proves incomplete and 6 for lost objects. Of those 6, 4 go to the heads of open pull requests, one head
// after the other, and 2 to the objects that are owed the longest. A kind with nothing to send leaves its
// turn to the next one, and the two limits take turns as well. The next pass goes on where this one
// stopped (ci_repair_turns).
//
// The objects that the record proves incomplete take at most NeedReadsPerPass of an installation's
// requests while a lost object is owed that the pass can read, and NeedGraphQLReadsPerPass of them by
// GraphQL in any case (needRoom). Those of a head that is quiet go last, SilentRunReadsPerPass at most.
// Of the others those never read go before those read before, the earliest due first. A list of a
// suite's runs that takes several requests goes only where the pass and the limit have room for all of
// them, and the objects after it go in its place. The pass reads none while the intake is stuck, and
// none whose proof is newer than the oldest copy that the intake has not applied, since that copy may
// complete the object. While the recovery owes a receipt at a head, or its answer may still be on its
// way to the record, the objects there wait, so that the two read none twice. The pass decides all this
// before it publishes the stored answers, or an object could be read while the recovery's answer has
// just left the table. An answer is published on the lane at once and not stored in ci_repair_outbox: a
// read whose answer is not published or not usable leaves its object owed.
//
// The answers go to the stream that webhooks come in on, and that stream refuses every message once
// it is full. So the pass asks how full it is before each request, a page, a query, a lookup and a
// token included, and before it publishes answers of lost objects. At CIRepairStreamCeiling it reads
// and publishes nothing more for lost objects: answers already read stay in ci_repair_outbox, and an
// answer that is a server error is dropped, so that its object is read again after its claim. At
// CIRepairNeedsStreamCeiling it reads nothing more for the objects that the record proves incomplete.
// Where NATS does not say, both stop. A stop holds for the rest of the pass, which logs it once.
//
// Each installation's reads run apart from the others'. A request goes to GitHub only where
// repairRoom leaves room for it: at most CIRepairReadsPerPass a pass for the installation, REST and
// GraphQL together, token mints, redirects and installation lookups included, and only while the
// limit that it draws on is under CIRepairUsedCeiling. The pass writes its start to ci_repair_passes
// right before its first request. Where CIRepairPassesPerHour passes began in the last
// CIRepairPassWindow, or that write fails, it sends nothing, leaves everything owed and logs it. So
// the repair's requests for one installation in any hour have a bound that no restart, lease move or
// other caller can raise.
//
// The statuses that a scan finds lost go to GitHub 20 to a query. A query takes one request of the pass,
// and a pass sends an installation 13 of them at most. After a query that failed, or where a pass needs
// a 14th, each status goes out alone, in at most 4 passes of the installation in a CIRepairPassWindow.
// In a further pass they stay owed.
//
// The other lost objects of a commit go to GitHub with its lists of the commit's objects, each page of
// which takes one request of the pass, where a page shows two or more of them (requestFor). An object
// that the list leaves out goes out alone, and so do all of a list that failed.
//
// The loop mints a repository's token, when it must, before its first read there. A read of one object
// may send up to 11 requests (githubreads.Reserve), more than the GitHub client's redirect limit lets
// one read send, or as many as are left. A follow-up that the budget refuses leaves the read's object
// unrequested, so its claim is released and its receipt stays owed. The pass names an installation with
// the first object that it would read; a repository the App is not installed on costs it one lookup and
// no reads. A lookup or mint its budget, its deadline or a rate limit refuses leaves the receipt owed, the
// last stopping the installation's reads for the pass; one that fails another way leaves the
// repository's receipts for the range's next round. A pass reads objects of at most 8 ready ranges for
// an installation, the oldest first, and a range counts only where the pass sent a request for it. Each
// search for owed receipts looks at no more than 4 rows for each request that the pass may send, and
// fetches no more at a time than 4 for each request that is left. The objects of the legacy scan inside
// the retained range come after those of the ranges, under a bound of its own: at most 128 rows for each
// account and one read for each request, both halved while a proven prefix waits.
//
// A limit at the ceiling stops only the reads that draw on it: GraphQL for a commit status, REST core
// for every other object. The pass leaves out the receipts of a full limit without counting them
// against its rows, and the range's place stays before the first of them, so they come first once the
// limit has room, and a range that holds only such receipts is not finished.
//
// Each request checks the budget again in its turn (githubapp.WithRESTRequestPermit): the recorded
// rate-limit holds, and then, under the process's Counter's lock and in one read
// (githubapp.Client.RateAdmit), the count of the budget it draws on, of the installation whose token
// signs it: the highest used count among the answers of any caller in the process whose reset has not
// passed, each reset's count kept on its own, plus the repair's requests of that installation and
// counter the Counter holds charged. A request is charged from its admission; an answer whose used
// count rose above the count its reset held pays for it, and one that went out with no such answer
// stays charged until an hour after it ended, by when every counter it could have spent has reset.
// The charges live in the process alone, so a restart or a lease move forgets them. Where no answer
// named the count within CIRepairQuotaAskAfter, the pass reads GitHub's counts, once for the
// installation in the pass (repairPass.quota). It tries a failed reading again every
// CIRepairCountRetryPace for CIRepairCountRetryFor, but only while a limit has no count of the last
// CIRepairQuotaFresh: the wait would make a good count too old. A limit without such a count is
// unknown, as when GitHub's reading names the lower of its two counters. Then the reads that draw on it
// stop for the pass like those of a full limit, and the others go on. The pass logs that once for each
// limit, with the count's reset and age, and how many passes in a row the limit was unknown. The
// requests that other callers send after the count was named are in no count, so the limit's share over
// the ceiling is left to them.
// A read GitHub refuses with a rate limit, its body read or not, stops the installation's reads for
// the pass, and the client records the wait the refusal names, its Retry-After or, with no request
// left, its reset (githubapp's rateLimitAt), as a hold of the installation's scope that every later
// request of the repair checks first: no pass sends that installation's requests again before the
// moment GitHub named. A status query GitHub answered with the requested status, though it spent the
// last of the budget, is read.
//
// Every installation's loop runs at once. Each request after the first CIRepairReadWorkers, a redirect's
// follow-up included, goes at least CIRepairReadPace after the one before, counted from when the one
// before passed its check of the holds; a request whose turn would pass the deadline is not sent. After
// all loops, also when a deploy cuts the pass, the pass writes the turns and the place of each range,
// while its process holds the lease. The place is the first receipt that is still owed, whichever loop
// or limit left it; a receipt whose read failed, or whose repository the pass could not read, does not
// hold it and waits for the range's next round. Inside the retained range the pass first proves each
// candidate's copy absent, and its cursor stops at the first copy it can prove neither present nor
// absent; a read the budget refused holds that cursor only where the pass met such a copy. A read whose object request never
// went out, its first request refused or a redirect's follow-up refused, and a read GitHub refused
// with a rate limit, release their claim under the object's lock; a receipt that inherits the claim
// takes the lock too and copies the claim again, so the receipt stays owed. One whose object request
// may have reached GitHub otherwise keeps its claim, the claim's time and the earliest time its answer
// can be stored, which a receipt that inherits the claim inherits too: once the read ends
// (CIRepairClaimLease), for as long as the receipt is kept; until then, for CIRepairClaimLease, after
// which the pass releases it under the object's lock before its reads, as it does a claim of a process
// that stopped mid-read. After the reads the pass records and logs, for each
// installation, the objects it still owes and how long they take to read at what its REST window
// leaves a pass, within 30 seconds of the reads; where it leaves nothing, how long
// from the window's reset at CIRepairReadsPerPass a pass.
func (s *RepairStep) Run(ctx context.Context, deadline time.Time) {
	if s == nil || s.Pool == nil || s.Publisher == nil {
		return
	}
	start := time.Now()
	stop := ctx
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	needs, err := s.listNeeds(ctx)
	if err != nil && !errors.Is(err, errNeedsReadLimit) {
		s.log().Error("dispatch ci repair: list the owed objects", "error", err)
	}
	pass := newRepairPass(start, deadline.Sub(start))
	defer s.noteStreamStops(pass)
	if err := s.publishOutbox(ctx, &pass.lostStop, start.Add(deadline.Sub(start)/partsOfAPass)); err != nil {
		s.log().Error("dispatch ci loss recovery: publish stored answers", "error", err)
	}
	if err := s.releaseLapsedClaims(ctx); err != nil {
		s.log().Error("dispatch ci loss recovery: release lapsed claims", "error", err)
	}
	if err := s.noteGaveUp(ctx, s.now()); err != nil && !errors.Is(err, errNeedsReadLimit) {
		s.log().Error("dispatch ci repair: report the objects that gave up", "error", err)
	}
	pass.due = needs
	if err := s.recoverLoss(ctx, pass); err != nil {
		s.log().Error("dispatch ci loss recovery: pass failed", "error", err)
	}
	s.reportOwed(stop, pass)
}

var repairAnswers sync.Map

// RepairAnswers is the intake's count of applied repair answers by need and result.
func RepairAnswers(registry *metrics.Registry) *metrics.Counter {
	if registry == nil {
		return nil
	}
	counter, _ := repairAnswers.LoadOrStore(registry, sync.OnceValue(func() *metrics.Counter {
		return registry.NewCounter("envoy_dispatch_ci_repair_answers_total",
			"Repair answers the CI intake applied, by the need that read them and their result.")
	}))
	return counter.(func() *metrics.Counter)()
}

// CountRepairAnswer also accepts legacy listing answers that remain on the lane
// during rollout. A replay, a backfill and a refused or parked message count nothing.
func CountRepairAnswer(counter *metrics.Counter, result Result) {
	answer := result.Repair
	if counter == nil || answer == nil || !answer.IsRead() || answer.Need == "" || result.Refused != "" || result.Parked != "" {
		return
	}
	need := [2]string{"need", answer.Need}
	if answer.Need == "3" {
		if answer.Kind == contracts.GithubCheckRun && answer.Status == http.StatusOK {
			counter.Inc(need, [2]string{"result", "listed"})
		}
		if answer.ListingLast && answer.ListingResult != "" {
			counter.Inc(need, [2]string{"result", answer.ListingResult})
		}
		return
	}
	outcome := contracts.ListingNothingNew
	switch {
	case answer.Status != http.StatusOK || answer.Phase == contracts.RepairPhaseToken:
		outcome = contracts.ListingFailed
	case slices.ContainsFunc(result.Applied, func(a Applied) bool { return a.Changed }):
		outcome = contracts.ListingChanged
	}
	counter.Inc(need, [2]string{"result", outcome})
}
