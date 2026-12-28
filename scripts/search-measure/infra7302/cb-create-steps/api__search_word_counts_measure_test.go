//go:build measure

package api

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"text/tabwriter"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/hubtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	// keptCountsMultiple is the rate the measurements write at, as a multiple of production's mean
	// rate over the day keptCountsRoutes' counts are read from: ten times that day's busiest hour,
	// whose 6,936 events were 1.36 times its mean hour of 122,656 / 24.
	keptCountsMultiple = 10 * 6936.0 / (122656.0 / 24)
	// keptCountsSeed makes each run send the same writes in the same order.
	keptCountsSeed = 20261219
	// keptCountsDocuments is how many documents the load makes for its document versions: a
	// version names the token of the one it replaces, so two versions of one document at once
	// would refuse each other, and the load writes each document from one writer at a time.
	keptCountsDocuments = 64
	// keptCountsInFlight bounds the writes the load has open at once. A write that finds every
	// slot taken waits, and is counted as behind the rate.
	keptCountsInFlight = 256
	// keptCountsWarmUp is how long the writes run before the walk starts, so that the walk starts
	// under the load rather than beside its first writes: the walk waits until the load has sent the
	// writes its rate makes in that time.
	keptCountsWarmUp = 30 * time.Second
	// keptCountsSettle is how long the walk's measurement waits, once the writes stop, for the
	// worker's line of taking each write made during the walk (keptCountsStampBook.awaitTaken).
	keptCountsSettle = 2 * time.Minute
	// keptCountsFillWriters is how many writers the fill sends its writes from at once
	// (keptCountsLoad.fill), and keptCountsFillRoute what a fill's write's route is printed with.
	keptCountsFillWriters = 16
	keptCountsFillRoute   = ", unpaced fill"
	// keptCountsSlowStatement is the time from which auto_explain reports the plan of a statement
	// on the backlog measurement's server's pool and its measured creates' pool
	// (keptCountsSlowPlans).
	keptCountsSlowStatement = 500 * time.Millisecond
	// keptCountsBoundStep is the longest a gate step its bound ended may take: the bound
	// (duplicateGateTimeout) and the rollback after it.
	keptCountsBoundStep = 2200 * time.Millisecond
	// keptCountsCommitAfterGate is the longest the median of a step's creates may take from the end
	// of a create's gate step to its write's commit.
	keptCountsCommitAfterGate = 250 * time.Millisecond
	// keptCountsLockHold is the longest a batch of the walk may hold the search items lock at p95.
	keptCountsLockHold = 250 * time.Millisecond
	// keptCountsSlowHold is the hold from which a batch of the walk is reported by itself, with what
	// ran beside it (logKeptCountsSlowHolds): between the walk's target for a batch
	// (store.SearchWordCountsFillBatchTarget) and keptCountsLockHold.
	keptCountsSlowHold = 200 * time.Millisecond
	// keptCountsReadBatches is about how many of the walk's batches the report reads the rows of, beside
	// the slow ones: each read takes tens of milliseconds, and a walk under load has over 20,000 batches.
	keptCountsReadBatches = 2000
	// keptCountsWalkSampleEvery is how often the walk's sampler reads every backend of the server:
	// several times within a batch of keptCountsSlowHold.
	keptCountsWalkSampleEvery = 50 * time.Millisecond
	// keptCountsCostRows is the fewest rows of a batch that logKeptCountsHoldCosts reads: the walk
	// starts each kind at one row and doubles, and those first holds are the batch's fixed cost.
	keptCountsCostRows = 16
	// keptCountsSyncs is how many commits logKeptCountsMachine times.
	keptCountsSyncs = 200
	// keptCountsLockText is the search items lock's statement (store's lockSearchItemsQuery), which
	// each batch of the walk takes before it reads anything.
	keptCountsLockText = "pg_advisory_xact_lock(hashtext('dispatch-search-items'), 0)"
	// keptCountsSampleEvery is how often keptCountsSampler reads what the measurement's backends
	// are doing, and keptCountsListedEvery how often it reads which projects are on the walk's
	// list.
	keptCountsSampleEvery = 100 * time.Millisecond
	keptCountsListedEvery = time.Second
	// keptCountsSampleRows bounds the rows keptCountsSampler prints for each pool.
	keptCountsSampleRows = 15
	// keptCountsTruncated is the length from which keptCountsStatementOf reads a statement of
	// pg_stat_activity as cut: the view holds a statement's first track_activity_query_size bytes
	// but one, 1,023 at that setting's default.
	keptCountsTruncated = 1000
	// keptCountsAgent opens the user agent each create of the load is sent under, followed by the
	// create's number, so its access-log line can be told from every other.
	keptCountsAgent = "dispatch-kept-counts-load/"
)

// The backlog measurement's sizes, which the smoke switch shrinks (keptCountsSmoke).
var (
	// keptCountsBacklogCreates is how many creates the backlog measurement reads in each of its
	// projects at each backlog.
	keptCountsBacklogCreates = 10
	// keptCountsBacklogFirst is the first backlog after the empty queue that the measurement reads
	// at (keptCountsNextBacklog).
	keptCountsBacklogFirst = 100
	// keptCountsBacklogDoubled is the backlog up to which each backlog the measurement reads at is
	// twice the one before, and keptCountsBacklogStep the most queue rows between two backlogs
	// past it.
	keptCountsBacklogDoubled = 20000
	keptCountsBacklogStep    = 5000
	// keptCountsBacklogLongest bounds how long the backlog measurement lets the queue grow while it
	// looks for the backlog at which the gate's whole read reaches its bound; a run that reaches that
	// time reports the largest backlog it read and that the read stayed under its bound there. The
	// paced load alone makes the queue grow by about 550 rows a minute, so the measurement fills the
	// queue between its steps (keptCountsLoad.fill).
	keptCountsBacklogLongest = 3*time.Hour + 30*time.Minute
	// keptCountsBacklogLeast is the least backlog, in queue rows, at or below which the gate's whole
	// read must not reach its bound at its median (keptCountsBars).
	keptCountsBacklogLeast = 45000
	// keptCountsNearCopies is how many near-copy creates each step of the backlog measurement
	// sends (keptCountsLoad.nearCopies).
	keptCountsNearCopies = 10
)

// keptCountsSmokeEnv names the switch that a seed Job's --smoke alone sets, under which the
// measurements run every phase on a small database that cmd/dispatch-seed builds, in minutes: their
// sizes shrink to what that database holds, and a bar that only the full seed's size can meet is
// printed and not judged (keptCountsJudge), so that the smoke fails on a fault of the harness alone.
const keptCountsSmokeEnv = "DISPATCH_BENCH_SMOKE"

var keptCountsSmoke = os.Getenv(keptCountsSmokeEnv) == "1"

func init() {
	if !keptCountsSmoke {
		return
	}
	keptCountsBacklogCreates, keptCountsNearCopies = 3, 3
	keptCountsBacklogFirst, keptCountsBacklogDoubled, keptCountsBacklogStep = 25, 100, 100
	keptCountsBacklogLeast = 300
	keptCountsBacklogExplained = []int{100, 200, keptCountsBacklogLeast}
	keptCountsBacklogLongest = 3 * time.Minute
	keptCountsStampBlock = 10 * time.Second
	// The smoke seed's smallest public project, whose creates the backlog reads, holds 11 issues.
	relatedPickTimingTexts = 10
}

// keptCountsJudge is how t fails on a bar that only the full seed's size can meet: t.Errorf, or under
// the smoke switch a line that says the bar was not judged.
func keptCountsJudge(t testing.TB) func(format string, args ...any) {
	if !keptCountsSmoke {
		return t.Errorf
	}
	return func(format string, args ...any) { t.Logf("smoke, not judged at this size: "+format, args...) }
}

// keptCountsLargestQueueEnv names, where it is set, the most rows search_items_queue held during a
// run with the search items worker running under writes at keptCountsMultiple: the backlog
// measurement's first bar is ten times it where that is more than keptCountsBacklogLeast
// (keptCountsBars).
const keptCountsLargestQueueEnv = "DISPATCH_BENCH_LARGEST_QUEUE"

// keptCountsControlEnv names, for a run with a mutated head, the one side of R5's limit it reads:
// below, near copies of an issue the worker has not taken, which must be refused; or past, the steps
// of the listed projects (keptCountsListedSteps), of which those past the gate's bound must be let in
// soon after it.
const keptCountsControlEnv = "DISPATCH_BENCH_BACKLOG_CONTROL"

// keptCountsBacklogExplained are the backlogs at which the backlog measurement prints the plans of
// the pick's set statement, the gate's scoring statement and the check's keyword match
// (explainKeptCountsStep).
var keptCountsBacklogExplained = []int{12800, 25600, keptCountsBacklogLeast}

// The application_name of each of the measurement's pools (keptCountsStore), which
// keptCountsSampler reads the backends of by its prefix.
const (
	keptCountsApplications = "kept-counts-"
	keptCountsServerName   = keptCountsApplications + "server"
	keptCountsWalkName     = keptCountsApplications + "walk"
	keptCountsWorkerName   = keptCountsApplications + "worker"
)

// keptCountsStatement is one statement of a create's gate and check, or of a write's check, as the
// measurements know it by its text: name, which the tables print it under and its variants share;
// variant, the Go name of its text, which tells the variants apart; step, the step of
// TestRelatedTermsPickTimingOnTheSeededDatabase's tables its time is summed into, if any; and setup,
// what the transaction it runs in sets before it, which an EXPLAIN of it sets too.
type keptCountsStatement struct {
	sql, name, variant, step string
	setup                    []string
}

// keptCountsStatementList is every such statement, in the order explainRelatedCreates compares
// their plans in: the picks', the gate's, then the check's in the order it sends them.
var keptCountsStatementList = []keptCountsStatement{
	{sql: relatedTermsSQL, name: "a pick's read of its text's lexemes", variant: "relatedTermsSQL"},
	{sql: relatedTermCountsSQL, name: "a pick's live count, for a project on the walk's list", variant: "relatedTermCountsSQL"},
	{sql: relatedTermSetSQL, name: "a pick's set statement over the kept counts", variant: "relatedTermSetSQL"},
	{sql: duplicateKeyLexemesQuery, name: relatedStepGateKeys, variant: "duplicateKeyLexemesQuery", step: relatedStepGateKeys},
	{sql: duplicateScoreQuery, name: relatedStepGateScore, variant: "duplicateScoreQuery", step: relatedStepGateScore},
	{sql: duplicateEqualLexemesQuery, name: "the gate's equal-lexemes statement", variant: "duplicateEqualLexemesQuery", step: relatedStepGateScore},
	{sql: relatedKeywordMatchesQuery, name: relatedStepMatches, variant: "relatedKeywordMatchesQuery", step: relatedStepMatches},
	{sql: relatedKeywordQuery, name: relatedStepKeyword, variant: "relatedKeywordQuery", step: relatedStepKeyword},
	{sql: relatedKeywordExcludingQuery, name: relatedStepKeyword, variant: "relatedKeywordExcludingQuery", step: relatedStepKeyword},
	{sql: relatedMeaningScopedStatement.plain, name: relatedStepMeaning, variant: "relatedMeaningScopedStatement.plain", step: relatedStepMeaning,
		setup: searchMeaningScan},
	{sql: relatedMeaningScopedStatement.excluding, name: relatedStepMeaning, variant: "relatedMeaningScopedStatement.excluding", step: relatedStepMeaning,
		setup: searchMeaningScan},
	{sql: relatedMeaningBoundStatement.plain, name: relatedStepMeaning, variant: "relatedMeaningBoundStatement.plain", step: relatedStepMeaning,
		setup: searchMeaningScan},
	{sql: relatedMeaningBoundStatement.excluding, name: relatedStepMeaning, variant: "relatedMeaningBoundStatement.excluding", step: relatedStepMeaning,
		setup: searchMeaningScan},
}

// keptCountsStatements names each statement of keptCountsStatementList by its text:
// keptCountsStatementClock times them, and keptCountsSampler names a sampled backend's statement
// by them.
var keptCountsStatements = func() map[string]string {
	names := make(map[string]string, len(keptCountsStatementList))
	for _, statement := range keptCountsStatementList {
		names[statement.sql] = statement.name
	}
	return names
}()

// keptCountsRoute is one write the load sends: its route as the tables print it, production's
// events of that write over the day the rates are read from, and how the load sends one.
type keptCountsRoute struct {
	name   string
	perDay float64
	write  func(*keptCountsLoad, *rand.Rand) keptCountsWrite
}

// keptCountsRoutes are the writes of the five kinds search_items holds, each at its share of
// production's writes of them over 2026-11-30T04Z to 2026-12-01T04Z (its events of that type)
// times keptCountsMultiple, 8.7 writes a second in all. A document version reads the document's token
// and uploads over it, as a client that replaces a document does; the load's own documents take
// them, since an upload over a document the seed wrote answers 404 (the seed builds no document
// state). Title edits are left out: that day's issue.updated events count every field's change,
// and a status, assignee or rank change writes no search_items row, since search reads those live.
var keptCountsRoutes = []keptCountsRoute{
	{name: "POST /api/v1/issues/{key}/comments", perDay: 27659, write: (*keptCountsLoad).writeComment},
	{name: "GET /api/v1/artifacts/{id}/text, POST /api/v1/issues/{key}/artifacts", perDay: 25675, write: (*keptCountsLoad).writeDocumentVersion},
	{name: "POST /api/v1/issues/{key}/messages", perDay: 1016, write: (*keptCountsLoad).writeMessage},
	{name: "POST /api/v1/issues", perDay: 840, write: (*keptCountsLoad).writeIssue},
	{name: "POST /api/v1/issues/{key}/asks", perDay: 418, write: (*keptCountsLoad).writeAsk},
}

// TestSearchWordCountsWalkUnderWritesOnTheSeededDatabase measures the search word counts' walk on
// the seeded measurement database (benchtime), restored from a dump taken before the counts'
// migration: it migrates the database to this head, as every database subcommand does
// (store.Migrate) and builds the search indexes a boot builds, which lists every project for the
// walk, and prints the database's census. Then, with the search items worker running and writes
// at keptCountsMultiple through the server's own routes (keptCountsRoutes), it runs the walk
// (store.FillSearchWordCounts) to its end, and prints:
//
//   - the walk's total time and the rows it counted;
//   - each batch's hold of the search items lock, from the moment its batch had the lock to its
//     commit, as the walk's own pool saw them (keptCountsLockClock): the time a worker batch that
//     came meanwhile waited behind it;
//   - the server's machine, its disk and how long a commit takes to reach it (logKeptCountsMachine),
//     and each batch that held the lock for longer than keptCountsSlowHold, with its rows, the batch
//     before it and what every backend of the server did meanwhile (logKeptCountsSlowHolds);
//   - the lag of each write made during the walk, from its write's commit to the worker's taking
//     it, both read from the head's commit stamps (keptCountsStampBook): the line the process logs
//     once a searchable write's Commit returns, and the line the worker logs once the batch that
//     took it has committed;
//   - each project the walk took off the list that a statement relisted, and the projects still
//     listed after it;
//   - each create the load sent, with its access-log line's create steps, its check's record and
//     whether its project was on the walk's list (logKeptCountsCreates); what the server's pool ran
//     for the gates and checks (logKeptCountsChecks); and what each of the measurement's pools'
//     backends was doing, sampled (keptCountsSampler).
//
// It fails where the head holds no commit stamps (requireKeptCountsStamps, migration
// 20261224201702), where a write failed, where a project is still listed after the walk, and where
// no project was listed to begin with: a database whose walk has run measures nothing. Its readings
// are wall time, so it runs only where DISPATCH_BENCH_TIMING is set as well as
// DISPATCH_BENCH_DATABASE_URL, and CI sets neither.
func TestSearchWordCountsWalkUnderWritesOnTheSeededDatabase(t *testing.T) {
	// Not parallel: it times the walk's batches and its writes' lag on the clock, which another test's work beside it would move.
	benchtime.Timing(t, os.Getenv(benchtime.TimingEnv))
	databaseURL := os.Getenv(benchtime.DatabaseURLEnv)
	runner := benchtime.Open(t, databaseURL)
	project := runner.Subjects().Project
	ctx := context.Background()
	database := benchtime.OpenStore(t, databaseURL)
	stamps := installKeptCountsStamps(t)
	logKeptCountsPhase(t, "the migration and the counts' list")
	migrateKeptCountsDatabase(t, ctx, database)
	requireKeptCountsStamps(t, ctx, database.Pool)
	listed := logKeptCountsCensus(t, ctx, database.Pool, "after the migration")
	if listed == 0 && keptCountsSmoke {
		listed = relistKeptCountsSmoke(t, ctx, database)
	}
	if listed == 0 {
		t.Fatal("no project is on the search word counts' list, so the walk has nothing to count: restore the dump again, which predates the counts' migration")
	}

	logKeptCountsMachine(t, ctx, database.Pool)
	walkClock := &keptCountsLockClock{locked: map[*pgx.Conn]*keptCountsHold{}}
	walkStore := keptCountsStore(t, database, keptCountsWalkName, walkClock, nil)
	workerStore := keptCountsStore(t, database, keptCountsWorkerName, nil, nil)
	serverClock := &keptCountsStatementClock{}
	handler, createLines := keptCountsServer(t, keptCountsStore(t, database, keptCountsServerName, serverClock, nil), nil)
	load := newKeptCountsLoad(t, ctx, runner.Conn(), database.Pool, handler, project)

	workerWake := hubtest.Wakes(t, workerStore, EventsChannel)[0]
	workerCtx, stopWorker := context.WithCancel(t.Context())
	workerDone := make(chan struct{})
	go func() {
		defer close(workerDone)
		RunSearchItemsWorker(workerCtx, workerStore, workerWake)
	}()
	logKeptCountsPhase(t, "the load's documents and the drained queue")
	load.makeDocuments(t)
	awaitKeptCountsQueueEmpty(t, ctx, database.Pool)

	sampler := newKeptCountsSampler(benchtime.OpenStore(t, databaseURL).Pool)
	sampler.every, sampler.keeps = keptCountsWalkSampleEvery, true
	sampleCtx, stopSampling := context.WithCancel(t.Context())
	sampling := sampler.run(sampleCtx)
	logKeptCountsPhase(t, "the load's warm-up writes")
	loadCtx, stopLoad := context.WithCancel(t.Context())
	loadStarted := time.Now()
	loadDone := load.run(loadCtx)
	warmUp := uint64(keptCountsRate() * keptCountsWarmUp.Seconds())
	testwait.Until(t, fmt.Sprintf("the load to send its %d warm-up writes", warmUp), func() (uint64, bool) {
		sent := load.sent.Load()
		return sent, sent >= warmUp
	})

	logKeptCountsPhase(t, "the walk under the load")
	walkStarted := time.Now()
	walking := make(chan struct{})
	walked := make(chan struct{})
	go func() {
		defer close(walked)
		var progress keptCountsProgress
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-walking:
				return
			case <-ticker.C:
				progress.note(t, "the walk has run %d batches", len(walkClock.taken()))
			}
		}
	}()
	counted, walkErr := walkStore.FillSearchWordCounts(ctx, map[string]int{})
	close(walking)
	<-walked
	walkEnded := time.Now()
	logKeptCountsPhase(t, "the load's end, the walk's writes' stamp lines and the worker's stop")
	stopLoad()
	<-loadDone
	loadEnded := time.Now()
	stamps.awaitTaken(keptCountsDuring(load.taken(), walkStarted, walkEnded), keptCountsSettle)
	stopSampling()
	<-sampling
	stopWorker()
	<-workerDone
	if walkErr != nil {
		t.Fatalf("the walk failed after %v and %d rows: %v", walkEnded.Sub(walkStarted).Round(time.Millisecond), counted, walkErr)
	}

	logKeptCountsPhase(t, "the walk's report")
	holds := walkClock.taken()
	held := make([]time.Duration, len(holds))
	for at, hold := range holds {
		held[at] = hold.took
	}
	t.Logf("the walk counted %d rows holding a word in %v and %d batches, under writes at %.2f times production's mean rate",
		counted, walkEnded.Sub(walkStarted).Round(time.Millisecond), len(held), keptCountsMultiple)
	logKeptCountsSpread(t, "each batch's hold of the search items lock", held)
	switch {
	case len(held) == 0:
		t.Error("no batch's hold of the search items lock was read")
	case relatedSpreadOf(held).p95 > keptCountsLockHold:
		keptCountsJudge(t)("a batch's hold of the search items lock is %v at p95, more than %v", relatedTimingRound(relatedSpreadOf(held).p95), keptCountsLockHold)
	}
	logKeptCountsSlowHolds(t, ctx, database.Pool, holds, sampler.kept, walkStarted)
	writes := load.taken()
	logKeptCountsWrites(t, writes, loadEnded.Sub(loadStarted), load.behind.Load())
	logKeptCountsLag(t, stamps, writes, walkStarted, walkEnded)
	logKeptCountsCreates(t, ctx, database.Pool, writes, createLines, sampler, walkStarted, walkEnded)
	logKeptCountsChecks(t, ctx, database.Pool, serverClock, loadStarted, time.Now())
	sampler.log(t, "the walk run")
	if listed := logKeptCountsRelists(t, ctx, database.Pool); listed > 0 {
		t.Errorf("%d projects are still on the search word counts' list after the walk ended", listed)
	}
	requireKeptCountsWritesAnswered(t, writes)
}

// TestRelatedTermsPickBacklogOnTheSeededDatabase measures, on the seeded measurement database
// (benchtime), the backlog of search_items_queue at which the near-copy gate's whole read reaches
// the gate's bound (duplicateGateTimeout), judges that backlog against its bar (keptCountsBars),
// and shows both sides of that limit: with the search items worker stopped, writes at
// keptCountsMultiple run through the server's own routes (keptCountsRoutes), and the queue grows;
// between steps the fill (keptCountsLoad.fill) sends the same mix unpaced until the queue holds the
// next step's backlog, and stops before the step's reads. It reads a step at the empty queue and
// then at each backlog keptCountsNextBacklog gives: twice the one before up to
// keptCountsBacklogDoubled, then at most keptCountsBacklogStep rows more, with a step at each
// backlog of keptCountsBacklogExplained and at the bar. At each step it reads keptCountsBacklogCreates
// creates in the largest project and as many in the smallest project the load writes in
// (keptCountsMeasuredProjects), as
// TestRelatedTermsPickTimingOnTheSeededDatabase reads them (relatedPickCreate.read: the gate's read
// with its scoring statement and key-word read, its ancestor read, the check as the create runs it
// with its meaning stage, and apart each pick, the check's keyword stage, its pick included, and its
// work after its choice, each timed), then sends a step of near-copy creates of an issue the worker
// has not taken to the largest project through the server (keptCountsLoad.nearCopies). Each step
// prints the queued items by project and kind (logKeptCountsQueued), each project's table, the
// statements each project's creates sent (keptCountsStatementTable); at each backlog of
// keptCountsBacklogExplained it prints the plans of the pick's set statement, of the gate's scoring
// statement and of the check's keyword match (explainKeptCountsStep). It stops at the first step whose
// gate reads in the largest project reach the bound at their median, at the step at the bar where
// they are still within it, or after keptCountsBacklogLongest; past the bound it fills the
// queue to 1.5 times that backlog and sends one more step there. Each phase prints the CPU pressure
// and throttled time of the test's cgroup (keptCountsPhase), and each step prints the plans
// auto_explain reported of the statements of keptCountsSlowStatement or more on the server's pool
// and the measured creates' pool (keptCountsSlowPlans).
//
// Then it prints the curve of the backlog against each step's time in each project and the
// queue's growth (logKeptCountsQueueGrowth), the load's creates, by project among others, what the
// server's pool ran for them and what the backends were doing, as
// TestSearchWordCountsWalkUnderWritesOnTheSeededDatabase prints them, and each near-copy step
// (logKeptCountsNearCopies) with each create's row of near_copy_checks, and how many runs of each
// measured statement Postgres planned for its values and how many under the generic plan, on the
// measured creates' pool and the server's (logRelatedPlanChoices). Last, with the worker running,
// it puts the largest and the smallest project back on the counts' list and sends a step to each, and
// a third to the largest with the gate's live count held past the bound where too few creates reached
// the bound by themselves (keptCountsListedSteps), and leaves both on the list. Both the measured creates' server and the
// load's have the embedder of TestRelatedTermsPickTimingOnTheSeededDatabase (relatedPacedEmbedder),
// so every check runs its meaning stage.
//
// It fails where the read reached its bound at a step at or below the bar, and where no step reached
// the bar (requireKeptCountsBars);
// where a near copy sent at no more than half that backlog, or half the queue at the bar where the
// bound was not reached, is not refused 409 naming the issue it
// copies (requireRefused); where one sent at 1.5 times it is not let in 201 by a gate step its bound
// ended within keptCountsBoundStep, or the median of that step's commits is not within
// keptCountsCommitAfterGate of their gate step's end (requireLetIn); and where the steps of the listed
// projects do not hold (keptCountsListedSent.require). The side of a listed
// project whose live count stays within the bound is
// TestANearCopyInAListedProjectWithinTheBoundIsRefused.
//
// Under keptCountsControlEnv it runs one side alone, for a mutated head that must fail it.
//
// A queue row names only its item's kind and id, so the gate reads every queued issue's and primary
// document's source row to find those of its project: the backlog is the queue's rows and its distinct
// items, whichever project they are of. The measurement drains the queue before the writes start, and
// fails where
// either measured project is still on the search word counts' list, whose picks count search_items
// live, where keptCountsLargestQueueEnv is set to no whole number of rows, and where the head holds
// no commit stamps (requireKeptCountsStamps), from which each near-copy create's commit is read.
// auto_explain is loaded on each connection of its two pools, which needs a role that may LOAD it.
// Its readings are wall time, so it runs only where DISPATCH_BENCH_TIMING is set as well as
// DISPATCH_BENCH_DATABASE_URL, and CI sets neither.
func TestRelatedTermsPickBacklogOnTheSeededDatabase(t *testing.T) {
	// Not parallel: it reads the backlog at which a gate read's wall time reaches 2 s, which another test's work beside it would move.
	benchtime.Timing(t, os.Getenv(benchtime.TimingEnv))
	databaseURL := os.Getenv(benchtime.DatabaseURLEnv)
	runner := benchtime.Open(t, databaseURL)
	bars := keptCountsBars(t, os.Getenv(keptCountsLargestQueueEnv))
	project := runner.Subjects().Project
	clock := newRelatedStatementClock()
	measuredRuns := &keptCountsStatementClock{}
	plans := &keptCountsSlowPlans{}
	database := keptCountsMeasuredStore(t, databaseURL, clock, measuredRuns, plans)
	ctx := context.Background()
	stamps := installKeptCountsStamps(t)
	requireKeptCountsStamps(t, ctx, database.Pool)
	logKeptCountsPhase(t, "the setup: the drained queue, the servers and the load's documents")
	drainForRelatedPickTiming(t, ctx, database)
	embedder := newRelatedPacedEmbedder(t, ctx, runner, os.Getenv(relatedQueryDelaysEnv))
	srv := relatedTimingServer(database, embedder)
	serverClock := &keptCountsStatementClock{}
	serverStore := keptCountsStore(t, benchtime.OpenStore(t, databaseURL), keptCountsServerName, serverClock, plans)
	handler, createLines := keptCountsServer(t, serverStore, embedder)
	load := newKeptCountsLoad(t, ctx, runner.Conn(), database.Pool, handler, project)
	load.stamps = stamps
	load.makeDocuments(t)
	drainForRelatedPickTiming(t, ctx, database)
	logKeptCountsSlowPlans(t, "the measurement's setup", plans.take(t), time.Now())

	switch side := os.Getenv(keptCountsControlEnv); side {
	case "":
	case "below":
		// The run before left two projects on the counts' list, where the gate's bound would let a near copy in.
		if _, err := database.FillSearchWordCounts(ctx, map[string]int{}); err != nil {
			t.Fatalf("walk the projects the run before listed: %v", err)
		}
		if !load.fill(t, ctx, database.Pool, keptCountsBacklogFirst, time.Now().Add(keptCountsBacklogLongest)) {
			t.Fatalf("the queue did not reach %d rows", keptCountsBacklogFirst)
		}
		step := load.nearCopies(t, ctx, database.Pool, createLines, project, "below the limit, with the worker stopped", nil)
		logKeptCountsNearCopies(t, "with the worker stopped", []keptCountsNearCopyStep{step})
		step.requireRefused(t)
		return
	case "past":
		listed := keptCountsListedSteps(t, ctx, database, load, createLines, serverClock, project, nil)
		logKeptCountsNearCopies(t, "with the worker running and both projects on the counts' list", listed.steps())
		listed.require(t)
		return
	default:
		t.Fatalf("%s is %q, want below or past", keptCountsControlEnv, side)
	}
	measured := keptCountsMeasuredProjects(t, ctx, runner.Conn(), database, load, project)

	sampler := newKeptCountsSampler(benchtime.OpenStore(t, databaseURL).Pool)
	sampleCtx, stopSampling := context.WithCancel(t.Context())
	sampling := sampler.run(sampleCtx)
	loadCtx, stopLoad := context.WithCancel(t.Context())
	queueAtStart := readKeptCountsBacklog(t, ctx, database.Pool)
	loadStarted := time.Now()
	loadPhase := beginKeptCountsPhase(t, "the load, from its start to its last write's answer")
	loadDone := load.run(loadCtx)
	defer func() {
		stopLoad()
		<-loadDone
		stopSampling()
		<-sampling
	}()
	marks := slices.Clone(keptCountsBacklogExplained)
	for _, bar := range bars {
		marks = append(marks, bar.rows)
	}
	var curve []keptCountsBacklogPoint
	reached := false
	for size := 0; load.fill(t, ctx, database.Pool, size, loadStarted.Add(keptCountsBacklogLongest)); size = keptCountsNextBacklog(size, marks) {
		at := fmt.Sprintf("the step at %d queue rows", size)
		point := keptCountsBacklogPoint{size: size, before: readKeptCountsBacklog(t, ctx, database.Pool)}
		logKeptCountsQueued(t, ctx, database.Pool, at)
		phase := beginKeptCountsPhase(t, at+", its measured creates")
		for _, in := range measured {
			point.measured = append(point.measured, in.readStep(t, ctx, srv, clock))
		}
		point.after = readKeptCountsBacklog(t, ctx, database.Pool)
		phase.end(t)
		for _, group := range point.measured {
			backlog := fmt.Sprintf("%s in %s, a backlog of %d to %d queue rows (%d to %d items)", at, group.project,
				point.before.rows, point.after.rows, point.before.items, point.after.items)
			logRelatedPickTimings(t, backlog, group.readings)
			t.Logf("%s, the statements its %d measured creates sent:\n%s", backlog, len(group.readings),
				keptCountsStatementTable(t, measuredRuns.between(group.from, group.to)))
		}
		phase = beginKeptCountsPhase(t, at+", its near-copy step")
		point.nearCopies = load.nearCopies(t, ctx, database.Pool, createLines, project,
			fmt.Sprintf("after the creates read at %d queue rows", point.before.rows), nil)
		phase.end(t)
		if slices.Contains(keptCountsBacklogExplained, size) {
			phase = beginKeptCountsPhase(t, at+", its plans")
			explainKeptCountsStep(t, ctx, runner.Conn(), at, point.measured[0], measured[0].creates)
			phase.end(t)
		}
		logKeptCountsSlowPlans(t, at, plans.take(t), loadStarted)
		curve = append(curve, point)
		if point.gateReadMedian() >= duplicateGateTimeout {
			reached = true
			break
		}
		if !slices.ContainsFunc(bars, func(bar keptCountsBar) bool { return size < bar.rows }) {
			break
		}
	}
	// Past the bound: the backlog the curve stopped at is read as its largest reading, after its
	// creates, so the step at 1.5 times it is at no less than 1.5 times the backlog of any of them.
	// The queue grows for at most as long again as it took to reach that backlog.
	var past *keptCountsNearCopyStep
	if reached {
		least := (curve[len(curve)-1].after.rows*3 + 1) / 2
		if load.fill(t, ctx, database.Pool, least, time.Now().Add(time.Since(loadStarted))) {
			name := fmt.Sprintf("past the bound, at %d queue rows or more", least)
			phase := beginKeptCountsPhase(t, "the step "+name)
			step := load.nearCopies(t, ctx, database.Pool, createLines, project, name, nil)
			phase.end(t)
			past = &step
		}
	}
	stopLoad()
	<-loadDone
	loadEnded := time.Now()
	loadPhase.end(t)
	queueAtEnd := readKeptCountsBacklog(t, ctx, database.Pool)
	stopSampling()
	<-sampling
	logKeptCountsPhase(t, "the backlog run's report")
	logKeptCountsSlowPlans(t, "from the curve's last step to the load's end", plans.take(t), loadStarted)
	logKeptCountsCurve(t, curve)
	if len(curve) == 0 {
		t.Fatal("no backlog was read")
	}
	last := curve[len(curve)-1]
	// limit is the backlog at which the gate's whole read reached its bound, read as the smallest
	// reading of it, before its creates; a run that never reached it holds the bound only above
	// its largest reading.
	limit := last.before.rows
	if reached {
		t.Logf("the gate's whole read in %s reached its %v bound at its median at the step at %d queue rows, a backlog of %d to %d queue rows (%d to %d items)",
			project, duplicateGateTimeout, last.size, last.before.rows, last.after.rows, last.before.items, last.after.items)
	} else {
		limit = last.after.rows
		t.Logf("the gate's whole read in %s stayed under its %v bound at its median up to the step at %d queue rows, a backlog of %d queue rows (%d items), the largest read in %v",
			project, duplicateGateTimeout, last.size, last.after.rows, last.after.items, keptCountsBacklogLongest)
	}
	writes := load.taken()
	logKeptCountsQueueGrowth(t, loadStarted, queueAtStart, curve, queueAtEnd, len(writes))
	logKeptCountsWrites(t, writes, loadEnded.Sub(loadStarted), load.behind.Load())
	logKeptCountsCreates(t, ctx, database.Pool, writes, createLines, sampler, time.Time{}, time.Time{})
	logKeptCountsChecks(t, ctx, database.Pool, serverClock, loadStarted, time.Now())
	sampler.log(t, "the backlog run")
	steps := []keptCountsNearCopyStep{}
	for _, point := range curve {
		steps = append(steps, point.nearCopies)
	}
	if past != nil {
		steps = append(steps, *past)
	}
	logKeptCountsNearCopies(t, "with the worker stopped under the load", steps)
	t.Log("the measured creates' pool, after the backlog run:")
	logRelatedPlanChoices(t, ctx, database.Pool)
	t.Log("the server's pool, after the backlog run:")
	logRelatedPlanChoices(t, ctx, serverStore.Pool)
	listedPhase := beginKeptCountsPhase(t, "the steps with both projects on the counts' list")
	listed := keptCountsListedSteps(t, ctx, database, load, createLines, serverClock, project, past)
	listedPhase.end(t)
	logKeptCountsSlowPlans(t, "the steps with both projects on the counts' list", plans.take(t), loadStarted)
	logKeptCountsNearCopies(t, "with the worker running and both projects on the counts' list", listed.steps())
	embedder.logDrawn(t)
	requireKeptCountsWritesAnswered(t, writes)

	requireKeptCountsBars(t, curve, reached, bars)
	below := 0
	for _, point := range curve {
		if point.nearCopies.after.rows*2 <= limit {
			below++
			point.nearCopies.requireRefused(t)
		}
	}
	if below == 0 {
		t.Errorf("no near-copy step ran at no more than half of %d queue rows", limit)
	}
	if reached && past == nil {
		keptCountsJudge(t)("the queue did not reach 1.5 times %d rows in as long again as it took to reach them, so no step past the bound ran", last.after.rows)
	}
	if past != nil {
		past.requireLetIn(t, keptCountsJudge(t))
	}
	listed.require(t)
}

// relistKeptCountsSmoke puts every project back on the counts' list (store.RecountSearchWordCounts)
// and answers how many are listed. The smoke's database is seeded at this head, so its counts'
// migration ran before its projects existed and listed none, where the full seed predates that
// migration and has every project listed by it.
func relistKeptCountsSmoke(t *testing.T, ctx context.Context, database *store.Store) int {
	t.Helper()
	rows, err := database.Pool.Query(ctx, `select key from projects order by key`)
	if err != nil {
		t.Fatalf("read the projects to put back on the counts' list: %v", err)
	}
	projects, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the projects to put back on the counts' list: %v", err)
	}
	for _, project := range projects {
		if err := database.RecountSearchWordCounts(ctx, project); err != nil {
			t.Fatalf("put %s back on the counts' list: %v", project, err)
		}
	}
	return logKeptCountsCensus(t, ctx, database.Pool, "after the smoke put every project back on the counts' list")
}

// TestSearchWordCountsFillOnTheSeededDatabase brings the restored database to the state that the
// picker's timing (TestRelatedTermsPickTimingOnTheSeededDatabase) needs, with no load beside it: this
// head's schema and search indexes, and the walk (store.FillSearchWordCounts) run to its end. It
// analyzes the counts' tables, as autovacuum does within a minute of the walk's end, and judges no
// time. It fails where a project is still listed after the walk.
func TestSearchWordCountsFillOnTheSeededDatabase(t *testing.T) {
	// Not parallel: it migrates and fills the one measurement database.
	benchtime.Timing(t, os.Getenv(benchtime.TimingEnv))
	ctx := context.Background()
	database := benchtime.OpenStore(t, os.Getenv(benchtime.DatabaseURLEnv))
	logKeptCountsPhase(t, "the migration and the counts' list")
	migrateKeptCountsDatabase(t, ctx, database)
	logKeptCountsCensus(t, ctx, database.Pool, "after the migration")
	walkClock := &keptCountsLockClock{locked: map[*pgx.Conn]*keptCountsHold{}}
	walkStore := keptCountsStore(t, database, keptCountsWalkName, walkClock, nil)

	logKeptCountsPhase(t, "the walk with no load")
	started := time.Now()
	walking, noted := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(noted)
		var progress keptCountsProgress
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-walking:
				return
			case <-ticker.C:
				progress.note(t, "the walk has run %d batches", len(walkClock.taken()))
			}
		}
	}()
	counted, err := walkStore.FillSearchWordCounts(ctx, map[string]int{})
	close(walking)
	<-noted
	if err != nil {
		t.Fatalf("the walk failed after %v and %d rows: %v", time.Since(started).Round(time.Millisecond), counted, err)
	}
	t.Logf("the walk counted %d rows holding a word in %v and %d batches, with no load beside it",
		counted, time.Since(started).Round(time.Millisecond), len(walkClock.taken()))
	if _, err := database.Pool.Exec(ctx, `analyze search_word_counts, search_word_projects`); err != nil {
		t.Fatalf("analyze the counts' tables: %v", err)
	}
	if listed := logKeptCountsCensus(t, ctx, database.Pool, "after the walk"); listed > 0 {
		t.Errorf("%d projects are still on the search word counts' list after the walk ended", listed)
	}
}

// migrateKeptCountsDatabase brings the restored database to this head's schema as a database
// subcommand does (store.Migrate), and builds the search indexes a boot builds after it
// (store.BuildSearchIndexes), and says how long each took.
func migrateKeptCountsDatabase(t *testing.T, ctx context.Context, database *store.Store) {
	t.Helper()
	started := time.Now()
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate the measurement database to this head: %v", err)
	}
	migrated := time.Since(started)
	started = time.Now()
	built, err := database.BuildSearchIndexes(ctx)
	if err != nil {
		t.Fatalf("build the search indexes a boot builds: %v", err)
	}
	t.Logf("migrated to this head in %v; the boot's search index builds took %v and built %v",
		migrated.Round(time.Millisecond), time.Since(started).Round(time.Millisecond), built)
}

// logKeptCountsCensus prints what the database holds that the walk and the picks read, and
// answers how many projects are on the search word counts' list.
func logKeptCountsCensus(t *testing.T, ctx context.Context, pool *store.Pool, when string) int {
	t.Helper()
	var projects, issues, queued, wordProjects, listed, words int
	var bytes int64
	if err := pool.QueryRow(ctx, `
		select (select count(*) from projects), (select count(*) from issues), (select count(*) from search_items_queue),
		       (select count(*) from search_word_projects), (select count(*) from search_word_projects where listed),
		       (select count(*) from search_word_counts), pg_database_size(current_database())`).
		Scan(&projects, &issues, &queued, &wordProjects, &listed, &words, &bytes); err != nil {
		t.Fatalf("read the census %s: %v", when, err)
	}
	rows, err := pool.Query(ctx, `select kind || ' ' || count(*) from search_items group by kind order by kind`)
	if err != nil {
		t.Fatalf("count search_items by kind %s: %v", when, err)
	}
	kinds, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("count search_items by kind %s: %v", when, err)
	}
	t.Logf("census %s: %d projects, %d issues; search_items %s; search_items_queue %d rows; "+
		"search_word_projects %d rows, %d listed; search_word_counts %d rows; the database %d bytes",
		when, projects, issues, strings.Join(kinds, ", "), queued, wordProjects, listed, words, bytes)
	return listed
}

// keptCountsTracer is a tracer of one of the measurement's pools, which wraps the tracer the
// store's own pool runs.
type keptCountsTracer interface {
	pgx.QueryTracer
	wrap(pgx.QueryTracer)
}

// keptCountsStore is a store on database's database whose connections run with JIT off, as
// production's Cloud SQL runs, under the application_name name, which keptCountsSampler reads its
// backends by, each measurement part on a pool of its own so that one part's statements reach
// another's tracer never. tracer, where not nil, wraps the tracer the store's own pool runs, and
// plans, where not nil, keeps the plans auto_explain reports on its connections under name.
func keptCountsStore(t *testing.T, database *store.Store, name string, tracer keptCountsTracer, plans *keptCountsSlowPlans) *store.Store {
	t.Helper()
	return storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["jit"] = "off"
		config.ConnConfig.RuntimeParams["application_name"] = name
		if tracer != nil {
			tracer.wrap(config.ConnConfig.Tracer)
			config.ConnConfig.Tracer = tracer
		}
		if plans != nil {
			plans.report(config, name)
		}
	})
}

// keptCountsMeasuredStore is the store the backlog measurement reads its measured creates on: a
// store on the measurement database whose every connection runs with JIT off, as
// relatedPickTimingStore's does, whose tracer is clock around runs around the tracer the store's
// own pool runs, so runs times each statement apart where clock sums them, and on whose
// connections plans keeps the plans auto_explain reports.
func keptCountsMeasuredStore(
	t *testing.T, databaseURL string, clock *relatedStatementClock, runs *keptCountsStatementClock, plans *keptCountsSlowPlans,
) *store.Store {
	t.Helper()
	return storetest.Reopened(t, benchtime.OpenStore(t, databaseURL), func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["jit"] = "off"
		runs.wrap(config.ConnConfig.Tracer)
		clock.QueryTracer = runs
		config.ConnConfig.Tracer = clock
		plans.report(config, "the measured creates' pool")
	})
}

// keptCountsServer is the API on database as the deployment serves it, but for its identity, the
// test header's (headerIdentity), its embedder, embedder (nil for none), and the listener, which
// it has none of: the search items worker is the measurement's to run or to stop, so no read
// drains the queue itself (Deps.SearchItemsWorkerRuns). Its lines go where the default logger writes,
// through keptCountsAccessLog, which keeps the access-log line of each create of the load; it answers
// those lines with the handler.
func keptCountsServer(t *testing.T, database *store.Store, embedder embed.Embedder) (http.Handler, *keptCountsCreateLines) {
	t.Helper()
	lines := &keptCountsCreateLines{byAgent: map[string]map[string]string{}}
	broker := events.NewBroker()
	documentService := docs.New(docs.Deps{Store: database, Events: broker, Origins: testOrigins, Settle: time.Hour})
	shutDownAtEnd(t, documentService)
	deps, err := NewDeps(DepsInput{
		Store:                 database,
		Identity:              headerIdentity(database),
		AgentTokens:           sharedAgentTokens(t, "agent-token"),
		ServerURL:             "https://dispatch.example",
		Docs:                  documentService,
		Events:                broker,
		Embedder:              embedder,
		SearchItemsWorkerRuns: true,
		Logger:                slog.New(&keptCountsAccessLog{next: slog.Default().Handler(), lines: lines}),
	})
	if err != nil {
		t.Fatalf("build the measurement server: %v", err)
	}
	mux := http.NewServeMux()
	srv := register(mux, t.Context(), deps)
	testcleanup.Add(t, srv.background().Wait)
	return mux, lines
}

// keptCountsCreateLines are the access-log lines of the load's creates, each line's fields by the
// user agent its create was sent under.
type keptCountsCreateLines struct {
	mu      sync.Mutex
	byAgent map[string]map[string]string
}

// of is the fields of the line of the create sent under agent, nil where the server wrote none.
func (l *keptCountsCreateLines) of(agent string) map[string]string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.byAgent[agent]
}

// keptCountsAccessLog is the measurement server's log handler. It hands every record to next, as
// the server wrote it, and keeps in lines the fields of each access-log line (accesslog.Message) of
// a create the load sent (POST /api/v1/issues under keptCountsAgent).
type keptCountsAccessLog struct {
	next  slog.Handler
	attrs []slog.Attr
	lines *keptCountsCreateLines
}

// Enabled admits every access-log line, which the server writes at info, whatever next admits.
func (h *keptCountsAccessLog) Enabled(ctx context.Context, level slog.Level) bool {
	return level >= slog.LevelInfo || h.next.Enabled(ctx, level)
}

func (h *keptCountsAccessLog) Handle(ctx context.Context, record slog.Record) error {
	if record.Message == accesslog.Message {
		fields := make(map[string]string, len(h.attrs)+record.NumAttrs())
		for _, attr := range h.attrs {
			fields[attr.Key] = attr.Value.Resolve().String()
		}
		record.Attrs(func(attr slog.Attr) bool {
			fields[attr.Key] = attr.Value.Resolve().String()
			return true
		})
		h.lines.mu.Lock()
		if fields["method"] == http.MethodPost && fields["route"] == "/api/v1/issues" && strings.HasPrefix(fields["user_agent"], keptCountsAgent) {
			h.lines.byAgent[fields["user_agent"]] = fields
		}
		h.lines.mu.Unlock()
	}
	if !h.next.Enabled(ctx, record.Level) {
		return nil
	}
	return h.next.Handle(ctx, record)
}

func (h *keptCountsAccessLog) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &keptCountsAccessLog{next: h.next.WithAttrs(attrs), attrs: append(slices.Clip(h.attrs), attrs...), lines: h.lines}
}

func (h *keptCountsAccessLog) WithGroup(name string) slog.Handler {
	return &keptCountsAccessLog{next: h.next.WithGroup(name), attrs: h.attrs, lines: h.lines}
}

// keptCountsIssue is an issue the load writes on, with its project.
type keptCountsIssue struct{ key, project string }

// keptCountsDocument is a document the load writes versions of.
type keptCountsDocument struct{ id, issue, name string }

// keptCountsWrite is one write the load sent: its route, the search_items item it writes (kind and
// id, the id empty for a write that failed before it named one), when it was sent and answered,
// and its status, with what failed where it did not answer as its route answers a write. A create
// also carries its project and the user agent it was sent under.
type keptCountsWrite struct {
	route             string
	kind, id          string
	project, agent    string
	started, answered time.Time
	status            int
	failure           string
}

// keptCountsLoad sends keptCountsRoutes' writes to the server, as the seed's own person (the
// measured project's default assignee), on the open issues of the public projects, with texts made
// of the words of the measured project's issues.
type keptCountsLoad struct {
	handler   http.Handler
	login     string
	issues    []keptCountsIssue
	words     [][]string
	documents chan keptCountsDocument
	behind    atomic.Int64
	sent      atomic.Uint64
	creates   atomic.Uint64
	// filled numbers the fill's writes (fill), so each draws texts of its own.
	filled atomic.Uint64
	mu     sync.Mutex
	writes []keptCountsWrite
	// stamps is the book of the commit stamps' lines that nearCopies reads each create's commit from.
	stamps *keptCountsStampBook
	// nearCopySteps numbers the near-copy steps sent (nearCopies), so each step's texts and user
	// agents are its own.
	nearCopySteps atomic.Uint64
}

// newKeptCountsLoad reads the load's writer, issues and words from the database.
func newKeptCountsLoad(
	t *testing.T, ctx context.Context, conn *pgx.Conn, pool *store.Pool, handler http.Handler, project string,
) *keptCountsLoad {
	t.Helper()
	load := &keptCountsLoad{handler: handler, documents: make(chan keptCountsDocument, keptCountsDocuments)}
	if err := pool.QueryRow(ctx, `select default_assignee from projects where key = $1`, project).Scan(&load.login); err != nil {
		t.Fatalf("read %s's default assignee, the load's writer: %v", project, err)
	}
	rows, err := pool.Query(ctx, `
		select i.key, i.project_key from issues i join projects p on p.key = i.project_key
		 where p.visibility = 'public' and i.status <> 'done'
		 order by md5(i.key), i.key limit 2000`)
	if err != nil {
		t.Fatalf("read the issues the load writes on: %v", err)
	}
	load.issues, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (keptCountsIssue, error) {
		var issue keptCountsIssue
		err := row.Scan(&issue.key, &issue.project)
		return issue, err
	})
	if err != nil || len(load.issues) == 0 {
		t.Fatalf("read the issues the load writes on: %d issues, %v", len(load.issues), err)
	}
	for _, create := range relatedPickTimingCreates(t, ctx, conn, pool, project) {
		words := slices.DeleteFunc(strings.Fields(create.title+" "+create.spec), func(word string) bool {
			return strings.ContainsFunc(word, keptCountsMarkup)
		})
		if len(words) >= 30 {
			load.words = append(load.words, words)
		}
	}
	if len(load.words) == 0 {
		t.Fatalf("no issue of %s holds 30 words to write with", project)
	}
	t.Logf("the load writes as %s on %d open issues of the public projects, at %.2f writes a second", load.login,
		len(load.issues), keptCountsRate())
	return load
}

// keptCountsMarkup reports a character that can make a word markup rather than text: a seeded spec
// holds typed blocks, headings, links and references, and a word of one, written at the start of a
// line of a comment or a spec the load writes, would open a block the write was never meant to
// hold, or name a block its create refuses.
func keptCountsMarkup(r rune) bool {
	return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune(".,;'-", r)
}

// keptCountsRate is the load's writes a second, every route together.
func keptCountsRate() float64 {
	rate := 0.0
	for _, route := range keptCountsRoutes {
		rate += route.perDay / 86400 * keptCountsMultiple
	}
	return rate
}

// makeDocuments makes the load's documents, each a first upload of one of its texts on one of its
// issues.
func (l *keptCountsLoad) makeDocuments(t *testing.T) {
	t.Helper()
	rng := rand.New(rand.NewPCG(keptCountsSeed, 0))
	stamp := time.Now().UTC().Format("20060102t150405")
	for index := range keptCountsDocuments {
		document := keptCountsDocument{issue: l.issues[index%len(l.issues)].key, name: fmt.Sprintf("kept-counts-%s-%02d.md", stamp, index)}
		status, body, err := l.send(http.MethodPost, "/api/v1/issues/"+document.issue+"/artifacts",
			map[string]any{"name": document.name, "content": l.markdown(rng)})
		if err != nil || status != http.StatusCreated {
			t.Fatalf("make the load's document %s on %s: status=%d body=%s %v", document.name, document.issue, status, body, err)
		}
		var created keptCountsCreated
		if err := json.Unmarshal(body, &created); err != nil || created.Artifact.ID == "" {
			t.Fatalf("read the load's document %s: %v %s", document.name, err, body)
		}
		document.id = created.Artifact.ID
		l.documents <- document
	}
}

// keptCountsCreated is the part of a write's answer that names what it wrote.
type keptCountsCreated struct {
	ID       string `json:"id"`
	Key      string `json:"key"`
	Artifact struct {
		ID string `json:"id"`
	} `json:"artifact"`
}

// run sends the writes until ctx ends, each route's at its rate with exponential gaps between them,
// and answers a channel closed once every write it sent has answered.
func (l *keptCountsLoad) run(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	slots := make(chan struct{}, keptCountsInFlight)
	var schedulers, writes sync.WaitGroup
	for index, route := range keptCountsRoutes {
		schedulers.Add(1)
		go func() {
			defer schedulers.Done()
			rng := rand.New(rand.NewPCG(keptCountsSeed, uint64(index)+1))
			perSecond := route.perDay / 86400 * keptCountsMultiple
			for {
				gap := time.Duration(rng.ExpFloat64() / perSecond * float64(time.Second))
				select {
				case <-ctx.Done():
					return
				case <-time.After(gap):
				}
				select {
				case slots <- struct{}{}:
				default:
					l.behind.Add(1)
					select {
					case <-ctx.Done():
						return
					case slots <- struct{}{}:
					}
				}
				writer := rand.New(rand.NewPCG(keptCountsSeed, l.sent.Add(1)<<8|uint64(index)))
				writes.Add(1)
				go func() {
					defer writes.Done()
					defer func() { <-slots }()
					write := route.write(l, writer)
					write.route = route.name
					l.mu.Lock()
					l.writes = append(l.writes, write)
					l.mu.Unlock()
				}()
			}
		}()
	}
	go func() {
		schedulers.Wait()
		writes.Wait()
		close(done)
	}()
	return done
}

// taken is every write the load sent.
func (l *keptCountsLoad) taken() []keptCountsWrite {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.writes)
}

// send serves one request as the load's writer and answers its status and body.
func (l *keptCountsLoad) send(method, path string, body any) (int, []byte, error) {
	return l.sendAs("", method, path, body)
}

// sendAs is send under the user agent agent, none where it is empty.
func (l *keptCountsLoad) sendAs(agent, method, path string, body any) (int, []byte, error) {
	reader := bytes.NewReader(nil)
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return 0, nil, fmt.Errorf("encode the body of %s %s: %w", method, path, err)
		}
		reader = bytes.NewReader(data)
	}
	request := httptest.NewRequestWithContext(keptCountsRequestContext(context.Background(), method, path), method, path, reader)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", l.login)
	if agent != "" {
		request.Header.Set("User-Agent", agent)
	}
	response := httptest.NewRecorder()
	l.handler.ServeHTTP(response, request)
	return response.Code, response.Body.Bytes(), nil
}

// answer completes write from its request's answer: answered 201, it names the item name reads
// from the answer; otherwise its failure says what answered.
func (l *keptCountsLoad) answer(
	write keptCountsWrite, status int, body []byte, err error, name func(keptCountsCreated) string,
) keptCountsWrite {
	write.answered, write.status = time.Now(), status
	if err != nil {
		write.failure = err.Error()
		return write
	}
	if status != http.StatusCreated {
		write.failure = fmt.Sprintf("status %d: %.300s", status, body)
		return write
	}
	var created keptCountsCreated
	if err := json.Unmarshal(body, &created); err != nil {
		write.failure = fmt.Sprintf("read the answer: %v", err)
		return write
	}
	if write.id = name(created); write.id == "" {
		write.failure = fmt.Sprintf("the answer names no item: %.300s", body)
		return write
	}
	return write
}

func (l *keptCountsLoad) issue(rng *rand.Rand) keptCountsIssue {
	return l.issues[rng.IntN(len(l.issues))]
}

func keptCountsCreatedID(created keptCountsCreated) string  { return created.ID }
func keptCountsCreatedKey(created keptCountsCreated) string { return created.Key }

func (l *keptCountsLoad) writeComment(rng *rand.Rand) keptCountsWrite {
	write := keptCountsWrite{kind: "comment", started: time.Now()}
	status, body, err := l.send(http.MethodPost, "/api/v1/issues/"+l.issue(rng).key+"/comments",
		map[string]any{"body": l.window(rng, 60, 200)})
	return l.answer(write, status, body, err, keptCountsCreatedID)
}

func (l *keptCountsLoad) writeMessage(rng *rand.Rand) keptCountsWrite {
	write := keptCountsWrite{kind: "message", started: time.Now()}
	status, body, err := l.send(http.MethodPost, "/api/v1/issues/"+l.issue(rng).key+"/messages",
		map[string]any{"body": l.window(rng, 20, 80)})
	return l.answer(write, status, body, err, keptCountsCreatedID)
}

func (l *keptCountsLoad) writeAsk(rng *rand.Rand) keptCountsWrite {
	write := keptCountsWrite{kind: "ask", started: time.Now()}
	status, body, err := l.send(http.MethodPost, "/api/v1/issues/"+l.issue(rng).key+"/asks", map[string]any{
		"question": l.window(rng, 8, 20) + "?",
		"options":  []map[string]string{{"label": "Yes"}, {"label": "No"}},
	})
	return l.answer(write, status, body, err, keptCountsCreatedID)
}

// writeIssue creates an issue in the project of one of the load's issues, under a user agent of its
// own (keptCountsAgent) that its access-log line names. It is forced, so that a text the gate finds
// near another issue still writes, as the load's rate counts it; a forced create runs the gate and
// the related-item check all the same.
func (l *keptCountsLoad) writeIssue(rng *rand.Rand) keptCountsWrite {
	write := keptCountsWrite{kind: "issue", agent: keptCountsAgent + strconv.FormatUint(l.creates.Add(1), 10), started: time.Now()}
	write.project = l.issue(rng).project
	status, body, err := l.sendAs(write.agent, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": write.project, "title": l.window(rng, 6, 12), "spec": l.markdown(rng), "force": true,
	})
	return l.answer(write, status, body, err, keptCountsCreatedKey)
}

// writeDocumentVersion uploads a new version of one of the load's documents, over the token a read
// of its text answers, taking the document from the others' writes until it has answered.
func (l *keptCountsLoad) writeDocumentVersion(rng *rand.Rand) keptCountsWrite {
	document := <-l.documents
	defer func() { l.documents <- document }()
	write := keptCountsWrite{kind: "document", started: time.Now()}
	status, body, err := l.send(http.MethodGet, "/api/v1/artifacts/"+document.id+"/text", nil)
	var read documentPreconditionRead
	switch {
	case err != nil:
	case status != http.StatusOK:
		err = fmt.Errorf("read the token of %s: status %d: %.300s", document.id, status, body)
	default:
		if err = json.Unmarshal(body, &read); err == nil && read.Token == "" {
			err = errors.New("the text read of " + document.id + " answered no token")
		}
	}
	if err != nil {
		write.answered, write.failure = time.Now(), err.Error()
		return write
	}
	status, body, err = l.send(http.MethodPost, "/api/v1/issues/"+document.issue+"/artifacts", map[string]any{
		"name": document.name, "content": l.markdown(rng), "precondition": map[string]string{"document": read.Token},
	})
	return l.answer(write, status, body, err, func(keptCountsCreated) string { return document.id })
}

// window is between least and most words in a row of one of the load's texts.
func (l *keptCountsLoad) window(rng *rand.Rand, least, most int) string {
	words := l.words[rng.IntN(len(l.words))]
	count := least + rng.IntN(most-least+1)
	if len(words) <= count {
		return strings.Join(words, " ")
	}
	from := rng.IntN(len(words) - count + 1)
	return strings.Join(words[from:from+count], " ")
}

// markdown is a document of a heading and three to eight paragraphs, each a window of the texts.
func (l *keptCountsLoad) markdown(rng *rand.Rand) string {
	var document strings.Builder
	document.WriteString("# " + l.window(rng, 3, 8) + "\n")
	for range 3 + rng.IntN(6) {
		document.WriteString("\n" + l.window(rng, 40, 120) + "\n")
	}
	return document.String()
}

// awaitKeptCountsQueueEmpty waits until the worker has taken every queued item.
func awaitKeptCountsQueueEmpty(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	var progress keptCountsProgress
	testwait.Until(t, "the worker to take every row of search_items_queue", func() (int, bool) {
		rows := readKeptCountsBacklog(t, ctx, pool).rows
		progress.note(t, "search_items_queue holds %d rows for the worker to take", rows)
		return rows, rows == 0
	})
}

// keptCountsBacklog is search_items_queue's rows and the distinct items they name, as read at at.
type keptCountsBacklog struct {
	rows, items int
	at          time.Time
}

func readKeptCountsBacklog(t *testing.T, ctx context.Context, pool *store.Pool) keptCountsBacklog {
	t.Helper()
	var backlog keptCountsBacklog
	if err := pool.QueryRow(ctx, `select count(*), count(distinct (kind, item_id)) from search_items_queue`).
		Scan(&backlog.rows, &backlog.items); err != nil {
		t.Fatalf("count search_items_queue: %v", err)
	}
	backlog.at = time.Now()
	return backlog
}

// awaitKeptCountsBacklog waits until the queue holds at least rows, and answers false where until
// came first. It counts at most rows rows of the queue at each look.
func awaitKeptCountsBacklog(t *testing.T, ctx context.Context, pool *store.Pool, rows int, until time.Time) bool {
	t.Helper()
	what := fmt.Sprintf("%d rows of search_items_queue, or the backlog measurement's end at %s", rows, until.Format(time.TimeOnly))
	var progress keptCountsProgress
	return testwait.Until(t, what, func() (bool, bool) {
		var held int
		if err := pool.QueryRow(ctx, `select count(*) from (select from search_items_queue limit $1) as held`, rows).Scan(&held); err != nil {
			t.Fatalf("count search_items_queue: %v", err)
		}
		progress.note(t, "search_items_queue holds %d of the %d rows the fill sends it to", held, rows)
		if held >= rows {
			return true, true
		}
		return false, !time.Now().Before(until)
	})
}

// fill sends writes in keptCountsRoutes' mix, each route drawn by its share of the day's writes,
// from keptCountsFillWriters writers as fast as the server answers them, beside the paced load, until
// search_items_queue holds at least rows rows or until comes, and answers whether it holds them
// before until: a queue the paced load has already grown past rows answers false once until has
// passed, so the backlog measurement's steps end at keptCountsBacklogLongest.
// Its writes are kept with the load's, each under its route's name and keptCountsFillRoute. The
// paced load alone grows the queue by about 550 rows a minute, so a limit past 100,000 rows would
// take hours to reach; the fill stops before a step's measured creates and near copies, so each step
// is read under the paced load alone, and the queue it reads holds items of the load's mix.
func (l *keptCountsLoad) fill(t *testing.T, ctx context.Context, pool *store.Pool, rows int, until time.Time) bool {
	t.Helper()
	if readKeptCountsBacklog(t, ctx, pool).rows >= rows {
		return time.Now().Before(until)
	}
	total := 0.0
	for _, route := range keptCountsRoutes {
		total += route.perDay
	}
	fillCtx, stop := context.WithCancel(ctx)
	var writers sync.WaitGroup
	for writer := range keptCountsFillWriters {
		writers.Add(1)
		go func() {
			defer writers.Done()
			draw := rand.New(rand.NewPCG(keptCountsSeed, 1<<40|uint64(writer)))
			for fillCtx.Err() == nil {
				pick, route := draw.Float64()*total, keptCountsRoutes[len(keptCountsRoutes)-1]
				for _, candidate := range keptCountsRoutes {
					if pick < candidate.perDay {
						route = candidate
						break
					}
					pick -= candidate.perDay
				}
				write := route.write(l, rand.New(rand.NewPCG(keptCountsSeed, 1<<41|l.filled.Add(1))))
				write.route = route.name + keptCountsFillRoute
				l.mu.Lock()
				l.writes = append(l.writes, write)
				l.mu.Unlock()
			}
		}()
	}
	held := awaitKeptCountsBacklog(t, ctx, pool, rows, until)
	stop()
	writers.Wait()
	return held
}

// keptCountsNextBacklog is the backlog the backlog measurement reads its step at after the one at
// size: twice size, or keptCountsBacklogFirst after the empty queue, while that is at most
// keptCountsBacklogDoubled, and keptCountsBacklogStep rows more past it, and never past the least
// of marks above size, so that each of marks is a step.
func keptCountsNextBacklog(size int, marks []int) int {
	next := size + keptCountsBacklogStep
	if 2*size <= keptCountsBacklogDoubled {
		next = max(2*size, keptCountsBacklogFirst)
	}
	for _, mark := range marks {
		if mark > size {
			next = min(next, mark)
		}
	}
	return next
}

// keptCountsBar is a backlog, in queue rows, at or below which the gate's whole read must not
// reach its bound at its median, with how the test names it.
type keptCountsBar struct {
	name string
	rows int
}

// keptCountsBars is the bar the backlog measurement judges, which it prints: keptCountsBacklogLeast
// rows, or ten times the queue setting names (keptCountsLargestQueueEnv) where that is more. A
// setting that is set to anything but a whole number of rows above 0 fails the test.
func keptCountsBars(t *testing.T, setting string) []keptCountsBar {
	t.Helper()
	bar := keptCountsBar{name: fmt.Sprintf("the bar, %d queue rows", keptCountsBacklogLeast), rows: keptCountsBacklogLeast}
	if setting != "" {
		largest, err := strconv.Atoi(setting)
		if err != nil || largest <= 0 {
			t.Fatalf("%s is %q, not a whole number of queue rows above 0: set it to the most rows search_items_queue held during a run with the worker running, or unset it",
				keptCountsLargestQueueEnv, setting)
		}
		if 10*largest > bar.rows {
			bar = keptCountsBar{
				name: fmt.Sprintf("the bar, %d queue rows, ten times the %d rows %s names", 10*largest, largest, keptCountsLargestQueueEnv),
				rows: 10 * largest,
			}
		}
	}
	t.Logf("the gate's whole read is judged at %s", bar.name)
	return []keptCountsBar{bar}
}

// requireKeptCountsBars fails t for each bar apart: where the gate's whole read reached its bound
// at its median (reached) at the curve's last step, and that step was at or below the bar; and
// where the read did not reach its bound and no step was at the bar. A step is at the backlog it
// waited for, the least the queue held as its creates began.
func requireKeptCountsBars(t testing.TB, curve []keptCountsBacklogPoint, reached bool, bars []keptCountsBar) {
	t.Helper()
	last := curve[len(curve)-1]
	for _, bar := range bars {
		switch {
		case reached && last.size <= bar.rows:
			keptCountsJudge(t)("%s: the gate's whole read reached its %v bound at its median at the step at %d queue rows (a backlog of %d to %d rows), at or below the bar",
				bar.name, duplicateGateTimeout, last.size, last.before.rows, last.after.rows)
		case !reached && last.size < bar.rows:
			keptCountsJudge(t)("%s: no step reached the bar in %v, so it was not judged; the read stayed under its %v bound at its median up to the step at %d queue rows",
				bar.name, keptCountsBacklogLongest, duplicateGateTimeout, last.size)
		}
	}
}

// keptCountsMeasuredProject is a project the backlog measurement reads measured creates in: its
// creates, read in turn, and how many it has read.
type keptCountsMeasuredProject struct {
	project string
	creates []relatedPickCreate
	read    int
}

// keptCountsMeasuredProjects is the projects the backlog measurement reads measured creates in:
// project, the seed's largest, then the smallest project the load writes in
// (keptCountsLoad.smallestProject) where that is another, each with its creates
// (relatedPickTimingCreates) read on conn. A project still on the word counts' not-filled list
// fails the test (requireRelatedPickProjectFilled).
func keptCountsMeasuredProjects(
	t *testing.T, ctx context.Context, conn *pgx.Conn, database *store.Store, load *keptCountsLoad, project string,
) []*keptCountsMeasuredProject {
	t.Helper()
	projects := []string{project}
	if smallest := load.smallestProject(t, ctx, database.Pool); smallest != project {
		projects = append(projects, smallest)
	}
	measured := make([]*keptCountsMeasuredProject, 0, len(projects))
	for _, one := range projects {
		requireRelatedPickProjectFilled(t, ctx, database, one)
		measured = append(measured, &keptCountsMeasuredProject{project: one, creates: relatedPickTimingCreates(t, ctx, conn, database.Pool, one)})
	}
	return measured
}

// keptCountsMeasured is the measured creates one step read in one project, from from to to.
type keptCountsMeasured struct {
	project  string
	from, to time.Time
	readings []relatedPickReading
}

// readStep reads the project's next keptCountsBacklogCreates creates (relatedPickCreate.read).
func (m *keptCountsMeasuredProject) readStep(t *testing.T, ctx context.Context, srv *server, clock *relatedStatementClock) keptCountsMeasured {
	t.Helper()
	group := keptCountsMeasured{project: m.project, from: time.Now()}
	for range keptCountsBacklogCreates {
		index := m.read % len(m.creates)
		group.readings = append(group.readings, m.creates[index].read(t, ctx, srv, clock, m.project, index))
		m.read++
	}
	group.to = time.Now()
	return group
}

// keptCountsBacklogPoint is one step of the backlog measurement: the backlog it waited for (size),
// the backlog before and after its measured creates, those creates in each of its projects, the
// largest's first, and the near-copy step sent after them.
type keptCountsBacklogPoint struct {
	size          int
	before, after keptCountsBacklog
	measured      []keptCountsMeasured
	nearCopies    keptCountsNearCopyStep
}

// gateReadMedian is the median of the gate's whole read over the point's creates in the largest
// project, the project its near-copy step is sent to.
func (p keptCountsBacklogPoint) gateReadMedian() time.Duration {
	largest := p.measured[0].readings
	reads := make([]time.Duration, 0, len(largest))
	for _, reading := range largest {
		reads = append(reads, reading.gateRead)
	}
	return relatedSpreadOf(reads).p50
}

// logKeptCountsCurve prints the backlog against each step's median and slowest reading over the
// creates read at it in each project.
func logKeptCountsCurve(t *testing.T, curve []keptCountsBacklogPoint) {
	t.Helper()
	steps := []struct {
		name string
		of   func(relatedPickReading) (time.Duration, bool)
	}{
		{"gate pick", func(r relatedPickReading) (time.Duration, bool) { return r.gatePick, true }},
		{"check pick", func(r relatedPickReading) (time.Duration, bool) { return r.checkPick, true }},
		{"gate score", func(r relatedPickReading) (time.Duration, bool) { return r.gateScore, r.gateScored }},
		{"gate keys", func(r relatedPickReading) (time.Duration, bool) { return r.gateKeys, r.gateKeyed }},
		{"ancestors", func(r relatedPickReading) (time.Duration, bool) { return r.ancestors, r.parented }},
		{"keyword stage", func(r relatedPickReading) (time.Duration, bool) { return r.keyword, true }},
		{"fill", func(r relatedPickReading) (time.Duration, bool) { return r.fill, true }},
		{"gate read", func(r relatedPickReading) (time.Duration, bool) { return r.gateRead, true }},
		{"gate + keyword half", func(r relatedPickReading) (time.Duration, bool) { return r.gateRead + r.keywordHalf(), true }},
		{"meaning statement", func(r relatedPickReading) (time.Duration, bool) { return r.runMeaning, r.runMeaningRan }},
		{"check run", func(r relatedPickReading) (time.Duration, bool) { return r.checkRun, true }},
		{"gate + check run", func(r relatedPickReading) (time.Duration, bool) { return r.together(), true }},
	}
	var table strings.Builder
	columns := tabwriter.NewWriter(&table, 0, 0, 2, ' ', 0)
	header := "step\tqueue rows\titems\tproject"
	for _, step := range steps {
		header += "\t" + step.name + " p50 / slowest"
	}
	_, _ = fmt.Fprintln(columns, header)
	for _, point := range curve {
		for _, group := range point.measured {
			line := fmt.Sprintf("%d\t%d-%d\t%d-%d\t%s", point.size, point.before.rows, point.after.rows, point.before.items, point.after.items, group.project)
			for _, step := range steps {
				times := []time.Duration{}
				for _, reading := range group.readings {
					if took, read := step.of(reading); read {
						times = append(times, took)
					}
				}
				if len(times) == 0 {
					line += "\t-"
					continue
				}
				spread := relatedSpreadOf(times)
				line += fmt.Sprintf("\t%v / %v", relatedTimingRound(spread.p50), relatedTimingRound(spread.slowest))
			}
			_, _ = fmt.Fprintln(columns, line)
		}
	}
	if err := columns.Flush(); err != nil {
		t.Fatalf("write the backlog curve: %v", err)
	}
	t.Logf("the backlog against each step's time, %d creates in each project at each backlog:\n%s", keptCountsBacklogCreates, table.String())
}

// logKeptCountsQueueGrowth prints how search_items_queue grew under the load with the worker
// stopped: each reading of it, from start, read just before the load began at loadStarted,
// through each backlog's readings before and after its creates to end, read once the load's last
// write had answered, with the rows and items it grew by a minute since the reading before it and
// since start; then the rows and items a minute over the whole load, beside the load's writes a
// minute.
func logKeptCountsQueueGrowth(
	t *testing.T, loadStarted time.Time, start keptCountsBacklog, curve []keptCountsBacklogPoint, end keptCountsBacklog, writes int,
) {
	t.Helper()
	type reading struct {
		name    string
		backlog keptCountsBacklog
	}
	readings := []reading{{"the load's start", start}}
	for _, point := range curve {
		readings = append(readings, reading{"before a backlog's creates", point.before}, reading{"after them", point.after})
	}
	readings = append(readings, reading{"the load's end", end})
	perMinute := func(grown int, over time.Duration) string {
		if over <= 0 {
			return "-"
		}
		return fmt.Sprintf("%.1f", float64(grown)/over.Minutes())
	}
	var table strings.Builder
	columns := tabwriter.NewWriter(&table, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(columns, "reading\tsince the load's start\tqueue rows\titems\trows/min since the reading before\titems/min since the reading before\trows/min since the start")
	for index, one := range readings {
		sinceBefore, itemsSinceBefore := "-", "-"
		if index > 0 {
			before := readings[index-1].backlog
			over := one.backlog.at.Sub(before.at)
			sinceBefore, itemsSinceBefore = perMinute(one.backlog.rows-before.rows, over), perMinute(one.backlog.items-before.items, over)
		}
		_, _ = fmt.Fprintf(columns, "%s\t%v\t%d\t%d\t%s\t%s\t%s\n", one.name, one.backlog.at.Sub(loadStarted).Round(time.Second),
			one.backlog.rows, one.backlog.items, sinceBefore, itemsSinceBefore, perMinute(one.backlog.rows-start.rows, one.backlog.at.Sub(start.at)))
	}
	if err := columns.Flush(); err != nil {
		t.Fatalf("write the queue's growth: %v", err)
	}
	over := end.at.Sub(start.at)
	t.Logf("search_items_queue under the load with the worker stopped grew by %d rows (%d items) in %v: %s rows and %s items a minute, "+
		"while the load sent %d writes, %s a minute:\n%s",
		end.rows-start.rows, end.items-start.items, over.Round(time.Second), perMinute(end.rows-start.rows, over),
		perMinute(end.items-start.items, over), writes, perMinute(writes, end.at.Sub(loadStarted)), table.String())
}

// keptCountsQueuedSQL counts the items search_items_queue names, each once, by kind and by the
// project its kind's source puts it in (store's searchItemSources): an issue's own, a document's
// artifact's, a comment's and an ask's issue's or else its document's, and a message's issue's;
// the empty project for an item that is gone.
const keptCountsQueuedSQL = `
with queued as materialized (
  select distinct kind, item_id from search_items_queue
)
select coalesce(case q.kind
         when 'issue' then (select i.project_key from issues i where i.key = q.item_id)
         when 'document' then (select a.project_key from artifacts a where a.id = q.item_id::uuid)
         when 'comment' then (
           select coalesce(i.project_key, a.project_key)
             from comments c left join issues i on i.key = c.issue_key left join artifacts a on a.id = c.artifact_id
            where c.id = q.item_id::uuid)
         when 'ask' then (
           select coalesce(i.project_key, a.project_key)
             from asks k left join issues i on i.key = k.issue_key
             left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
            where k.id = q.item_id::uuid)
         when 'message' then (
           select i.project_key from messages m join issues i on i.key = m.issue_key where m.id = q.item_id::uuid)
       end, ''), q.kind, count(*)
  from queued q
 group by 1, 2`

// logKeptCountsQueued prints, at a step of the backlog measurement, the items search_items_queue
// names by project and kind (keptCountsQueuedSQL), the project with the most first.
func logKeptCountsQueued(t *testing.T, ctx context.Context, pool *store.Pool, at string) {
	t.Helper()
	rows, err := pool.Query(ctx, keptCountsQueuedSQL)
	if err != nil {
		t.Fatalf("%s: count the queued items by project and kind: %v", at, err)
	}
	defer rows.Close()
	type place struct{ project, kind string }
	counts, totals, kinds := map[place]int{}, map[string]int{}, map[string]bool{}
	items := 0
	for rows.Next() {
		var one place
		var count int
		if err := rows.Scan(&one.project, &one.kind, &count); err != nil {
			t.Fatalf("%s: read the queued items by project and kind: %v", at, err)
		}
		counts[one] = count
		totals[one.project] += count
		kinds[one.kind] = true
		items += count
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("%s: read the queued items by project and kind: %v", at, err)
	}
	columns := slices.Sorted(maps.Keys(kinds))
	projects := slices.SortedFunc(maps.Keys(totals), func(a, b string) int { return cmp.Or(cmp.Compare(totals[b], totals[a]), strings.Compare(a, b)) })
	var table strings.Builder
	writer := tabwriter.NewWriter(&table, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintf(writer, "project\t%s\titems\n", strings.Join(columns, "\t"))
	for _, project := range projects {
		line := cmp.Or(project, "(gone)")
		for _, kind := range columns {
			line += fmt.Sprintf("\t%d", counts[place{project, kind}])
		}
		_, _ = fmt.Fprintf(writer, "%s\t%d\n", line, totals[project])
	}
	if err := writer.Flush(); err != nil {
		t.Fatalf("%s: write the queued items' table: %v", at, err)
	}
	t.Logf("%s: search_items_queue names %d items, by the project its source puts each in and by kind:\n%s", at, items, table.String())
}

// explainKeptCountsStep prints, at a step of the backlog measurement, the plans of three
// statements, each as sent by the median one, by gate and check together, of group's creates that
// sent it (relatedSendersOf): the pick's set statement as the gate's pick sent it, the gate's scoring
// statement, and the check's keyword match (explainKeptCountsSent), on conn. creates are group's
// project's.
func explainKeptCountsStep(t *testing.T, ctx context.Context, conn *pgx.Conn, at string, group keptCountsMeasured, creates []relatedPickCreate) {
	t.Helper()
	for _, explained := range []struct{ check, sql string }{
		{relatedSentByGate, relatedTermSetSQL},
		{relatedSentByGate, duplicateScoreQuery},
		{relatedSentByCheck, relatedKeywordMatchesQuery},
	} {
		statement := keptCountsStatementList[slices.IndexFunc(keptCountsStatementList, func(s keptCountsStatement) bool { return s.sql == explained.sql })]
		senders, _ := relatedSendersOf(t, creates, group.readings, explained.check, explained.sql)
		if len(senders) == 0 {
			t.Logf("%s: no measured create in %s sent %s (%s) as %s, so its plan is not read", at, group.project, statement.name, statement.variant, explained.check)
			continue
		}
		median := senders[(len(senders)-1)/2]
		explainKeptCountsSent(t, ctx, conn, fmt.Sprintf("%s, %s (%s) as %s of the median of the %d creates in %s that sent it, %s, sent it",
			at, statement.name, statement.variant, explained.check, len(senders), group.project, creates[median.reading.create].key), statement, median.sent)
	}
}

// explainKeptCountsSent explains statement as a create sent it (sent) on conn under the plan for
// its values, the plan it runs by in production, inside the settings its own transaction sets, as
// explainRelatedStatement explains each plan: once as EXPLAIN (ANALYZE, BUFFERS, SETTINGS, FORMAT
// JSON), around which it reads search_items' block counts, and once as EXPLAIN (ANALYZE, BUFFERS,
// SETTINGS), which it prints with those counts, the nodes that took the most time of their own
// (logRelatedSelfTimes) and what the plan shows of the faults a read of search_items can carry
// (logRelatedPlanFaults). Then it prints, from that plan, the rows each arm of the scoring statement's
// hits read (logRelatedGateArms), or the rows the keyword match reads and keeps
// (logRelatedKeywordMatches).
func explainKeptCountsSent(t *testing.T, ctx context.Context, conn *pgx.Conn, name string, statement keptCountsStatement, sent relatedSentStatement) {
	t.Helper()
	bound := bindRelatedStatement(t, ctx, conn, name, sent)
	defer deallocateRelatedStatement(t, ctx, conn, name)
	mode := relatedPlanModes[0]
	under := name + " under " + mode.name
	execute := "execute " + relatedExplained
	if len(bound.literals) > 0 {
		// Postgres refuses EXECUTE with an empty argument list (SQLSTATE 42601).
		execute += "(" + strings.Join(bound.literals, ", ") + ")"
	}
	before := readRelatedTableReads(t, ctx, conn)
	raw := relatedExplain(t, ctx, conn, under, mode, statement.setup, "analyze, buffers, settings, format json", execute)
	reads := readRelatedTableReads(t, ctx, conn).minus(before)
	var answers []struct {
		Plan      relatedPlanNode `json:"Plan"`
		Planning  float64         `json:"Planning Time"`
		Execution float64         `json:"Execution Time"`
	}
	if err := json.Unmarshal([]byte(raw), &answers); err != nil || len(answers) != 1 {
		t.Fatalf("%s: read the plan: %v:\n%s", under, err, raw)
	}
	explanation := relatedExplanation{mode: mode.name, plan: answers[0].Plan, planning: answers[0].Planning, execution: answers[0].Execution, reads: reads}
	t.Logf("%s, EXPLAIN (ANALYZE, BUFFERS, SETTINGS):\n%s", under,
		relatedExplain(t, ctx, conn, under, mode, statement.setup, "analyze, buffers, settings", execute))
	t.Logf("%s read %s", under, reads)
	logRelatedSelfTimes(t, under, explanation.plan)
	logRelatedPlanFaults(t, under, explanation.plan)
	switch sent.sql {
	case duplicateScoreQuery:
		logRelatedGateArms(t, name, explanation)
	case relatedKeywordMatchesQuery:
		logRelatedKeywordMatches(t, ctx, conn, name, bound, []relatedExplanation{explanation})
	}
}

// keptCountsCgroup is the cgroup v2 directory of the test's own processes, whose CPU files each
// phase of the backlog measurement reads (keptCountsPhase).
const keptCountsCgroup = "/sys/fs/cgroup"

// keptCountsCPU is one reading of the cgroup's CPU files: the total stall of each line of
// cpu.pressure ("some" and "full") in microseconds, each field of cpu.stat, and each of the two
// files it could not read, with why.
type keptCountsCPU struct {
	at       time.Time
	pressure map[string]int64
	stat     map[string]int64
	absent   []string
}

func readKeptCountsCPU() keptCountsCPU {
	reading := keptCountsCPU{at: time.Now(), pressure: map[string]int64{}, stat: map[string]int64{}}
	if text, err := os.ReadFile(keptCountsCgroup + "/cpu.pressure"); err != nil {
		reading.absent = append(reading.absent, err.Error())
	} else {
		// Each line is `some avg10=0.00 avg60=0.00 avg300=0.00 total=<µs>`, then the same for full.
		for _, line := range strings.Split(string(text), "\n") {
			fields := strings.Fields(line)
			for _, field := range fields {
				if total, ok := strings.CutPrefix(field, "total="); ok {
					if value, err := strconv.ParseInt(total, 10, 64); err == nil {
						reading.pressure[fields[0]] = value
					}
				}
			}
		}
	}
	if text, err := os.ReadFile(keptCountsCgroup + "/cpu.stat"); err != nil {
		reading.absent = append(reading.absent, err.Error())
	} else {
		for _, line := range strings.Split(string(text), "\n") {
			if name, value, ok := strings.Cut(line, " "); ok {
				if count, err := strconv.ParseInt(value, 10, 64); err == nil {
					reading.stat[name] = count
				}
			}
		}
	}
	return reading
}

// keptCountsPhase is a phase of the backlog measurement, with the cgroup's CPU files as read at its
// start.
type keptCountsPhase struct {
	name string
	from keptCountsCPU
}

func beginKeptCountsPhase(t *testing.T, name string) keptCountsPhase {
	t.Helper()
	logKeptCountsPhase(t, name)
	return keptCountsPhase{name: name, from: readKeptCountsCPU()}
}

// logKeptCountsPhase prints the line a seed Job's step copies to the Job's log as a phase starts
// (seed/common.sh, step), so that a Job that stops names the phase it stopped in.
func logKeptCountsPhase(t *testing.T, name string) {
	t.Helper()
	t.Logf("PHASE %s", name)
}

// keptCountsProgressEvery is the least time between two of a measurement's PROGRESS lines.
const keptCountsProgressEvery = time.Minute

// keptCountsProgress prints a PROGRESS line, which a seed Job's step reads as the measurement's work
// moving (seed/common.sh, step): only a line that changed since the last it printed, and at most one
// a keptCountsProgressEvery, so that the lines stop when the work does.
type keptCountsProgress struct {
	mu      sync.Mutex
	printed string
	at      time.Time
}

func (p *keptCountsProgress) note(t *testing.T, format string, args ...any) {
	t.Helper()
	line := fmt.Sprintf(format, args...)
	p.mu.Lock()
	defer p.mu.Unlock()
	if line == p.printed || time.Since(p.at) < keptCountsProgressEvery {
		return
	}
	p.printed, p.at = line, time.Now()
	t.Logf("PROGRESS %s", line)
}

// end prints what the cgroup's CPU files grew by over the phase: how long some and all of its
// processes waited for a CPU (cpu.pressure), each with its share of the phase; the CPU time they
// used (usage_usec), as CPUs over the phase; and in how many of its periods they were throttled
// (nr_throttled of nr_periods) and for how long (throttled_usec). It names each file it could not
// read, with why, and each of those fields cpu.stat does not hold.
func (p keptCountsPhase) end(t *testing.T) {
	t.Helper()
	to := readKeptCountsCPU()
	over := to.at.Sub(p.from.at)
	micro := func(us int64) time.Duration { return time.Duration(us) * time.Microsecond }
	parts := []string{}
	for _, line := range []string{"some", "full"} {
		before, had := p.from.pressure[line]
		after, has := to.pressure[line]
		if had && has {
			parts = append(parts, fmt.Sprintf("cpu.pressure %s %v (%.1f%% of the phase)", line,
				micro(after-before).Round(time.Millisecond), 100*micro(after-before).Seconds()/over.Seconds()))
		}
	}
	grew := func(field string) (int64, bool) {
		before, had := p.from.stat[field]
		after, has := to.stat[field]
		if !has && len(to.stat) > 0 {
			parts = append(parts, "cpu.stat holds no "+field)
		}
		return after - before, had && has
	}
	if used, read := grew("usage_usec"); read {
		parts = append(parts, fmt.Sprintf("used %v of CPU (%.2f CPUs)", micro(used).Round(time.Millisecond), micro(used).Seconds()/over.Seconds()))
	}
	periods, _ := grew("nr_periods")
	if throttled, read := grew("nr_throttled"); read {
		parts = append(parts, fmt.Sprintf("throttled in %d of %d periods", throttled, periods))
	}
	if throttled, read := grew("throttled_usec"); read {
		parts = append(parts, fmt.Sprintf("throttled for %v", micro(throttled).Round(time.Millisecond)))
	}
	for _, why := range slices.Compact(slices.Sorted(slices.Values(append(slices.Clip(p.from.absent), to.absent...)))) {
		parts = append(parts, "not read: "+why)
	}
	t.Logf("%s, over %v: %s", p.name, over.Round(time.Millisecond), strings.Join(parts, "; "))
}

// keptCountsSlowPlans keeps the plans auto_explain reports, as notices, of the statements of
// keptCountsSlowStatement or more on the connections of the pools it reports on (report), each
// with the statement it is of, as reportedPlans keeps one statement's. A notice it cannot read is
// kept as a fault, which take fails the test on, since a notice handler runs inside pgx's read of
// the connection.
type keptCountsSlowPlans struct {
	mu     sync.Mutex
	plans  []keptCountsSlowPlan
	faults []string
}

// keptCountsSlowPlan is one plan auto_explain reported: the pool whose connection ran the
// statement, the statement as keptCountsStatementOf names it, when the notice came, the statement's
// time, and its plan.
type keptCountsSlowPlan struct {
	pool, statement string
	at              time.Time
	took            time.Duration
	plan            relatedPlanNode
}

// report makes each connection config opens load auto_explain into its own session, after
// whatever config already runs on a new connection, and report to p, under pool, the plan of each
// statement of keptCountsSlowStatement or more, with each node's rows, loops and buffers. It
// carries no node's time: log_timing off spares the clock reads at every node of every statement
// the measurement times, which can slow a statement down where reading the clock is dear. Every
// notice still reaches the handler config had, which takes the commit stamps' notices.
func (p *keptCountsSlowPlans) report(config *pgxpool.Config, pool string) {
	connected := config.AfterConnect
	config.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		if connected != nil {
			if err := connected(ctx, conn); err != nil {
				return err
			}
		}
		for _, statement := range []string{
			"load 'auto_explain'",
			fmt.Sprintf("set auto_explain.log_min_duration = %d", keptCountsSlowStatement.Milliseconds()),
			"set auto_explain.log_format = json",
			"set auto_explain.log_level = notice",
			"set auto_explain.log_analyze = on",
			"set auto_explain.log_timing = off",
			"set auto_explain.log_buffers = on",
		} {
			if _, err := conn.Exec(ctx, statement); err != nil {
				return fmt.Errorf("%s on a connection of %s: %w", statement, pool, err)
			}
		}
		return nil
	}
	noticed := config.ConnConfig.OnNotice
	config.ConnConfig.OnNotice = func(conn *pgconn.PgConn, notice *pgconn.Notice) {
		p.notice(pool, notice)
		if noticed != nil {
			noticed(conn, notice)
		}
	}
}

// notice keeps the plan of a notice of auto_explain's, sent on a connection of pool:
// `duration: <ms> ms  plan:` and, under auto_explain.log_format = json, one object holding the
// statement's text and its plan.
func (p *keptCountsSlowPlans) notice(pool string, notice *pgconn.Notice) {
	duration, found := strings.CutPrefix(notice.Message, "duration: ")
	if !found {
		return
	}
	ms, plan, found := strings.Cut(duration, " ms  plan:\n")
	if !found {
		return
	}
	var explained struct {
		Text string          `json:"Query Text"`
		Plan relatedPlanNode `json:"Plan"`
	}
	took, err := strconv.ParseFloat(ms, 64)
	if err == nil {
		err = json.Unmarshal([]byte(plan), &explained)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil {
		p.faults = append(p.faults, fmt.Sprintf("read the plan of a notice on %s (%v): %.200s", pool, err, notice.Message))
		return
	}
	p.plans = append(p.plans, keptCountsSlowPlan{pool: pool, statement: keptCountsStatementOf(explained.Text), at: time.Now(),
		took: time.Duration(took * float64(time.Millisecond)), plan: explained.Plan})
}

// take answers the plans reported since the last take, and fails t where a notice since could not
// be read.
func (p *keptCountsSlowPlans) take(t *testing.T) []keptCountsSlowPlan {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.faults) > 0 {
		t.Errorf("auto_explain sent plans the measurement could not read: %q", p.faults)
		p.faults = nil
	}
	plans := p.plans
	p.plans = nil
	return plans
}

// logKeptCountsSlowPlans prints plans, the plans auto_explain reported over when: each with its
// time from from, its pool, its statement and the statement's time; then, for the statements of
// one name on one pool that Postgres ran by one plan (keptCountsPlanTree without counts), how
// many it ran by it and the slowest's time, with the slowest's plan and its counts.
func logKeptCountsSlowPlans(t *testing.T, when string, plans []keptCountsSlowPlan, from time.Time) {
	t.Helper()
	if len(plans) == 0 {
		t.Logf("%s: auto_explain reported no statement of %v or more", when, keptCountsSlowStatement)
		return
	}
	type shape struct {
		pool, statement, tree string
		runs                  int
		slowest               keptCountsSlowPlan
	}
	shapes := []*shape{}
	var each strings.Builder
	columns := tabwriter.NewWriter(&each, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(columns, "at\tpool\tstatement\ttook")
	for _, plan := range plans {
		_, _ = fmt.Fprintf(columns, "%v\t%s\t%s\t%v\n", plan.at.Sub(from).Round(time.Second), plan.pool, plan.statement, relatedTimingRound(plan.took))
		tree := keptCountsPlanTree(plan.plan, false)
		at := slices.IndexFunc(shapes, func(s *shape) bool { return s.pool == plan.pool && s.statement == plan.statement && s.tree == tree })
		if at < 0 {
			at, shapes = len(shapes), append(shapes, &shape{pool: plan.pool, statement: plan.statement, tree: tree, slowest: plan})
		}
		shapes[at].runs++
		if plan.took > shapes[at].slowest.took {
			shapes[at].slowest = plan
		}
	}
	if err := columns.Flush(); err != nil {
		t.Fatalf("%s: write the slow statements' table: %v", when, err)
	}
	var trees strings.Builder
	for _, one := range shapes {
		fmt.Fprintf(&trees, "\n%s on %s, %d runs, the slowest %v:\n%s", one.statement, one.pool, one.runs, relatedTimingRound(one.slowest.took),
			keptCountsPlanTree(one.slowest.plan, true))
	}
	t.Logf("%s: auto_explain reported %d statements of %v or more, each at its time from %s:\n%s\nthe plans Postgres ran them by:%s",
		when, len(plans), keptCountsSlowStatement, from.UTC().Format(time.TimeOnly), each.String(), trees.String())
}

// keptCountsPlanTree is plan as auto_explain reports it, one line a node under its parent, each
// node with what it reads and how (relatedPlanNode.label), where counts says so its rows over all
// its loops, its loops and the shared blocks it found and read, and its index condition, join
// filter and filter, each cut at 160 bytes.
func keptCountsPlanTree(plan relatedPlanNode, counts bool) string {
	var tree strings.Builder
	var write func(node relatedPlanNode, depth int)
	write = func(node relatedPlanNode, depth int) {
		tree.WriteString(strings.Repeat("  ", depth+1) + node.label())
		if counts {
			fmt.Fprintf(&tree, " (rows %.0f, loops %.0f, shared hit %.0f, read %.0f)", node.rows(), node.ActualLoops, node.SharedHitBlocks, node.SharedReadBlocks)
		}
		for _, condition := range []struct{ name, text string }{
			{"Index Cond", node.IndexCond}, {"Join Filter", node.JoinFilter}, {"Filter", node.Filter},
		} {
			if len(condition.text) > 160 {
				condition.text = condition.text[:160] + "..."
			}
			if condition.text != "" {
				fmt.Fprintf(&tree, " (%s: %s)", condition.name, condition.text)
			}
		}
		tree.WriteString("\n")
		for _, child := range node.Plans {
			write(child, depth+1)
		}
	}
	write(plan, 0)
	return tree.String()
}

// keptCountsNearCopy is one near-copy create of a step (keptCountsLoad.nearCopies): the user agent
// it was sent under, when it was sent, its answer (its status, a 409's code and the keys it named,
// a 201's key, and the start of any other answer's body), its access-log line, its row of
// near_copy_checks, and for a 201 the commit of its issue, from the process's commit stamp line.
type keptCountsNearCopy struct {
	agent  string
	sent   time.Time
	status int
	code   string
	named  []string
	key    string
	other  string
	line   map[string]string
	check  keptCountsNearCopyCheck
	commit time.Time
}

// keptCountsNearCopyCheck is a near-copy create's row of near_copy_checks: what the gate answered,
// why it made no check where it made none, the stage its read ended at and how long the read took,
// and the candidates it read at or above the nudge bar with their scores.
type keptCountsNearCopyCheck struct{ outcome, reason, stage, readMS, candidates string }

// took is the line's field name read as milliseconds, false where the line holds none.
func (c keptCountsNearCopy) took(name string) (time.Duration, bool) {
	value, err := strconv.ParseInt(c.line[name], 10, 64)
	return time.Duration(value) * time.Millisecond, err == nil
}

// afterGate is at most the time from the end of the create's gate step to its write's commit: the
// step's end is read as the create's send plus the step's time, which is no later than the step's
// end, since the step starts after the create is sent. False where the create holds no commit or
// its line no gate time.
func (c keptCountsNearCopy) afterGate() (time.Duration, bool) {
	gate, timed := c.took("near_copy_ms")
	if !timed || c.commit.IsZero() {
		return 0, false
	}
	return c.commit.Sub(c.sent.Add(gate)), true
}

// keptCountsNearCopyStep is one step of near-copy creates: what it is, the project its creates went
// to, the issue each copies, and search_items_queue before and after its creates.
type keptCountsNearCopyStep struct {
	name, project, target string
	before, after         keptCountsBacklog
	creates               []keptCountsNearCopy
}

// nearCopies sends one step of near-copy creates to project. First it creates the issue they copy,
// forced, with a title of plain words and a spec of the load's texts, and calls settle, where it is
// not nil, once that create has answered. Then it sends keptCountsNearCopies unforced creates, one
// at a time, each under a user agent of its own whose line keptCountsAccessLog keeps, with the
// copied issue's title and spec: an exact copy, which the gate refuses wherever its read answers,
// whether it scores the text or, for a text that gives it too few terms to score, compares its
// words (duplicateEqualLexemesQuery), and whose title names no issue key, which would leave the
// copied issue out of the gate's candidates (duplicateNamesAnotherIssue). After the creates it
// reads each one's line and its row of near_copy_checks, which it matches to the creates in their
// order, and, for each 201, the commit of its issue: the committed_at of the process's line of it
// (keptCountsCommittedLine), waited for at most keptCountsStampWait.
func (l *keptCountsLoad) nearCopies(
	t *testing.T, ctx context.Context, pool *store.Pool, lines *keptCountsCreateLines, project, name string, settle func(),
) keptCountsNearCopyStep {
	t.Helper()
	if l.stamps == nil {
		t.Fatal("the near-copy step reads each create's commit from the commit stamps' lines: set the load's stamps (installKeptCountsStamps)")
	}
	number := l.nearCopySteps.Add(1)
	step := keptCountsNearCopyStep{name: name, project: project, before: readKeptCountsBacklog(t, ctx, pool)}
	rng := rand.New(rand.NewPCG(keptCountsSeed, number<<32))
	words := []string{}
	for attempt := 0; len(words) < 6; attempt++ {
		if attempt == 100 {
			t.Fatalf("%s: no text of the load gave six plain words in 100 draws", name)
		}
		words = slices.DeleteFunc(strings.Fields(l.window(rng, 30, 60)), func(word string) bool {
			return strings.ContainsFunc(word, func(r rune) bool { return !unicode.IsLetter(r) })
		})
	}
	title, spec := strings.Join(words[:6], " "), l.markdown(rng)
	agent := fmt.Sprintf("%snear-copy-%d", keptCountsAgent, number)
	status, body, err := l.sendAs(agent+"/copied", http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": title, "spec": spec, "force": true,
	})
	var copied keptCountsCreated
	if err != nil || status != http.StatusCreated || json.Unmarshal(body, &copied) != nil || copied.Key == "" {
		t.Fatalf("%s: create the issue the near copies copy in %s: status=%d body=%.300s %v", name, project, status, body, err)
	}
	step.target = copied.Key
	if settle != nil {
		settle()
	}
	for index := range keptCountsNearCopies {
		create := keptCountsNearCopy{agent: fmt.Sprintf("%s/%d", agent, index+1), sent: time.Now()}
		create.status, body, err = l.sendAs(create.agent, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": project, "title": title, "spec": spec,
		})
		if err != nil {
			t.Fatalf("%s: send near copy %d of %s: %v", name, index+1, step.target, err)
		}
		var answer struct {
			Key        string `json:"key"`
			Code       string `json:"code"`
			Candidates []struct {
				Key string `json:"key"`
			} `json:"candidates"`
		}
		if json.Unmarshal(body, &answer) != nil || (create.status != http.StatusCreated && create.status != http.StatusConflict) {
			create.other = fmt.Sprintf("%.300s", body)
		}
		create.key, create.code = answer.Key, answer.Code
		for _, candidate := range answer.Candidates {
			create.named = append(create.named, candidate.Key)
		}
		step.creates = append(step.creates, create)
	}
	step.after = readKeptCountsBacklog(t, ctx, pool)
	checks := readKeptCountsNearCopyChecks(t, ctx, pool, project, title)
	if len(checks) != len(step.creates) {
		t.Errorf("%s: near_copy_checks holds %d rows of the step's unforced creates, want one for each of its %d", name, len(checks), len(step.creates))
		checks = nil
	}
	for index := range step.creates {
		create := &step.creates[index]
		create.line = lines.of(create.agent)
		if checks != nil {
			create.check = checks[index]
		}
		if create.status != http.StatusCreated || create.key == "" {
			continue
		}
		create.commit = l.stamps.awaitCommitted(store.SearchItemKey{Kind: "issue", ID: create.key}, keptCountsStampWait)
	}
	return step
}

// readKeptCountsNearCopyChecks reads the rows of near_copy_checks that the unforced creates of
// title in project wrote, in the order they were written.
func readKeptCountsNearCopyChecks(t *testing.T, ctx context.Context, pool *store.Pool, project, title string) []keptCountsNearCopyCheck {
	t.Helper()
	rows, err := pool.Query(ctx, `
		select outcome, coalesce(reason, '-'), coalesce(read_stage, '-'), coalesce(read_ms::text, '-'),
		       coalesce((select string_agg(c->>'key' || ' ' || round((c->>'score')::numeric, 3), ', ') from jsonb_array_elements(candidates) c), '-')
		  from near_copy_checks
		 where project_key = $1 and title = $2 and not force
		 order by created_at, id`, project, title)
	if err != nil {
		t.Fatalf("read the near-copy creates' rows of near_copy_checks: %v", err)
	}
	checks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (keptCountsNearCopyCheck, error) {
		var check keptCountsNearCopyCheck
		err := row.Scan(&check.outcome, &check.reason, &check.stage, &check.readMS, &check.candidates)
		return check, err
	})
	if err != nil {
		t.Fatalf("read the near-copy creates' rows of near_copy_checks: %v", err)
	}
	return checks
}

// requireRefused fails the test unless each create of the step answered 409 POSSIBLE_DUPLICATE
// naming the issue it copies.
func (s keptCountsNearCopyStep) requireRefused(t *testing.T) {
	t.Helper()
	code := apicode.PossibleDuplicate.V1Name()
	for _, create := range s.creates {
		if create.status != http.StatusConflict || create.code != code || !slices.Contains(create.named, s.target) {
			t.Errorf("%s: the near copy sent as %s answered %d %s naming %v %s, not %d %s naming %s, the issue it copies (its gate step %s in %s ms)",
				s.name, create.agent, create.status, cmp.Or(create.code, "-"), create.named, create.other, http.StatusConflict, code, s.target,
				cmp.Or(create.line["near_copy_step"], "-"), cmp.Or(create.line["near_copy_ms"], "-"))
		}
	}
}

// bound is the creates of the step whose gate step its bound ended.
func (s keptCountsNearCopyStep) bound() []keptCountsNearCopy {
	return slices.DeleteFunc(slices.Clone(s.creates), func(create keptCountsNearCopy) bool {
		return create.line["near_copy_step"] != accesslog.CreateStepBound
	})
}

// requireLetIn reports to judge each create of the step that did not answer 201 after a gate step
// that its bound ended (accesslog.CreateStepBound) within keptCountsBoundStep, and the step where
// its creates' commits came too late after it (requireKeptCountsCommits).
func (s keptCountsNearCopyStep) requireLetIn(t *testing.T, judge func(format string, args ...any)) {
	t.Helper()
	for _, create := range s.creates {
		gate, timed := create.took("near_copy_ms")
		if step := create.line["near_copy_step"]; step != accesslog.CreateStepBound || !timed || gate > keptCountsBoundStep {
			judge("%s: the near copy sent as %s recorded its gate step %q in %s ms, not %q within %v",
				s.name, create.agent, step, cmp.Or(create.line["near_copy_ms"], "-"), accesslog.CreateStepBound, keptCountsBoundStep)
		}
		if create.status != http.StatusCreated {
			judge("%s: the near copy sent as %s answered %d %s %s, not %d", s.name, create.agent, create.status,
				cmp.Or(create.code, "-"), create.other, http.StatusCreated)
		}
	}
	requireKeptCountsCommits(t, judge, s.name, s.creates)
}

// requireKeptCountsCommits reports to judge where the median over the 201s of creates of the time from
// the gate step's end to the write's commit (afterGate) is more than keptCountsCommitAfterGate: a
// create held after its gate moves the median, and one commit that waited on the disk does not.
func requireKeptCountsCommits(t *testing.T, judge func(format string, args ...any), name string, creates []keptCountsNearCopy) {
	t.Helper()
	var commits []time.Duration
	for _, create := range creates {
		if create.status != http.StatusCreated {
			continue
		}
		if after, read := create.afterGate(); read {
			commits = append(commits, after)
		} else {
			judge("%s: the near copy sent as %s, %s, has no commit or gate time to read its commit after the gate by", name, create.agent, create.key)
		}
	}
	if len(commits) == 0 {
		return
	}
	median := relatedSpreadOf(commits).p50
	t.Logf("%s: commits after the gate step's end, median of %d creates: %v", name, len(commits), relatedTimingRound(median))
	if median > keptCountsCommitAfterGate {
		judge("%s: the median of %d creates' commits after their gate step ended is %v, not within %v",
			name, len(commits), relatedTimingRound(median), keptCountsCommitAfterGate)
	}
}

// requireAnsweredAsRecorded fails the test unless each create of the step answered as its gate's
// step says: 201 after a gate step its bound ended within keptCountsBoundStep, or 409
// POSSIBLE_DUPLICATE naming the issue it copies after a gate read that answered.
func (s keptCountsNearCopyStep) requireAnsweredAsRecorded(t *testing.T) {
	t.Helper()
	code := apicode.PossibleDuplicate.V1Name()
	for _, create := range s.creates {
		gate, timed := create.took("near_copy_ms")
		switch step := create.line["near_copy_step"]; {
		case step == accesslog.CreateStepBound && timed && gate <= keptCountsBoundStep && create.status == http.StatusCreated:
		case step == accesslog.CreateStepRan && create.status == http.StatusConflict && create.code == code && slices.Contains(create.named, s.target):
		default:
			t.Errorf("%s: the near copy sent as %s recorded its gate step %q in %s ms and answered %d %s naming %v %s, not %q within %v with 201, nor %q with %d %s naming %s",
				s.name, create.agent, step, cmp.Or(create.line["near_copy_ms"], "-"), create.status, cmp.Or(create.code, "-"), create.named, create.other,
				accesslog.CreateStepBound, keptCountsBoundStep, accesslog.CreateStepRan, http.StatusConflict, code, s.target)
		}
	}
}

// keptCountsListedSent is what keptCountsListedSteps sent: the step of each listed project, the step with
// the gate's live count held, nil where it did not run, and the creates its median is judged on where
// neither that step nor the step past the limit judges it.
type keptCountsListedSent struct {
	largest, smallest keptCountsNearCopyStep
	held              *keptCountsNearCopyStep
	bound             []keptCountsNearCopy
}

func (l keptCountsListedSent) steps() []keptCountsNearCopyStep {
	steps := []keptCountsNearCopyStep{l.largest, l.smallest}
	if l.held != nil {
		steps = append(steps, *l.held)
	}
	return steps
}

// require fails the test unless each create in either listed project answered as its gate's step says
// (requireAnsweredAsRecorded), and unless each create of the held step was let in after its bound
// (requireLetIn). The hold makes the held step's outcome the same at every size of the database, so a
// smoke judges it too.
func (l keptCountsListedSent) require(t *testing.T) {
	t.Helper()
	l.largest.requireAnsweredAsRecorded(t)
	l.smallest.requireAnsweredAsRecorded(t)
	if l.held != nil {
		l.held.requireLetIn(t, t.Errorf)
	}
	requireKeptCountsCommits(t, t.Errorf, "the listed projects' creates past the bound", l.bound)
}

// keptCountsListedSteps is the backlog measurement's last steps, with the search items worker
// running. Once the worker has taken the whole queue, it puts project, the seed's largest, and the
// smallest project the load writes in (keptCountsLoad.smallestProject) back on the counts' list
// (store.RecountSearchWordCounts), which leaves their picks counting search_items live, and sends a
// near-copy step to each, each copied issue taken by the worker before its copies are sent. Where
// fewer than keptCountsNearCopies creates of these steps and of past, the step past the limit or nil,
// ended their gate step at its bound, it sends one more step to project with the gate's live count held
// past the bound (keptCountsStatementClock.holdGateCount on server, the clock of the server's pool).
// Nothing walks the list meanwhile, and it fails where either project has left the list after its step.
func keptCountsListedSteps(
	t *testing.T, ctx context.Context, database *store.Store, load *keptCountsLoad, lines *keptCountsCreateLines,
	server *keptCountsStatementClock, project string, past *keptCountsNearCopyStep,
) keptCountsListedSent {
	t.Helper()
	wake := hubtest.Wakes(t, database, EventsChannel)[0]
	workerCtx, stopWorker := context.WithCancel(ctx)
	worker := make(chan struct{})
	go func() {
		defer close(worker)
		RunSearchItemsWorker(workerCtx, database, wake)
	}()
	defer func() {
		stopWorker()
		<-worker
	}()
	taken := func() { awaitKeptCountsQueueEmpty(t, ctx, database.Pool) }
	taken()
	small := load.smallestProject(t, ctx, database.Pool)
	for _, listed := range []string{project, small} {
		if err := database.RecountSearchWordCounts(ctx, listed); err != nil {
			t.Fatalf("put %s back on the counts' list: %v", listed, err)
		}
	}
	sent := keptCountsListedSent{
		largest:  load.nearCopies(t, ctx, database.Pool, lines, project, "the largest project, on the counts' list", taken),
		smallest: load.nearCopies(t, ctx, database.Pool, lines, small, "the smallest project, on the counts' list", taken),
	}
	sent.bound = append(sent.largest.bound(), sent.smallest.bound()...)
	reached := len(sent.bound)
	if past != nil {
		reached += len(past.bound())
		sent.bound = nil
	}
	t.Logf("%d creates of the listed projects' steps and the step past the limit ended their gate step at its bound, of the %d the commits are judged on",
		reached, keptCountsNearCopies)
	if reached < keptCountsNearCopies {
		sent.bound = nil
		server.holdGateCount.Store(true)
		held := load.nearCopies(t, ctx, database.Pool, lines, project, "the largest project, on the counts' list, with the gate's live count held past its bound", taken)
		server.holdGateCount.Store(false)
		sent.held = &held
	}
	for _, listed := range []string{project, small} {
		var still bool
		if err := database.Pool.QueryRow(ctx, relatedProjectListedSQL, listed).Scan(&still); err != nil {
			t.Fatalf("read whether %s is on the counts' list: %v", listed, err)
		}
		if !still {
			t.Errorf("%s left the counts' list during its step, so its creates did not all read it listed", listed)
		}
	}
	return sent
}

// smallestProject is the project of the load's issues that holds the fewest issues.
func (l *keptCountsLoad) smallestProject(t *testing.T, ctx context.Context, pool *store.Pool) string {
	t.Helper()
	projects := []string{}
	for _, issue := range l.issues {
		if !slices.Contains(projects, issue.project) {
			projects = append(projects, issue.project)
		}
	}
	var smallest string
	if err := pool.QueryRow(ctx, `
		select project_key from issues where project_key = any($1)
		 group by project_key order by count(*), project_key limit 1`, projects).Scan(&smallest); err != nil {
		t.Fatalf("read the smallest of the projects %v: %v", projects, err)
	}
	return smallest
}

// logKeptCountsNearCopies prints each create of steps, sent when, with its answer, its line's
// create steps and its commit after its gate step; then, for each step, the p95 and p99 over its
// creates of the gate step, of the check, of the two summed for each create that ran both, beside
// R5's budget for them, and of the commit after the gate step.
func logKeptCountsNearCopies(t *testing.T, when string, steps []keptCountsNearCopyStep) {
	t.Helper()
	field := func(create keptCountsNearCopy, name string) string { return cmp.Or(create.line[name], "-") }
	var creates strings.Builder
	columns := tabwriter.NewWriter(&creates, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(columns, "step\tproject\tqueue rows\tcopies\tcreate\tstatus\tcode\tnamed it\tnear_copy_step\tnear_copy_ms\t"+
		"related_check_step\trelated_check_ms\telapsed_ms\tcommit after the gate step\tcheck outcome\treason\tread stage\tread_ms\tcandidates")
	for _, step := range steps {
		for _, create := range step.creates {
			after := "-"
			if took, read := create.afterGate(); read {
				after = took.Round(time.Millisecond).String()
			}
			check := create.check
			_, _ = fmt.Fprintf(columns, "%s\t%s\t%d-%d\t%s\t%s\t%d\t%s\t%t\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", step.name, step.project,
				step.before.rows, step.after.rows, step.target, strings.TrimPrefix(create.agent, keptCountsAgent), create.status,
				cmp.Or(create.code, "-"), slices.Contains(create.named, step.target), field(create, "near_copy_step"),
				field(create, "near_copy_ms"), field(create, "related_check_step"), field(create, "related_check_ms"),
				field(create, "elapsed_ms"), after, cmp.Or(check.outcome, "-"), cmp.Or(check.reason, "-"), cmp.Or(check.stage, "-"),
				cmp.Or(check.readMS, "-"), cmp.Or(check.candidates, "-"))
		}
	}
	if err := columns.Flush(); err != nil {
		t.Fatalf("write the near-copy creates: %v", err)
	}
	tails := func(times []time.Duration) string {
		if len(times) == 0 {
			return "-"
		}
		spread := relatedSpreadOf(times)
		return fmt.Sprintf("%v / %v over %d", relatedTimingRound(spread.p95), relatedTimingRound(spread.p99), len(times))
	}
	var spreads strings.Builder
	columns = tabwriter.NewWriter(&spreads, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintf(columns, "step\tqueue rows\tgate step p95 / p99\tcheck p95 / p99\tgate + check p95 / p99 (R5: %v / %v)\tcommit after the gate step p95 / p99\n",
		relatedCreateBudgetP95, relatedCreateBudgetP99)
	for _, step := range steps {
		var gates, checks, together, commits []time.Duration
		for _, create := range step.creates {
			gate, gated := create.took("near_copy_ms")
			if gated {
				gates = append(gates, gate)
			}
			check, checked := create.took("related_check_ms")
			if checked {
				checks = append(checks, check)
			}
			if gated && checked {
				together = append(together, gate+check)
			}
			if after, read := create.afterGate(); read {
				commits = append(commits, after)
			}
		}
		_, _ = fmt.Fprintf(columns, "%s\t%d-%d\t%s\t%s\t%s\t%s\n", step.name, step.before.rows, step.after.rows,
			tails(gates), tails(checks), tails(together), tails(commits))
	}
	if err := columns.Flush(); err != nil {
		t.Fatalf("write the near-copy steps: %v", err)
	}
	t.Logf("the near-copy steps %s, each of %d creates copying one issue:\n%s\neach create:\n%s",
		when, keptCountsNearCopies, spreads.String(), creates.String())
}

// keptCountsHold is one batch of the walk from the moment it had the search items lock: how long it
// held it, the kind it read, how many rows it was sized to read (asked), the keys its rows lie
// between, and each statement it ran under the lock.
type keptCountsHold struct {
	at               time.Time
	took             time.Duration
	asked            int
	fromKind, fromID string
	kind, endID      string
	statements       []keptCountsHoldStatement
}

type keptCountsHoldStatement struct {
	name string
	took time.Duration
}

// spent is the time of the hold by statement, the time between two statements under
// keptCountsBetween: the walk's own code, its connection and the wait for a CPU to run them.
func (h keptCountsHold) spent() map[string]time.Duration {
	spent, rest := map[string]time.Duration{}, h.took
	for _, statement := range h.statements {
		spent[statement.name] += statement.took
		rest -= statement.took
	}
	spent[keptCountsBetween] = rest
	return spent
}

// The statements of a batch (store's fillSearchWordCountsBatch), as keptCountsWalkStatement names them.
const (
	keptCountsWalkStart   = "the smallest cursor"
	keptCountsWalkEnd     = "the batch's end"
	keptCountsWalkCount   = "the count"
	keptCountsWalkCursors = "the cursors' move"
	keptCountsWalkCommit  = "the commit"
	keptCountsBetween     = "between them"
)

func keptCountsWalkStatement(sql string) string {
	switch {
	case sql == "commit" || sql == "rollback":
		return keptCountsWalkCommit
	case strings.Contains(sql, "search_word_counts_add("):
		return keptCountsWalkCount
	case strings.Contains(sql, "limit $4"):
		return keptCountsWalkEnd
	case strings.Contains(sql, "set cursor_kind = $1"):
		return keptCountsWalkCursors
	case strings.Contains(sql, "order by cursor_kind, cursor_id"):
		return keptCountsWalkStart
	}
	return "another statement"
}

// keptCountsLockClock is the walk's pool's tracer. It keeps each hold of the search items lock on
// a connection, from the end of the statement that took it to the end of the commit or rollback
// that let it go, and hands every statement and release on to the tracer the store's own pool runs.
type keptCountsLockClock struct {
	pgx.QueryTracer
	mu     sync.Mutex
	locked map[*pgx.Conn]*keptCountsHold
	held   []keptCountsHold
}

// keptCountsWalkRun is a statement of the walk's pool, in its context from TraceQueryStart, which
// reads its text and arguments, to TraceQueryEnd, which does not.
type keptCountsWalkRun struct {
	name string
	at   time.Time
	args []any
}

type keptCountsWalkRunKey struct{}

func (c *keptCountsLockClock) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if c.QueryTracer != nil {
		ctx = c.QueryTracer.TraceQueryStart(ctx, conn, data)
	}
	return context.WithValue(ctx, keptCountsWalkRunKey{}, keptCountsWalkRun{name: keptCountsWalkStatement(data.SQL), at: time.Now(), args: data.Args})
}

func (c *keptCountsLockClock) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	now := time.Now()
	run, _ := ctx.Value(keptCountsWalkRunKey{}).(keptCountsWalkRun)
	c.mu.Lock()
	if hold := c.locked[conn]; hold != nil {
		hold.statements = append(hold.statements, keptCountsHoldStatement{name: run.name, took: now.Sub(run.at)})
		switch {
		case run.name == keptCountsWalkEnd && len(run.args) == 4:
			hold.fromKind, _ = run.args[0].(string)
			hold.fromID, _ = run.args[1].(string)
			hold.kind, _ = run.args[2].(string)
			hold.asked, _ = run.args[3].(int)
		case run.name == keptCountsWalkCount && len(run.args) == 4:
			hold.endID, _ = run.args[3].(string)
		case run.name == keptCountsWalkCommit:
			hold.took = now.Sub(hold.at)
			c.held = append(c.held, *hold)
			delete(c.locked, conn)
		}
	}
	c.mu.Unlock()
	if c.QueryTracer != nil {
		c.QueryTracer.TraceQueryEnd(ctx, conn, data)
	}
}

// The walk takes the lock by one statement of a batch (store.ExecLockWait), whose answer comes with
// those of the batch's other statements, so the batch's own trace says when the lock was held.
func (c *keptCountsLockClock) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if batches, ok := c.QueryTracer.(pgx.BatchTracer); ok {
		ctx = batches.TraceBatchStart(ctx, conn, data)
	}
	return ctx
}

func (c *keptCountsLockClock) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	if data.Err == nil && strings.Contains(data.SQL, keptCountsLockText) {
		c.mu.Lock()
		c.locked[conn] = &keptCountsHold{at: time.Now()}
		c.mu.Unlock()
	}
	if batches, ok := c.QueryTracer.(pgx.BatchTracer); ok {
		batches.TraceBatchQuery(ctx, conn, data)
	}
}

func (c *keptCountsLockClock) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	if batches, ok := c.QueryTracer.(pgx.BatchTracer); ok {
		batches.TraceBatchEnd(ctx, conn, data)
	}
}

// TraceRelease hands a release on to the store's own tracer, as relatedStatementClock does.
func (c *keptCountsLockClock) TraceRelease(pool *pgxpool.Pool, data pgxpool.TraceReleaseData) {
	if releases, ok := c.QueryTracer.(pgxpool.ReleaseTracer); ok {
		releases.TraceRelease(pool, data)
	}
}

func (c *keptCountsLockClock) wrap(next pgx.QueryTracer) { c.QueryTracer = next }

func (c *keptCountsLockClock) taken() []keptCountsHold {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.held)
}

// keptCountsFresh says whether a write of kind makes a new item: every kind the load writes but a
// document version, which writes over a document the load made.
func keptCountsFresh(kind string) bool { return kind != "document" }

func keptCountsSleep(ctx context.Context, wait time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(wait):
	}
}

// logKeptCountsSpread prints the spread of readings under name, with how many there were.
func logKeptCountsSpread(t *testing.T, name string, readings []time.Duration) {
	t.Helper()
	if len(readings) == 0 {
		t.Logf("%s: no reading", name)
		return
	}
	spread := relatedSpreadOf(readings)
	t.Logf("%s, over %d: p50 %v, p95 %v, p99 %v, max %v", name, len(readings), relatedTimingRound(spread.p50),
		relatedTimingRound(spread.p95), relatedTimingRound(spread.p99), relatedTimingRound(spread.slowest))
}

// logKeptCountsWrites prints, for each route, its target rate, the writes it sent and the rate they
// make over span, how many failed, and its answers' p50 and p95, with how many writes waited for a
// slot behind the rate.
func logKeptCountsWrites(t *testing.T, writes []keptCountsWrite, span time.Duration, behind int64) {
	t.Helper()
	var table strings.Builder
	columns := tabwriter.NewWriter(&table, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(columns, "route\ttarget/s\tsent\tsent/s\tfailed\tanswer p50\tanswer p95")
	for _, route := range keptCountsRoutes {
		sent, failed := 0, 0
		answers := []time.Duration{}
		for _, write := range writes {
			if write.route != route.name {
				continue
			}
			sent++
			if write.failure != "" {
				failed++
			}
			answers = append(answers, write.answered.Sub(write.started))
		}
		p50, p95 := "-", "-"
		if len(answers) > 0 {
			spread := relatedSpreadOf(answers)
			p50, p95 = relatedTimingRound(spread.p50).String(), relatedTimingRound(spread.p95).String()
		}
		_, _ = fmt.Fprintf(columns, "%s\t%.3f\t%d\t%.3f\t%d\t%s\t%s\n", route.name, route.perDay/86400*keptCountsMultiple, sent,
			float64(sent)/span.Seconds(), failed, p50, p95)
	}
	if err := columns.Flush(); err != nil {
		t.Fatalf("write the writes' table: %v", err)
	}
	t.Logf("the writes over %v, %d of them behind the rate for want of one of %d slots:\n%s",
		span.Round(time.Second), behind, keptCountsInFlight, table.String())
}

// keptCountsDuring is the writes of writes that answered and were sent from from to to.
func keptCountsDuring(writes []keptCountsWrite, from, to time.Time) []keptCountsWrite {
	return slices.DeleteFunc(slices.Clone(writes), func(write keptCountsWrite) bool {
		return write.failure != "" || write.started.Before(from) || write.started.After(to)
	})
}

// logKeptCountsLag prints the lag of the writes sent during the walk that answered, from each
// write's commit to the worker's taking it (keptCountsStampBook.lagOf), with how many of them the
// process logged no commit of and how many the worker logged no taking of. One with no taking counts
// as late: its lag is the time from its commit to this reading.
func logKeptCountsLag(t *testing.T, stamps *keptCountsStampBook, writes []keptCountsWrite, from, to time.Time) {
	t.Helper()
	during := keptCountsDuring(writes, from, to)
	lags := []time.Duration{}
	uncommitted, untaken := 0, 0
	for _, write := range during {
		committed, taken := stamps.lagOf(store.SearchItemKey{Kind: write.kind, ID: write.id}, write.started, keptCountsFresh(write.kind))
		switch {
		case committed.IsZero():
			uncommitted++
		case taken.IsZero():
			untaken++
			lags = append(lags, time.Since(committed))
		default:
			lags = append(lags, taken.Sub(committed))
		}
	}
	logKeptCountsSpread(t, fmt.Sprintf("the lag from a write's commit to the worker's taking it, read from the commit stamps' lines, of the %d writes during the walk", len(during)), lags)
	t.Logf("of those writes, the process logged no commit of %d and the worker no taking of %d within %v of the writes' end, each counted with the time to this reading as its lag; %s",
		uncommitted, untaken, keptCountsSettle, stamps.summary())
}

// logKeptCountsRelists prints each project that a statement relisted, with how many times and the
// count it found wrong the last time, and their sum, and answers how many projects are listed.
func logKeptCountsRelists(t *testing.T, ctx context.Context, pool *store.Pool) int {
	t.Helper()
	rows, err := pool.Query(ctx, `
		select project_key || ' relists=' || relists || ' relisted_word=' || coalesce(quote_literal(relisted_word), 'null')
		  from search_word_projects where relists > 0 order by project_key`)
	if err != nil {
		t.Fatalf("read the relisted projects: %v", err)
	}
	relisted, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the relisted projects: %v", err)
	}
	var relists, listed int
	if err := pool.QueryRow(ctx, `select coalesce(sum(relists), 0), count(*) filter (where listed) from search_word_projects`).
		Scan(&relists, &listed); err != nil {
		t.Fatalf("sum the relists: %v", err)
	}
	t.Logf("after the walk: %d relists in all, over %d projects %v; %d projects listed", relists, len(relisted), relisted, listed)
	return listed
}

// requireKeptCountsWritesAnswered fails the test where a write did not answer as its route answers
// one, naming the first few: the rate the measurement ran at is then less than the one it states.
func requireKeptCountsWritesAnswered(t *testing.T, writes []keptCountsWrite) {
	t.Helper()
	failed := []string{}
	for _, write := range writes {
		if write.failure != "" {
			failed = append(failed, write.route+": "+write.failure)
		}
	}
	if len(failed) > 0 {
		t.Errorf("%d of %d writes failed; the first: %v", len(failed), len(writes), failed[:min(len(failed), 5)])
	}
}

// keptCountsStatementClock is the tracer of the server's pool, and one of the backlog
// measurement's measured creates' pool (keptCountsMeasuredStore). It times each execution of a
// statement keptCountsStatements names, with when it started and whether it failed, and hands
// every statement and release on to the tracer the store's own pool runs.
//
// While holdGateCount is set, it holds each live count of a near-copy gate (relatedTermCountsSQL) before
// it is sent until the gate's context ends, and for at most twice the gate's bound. The related-item
// check sends the same statement and is not held: it leaves out the issue it is for, the statement's
// third argument, which the gate, whose issue is not written yet, sends empty.
type keptCountsStatementClock struct {
	pgx.QueryTracer
	holdGateCount atomic.Bool
	mu            sync.Mutex
	runs          []keptCountsStatementRun
}

// keptCountsStatementRun is one execution of a named statement.
type keptCountsStatementRun struct {
	name    string
	started time.Time
	took    time.Duration
	failed  bool
}

// keptCountsStatementStarted carries a named statement's name and start from TraceQueryStart to its
// TraceQueryEnd, which pgx calls with the context TraceQueryStart answered.
type keptCountsStatementStarted struct {
	name string
	at   time.Time
}

type keptCountsStatementKey struct{}

func (c *keptCountsStatementClock) wrap(next pgx.QueryTracer) { c.QueryTracer = next }

func (c *keptCountsStatementClock) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if c.QueryTracer != nil {
		ctx = c.QueryTracer.TraceQueryStart(ctx, conn, data)
	}
	if name, named := keptCountsStatements[data.SQL]; named {
		ctx = context.WithValue(ctx, keptCountsStatementKey{}, keptCountsStatementStarted{name: name, at: time.Now()})
	}
	if c.holdGateCount.Load() && data.SQL == relatedTermCountsSQL && data.Args[2] == "" {
		select {
		case <-ctx.Done():
		case <-time.After(2 * duplicateGateTimeout):
		}
	}
	return ctx
}

func (c *keptCountsStatementClock) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	if started, named := ctx.Value(keptCountsStatementKey{}).(keptCountsStatementStarted); named {
		run := keptCountsStatementRun{name: started.name, started: started.at, took: time.Since(started.at), failed: data.Err != nil}
		c.mu.Lock()
		c.runs = append(c.runs, run)
		c.mu.Unlock()
	}
	if c.QueryTracer != nil {
		c.QueryTracer.TraceQueryEnd(ctx, conn, data)
	}
}

// TraceRelease hands a release on to the store's own tracer, as relatedStatementClock does.
func (c *keptCountsStatementClock) TraceRelease(pool *pgxpool.Pool, data pgxpool.TraceReleaseData) {
	if releases, ok := c.QueryTracer.(pgxpool.ReleaseTracer); ok {
		releases.TraceRelease(pool, data)
	}
}

// between is every run that started from from on and before to.
func (c *keptCountsStatementClock) between(from, to time.Time) []keptCountsStatementRun {
	c.mu.Lock()
	defer c.mu.Unlock()
	runs := []keptCountsStatementRun{}
	for _, run := range c.runs {
		if !run.started.Before(from) && run.started.Before(to) {
			runs = append(runs, run)
		}
	}
	return runs
}

// keptCountsStatementTable is a table of runs by statement: each statement's runs, how many failed
// (a bound that ended one among them), and the sum, p50, p95 and max of its time.
func keptCountsStatementTable(t *testing.T, runs []keptCountsStatementRun) string {
	t.Helper()
	byName := map[string][]keptCountsStatementRun{}
	for _, run := range runs {
		byName[run.name] = append(byName[run.name], run)
	}
	var table strings.Builder
	columns := tabwriter.NewWriter(&table, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(columns, "statement\truns\tfailed\tsum\tp50\tp95\tmax")
	for _, name := range slices.Sorted(maps.Keys(byName)) {
		runs := byName[name]
		times, failed, sum := make([]time.Duration, 0, len(runs)), 0, time.Duration(0)
		for _, run := range runs {
			times, sum = append(times, run.took), sum+run.took
			if run.failed {
				failed++
			}
		}
		spread := relatedSpreadOf(times)
		_, _ = fmt.Fprintf(columns, "%s\t%d\t%d\t%v\t%v\t%v\t%v\n", name, len(runs), failed, relatedTimingRound(sum),
			relatedTimingRound(spread.p50), relatedTimingRound(spread.p95), relatedTimingRound(spread.slowest))
	}
	if err := columns.Flush(); err != nil {
		t.Fatalf("write the statements' table: %v", err)
	}
	return table.String()
}

// keptCountsStatementOf names a statement as pg_stat_activity shows it: by keptCountsStatements
// where it is a whole text there, or where it is cut (keptCountsTruncated) and begins texts there,
// every name they carry; the search items lock by its text; and any other by its first words.
func keptCountsStatementOf(query string) string {
	if name, named := keptCountsStatements[query]; named {
		return name
	}
	if strings.Contains(query, keptCountsLockText) {
		return "the search items lock"
	}
	if len(query) >= keptCountsTruncated {
		names := map[string]bool{}
		for text, name := range keptCountsStatements {
			if strings.HasPrefix(text, query) {
				names[name] = true
			}
		}
		if len(names) > 0 {
			return strings.Join(slices.Sorted(maps.Keys(names)), " or ")
		}
	}
	words := strings.Join(strings.Fields(query), " ")
	if len(words) > 72 {
		words = words[:72] + "..."
	}
	return "other: " + words
}

// keptCountsSampler samples, every keptCountsSampleEvery, what each backend of the measurement's
// own pools (keptCountsStore's application_name) is doing, from pg_stat_activity: the statement it
// runs (keptCountsStatementOf) and what it waits on, where nothing is work on a CPU; and, every
// keptCountsListedEvery, which projects are on the walk's list (search_word_projects.listed), kept
// as each project's changes. Where keeps is set it also keeps each sample whole, of every backend of
// the server at work, autovacuum's and the checkpointer among them (keptCountsSample). every is
// keptCountsSampleEvery unless the caller sets it before run.
type keptCountsSampler struct {
	pool   *store.Pool
	every  time.Duration
	keeps  bool
	mu     sync.Mutex
	ticks  int
	seen   map[keptCountsActivity]int
	kept   []keptCountsSample
	listed map[string][]keptCountsListed
}

// keptCountsSample is what every backend at work was doing at at, but the sampler's own.
type keptCountsSample struct {
	at    time.Time
	found []keptCountsBeside
}

// keptCountsBeside is what one backend was doing: who it is, one of the measurement's pools by its
// name or a process of the server by its type; the statement it runs; what it waits on; and behind,
// who held the lock it waits for, where it waits for one.
type keptCountsBeside struct{ who, statement, wait, behind string }

func (b keptCountsBeside) String() string {
	text := b.who
	if b.statement != "" {
		text += ", " + b.statement
	}
	text += ", " + b.wait
	if b.behind != "" {
		text += ", behind " + b.behind
	}
	return text
}

// keptCountsActivity is what a sample found one backend doing.
type keptCountsActivity struct{ application, statement, wait string }

// keptCountsListed is a project's place on the walk's list from at on.
type keptCountsListed struct {
	at     time.Time
	listed bool
}

func newKeptCountsSampler(pool *store.Pool) *keptCountsSampler {
	return &keptCountsSampler{pool: pool, every: keptCountsSampleEvery, seen: map[keptCountsActivity]int{}, listed: map[string][]keptCountsListed{}}
}

// run samples until ctx ends, and answers a channel closed once it has stopped.
func (s *keptCountsSampler) run(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		var listedAt time.Time
		for ctx.Err() == nil {
			s.sampleActivity(ctx)
			if now := time.Now(); now.Sub(listedAt) >= keptCountsListedEvery {
				listedAt = now
				s.sampleListed(ctx, now)
			}
			keptCountsSleep(ctx, s.every)
		}
	}()
	return done
}

// sampleActivity reads what each backend at work is doing, a backend between two statements of a
// transaction counted as the server's own code running. A process of the server that waits for work
// (an Activity wait) is at none; the checkpointer between two writes of a checkpoint is.
func (s *keptCountsSampler) sampleActivity(ctx context.Context) {
	asked := time.Now()
	rows, err := s.pool.Query(ctx, `
		select pid, coalesce(backend_type, ''), coalesce(application_name, ''), coalesce(state, ''),
		       coalesce(wait_event_type || ': ' || wait_event, ''), coalesce(query, ''),
		       case when wait_event_type = 'Lock' then pg_blocking_pids(pid) else '{}'::int[] end
		  from pg_stat_activity
		 where pid <> pg_backend_pid()
		   and case when backend_type in ('client backend', 'parallel worker') then state in ('active', 'idle in transaction')
		            else coalesce(wait_event_type, '') <> 'Activity' end`)
	if err != nil {
		return
	}
	defer rows.Close()
	seen := []keptCountsActivity{}
	found, blockers, names := []keptCountsBeside{}, [][]int32{}, map[int32]string{}
	for rows.Next() {
		var pid int32
		var process, application, state, wait, query string
		var blocking []int32
		if rows.Scan(&pid, &process, &application, &state, &wait, &query, &blocking) != nil {
			return
		}
		session := process == "client backend" || process == "parallel worker"
		switch {
		case session && state != "active":
			wait = "idle in transaction: the server's own code runs between statements"
		case wait == "":
			wait = "on a CPU: no wait event"
		}
		who, statement := process, ""
		switch {
		case session:
			who, statement = cmp.Or(strings.TrimPrefix(application, keptCountsApplications), "a session with no name"), keptCountsStatementOf(query)
			if process == "parallel worker" {
				who += "'s parallel worker"
			}
		case process == "autovacuum worker":
			statement = query
		}
		if session && strings.HasPrefix(application, keptCountsApplications) {
			seen = append(seen, keptCountsActivity{application: application, statement: statement, wait: wait})
		}
		names[pid] = who
		found, blockers = append(found, keptCountsBeside{who: who, statement: statement, wait: wait}), append(blockers, blocking)
	}
	if rows.Err() != nil {
		return
	}
	for at, blocking := range blockers {
		behind := map[string]bool{}
		for _, pid := range blocking {
			behind[cmp.Or(names[pid], "a session at rest")] = true
		}
		found[at].behind = strings.Join(slices.Sorted(maps.Keys(behind)), " and ")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ticks++
	for _, activity := range seen {
		s.seen[activity]++
	}
	if s.keeps {
		s.kept = append(s.kept, keptCountsSample{at: asked.Add(time.Since(asked) / 2), found: found})
	}
}

// sampleListed reads which projects are on the walk's list, as of at, and keeps each change.
func (s *keptCountsSampler) sampleListed(ctx context.Context, at time.Time) {
	rows, err := s.pool.Query(ctx, `select project_key, listed from search_word_projects`)
	if err != nil {
		return
	}
	defer rows.Close()
	places := map[string]bool{}
	for rows.Next() {
		var project string
		var listed bool
		if rows.Scan(&project, &listed) != nil {
			return
		}
		places[project] = listed
	}
	if rows.Err() != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for project, listed := range places {
		changes := s.listed[project]
		if len(changes) == 0 || changes[len(changes)-1].listed != listed {
			s.listed[project] = append(changes, keptCountsListed{at: at, listed: listed})
		}
	}
}

// listedAt says where project stood on the walk's list at at, as the last sample before at read
// it: listed, off the list, or not read where no sample came before at.
func (s *keptCountsSampler) listedAt(project string, at time.Time) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	place := "not read"
	for _, change := range s.listed[project] {
		if change.at.After(at) {
			break
		}
		place = "off the list"
		if change.listed {
			place = "listed"
		}
	}
	return place
}

// log prints, for each of the measurement's pools, what its backends were found doing over run:
// each statement and wait, the samples that found a backend in it, their share of the pool's
// samples, and the seconds of one backend's time they stand for at one sample every
// the sampler's period; the pool's first keptCountsSampleRows of them, the most found first.
func (s *keptCountsSampler) log(t *testing.T, run string) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	byPool, totals := map[string][]keptCountsActivity{}, map[string]int{}
	for activity, count := range s.seen {
		byPool[activity.application] = append(byPool[activity.application], activity)
		totals[activity.application] += count
	}
	var table strings.Builder
	columns := tabwriter.NewWriter(&table, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(columns, "pool\tstatement\twaiting on\tsamples\tshare\tseconds")
	for _, pool := range slices.Sorted(maps.Keys(byPool)) {
		activities := byPool[pool]
		slices.SortFunc(activities, func(a, b keptCountsActivity) int {
			return cmp.Or(cmp.Compare(s.seen[b], s.seen[a]), strings.Compare(a.statement, b.statement), strings.Compare(a.wait, b.wait))
		})
		for _, activity := range activities[:min(len(activities), keptCountsSampleRows)] {
			count := s.seen[activity]
			_, _ = fmt.Fprintf(columns, "%s\t%s\t%s\t%d\t%.1f%%\t%.1f\n", pool, activity.statement, activity.wait, count,
				100*float64(count)/float64(totals[pool]), float64(count)*s.every.Seconds())
		}
	}
	if err := columns.Flush(); err != nil {
		t.Fatalf("write the samples' table: %v", err)
	}
	t.Logf("%s: what the measurement's pools' backends were doing, over %d samples of pg_stat_activity, one every %v:\n%s",
		run, s.ticks, s.every, table.String())
}

// keptCountsRows is what the rows of a batch hold: how many there are, the words of them all and
// the words of the one that holds most.
type keptCountsRows struct{ rows, words, most int64 }

// readKeptCountsRows reads what the rows between hold's keys hold after the walk, which a write since
// can have changed; a batch that read no row, as the last one, holds none.
func readKeptCountsRows(t *testing.T, ctx context.Context, pool *store.Pool, hold keptCountsHold) keptCountsRows {
	t.Helper()
	var read keptCountsRows
	if hold.endID == "" {
		return read
	}
	if err := pool.QueryRow(ctx, `
		select count(*), coalesce(sum(length(search)), 0)::bigint, coalesce(max(length(search)), 0)::bigint
		  from search_items
		 where (kind, id) > ($1, $2) and (kind, id) <= ($3, $4)`,
		hold.fromKind, hold.fromID, hold.kind, hold.endID).Scan(&read.rows, &read.words, &read.most); err != nil {
		t.Fatalf("read the rows of a batch of the walk: %v", err)
	}
	return read
}

// logKeptCountsHoldCosts prints what the time of a batch follows, its rows, by which the walk sizes
// it, or their words: over the batches it is given the rows of that hold keptCountsCostRows or more, the hold for each row and
// for each 1,000 words, with its spread and its standard deviation as a share of its mean. The one
// that varies less is the one the hold follows.
func logKeptCountsHoldCosts(t *testing.T, holds []keptCountsHold, reads []keptCountsRows) {
	t.Helper()
	perRow, perWords := []float64{}, []float64{}
	for at, read := range reads {
		if read.rows < keptCountsCostRows || read.words == 0 {
			continue
		}
		ms := 1000 * holds[at].took.Seconds()
		perRow, perWords = append(perRow, ms/float64(read.rows)), append(perWords, 1000*ms/float64(read.words))
	}
	if len(perRow) == 0 {
		t.Errorf("no batch of the walk read %d rows, so what its time follows is not known", keptCountsCostRows)
		return
	}
	spread := func(costs []float64) string {
		slices.Sort(costs)
		count, sum, squares := float64(len(costs)), 0.0, 0.0
		for _, cost := range costs {
			sum += cost
			squares += cost * cost
		}
		mean := sum / count
		at := func(share float64) float64 { return costs[int(share*(count-1))] }
		return fmt.Sprintf("p50 %.2f ms, p95 %.2f ms, max %.2f ms, deviation %.0f%% of the mean", at(0.5), at(0.95), at(1),
			100*math.Sqrt(max(squares/count-mean*mean, 0))/mean)
	}
	t.Logf("what the walk's holds follow, over the %d batches of %d rows or more whose rows were read: for each row %s; for each 1,000 words %s",
		len(perRow), keptCountsCostRows, spread(perRow), spread(perWords))
}

// logKeptCountsSlowHolds prints which batches of the walk held the search items lock for longer than
// keptCountsSlowHold, so that one run can say why. First, what every batch's hold follows
// (logKeptCountsHoldCosts), by the rows of each slow batch, of the batch before it and of at least
// keptCountsReadBatches others spread evenly over the walk. Then how many were slow, and the share of their time each
// statement took, beside the other batches' shares. Then what every backend was doing in the samples
// that fall in a slow batch, each with the share of those samples it is in, beside its share of the
// samples in the other batches: what runs as often beside a fast batch explains no slow one. Then
// each slow batch, the slowest first: its hold, its place in the walk, its rows and their words, the
// batch before it, whose hold set its size (store.NextTimedBatch), its statements, and what its own
// samples found.
func logKeptCountsSlowHolds(t *testing.T, ctx context.Context, pool *store.Pool, holds []keptCountsHold, samples []keptCountsSample, walkFrom time.Time) {
	t.Helper()
	if !slices.ContainsFunc(holds, func(hold keptCountsHold) bool { return hold.asked > 0 }) {
		t.Error("no batch of the walk ran the statement that reads its end, so its rows are not known: the walk's statements are not the ones keptCountsWalkStatement names")
	}
	slow := func(hold keptCountsHold) bool { return hold.took > keptCountsSlowHold }
	reads := make([]keptCountsRows, len(holds))
	every := max(len(holds)/keptCountsReadBatches, 1)
	var progress keptCountsProgress
	for at, hold := range holds {
		progress.note(t, "the report has passed %d of the walk's %d batches", at, len(holds))
		if at%every == 0 || slow(hold) || (at+1 < len(holds) && slow(holds[at+1])) {
			reads[at] = readKeptCountsRows(t, ctx, pool, hold)
		}
	}
	logKeptCountsHoldCosts(t, holds, reads)
	slowest, spent, took := []int{}, map[bool]map[string]time.Duration{true: {}, false: {}}, map[bool]time.Duration{}
	beside, ticks := map[bool]map[keptCountsBeside]int{true: {}, false: {}}, map[bool]int{}
	own := make([][]keptCountsSample, len(holds))
	for at, hold := range holds {
		of := slow(hold)
		if of {
			slowest = append(slowest, at)
		}
		took[of] += hold.took
		for statement, part := range hold.spent() {
			spent[of][statement] += part
		}
		for _, sample := range samples {
			if sample.at.Before(hold.at) || sample.at.After(hold.at.Add(hold.took)) {
				continue
			}
			own[at] = append(own[at], sample)
			ticks[of]++
			in := map[keptCountsBeside]bool{}
			for _, found := range sample.found {
				in[found] = true
			}
			for found := range in {
				beside[of][found]++
			}
		}
	}
	shares := func(spent map[string]time.Duration, took time.Duration) string {
		if took == 0 {
			return "nothing"
		}
		names := slices.SortedFunc(maps.Keys(spent), func(a, b string) int { return cmp.Or(cmp.Compare(spent[b], spent[a]), strings.Compare(a, b)) })
		for at, name := range names {
			names[at] = fmt.Sprintf("%s %.0f%%", name, 100*spent[name].Seconds()/took.Seconds())
		}
		return strings.Join(names, ", ")
	}
	t.Logf("%d of the walk's %d batches held the lock for longer than %v; their time went to %s; the other batches' to %s",
		len(slowest), len(holds), keptCountsSlowHold, shares(spent[true], took[true]), shares(spent[false], took[false]))
	if len(slowest) == 0 {
		return
	}

	share := func(found keptCountsBeside, of bool) float64 {
		return 100 * float64(beside[of][found]) / float64(max(ticks[of], 1))
	}
	var table strings.Builder
	columns := tabwriter.NewWriter(&table, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(columns, "in the slow batches' samples\tin the other batches'\twhat a backend was doing")
	all := slices.SortedFunc(maps.Keys(beside[true]), func(a, b keptCountsBeside) int {
		return cmp.Or(cmp.Compare(beside[true][b], beside[true][a]), strings.Compare(a.String(), b.String()))
	})
	for _, found := range all[:min(len(all), 2*keptCountsSampleRows)] {
		_, _ = fmt.Fprintf(columns, "%.0f%%\t%.0f%%\t%s\n", share(found, true), share(found, false), found)
	}
	if err := columns.Flush(); err != nil {
		t.Fatalf("write the table of what ran beside the walk: %v", err)
	}
	t.Logf("what ran beside the walk's slow batches, over %d samples in them and %d in the others:\n%s", ticks[true], ticks[false], table.String())

	slices.SortFunc(slowest, func(a, b int) int { return cmp.Compare(holds[b].took, holds[a].took) })
	batch := func(at int) string {
		read := reads[at]
		return fmt.Sprintf("%v for %d %s rows of %d asked, %d words, %d in one row", relatedTimingRound(holds[at].took), read.rows, cmp.Or(holds[at].kind, "no"),
			holds[at].asked, read.words, read.most)
	}
	for _, at := range slowest {
		hold, before := holds[at], "it was the first"
		if at > 0 {
			before = "the batch before held it " + batch(at-1)
		}
		statements := []string{}
		for _, statement := range hold.statements {
			statements = append(statements, fmt.Sprintf("%s %v", statement.name, relatedTimingRound(statement.took)))
		}
		counts := map[keptCountsBeside]int{}
		for _, sample := range own[at] {
			for _, found := range sample.found {
				counts[found]++
			}
		}
		lines := []string{}
		for _, found := range slices.SortedFunc(maps.Keys(counts), func(a, b keptCountsBeside) int {
			return cmp.Or(cmp.Compare(counts[b], counts[a]), strings.Compare(a.String(), b.String()))
		}) {
			lines = append(lines, fmt.Sprintf("%dx %s", counts[found], found))
		}
		t.Logf("slow batch %d of %d, at %v of the walk, held the lock %s; %s; statements: %s, %s %v; in its %d samples: %s",
			at+1, len(holds), hold.at.Sub(walkFrom).Round(time.Millisecond), batch(at), before, strings.Join(statements, ", "),
			keptCountsBetween, relatedTimingRound(hold.spent()[keptCountsBetween]), len(own[at]), cmp.Or(strings.Join(lines, "; "), "nothing at work"))
	}
}

// keptCountsPartition is the name of a partition of an NVMe disk or of a SCSI one, with its disk's.
var keptCountsPartition = regexp.MustCompile(`^(?:(nvme[0-9]+n[0-9]+)p[0-9]+|((?:s|v|xv)d[a-z]+)[0-9]+)$`)

// keptCountsLocalSSD is the model of a Google Cloud local SSD on NVMe.
var keptCountsLocalSSD = regexp.MustCompile(`^nvme_card[0-9]*$`)

// keptCountsDiskKind names what kind of disk a model is, by the names Google Cloud's own rules go by
// (guest-configs, 65-gce-disk-naming.rules), since a commit's flush takes as long as its disk needs.
func keptCountsDiskKind(model string) string {
	switch {
	case model == "nvme_card-pd" || model == "PersistentDisk":
		return "a network disk, as production's"
	case model == "EphemeralDisk" || keptCountsLocalSSD.MatchString(model):
		return "a LOCAL SSD, which flushes faster than production's network disk"
	}
	return "a disk of unknown kind"
}

// logKeptCountsMachine prints, once, the machine the database server runs on and the disk its data
// directory lies on, as the server itself reads them (pg_read_file, so the role must be a
// superuser), the settings a commit and the background work go by, and the spread of
// keptCountsSyncs commits of one small WAL record each, sent one after the other by one session
// before the load starts: how long the disk takes to make a commit durable.
func logKeptCountsMachine(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	read := func(path string) string {
		var text *string
		if err := pool.QueryRow(ctx, `select pg_read_file($1::text, true)`, path).Scan(&text); err != nil {
			return "unread: " + err.Error()
		}
		if text == nil {
			return "no such file"
		}
		return strings.TrimSpace(*text)
	}
	cpuinfo, model := read("/proc/cpuinfo"), "unnamed"
	for line := range strings.Lines(cpuinfo) {
		if name, value, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(name) == "model name" {
			model = strings.TrimSpace(value)
			break
		}
	}
	memory, _, _ := strings.Cut(read("/proc/meminfo"), "\n")
	var directory, settings string
	if err := pool.QueryRow(ctx, `
		select current_setting('data_directory'),
		       string_agg(name || '=' || current_setting(name), ', ' order by name)
		  from pg_settings
		 where name in ('fsync', 'wal_sync_method', 'synchronous_commit', 'full_page_writes', 'shared_buffers', 'max_wal_size', 'checkpoint_timeout',
		                'checkpoint_completion_target', 'autovacuum_naptime', 'autovacuum_vacuum_cost_delay', 'io_method')`).Scan(&directory, &settings); err != nil {
		t.Fatalf("read the server's settings: %v", err)
	}
	mount, source, disk := "", "", "its mount is not in /proc/self/mountinfo"
	for line := range strings.Lines(read("/proc/self/mountinfo")) {
		fields := strings.Fields(line)
		dash := slices.Index(fields, "-")
		if len(fields) < 5 || dash < 0 || dash+2 >= len(fields) {
			continue
		}
		if at := fields[4]; len(at) >= len(mount) && (directory == at || strings.HasPrefix(directory, strings.TrimSuffix(at, "/")+"/")) {
			mount, source, disk = at, fields[dash+2], fields[dash+1]+" on "+fields[dash+2]
		}
	}
	if name, ok := strings.CutPrefix(source, "/dev/"); ok {
		// A partition has no queue or model of its own: its disk does.
		about := "/sys/block/" + keptCountsPartition.ReplaceAllString(name, "$1$2")
		model := read(about + "/device/model")
		disk += fmt.Sprintf(", %s (model %s, rotational %s, scheduler %s)", keptCountsDiskKind(model), model, read(about+"/queue/rotational"), read(about+"/queue/scheduler"))
	}
	t.Logf("the measurement's server: %d CPUs of %s, its share %s, its memory limit %s bytes, the machine's %s; %s holds the data: %s; %s",
		strings.Count(cpuinfo, "processor\t"), model, read("/sys/fs/cgroup/cpu.max"), read("/sys/fs/cgroup/memory.max"), strings.Join(strings.Fields(memory), " "),
		mount, disk, settings)

	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("open a session for the commits: %v", err)
	}
	defer conn.Release()
	commits := make([]time.Duration, keptCountsSyncs)
	for at := range commits {
		began := time.Now()
		if _, err := conn.Exec(ctx, `select pg_logical_emit_message(true, 'dispatch-bench', 'a commit')`); err != nil {
			t.Fatalf("commit a small WAL record: %v", err)
		}
		commits[at] = time.Since(began)
	}
	slices.Sort(commits)
	at := func(share float64) time.Duration {
		return commits[int(share*float64(len(commits)-1))].Round(time.Microsecond)
	}
	t.Logf("the measurement's server: a commit of one small WAL record, one after the other, over %d: p50 %v, p95 %v, max %v", len(commits), at(0.5), at(0.95), at(1))
}

// keptCountsCheck is a related-item check as related_checks recorded it.
type keptCountsCheck struct {
	outcome, search, reason string
	keywordMS, meaningMS    *int64
	totalMS                 int64
}

// readKeptCountsChecks reads the related-item check related_checks recorded for each issue of keys.
func readKeptCountsChecks(t *testing.T, ctx context.Context, pool *store.Pool, keys []string) map[string]keptCountsCheck {
	t.Helper()
	rows, err := pool.Query(ctx, `
		select source_issue_key, outcome, coalesce(search, ''), coalesce(reason, ''), keyword_ms, meaning_ms, total_ms
		  from related_checks where source_kind = 'issue' and source_issue_key = any($1)`, keys)
	if err != nil {
		t.Fatalf("read the creates' related-item checks: %v", err)
	}
	defer rows.Close()
	checks := map[string]keptCountsCheck{}
	for rows.Next() {
		var key string
		var check keptCountsCheck
		if err := rows.Scan(&key, &check.outcome, &check.search, &check.reason, &check.keywordMS, &check.meaningMS, &check.totalMS); err != nil {
			t.Fatalf("read the creates' related-item checks: %v", err)
		}
		checks[key] = check
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the creates' related-item checks: %v", err)
	}
	return checks
}

// keptCountsCreateTimes are the times of a create logKeptCountsCreates spreads: its access-log
// line's elapsed_ms and its create steps' (accesslog.NoteCreateSteps), its check's keyword_ms and
// total_ms as related_checks recorded them, and the gate's step summed with the check's and with
// the check's keyword half.
var keptCountsCreateTimes = []string{"elapsed_ms", "near_copy_ms", "related_check_ms", "related_embed_ms", "check keyword_ms", "check total_ms",
	keptCountsGateAndCheck, keptCountsGateAndKeywordHalf}

// The two sums of keptCountsCreateTimes, as the tables print them.
const (
	keptCountsGateAndCheck       = "near_copy_ms + related_check_ms"
	keptCountsGateAndKeywordHalf = "near_copy_ms + check keyword_ms"
)

// keptCountsCreate is one create of the load with what the server and the samples hold of it.
type keptCountsCreate struct {
	write                      keptCountsWrite
	line                       map[string]string
	check                      keptCountsCheck
	checked, duringWalk        bool
	sentListed, answeredListed string
}

// field is the access-log line's field name, "-" where the line holds none.
func (c keptCountsCreate) field(name string) string { return cmp.Or(c.line[name], "-") }

// took is one of keptCountsCreateTimes, false where the create holds none.
func (c keptCountsCreate) took(name string) (time.Duration, bool) {
	switch name {
	case "check keyword_ms":
		if !c.checked || c.check.keywordMS == nil {
			return 0, false
		}
		return time.Duration(*c.check.keywordMS) * time.Millisecond, true
	case "check total_ms":
		return time.Duration(c.check.totalMS) * time.Millisecond, c.checked
	case keptCountsGateAndCheck:
		return c.sum("near_copy_ms", "related_check_ms")
	case keptCountsGateAndKeywordHalf:
		return c.sum("near_copy_ms", "check keyword_ms")
	}
	value, err := strconv.ParseInt(c.line[name], 10, 64)
	return time.Duration(value) * time.Millisecond, err == nil
}

// sum is two of keptCountsCreateTimes summed, false where the create holds either one not.
func (c keptCountsCreate) sum(first, second string) (time.Duration, bool) {
	one, heldOne := c.took(first)
	other, heldOther := c.took(second)
	return one + other, heldOne && heldOther
}

// logKeptCountsCreates prints each create of writes as the server's access-log line wrote it
// (keptCountsAccessLog) and as related_checks recorded its check, with where its project stood on
// the walk's list when it was sent and when it answered (keptCountsSampler) and whether it was sent
// while the walk ran, from walkFrom to walkTo, zero for a run with no walk. Then, for every create,
// for those whose project was and was not listed when sent, and for those of each project, the
// p50, p95, p99 and max of each of keptCountsCreateTimes and the count of each step's answers.
func logKeptCountsCreates(
	t *testing.T, ctx context.Context, pool *store.Pool, writes []keptCountsWrite, lines *keptCountsCreateLines,
	sampler *keptCountsSampler, walkFrom, walkTo time.Time,
) {
	t.Helper()
	creates, keys := []keptCountsCreate{}, []string{}
	for _, write := range writes {
		if write.kind != "issue" {
			continue
		}
		creates = append(creates, keptCountsCreate{
			write: write, line: lines.of(write.agent),
			sentListed: sampler.listedAt(write.project, write.started), answeredListed: sampler.listedAt(write.project, write.answered),
			duringWalk: !walkFrom.IsZero() && !write.started.Before(walkFrom) && !write.started.After(walkTo),
		})
		if write.id != "" {
			keys = append(keys, write.id)
		}
	}
	checks := readKeptCountsChecks(t, ctx, pool, keys)
	unlogged := 0
	for index := range creates {
		creates[index].check, creates[index].checked = checks[creates[index].write.id]
		if creates[index].line == nil {
			unlogged++
		}
	}
	slices.SortFunc(creates, func(a, b keptCountsCreate) int { return a.write.started.Compare(b.write.started) })

	var table strings.Builder
	columns := tabwriter.NewWriter(&table, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(columns, "issue\tproject\tsent\tduring the walk\twhen sent\twhen answered\tstatus\telapsed_ms\t"+
		"near_copy_step\tnear_copy_ms\trelated_check_step\trelated_check_ms\trelated_embed_ms\tcheck\tcheck keyword_ms\tcheck total_ms")
	for _, create := range creates {
		check, keywordMS, totalMS := "-", "-", "-"
		if create.checked {
			check = strings.Join([]string{create.check.outcome, cmp.Or(create.check.search, "-"), cmp.Or(create.check.reason, "-")}, " ")
			if create.check.keywordMS != nil {
				keywordMS = strconv.FormatInt(*create.check.keywordMS, 10)
			}
			totalMS = strconv.FormatInt(create.check.totalMS, 10)
		}
		_, _ = fmt.Fprintf(columns, "%s\t%s\t%s\t%t\t%s\t%s\t%d\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			cmp.Or(create.write.id, create.write.agent), create.write.project, create.write.started.UTC().Format("15:04:05.000"),
			create.duringWalk, create.sentListed, create.answeredListed, create.write.status, create.field("elapsed_ms"),
			create.field("near_copy_step"), create.field("near_copy_ms"), create.field("related_check_step"),
			create.field("related_check_ms"), create.field("related_embed_ms"), check, keywordMS, totalMS)
	}
	if err := columns.Flush(); err != nil {
		t.Fatalf("write the creates' table: %v", err)
	}
	t.Logf("the load's %d creates, as the server's access-log lines and related_checks hold them, with where each one's project stood on the walk's list (%d have no access-log line):\n%s",
		len(creates), unlogged, table.String())

	type createGroup struct {
		name  string
		holds func(keptCountsCreate) bool
	}
	groups := []createGroup{
		{"every create", func(keptCountsCreate) bool { return true }},
		{"its project on the walk's list when sent", func(c keptCountsCreate) bool { return c.sentListed == "listed" }},
		{"its project off the walk's list when sent", func(c keptCountsCreate) bool { return c.sentListed == "off the list" }},
	}
	projects := map[string]bool{}
	for _, create := range creates {
		projects[create.write.project] = true
	}
	for _, project := range slices.Sorted(maps.Keys(projects)) {
		groups = append(groups, createGroup{"in " + project, func(c keptCountsCreate) bool { return c.write.project == project }})
	}
	var spreads strings.Builder
	spreadColumns := tabwriter.NewWriter(&spreads, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(spreadColumns, "creates\ttime\treadings\tp50\tp95\tp99\tmax")
	answers := []string{}
	for _, group := range groups {
		members := slices.DeleteFunc(slices.Clone(creates), func(c keptCountsCreate) bool { return !group.holds(c) })
		if len(members) == 0 {
			continue
		}
		for _, name := range keptCountsCreateTimes {
			times := []time.Duration{}
			for _, create := range members {
				if took, held := create.took(name); held {
					times = append(times, took)
				}
			}
			if len(times) == 0 {
				_, _ = fmt.Fprintf(spreadColumns, "%s\t%s\t0\t-\t-\t-\t-\n", group.name, name)
				continue
			}
			spread := relatedSpreadOf(times)
			_, _ = fmt.Fprintf(spreadColumns, "%s\t%s\t%d\t%v\t%v\t%v\t%v\n", group.name, name, len(times), spread.p50, spread.p95, spread.p99, spread.slowest)
		}
		nearCopy, related, check := []string{}, []string{}, []string{}
		for _, create := range members {
			nearCopy, related = append(nearCopy, create.field("near_copy_step")), append(related, create.field("related_check_step"))
			if create.checked {
				check = append(check, create.check.outcome+" "+cmp.Or(create.check.reason, create.check.search))
			} else {
				check = append(check, "no record")
			}
		}
		answers = append(answers, fmt.Sprintf("%s, %d creates: near_copy_step %s; related_check_step %s; check %s",
			group.name, len(members), keptCountsTally(nearCopy), keptCountsTally(related), keptCountsTally(check)))
	}
	if err := spreadColumns.Flush(); err != nil {
		t.Fatalf("write the creates' spreads: %v", err)
	}
	t.Logf("the load's creates, the spread of each time:\n%s\neach step's answers:\n  %s", spreads.String(), strings.Join(answers, "\n  "))
}

// keptCountsTally is how many times each of values occurs, the most frequent first.
func keptCountsTally(values []string) string {
	counts := map[string]int{}
	for _, value := range values {
		counts[value]++
	}
	names := slices.SortedFunc(maps.Keys(counts), func(a, b string) int { return cmp.Or(cmp.Compare(counts[b], counts[a]), strings.Compare(a, b)) })
	parts := make([]string, 0, len(names))
	for _, name := range names {
		parts = append(parts, fmt.Sprintf("%s %d", name, counts[name]))
	}
	return strings.Join(parts, ", ")
}

// logKeptCountsChecks prints what the server's pool ran for the gates and the checks of the writes
// from from to to: each statement keptCountsStatements names (keptCountsStatementTable). Then the
// related-item checks related_checks recorded from from to to, by source, against the runs of the
// check's keyword_matches, keyword and meaning statements: the keyword_matches statement
// (relatedKeywordMatchesQuery) reads search_items for both of the others, so its runs over the
// checks are the reads of keyword_matches a check makes.
func logKeptCountsChecks(t *testing.T, ctx context.Context, pool *store.Pool, clock *keptCountsStatementClock, from, to time.Time) {
	t.Helper()
	runs := clock.between(from, to)
	t.Logf("what the server's pool ran for the gates and checks of the writes from %s on:\n%s", from.UTC().Format(time.RFC3339),
		keptCountsStatementTable(t, runs))
	sent := map[string]int{}
	for _, run := range runs {
		sent[run.name]++
	}

	rows, err := pool.Query(ctx, `
		select source_kind, count(*), count(*) filter (where search = 'meaning_and_keywords')
		  from related_checks where created_at >= $1 and created_at <= $2
		 group by source_kind order by source_kind`, from, to)
	if err != nil {
		t.Fatalf("count the related-item checks recorded: %v", err)
	}
	defer rows.Close()
	sources := []string{}
	var checks int64
	for rows.Next() {
		var source string
		var count, meaning int64
		if err := rows.Scan(&source, &count, &meaning); err != nil {
			t.Fatalf("count the related-item checks recorded: %v", err)
		}
		checks += count
		sources = append(sources, fmt.Sprintf("%s %d, %d of them by meaning and keywords", source, count, meaning))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("count the related-item checks recorded: %v", err)
	}
	matches, keyword, meaning := sent[relatedStepMatches], sent[relatedStepKeyword], sent[relatedStepMeaning]
	t.Logf("related_checks recorded %d checks from %s to %s (%s); the server sent the check's keyword_matches statement %d times, its keyword statement %d times "+
		"and its meaning statement %d times: %.2f reads of keyword_matches a check",
		checks, from.UTC().Format(time.RFC3339), to.UTC().Format(time.RFC3339), strings.Join(sources, "; "), matches, keyword, meaning,
		float64(matches)/float64(max(checks, 1)))
}
