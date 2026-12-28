//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package cievents

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

// RepairCaller is the caller kind every GitHub call of the repair step counts under.
const RepairCaller = "ci_repair"

// CIRepairReadsPerPass is the fewest requests, credentials and redirects included, that one pass
// may send GitHub for one App installation whose REST core window leaves this many or more under
// the ceiling (CIRepairUsedCeiling), and the allowance of an installation whose window Dispatch has
// seen no live answer of. A window that leaves fewer under the ceiling gives what it leaves, and
// none at or past it.
const CIRepairReadsPerPass = 100

// CIRepairMostReadsPerPass is the most requests one pass may send GitHub for one App installation.
const CIRepairMostReadsPerPass = 1000

// CIRepairUsedCeiling is the most of each of an installation's GitHub limits, REST core and
// GraphQL, in percent, that the window's used count and the repair's own requests not yet in it may
// reach: the repair sends a request only while they stay at or under it. The rest of the limit is
// the other callers': the 10 points between the ceiling and 70% of the limit hold their requests
// that no answer has shown the repair yet, in this process or another, and those they send after
// the repair stops.
const CIRepairUsedCeiling = 60

// CIRepairReadPace is the least time between two GitHub requests of one installation, token mints,
// lookups and redirects' follow-ups included, once the pass's first CIRepairReadWorkers have gone: at
// most 600 a minute, two thirds of the 900 points a minute GitHub's secondary limit allows REST
// endpoints.
const CIRepairReadPace = 100 * time.Millisecond

// CIRepairReadWorkers is how many object reads of one installation a pass has in flight at once.
const CIRepairReadWorkers = 6

// CIRepairQuotaFresh is how recently one of GitHub's answers must have named an installation's
// counter window for a read to go out under that window alone. A read whose window no answer has
// named this recently first asks GitHub the installation's counts (GET /rate_limit), at most once
// per installation in a pass, and goes out under the higher of the two counts.
const CIRepairQuotaFresh = time.Minute

// CIRepairClaimLease is how long a receipt's claim holds its object for a read the repair has not
// ended: the claim commits before the object request goes out, and a process that stops between
// the two, or before it publishes the answer, ends nothing. Each pass first releases the claims
// older than this whose reads did not end, so their receipts are owed again. A read ends when the
// repair releases its claim, publishes GitHub's answer, or finds the answer unprovable or not of the
// object; the claim then stays, so an object GitHub answers with 404 is not read again every lease.
const CIRepairClaimLease = 30 * time.Minute

// RepairStep reads the objects named by unapplied receipts only when their raw
// copies are proved lost. Delivery reconciliation runs it under its existing
// lease; the CI intake applies the answers.
type RepairStep struct {
	Pool      *store.Pool
	Publisher *lanerepair.Publisher
	// ReadsPerPass, where positive, is each installation's allowance in every pass, in place of the
	// one its rate window gives (Run).
	ReadsPerPass int
	// ReadPace, where positive, replaces CIRepairReadPace.
	ReadPace time.Duration
	// ClaimLease, where positive, replaces CIRepairClaimLease.
	ClaimLease time.Duration
	// AnswerClockSkew, where positive, replaces receiptAnswerClockSkew.
	AnswerClockSkew time.Duration
	Logger          *slog.Logger

	mu       sync.Mutex
	owed     owedReport
	lastPass time.Time
	// staleHolds counts, for each installation, the passes in a row that stopped it on a count the
	// pass's reading left stale (installationReads.permit).
	staleHolds staleHolds
	// searches is where each lapsed claim's answer search goes on in the next pass (searchStoredAnswer).
	searches map[answerSearchKey]answerSearch
	// answerLooks is where each answered claim's answer search goes on in the next pass
	// (checkAnsweredClaims).
	answerLooks map[answerSearchKey]answerSearch
	// stopAfterStore, set by a test alone, is asked after the broker stored a read's answer: where it
	// answers true, the read ends there and does nothing more, as a process that stops then would.
	stopAfterStore func() bool
	// turnTaken, set by a test alone, runs in each installation's permit when a request past the first
	// CIRepairReadWorkers has waited its turn, before the check of the recorded holds.
	turnTaken func()
	// stopBeforePublish, set by a test alone, is asked after a read's answer is stored in
	// ci_repair_outbox and before its publish: where it answers true, the read ends there.
	stopBeforePublish func() bool
	// publishRefused, set by a test alone, is asked before each publish of stored answers on a
	// subject: an error it answers stands for the broker refusing that publish.
	publishRefused func(subject string) error
}

func NewRepairStep(pool *store.Pool, publisher *lanerepair.Publisher, logger *slog.Logger) *RepairStep {
	return &RepairStep{Pool: pool, Publisher: publisher, Logger: logger}
}

func (s *RepairStep) log() *slog.Logger {
	if s.Logger != nil {
		return s.Logger
	}
	return slog.Default()
}

// Run runs one pass, whose reads end at deadline. The delivery reconcile passes one pass interval
// from the step's start, which Run also takes as the spacing of passes.
//
// Each installation's reads run under an allowance of their own, so one installation's budget
// never pays for another's reads: the requests the pass may send GitHub for it, token mints,
// redirects and installation lookups included. The scan mints a repository's token, when it must,
// before its first read, and reserves 11 requests for each read it plans (githubreads.Reserve), more
// than the GitHub client's redirect limit lets one read send, so no later lookup or read can spend
// them and a read finishes however GitHub redirects it; the read gives back what it leaves. When
// fewer than 11 are left, the scan waits for the reads in flight to give back theirs and reserves
// all that is left for one read once none is in flight. A follow-up the allowance refuses leaves
// the read's object unrequested, so its claim is released and its receipt stays owed. The pass
// names an installation with the first of its receipts it would read, so a repository the App is
// not installed on does not set the allowance and costs it one lookup and no reads. A lookup or
// mint its budget, its deadline, the ceiling or a rate limit refuses holds the range's cursor at
// the receipt that needed it, the last two stopping the installation's reads for the pass; one that
// fails another way leaves the repository's receipts for the range's next round. The allowance
// comes from the installation's REST core window, which every read but a commit status's draws on,
// as the newest GitHub answers the process saw name it (githubapp.Client.RateWindow):
// CIRepairUsedCeiling of the limit rounded down, less the most used the window has shown, less what
// the other callers will spend before the reset at the pace they spent the window so far, spread
// over the passes left until the reset, and held between CIRepairReadsPerPass and
// CIRepairMostReadsPerPass, but never more than the window leaves under the ceiling: the floor
// yields to it. Reserving the other callers' pace leaves the ceiling's room to them at the reset
// under a steady load, where the remaining room alone would let the last passes before the reset
// spend it, and where the floor does not take its place: a window whose forecast leaves nothing
// still allows the floor while it is under the ceiling. A window not seen, with no used count, or
// past its reset, gives CIRepairReadsPerPass. The pass scans at most 4 receipt rows for each
// request of the installation's allowance, and no more at a time than 4 for each request its budget
// has left.
//
// Each request checks the budget again in its turn (githubapp.WithRESTRequestPermit): the recorded
// rate-limit holds, and then, under the process's Counter's lock and in one read
// (githubapp.Client.RateAdmit), the count of the budget it draws on, the REST core counter or, for
// a commit status's GraphQL query, the GraphQL counter, of the installation whose token signs it:
// the highest used count among the answers of any caller in the process whose reset has not
// passed, each reset's count kept on its own, plus the repair's requests of that installation and
// counter the Counter holds charged. A request is charged from its admission; an answer whose used
// count rose above the count its reset held pays for it, and one that went out with no such answer
// stays charged until an hour after it ended, by when every counter it could have spent has reset.
// The charges live in the process alone, so a restart or a lease move forgets them. When no answer
// named that highest count within CIRepairQuotaFresh, the pass reads GitHub's count, once for the
// installation in the pass (repairPass.quota), and checks the holds and the count again; a highest
// count that reading leaves as old, as when it names another reset, stops the installation's reads
// for the pass, and the pass logs the installation, that count's reset and age, and how many passes
// in a row it stopped this way. Once the count reaches the ceiling, the pass sends nothing more for
// the installation; the requests of other callers GitHub has not answered are not in it, which the
// room between the ceiling and 70% of the limit leaves them. A read GitHub refuses with a rate limit,
// its body read or not, stops the installation's reads for the pass, and the client records the
// wait the refusal names, its Retry-After or, with no request left, its reset (githubapp's
// rateLimitAt), as a hold of the installation's scope that every later request of the repair checks
// first: no pass sends that installation's requests again before the moment GitHub named. A status
// query GitHub answered with the requested status, though it spent the last of the budget, is read.
//
// Each installation's receipts are scanned, its repositories looked up and its objects read on its
// own, every installation at once, the reads in receipt order on CIRepairReadWorkers workers that
// start each read as soon as the scan plans it. Its first CIRepairReadWorkers requests go at once
// and each later one, a redirect's follow-up included, goes at least CIRepairReadPace after the one
// before, counted from when the one before passed its check of the holds; a request whose turn
// would pass the deadline is not sent. A range's cursor stops at the first receipt whose read the
// pass did not start, or whose read its budget, its deadline, the ceiling or a rate limit
// refused; a receipt whose read failed any other way counts as processed and waits for the range's
// next round. A read whose object request never went out, its first request
// refused or a redirect's follow-up refused, and a read GitHub refused with a rate limit, release
// their claim under the object's lock; a receipt that inherits the claim takes the lock too and
// copies the claim again, so the receipt stays owed. One whose object request may have reached
// GitHub otherwise keeps its claim, the claim's time and the earliest time its answer can be
// stored, which a receipt that inherits the claim inherits too: once the read ends
// (CIRepairClaimLease), for as long as the receipt is kept; until then, for CIRepairClaimLease,
// after which the pass releases it under the object's lock before its reads, as it does a claim
// of a process that stopped mid-read. A range the pass reaches with an
// installation's allowance spent keeps its turn, so the next pass reaches it first. After the reads
// the pass records and logs, for each installation, the objects it still owes and how long they
// take to read at its allowance (RegisterMetrics), within 10 seconds of the reads; at an allowance
// of 0, how long from the window's reset at CIRepairReadsPerPass a pass.
//
// The pass runs under the delivery-reconcile lease, so none of its NATS calls waits for a
// connection that is down (bus.WithLockHeld): each fails at once, and the pass's reads end at the
// first read that lost the connection, which fails the pass. An answer such a read stored is
// published by a later pass (publishOutbox).
func (s *RepairStep) Run(ctx context.Context, deadline time.Time) {
	if s == nil || s.Pool == nil || s.Publisher == nil {
		return
	}
	start := time.Now()
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	ctx = bus.WithLockHeld(ctx)
	if err := s.checkAnsweredClaims(ctx); err != nil {
		s.log().Error("dispatch ci loss recovery: check answered claims", "error", err)
	}
	notifications, err := s.publishOutbox(ctx)
	if err != nil {
		s.log().Error("dispatch ci loss recovery: publish stored answers", "error", err)
	}
	if notifications != 0 {
		ctx = withNotificationEpoch(ctx, notifications)
	}
	if err := s.releaseLapsedClaims(ctx); err != nil {
		s.log().Error("dispatch ci loss recovery: release lapsed claims", "error", err)
	}
	pass := newRepairPass(start, deadline.Sub(start))
	if err := s.recoverLoss(ctx, pass); err != nil {
		s.log().Error("dispatch ci loss recovery: pass failed", "error", err)
	}
	s.reportOwed(ctx, pass)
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
