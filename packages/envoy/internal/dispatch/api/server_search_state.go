package api

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

// serverSearchState holds search, related-item and reference-read state shared by the server's
// handlers.
type serverSearchState struct {
	// searchLogKey is the key a search's request line hashes its request under
	// (searchRequestKey): 32 bytes from crypto/rand that register makes once, kept here and never
	// logged or written, so no setting names it and no deploy can pin it, and a reader of the log
	// cannot rebuild the hash of a guessed query. A server register did not build has none and
	// hashes under the empty key, which only a test's server does.
	searchLogKey []byte
	// searchPipeline is the version of the search pipeline this process runs
	// (searchPipelineVersion over searchPipelineInputsOf its Deps), which each search's record
	// names: register computes it once, since every input is fixed for the process's life. A
	// server register did not build has none, and its records name "", which only a test's server
	// does.
	searchPipeline string
	// searchRecordFailures counts the search records that could not be stored
	// (storeSearchRecord); nil, which counts nothing, where Deps.Metrics is nil.
	searchRecordFailures *metrics.Counter
	// searchDegraded counts the answers runSearch marked degraded, by reason and cause
	// (storeSearchRecord); nil, which counts nothing, where Deps.Metrics is nil.
	searchDegraded *metrics.Counter
	// beforeSearchAskStates runs on a route search's request once runSearch has answered, just
	// before the route reads its hits' ask states (attachAskStates, searchAnswer), and its error
	// stands in for that read failing; nil, which every server the deployment builds leaves it,
	// runs nothing. Only a test sets it: it is how a case fails a search after runSearch answered,
	// to read that the search's record names that failure and the handler's whole time.
	beforeSearchAskStates func(ctx context.Context) error
	// searchScanned is handed each answer runMeaningSearch scans, as scanSearchRows gives it,
	// before anything stamps or decorates its results, and copies what it keeps, since the route
	// goes on to write those results in place; nil, which every server the deployment builds
	// leaves it, hands it to nothing. Only a test sets it: it is how a case reads the rows the
	// route's own meaning statement answered, which the routed answer no longer shows once it is
	// stamped, decorated and has fields left out.
	searchScanned func(displaymodel.SearchResponse)
	// forceMeaningVectorWalk is a tests' seam, false on every server the deployment builds. It makes
	// every arm walk each slice whose graph the database records warm, whatever the slice's size
	// (meaningGraphKindOf), so a small fixture's walk runs through its graph under production's walk
	// settings (hnsw.ef_search, hnsw.iterative_scan, hnsw.max_scan_tuples, searchMeaningScan, and
	// the walk's own batch, meaningQueue.runItem).
	forceMeaningVectorWalk bool
	// meaningArmsInline, meaningArmsExport, beforeMeaningArmsOpen and meaningArmsAcquire are tests'
	// seams in a search's meaning queue (search_meaning_vectors_parallel.go), zero on every server
	// the deployment builds. meaningArmsInline opens no helper, so conn 0 serves the queue alone, as
	// a search whose helpers have no connection does: a test's reference. meaningArmsExport, where
	// not "", replaces the snapshot's export (meaningArmsExportSQL), so a test makes it fail.
	// beforeMeaningArmsOpen is handed the statement that opens a helper's transaction at the present
	// once the helper holds its connection, and answers the one to send, so a test commits a write
	// between the export and the import, or holds a helper. meaningArmsAcquire, where not 0, replaces
	// meaningArmsAcquireWait: a test that must see the helpers serve waits long enough for their
	// connections that the machine's load cannot keep them out.
	meaningArmsInline     bool
	meaningArmsExport     string
	beforeMeaningArmsOpen func(open string) string
	meaningArmsAcquire    time.Duration
	// meaningQueueHelpers, where not 0, is how many helpers a search's meaning queue opens in place
	// of meaningQueueHelpers or meaningQueueOneProjectHelpers, none where it is negative.
	// meaningColdBudget, where not 0, replaces meaningColdBudget, and a negative one caps no cold
	// walk, so a cold walk's share alone stops it. meaningGraphTuning, where not nil, answers each
	// graph kind's bounds and depths as a test sets them (meaningGraphKindOf), and
	// meaningWalkSettings are queued in every walk's batch right before its walk and set back to
	// their restore values right after it, so a test's lowered settings reach the walk alone.
	// meaningFirstHelperOffShared holds the first helper off the shared queue, so another connection
	// takes each item and only an item sent to the first helper runs there. meaningConn0OffShared
	// holds conn 0 off the shared queue while a helper holds a connection, so each item runs on a
	// helper unless one is sent to conn 0. afterMeaningQueueLocks
	// runs on the first helper once its lock batch has answered, so a test holds the search there.
	// beforeMeaningItem runs on each connection once it has taken an item, before the item's cold
	// bound is read and its batch sent, and answers statements to queue in that batch before the
	// item's statement, inside its savepoint; it may block to hold that connection.
	// meaningQueueLockLeaves names relations the first helper's lock batch leaves out.
	// meaningItemRewrite, where not nil, rewrites each item's statement before its batch sends it,
	// so a control plants its fault in the statements the queue runs. meaningTimeoutsToConn0 sends
	// an item whose lock wait ran out on any helper to conn 0 and ends every helper;
	// meaningColdUnderTimeLeft runs a cold walk under the time left in place of its share and the
	// budget; meaningMissingLeftOut leaves out every slice whose graph is missing, as the document and
	// comment arms do: each is the control of a test of the rule it breaks.
	meaningQueueHelpers         int
	meaningColdBudget           time.Duration
	meaningGraphTuning          func(store.MeaningGraphKind) store.MeaningGraphKind
	meaningWalkSettings         []meaningSetting
	meaningFirstHelperOffShared bool
	meaningConn0OffShared       bool
	afterMeaningQueueLocks      func(ctx context.Context)
	beforeMeaningItem           func(ctx context.Context, item meaningItemSeen) []string
	meaningQueueLockLeaves      []string
	meaningItemRewrite          func(sql string) string
	meaningTimeoutsToConn0      bool
	meaningColdUnderTimeLeft    bool
	meaningMissingLeftOut       bool
	// meaningSlots bounds the meaning work this process runs at once; the first call of
	// meaningSearchSlots makes it.
	meaningSlots     meaningSlots
	meaningSlotsOnce sync.Once
	adviceQueryHook  func(context.Context, pgx.Tx, string) error
	// suggestionTimeout overrides the allowance the related-item check runs under; zero, which
	// every server the deployment builds leaves it, means relatedCheckAllowance. Only tests set it
	// (newFailingAdviceHandler, and the check's bound tests), so a case's outcome is its own choice
	// rather than its machine's speed.
	suggestionTimeout time.Duration
	// beforeCrossProjectRead runs in relatedOtherProjects once the leg holds its slot, before it
	// reads, and its error stands in for the read failing. Only a test sets it: it is how a case
	// holds that one leg of the related-item check past its grace, holding its slot as a read
	// still running does, or makes it fail, while every other leg runs as it runs in production.
	beforeCrossProjectRead func(ctx context.Context) error
	// meaningStatementSettings are set in a related-item check's meaning statement's transaction just
	// before that statement runs (applyMeaningStatementSettings); nil, which every server the
	// deployment builds leaves it, sets nothing. Only a test sets it: it is how a case runs the
	// check's arms under walk settings lowered so far that a walk of a small fixture is approximate.
	// A search's meaning queue takes meaningWalkSettings in its walks' batches instead.
	meaningStatementSettings []string
	// betweenPersonPageReads runs on a person page's read once it has decided the page is shown
	// and before it lists the rows (readPersonNodes, which GET /api/v1/people/{login}/nodes and
	// GET /api/v2/nodes both run), inside the transaction both reads share; nil, which every
	// server the deployment builds leaves it, runs nothing. Only a test sets it: it is how a case
	// commits a write between the decision and the list, to read that the list answers the
	// snapshot the decision read.
	betweenPersonPageReads func()
	// crossProjectWait overrides how long the related-item check waits for its cross-project leg
	// once its meaning stage has answered (awaitCrossProject); zero, which every server the
	// deployment builds leaves it, means crossProjectGrace. Only a test sets it, so a grace that
	// reaches past the meaning deadline is the test's choice rather than a race between the
	// meaning query and 300 ms of wall clock (INFRA-3904).
	crossProjectWait time.Duration
	// meaningBound overrides the meaning allowance of the related-item check
	// (relatedMeaningAllowance), which the check's own allowance still caps; zero, which every
	// server the deployment builds leaves it, means relatedMeaningAllowance. Only a test sets it,
	// so a meaning deadline no load reaches is the test's choice, and what ends a wait before it
	// can be told from that deadline without a clock (INFRA-3904).
	meaningBound time.Duration
	// writeSearchBudget overrides how long a write's two search steps may take together before
	// its related-item check stops waiting on its meaning half (relatedWriteSearchBudget); zero,
	// which every server the deployment builds leaves it, means relatedWriteSearchBudget. Only a
	// test sets it, so a case about something else of a write's meaning half (the slots it shares)
	// is not decided by its machine's speed against 200 ms.
	writeSearchBudget time.Duration
	// meaningVectorExactWindows overrides the most copies of a kind in one project that the arms
	// read exactly rather than walk (meaningVectorExactBound, and every graph kind's ExactBound in a
	// search's meaning queue, meaningGraphKindOf); zero, which every server the deployment builds
	// leaves it, keeps each kind's own, and a negative bound reads none exactly, so a small fixture's
	// project is a large one. Only a test sets it, so a fixture of tens of windows has partitions a
	// search walks.
	meaningVectorExactWindows int64
	// keepLosingKeywordRead leaves running the keyword read a hedged search started and its meaning
	// answer then beat (runHedgedMeaningSearch), which every server the deployment builds cancels.
	// Only a test sets it: it is the control of the test that reads the cancelled read's backend
	// in pg_stat_activity
	// (TestAHedgedSearchWhoseMeaningAnswersAfterTheHedgeAnswersInFullAndCancelsItsKeywordRead).
	keepLosingKeywordRead bool
	// duplicateBound overrides the bound the near-copy gate's read runs under; zero, which every
	// server the deployment builds leaves it, means duplicateGateTimeout. Only a test sets it: a
	// case that reads the gate's verdict gives it a bound of its own (testServerOptions'
	// duplicateBound), and a forced create whose check does not answer a short one, so a case's
	// outcome is its own choice rather than its machine's speed.
	duplicateBound time.Duration
	// beforeDuplicateRead runs at the head of the near-copy gate's read, inside its bound, and its
	// error stands in for the read failing. Only a test sets it: it is how a case holds the read
	// until the bound ends it, so the bound and nothing else decides that case.
	beforeDuplicateRead func(ctx context.Context) error
	// betweenKeptCountReads runs inside a pick's read of the word counts the database keeps
	// (readRelatedTermCounts), once it has read the queued items' keys and live rows and before
	// the set statement reads the counts and the queue again, and its error stands in for the read
	// failing; nil, which every server the deployment builds leaves it, runs nothing. Only a test
	// sets it: it is how a case commits a worker batch between the reads, to read that the pick
	// reads them all in one snapshot.
	betweenKeptCountReads func(ctx context.Context) error
	// nearCopyRowID overrides how a near_copy_checks row gets its id; nil, which every server the
	// deployment builds leaves it, means a random uuid. Only a test sets it, to put a refused row in
	// place under the id a create will write, as a refusal whose insert landed but whose answer the
	// server never read.
	nearCopyRowID func() string
	// referencesBound overrides the bound an issue's references read runs under
	// (referencesClosureAllowance); zero, which every server the deployment builds leaves it,
	// means referencesClosureBound. Only a test sets it: a test server that sets
	// none runs under testReferencesClosureBound (testServerOptions' referencesBound), so a read a
	// loaded machine slows is not refused, and a test of the bound itself passes
	// referencesClosureBound.
	referencesBound time.Duration
	// searchFallbackBudget overrides the keyword fallback's allowance for a search of the present.
	// Zero, which every server the deployment builds leaves it, keeps searchTimeoutFallbackBudget
	// after a meaning timeout with no hedge (searchFallbackAllowance), or the remaining time until
	// the hedged search's original statement deadline (runHedgedMeaningSearch). A nonzero value
	// sets that hedged deadline relative to the search's start, without changing the meaning bound.
	// Only a test sets it, so a row that needs the fallback to finish need not race the wall clock.
	// A search at a cut keeps its own share of the bound instead (searchBoundsAtACut), which
	// searchCutKeywordBudget overrides.
	searchFallbackBudget time.Duration
	// slotWait overrides how long an interactive search waits in line for a meaning slot
	// (meaningSlotWaitBound); zero, which every server the deployment builds leaves it, means
	// meaningSlotWait. Only a test sets it: a row that must see a search take a slot that comes
	// free, or leave the line when its client leaves, gives it pastTheRun, and a row of a busy
	// search gives it a short wait it holds every slot through (search_busy_test.go), so none is a
	// race against 2 s of wall clock.
	slotWait time.Duration
	// searchBound overrides the bound each regular search statement runs under
	// (statementBound); zero, which every server the deployment builds leaves it, means
	// SearchStatementBound. Only a test sets it (endSearchStatementsAt), so a statement the test
	// holds is ended at a bound of its own rather than at production's fifteen seconds, on that
	// test's server alone and on no server of the tests beside it.
	searchBound time.Duration
	// searchCutKeywordBudget overrides the part of the bound a search at a cut keeps for the
	// keyword statement its meaning timeout falls back to (searchBoundsAtACut); zero, which every
	// server the deployment builds leaves it, means searchKeywordBudgetAtACut. Only a test sets
	// it, beside searchBound (splitSearchStatementsAtACut), so a row that needs the fallback to
	// finish need not race the wall clock.
	searchCutKeywordBudget time.Duration
	// cutStatementBound overrides the whole bound a search at a cut splits between its meaning
	// statement and keyword fallback (searchBoundsAtACut); zero keeps statementBound().
	// Only a test sets it, independently of the regular searchBound.
	cutStatementBound time.Duration
	// readWorkers is an optional test barrier for read stages that can outlive their request.
	// A nil barrier leaves their scheduling and the production path unchanged.
	readWorkers *duty.Work
	// relatedRecordRetrying is how many records being retried in the background (retryRecord:
	// related_checks and near_copy_checks rows, run as detached work) hold or wait on a pool
	// connection right now, at most relatedRecordRetryLimit.
	relatedRecordRetrying atomic.Int32
	// meaningVectorsFill is what this process has read of the fill of meaning_vectors, whose
	// copies the vector arms read once it is done and embeddings before (meaningVectorsFilled): a
	// done read is kept for the process's life, a not-done one for a second.
	meaningVectorsFill fillRecordRead
	// embeddingProjectKeysFill is what this process has read of the fill of embeddings.project_key,
	// which a search at a cut reads before its transaction opens (embeddingProjectKeysFilledAtACut):
	// a done read is kept for the process's life, a not-done one for a second.
	embeddingProjectKeysFill fillRecordRead
}

// meaningSetting is one setting a test lowers in every walk's batch (meaningWalkSettings): its
// name, the value it takes for the walk, and the value it is set back to after it.
type meaningSetting struct{ name, value, restore string }
