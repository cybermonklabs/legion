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
// lookups and redirects' follow-ups included: at most 600 a minute, two thirds of the 900 points a minute
// GitHub's secondary limit allows REST endpoints.
const CIRepairReadPace = 100 * time.Millisecond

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

// Waits are the repair's waits: W between two reads of one need and before a silent commit is asked about, G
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
	Pool             *store.Pool
	Publisher        *lanerepair.Publisher
	Waits            Waits
	ReadsPerPass     int
	ReadPace         time.Duration
	CountRetryPace   time.Duration
	CountRetryFor    time.Duration
	Logger           *slog.Logger
	Now              func() time.Time
	ListenerRequests func(ctx context.Context) ([]contracts.CIReadRequest, error)

	VerdictAppID string

	answers *metrics.Counter

	mu                sync.Mutex
	given             map[HeadRef][]givenUp
	givenWhole        []givenUp
	gaveUp            []metrics.GaugeSample
	heldCommits       []metrics.GaugeSample
	owed              owedReport
	streamStops       streamStops
	lastPass          time.Time
	staleHolds        staleHolds
	aloneNext         map[lanerepair.Object]bool
	runsListed        listedRuns
	stopAfterStore    func() bool
	turnTaken         func()
	stopBeforePublish func() bool
	publishRefused    func() error
	beforeEachAnswer  func()
	commitsPerLook    int
	looksLast         time.Duration
	needsReads        needsReads
	searchLasts       time.Duration
	silentGroup       int
	judgingLasts      time.Duration
	answerBytes       int
	needAnswerBytes   int
	outboxBytes       int64
}

// NewRepairStep is a step that reads through publisher and whose needs wait by waits. On registry it
// keeps its gauges and counts a listing that no intake can count, as its publish failed: the objects
// that gave up (envoy_dispatch_ci_repair_gave_up_objects), and, from the last pass for up to twice that
// pass's interval, what each installation owes in proven loss ranges and how long that takes to read
// (envoy_dispatch_ci_repair_owed_objects, envoy_dispatch_ci_repair_drain_seconds_estimate), and which
// reads the last pass stopped for the fill of the answers' stream
// (envoy_dispatch_ci_repair_stream_stop). It also counts the statements that ended at
// CIRepairNeedsReadLimit, in the search for needs and before it in the end of gaps
// (envoy_dispatch_ci_repair_needs_read_timeouts_total).
func NewRepairStep(pool *store.Pool, publisher *lanerepair.Publisher, waits Waits, logger *slog.Logger,
	registry *metrics.Registry) *RepairStep {
	s := &RepairStep{Pool: pool, Publisher: publisher, Waits: waits, Logger: logger, answers: RepairAnswers(registry)}
	s.registerGaveUp(registry)
	s.registerOwed(registry)
	s.registerHeld(registry)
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
// from the step's start, which Run also takes as the spacing of passes. An answer stays in ci_repair_outbox
// until the intake applied it: where the intake is Waits.W past its publish without it, the pass publishes
// it once more, and after a second loss it reads the object again.
//
// The pass lists the objects that the record proves incomplete before it publishes stored answers. An
// answer of the recovery that has just left ci_repair_outbox may not be in the record yet, so a later
// list would have its object read twice. Its answer for such an object is not stored in ci_repair_outbox:
// an answer that is lost leaves the object owed.
//
// A commit whose CI messages stopped, and that the record or the webhook listener still holds open, is asked
// about before anything of it is read (lookForSilent): one GraphQL query names the suites of up to
// commitsPerQuestion commits. While GitHub calls one of them running, the question comes again at growing
// distances for a day. At most QuestionsPerPass of these queries go in a pass, after the other needs by
// GraphQL. A commit that stays held is named in the log once.
//
// The answers go to the stream that webhooks come in on, and that stream refuses every message once it is
// full. So the pass asks how full it is before each request and each publish, and stops for lost objects
// at CIRepairStreamCeiling and for the others at CIRepairNeedsStreamCeiling.
//
// The start in ci_repair_passes is written before the first request, and a pass that cannot write it
// sends nothing. So no restart, lease move or other caller raises the bound of an installation's hour.
//
// The loop for re-runs (RunHeld) records the most requests of its lists there too, and a pass counts each
// hundred that they begin as one pass, so both together stay in CIRepairPassesPerHour. The loop has a lease
// of its own (HeldReadsLease): it lists a suite 10 seconds after a re-run's last message, and a pass keeps
// the delivery reconcile's lease to its end.
//
// The requests charged before their answers live in the process alone (githubrate.Counter.Admit), so a
// restart or a lease move forgets them. GitHub keeps two counters for one limit, and its reading can name
// the lower one. Then the limit is unknown, and only the reads that draw on it stop.
//
// A receipt whose limit is full keeps its range's place. One whose read failed does not, or an object
// that GitHub never answers would hold the range.
//
// A read whose object request did not go out, or that a rate limit refused, gives its claim back. One that
// may have reached GitHub keeps it for CIRepairClaimLease, because its answer may still arrive.
func (s *RepairStep) Run(ctx context.Context, deadline time.Time) {
	if s == nil || s.Pool == nil || s.Publisher == nil {
		return
	}
	start := time.Now()
	stop := ctx
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	if err := s.endGaps(ctx); err != nil && !errors.Is(err, errNeedsReadLimit) {
		s.log().Error("dispatch ci repair: end the gaps that the intake is past", "error", err)
	}
	pass := newRepairPass(start, deadline.Sub(start))
	moment, err := s.intakeMoment(ctx)
	var lostBefore time.Time
	if moment.known {
		lostBefore = moment.answersThrough.Add(-s.Waits.W)
	}
	if err := s.tendOutbox(ctx, pass, lostBefore); err != nil {
		s.log().Error("dispatch ci loss recovery: look after the stored answers", "error", err)
	}
	search := s.searchNeeds(ctx, moment)
	if err == nil {
		pass.due, err = s.listNeeds(ctx, moment, search)
	}
	if err != nil && !errors.Is(err, errNeedsReadLimit) {
		s.log().Error("dispatch ci repair: list the owed objects", "error", err)
	}
	if pass.silent, err = s.lookForSilent(ctx, moment); err != nil {
		s.log().Error("dispatch ci repair: look for silent commits", "error", err)
	}
	defer s.noteStreamStops(pass)
	publishing := time.Now()
	if err := s.publishOutbox(ctx, &pass.lostStop, lostBefore, publishing.Add(deadline.Sub(publishing)/partsOfAPass)); err != nil {
		s.log().Error("dispatch ci loss recovery: publish stored answers", "error", err)
	}
	if err := s.releaseLapsedClaims(ctx); err != nil {
		s.log().Error("dispatch ci loss recovery: release lapsed claims", "error", err)
	}
	if err := s.noteGaveUp(ctx, search, s.now()); err != nil {
		s.log().Error("dispatch ci repair: report the objects that gave up", "error", err)
	}
	if err := s.recoverLoss(ctx, pass); err != nil {
		s.log().Error("dispatch ci loss recovery: pass failed", "error", err)
	}
	s.reportSilent(stop, pass.silent)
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
