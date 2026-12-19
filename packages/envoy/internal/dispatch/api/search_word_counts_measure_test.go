package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"text/tabwriter"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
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
	// under the load rather than beside its first writes.
	keptCountsWarmUp = 30 * time.Second
	// keptCountsQueueEvery and keptCountsRowsEvery are how often the lag's two watchers read the
	// queue and the rows of the items written. The queue's is short because a queue row lives
	// only from its writer's commit to the worker's batch that takes it.
	keptCountsQueueEvery = 20 * time.Millisecond
	keptCountsRowsEvery  = 100 * time.Millisecond
	// keptCountsSettle is how long the walk's measurement waits, once the writes stop, for the
	// worker to write the rows of the writes made during the walk.
	keptCountsSettle = 2 * time.Minute
	// keptCountsBacklogCreates is how many creates the backlog measurement reads at each backlog.
	keptCountsBacklogCreates = 10
	// keptCountsBacklogFirst is the first backlog after the empty queue that the measurement reads
	// at; each later one is twice the one before.
	keptCountsBacklogFirst = 100
	// keptCountsBacklogLongest bounds how long the backlog measurement lets the queue grow; a run
	// that reaches it reports the largest backlog it read and that the pick stayed under its bound
	// there.
	keptCountsBacklogLongest = 2 * time.Hour
	// keptCountsLockText is the search items lock's statement (store's lockSearchItemsQuery), which
	// each batch of the walk takes before it reads anything.
	keptCountsLockText = "pg_advisory_xact_lock(hashtext('dispatch-search-items'), 0)"
)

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
//   - the lag of each write made during the walk, from its writer's commit to the commit of the
//     worker's batch that wrote its item's search_items row, both read as the database's commit
//     timestamps (keptCountsLagTracker), so the server needs track_commit_timestamp on;
//   - each project the walk took off the list that a statement relisted, and the projects still
//     listed after it.
//
// It fails where a write failed, where a project is still listed after the walk, and where no
// project was listed to begin with: a database whose walk has run measures nothing. Its readings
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
	requireKeptCountsCommitTimestamps(t, ctx, database.Pool)
	migrateKeptCountsDatabase(t, ctx, database)
	if listed := logKeptCountsCensus(t, ctx, database.Pool, "after the migration"); listed == 0 {
		t.Fatal("no project is on the search word counts' list, so the walk has nothing to count: restore the dump again, which predates the counts' migration")
	}

	walkClock := &keptCountsLockClock{locked: map[*pgx.Conn]time.Time{}}
	walkStore := keptCountsStore(t, database, walkClock)
	workerStore := keptCountsStore(t, database, nil)
	handler := keptCountsServer(t, keptCountsStore(t, database, nil))
	load := newKeptCountsLoad(t, ctx, runner.Conn(), database.Pool, handler, project)

	workerCtx, stopWorker := context.WithCancel(t.Context())
	workerDone := make(chan struct{})
	go func() {
		defer close(workerDone)
		RunSearchItemsWorker(workerCtx, workerStore)
	}()
	load.makeDocuments(t)
	awaitKeptCountsQueueEmpty(t, ctx, database.Pool)

	lag := &keptCountsLagTracker{pool: database.Pool, queue: map[store.SearchItemKey][]time.Time{},
		rows: map[store.SearchItemKey][]time.Time{}, open: map[store.SearchItemKey]keptCountsOpen{}}
	load.queued = lag.readQueued
	trackCtx, stopTracking := context.WithCancel(t.Context())
	tracking := lag.watch(trackCtx)
	loadCtx, stopLoad := context.WithCancel(t.Context())
	loadStarted := time.Now()
	loadDone := load.run(loadCtx)
	time.Sleep(keptCountsWarmUp)

	walkStarted := time.Now()
	counted, walkErr := walkStore.FillSearchWordCounts(ctx)
	walkEnded := time.Now()
	stopLoad()
	<-loadDone
	loadEnded := time.Now()
	lag.awaitClosed(keptCountsSettle)
	stopTracking()
	<-tracking
	stopWorker()
	<-workerDone
	if walkErr != nil {
		t.Fatalf("the walk failed after %v and %d rows: %v", walkEnded.Sub(walkStarted).Round(time.Millisecond), counted, walkErr)
	}

	t.Logf("the walk counted %d rows holding a word in %v, under writes at %.2f times production's mean rate",
		counted, walkEnded.Sub(walkStarted).Round(time.Millisecond), keptCountsMultiple)
	logKeptCountsSpread(t, "each batch's hold of the search items lock", walkClock.taken())
	writes := load.taken()
	logKeptCountsWrites(t, writes, loadEnded.Sub(loadStarted), load.behind.Load())
	logKeptCountsLag(t, lag, writes, walkStarted, walkEnded)
	if listed := logKeptCountsRelists(t, ctx, database.Pool); listed > 0 {
		t.Errorf("%d projects are still on the search word counts' list after the walk ended", listed)
	}
	requireKeptCountsWritesAnswered(t, writes)
}

// TestRelatedTermsPickBacklogOnTheSeededDatabase measures, on the seeded measurement database
// (benchtime), the backlog of search_items_queue at which the near-copy gate's pick reaches the
// gate's bound (duplicateGateTimeout): with the search items worker stopped, writes at
// keptCountsMultiple run through the server's own routes (keptCountsRoutes), and the queue grows. At the
// empty queue, then at keptCountsBacklogFirst rows and each twice the one before, it reads
// keptCountsBacklogCreates creates of the largest project as TestRelatedTermsPickTimingOnTheSeededDatabase
// reads them (relatedPickCreate.read: each pick, the gate's scoring statement, its key-word read and
// its ancestor read, the check's keyword legs and its work after its choice, each timed), prints each
// backlog's table and, at the end, the curve of the backlog against each step's time. It stops at the
// first backlog whose gate picks reach the bound at their median, or after keptCountsBacklogLongest.
//
// A queue row names only its item's kind and id, so a pick reads every queued item's live row to
// find those of its project: the backlog is the queue's rows and its distinct items, whichever
// project they are of. The measurement drains the queue before the writes start, and fails where the
// measured project is still on the search word counts' list, whose picks count search_items live. Its
// readings are wall time, so it runs only where DISPATCH_BENCH_TIMING is set as well as
// DISPATCH_BENCH_DATABASE_URL, and CI sets neither.
func TestRelatedTermsPickBacklogOnTheSeededDatabase(t *testing.T) {
	// Not parallel: it reads the backlog at which a pick's wall time reaches 2 s, which another test's work beside it would move.
	benchtime.Timing(t, os.Getenv(benchtime.TimingEnv))
	databaseURL := os.Getenv(benchtime.DatabaseURLEnv)
	runner := benchtime.Open(t, databaseURL)
	project := runner.Subjects().Project
	clock := newRelatedStatementClock()
	database := relatedPickTimingStore(t, databaseURL, clock)
	ctx := context.Background()
	drainForRelatedPickTiming(t, ctx, database)
	requireRelatedPickProjectFilled(t, ctx, database, project)
	creates := relatedPickTimingCreates(t, ctx, runner.Conn(), database.Pool, project)
	srv := directServer(Deps{Store: database, SearchItemsWorkerRuns: true})
	handler := keptCountsServer(t, keptCountsStore(t, benchtime.OpenStore(t, databaseURL), nil))
	load := newKeptCountsLoad(t, ctx, runner.Conn(), database.Pool, handler, project)
	load.makeDocuments(t)
	drainForRelatedPickTiming(t, ctx, database)

	loadCtx, stopLoad := context.WithCancel(t.Context())
	loadStarted := time.Now()
	loadDone := load.run(loadCtx)
	defer func() {
		stopLoad()
		<-loadDone
	}()
	var curve []keptCountsBacklogPoint
	reached := false
	next, created := 0, 0
	for {
		if !awaitKeptCountsBacklog(t, ctx, database.Pool, next, loadStarted.Add(keptCountsBacklogLongest)) {
			break
		}
		point := keptCountsBacklogPoint{before: readKeptCountsBacklog(t, ctx, database.Pool)}
		for range keptCountsBacklogCreates {
			point.readings = append(point.readings, creates[created%len(creates)].read(t, ctx, srv, clock, project, created%len(creates)))
			created++
		}
		point.after = readKeptCountsBacklog(t, ctx, database.Pool)
		logRelatedPickTimings(t, fmt.Sprintf("a backlog of %d to %d queue rows (%d to %d items)",
			point.before.rows, point.after.rows, point.before.items, point.after.items), point.readings)
		curve = append(curve, point)
		if point.gatePickMedian() >= duplicateGateTimeout {
			reached = true
			break
		}
		next = max(next*2, keptCountsBacklogFirst)
	}
	stopLoad()
	<-loadDone
	logKeptCountsCurve(t, curve)
	switch {
	case len(curve) == 0:
		t.Fatal("no backlog was read")
	case reached:
		last := curve[len(curve)-1]
		t.Logf("the gate's pick reached its %v bound at its median at a backlog of %d to %d queue rows (%d to %d items)",
			duplicateGateTimeout, last.before.rows, last.after.rows, last.before.items, last.after.items)
	default:
		last := curve[len(curve)-1]
		t.Logf("the gate's pick stayed under its %v bound at its median up to a backlog of %d queue rows (%d items), the largest read in %v",
			duplicateGateTimeout, last.after.rows, last.after.items, keptCountsBacklogLongest)
	}
	writes := load.taken()
	logKeptCountsWrites(t, writes, time.Since(loadStarted), load.behind.Load())
	requireKeptCountsWritesAnswered(t, writes)
}

// requireKeptCountsCommitTimestamps fails the test where the server keeps no commit timestamps,
// from which the lag of a write is read on both of its ends.
func requireKeptCountsCommitTimestamps(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	var tracked string
	if err := pool.QueryRow(ctx, `show track_commit_timestamp`).Scan(&tracked); err != nil {
		t.Fatalf("read track_commit_timestamp: %v", err)
	}
	if tracked != "on" {
		t.Fatalf("track_commit_timestamp is %s: the lag of a write is read from the commit timestamps of its writer and of the worker's batch, so start the server with track_commit_timestamp=on", tracked)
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
	var filled bool
	if err := pool.QueryRow(ctx, `
		select (select count(*) from projects), (select count(*) from issues),
		       (select count(*) from search_items_queue), (select done from search_items_fill),
		       (select count(*) from search_word_projects), (select count(*) from search_word_projects where listed),
		       (select count(*) from search_word_counts), pg_database_size(current_database())`).
		Scan(&projects, &issues, &queued, &filled, &wordProjects, &listed, &words, &bytes); err != nil {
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
	t.Logf("census %s: %d projects, %d issues; search_items %s; search_items_queue %d rows; search_items fill done %t; "+
		"search_word_projects %d rows, %d listed; search_word_counts %d rows; the database %d bytes",
		when, projects, issues, strings.Join(kinds, ", "), queued, filled, wordProjects, listed, words, bytes)
	return listed
}

// keptCountsStore is a store on database's database whose connections run with JIT off, as
// production's Cloud SQL runs, each measurement part on a pool of its own so that one part's
// statements reach another's tracer never. tracer, where not nil, wraps the tracer the store's own
// pool runs.
func keptCountsStore(t *testing.T, database *store.Store, tracer *keptCountsLockClock) *store.Store {
	t.Helper()
	return storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["jit"] = "off"
		if tracer != nil {
			tracer.QueryTracer = config.ConnConfig.Tracer
			config.ConnConfig.Tracer = tracer
		}
	})
}

// keptCountsServer is the API on database as the deployment serves it, but for its identity, the
// test header's (headerIdentity), and the listener, which it has none of: the search items worker
// is the measurement's to run or to stop, so no read drains the queue itself
// (Deps.SearchItemsWorkerRuns).
func keptCountsServer(t *testing.T, database *store.Store) http.Handler {
	t.Helper()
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
		SearchItemsWorkerRuns: true,
	})
	if err != nil {
		t.Fatalf("build the measurement server: %v", err)
	}
	mux := http.NewServeMux()
	testcleanup.Add(t, Register(mux, t.Context(), deps).Wait)
	return mux
}

// keptCountsIssue is an issue the load writes on, with its project.
type keptCountsIssue struct{ key, project string }

// keptCountsDocument is a document the load writes versions of.
type keptCountsDocument struct{ id, issue, name string }

// keptCountsWrite is one write the load sent: its route, the search_items item it writes (kind and
// id, the id empty for a write that failed before it named one), when it was sent and answered,
// and its status, with what failed where it did not answer as its route answers a write.
type keptCountsWrite struct {
	route             string
	kind, id          string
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
	// queued, where not nil, is told each item a write answered, with when the write was sent, as
	// soon as it answered.
	queued func(key store.SearchItemKey, sent time.Time)
	behind atomic.Int64
	sent   atomic.Uint64
	mu     sync.Mutex
	writes []keptCountsWrite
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
	reader := bytes.NewReader(nil)
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return 0, nil, fmt.Errorf("encode the body of %s %s: %w", method, path, err)
		}
		reader = bytes.NewReader(data)
	}
	request := httptest.NewRequest(method, path, reader)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", l.login)
	response := httptest.NewRecorder()
	l.handler.ServeHTTP(response, request)
	return response.Code, response.Body.Bytes(), nil
}

// answer completes write from its request's answer: answered 201, it names the item name reads
// from the answer; otherwise its failure says what answered. An item it names is told to queued.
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
	if l.queued != nil {
		l.queued(store.SearchItemKey{Kind: write.kind, ID: write.id}, write.started)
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

// writeIssue creates an issue in the project of one of the load's issues. It is forced, so that a
// text the gate finds near another issue still writes, as the load's rate counts it; a forced
// create runs the gate and the related-item check all the same.
func (l *keptCountsLoad) writeIssue(rng *rand.Rand) keptCountsWrite {
	write := keptCountsWrite{kind: "issue", started: time.Now()}
	status, body, err := l.send(http.MethodPost, "/api/v1/issues", map[string]any{
		"project": l.issue(rng).project, "title": l.window(rng, 6, 12), "spec": l.markdown(rng), "force": true,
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
	deadline := time.Now().Add(5 * time.Minute)
	for {
		if backlog := readKeptCountsBacklog(t, ctx, pool); backlog.rows == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the worker left search_items_queue with rows for 5 minutes before the walk")
		}
		time.Sleep(time.Second)
	}
}

// keptCountsBacklog is search_items_queue's rows and the distinct items they name.
type keptCountsBacklog struct{ rows, items int }

func readKeptCountsBacklog(t *testing.T, ctx context.Context, pool *store.Pool) keptCountsBacklog {
	t.Helper()
	var backlog keptCountsBacklog
	if err := pool.QueryRow(ctx, `select count(*), count(distinct (kind, item_id)) from search_items_queue`).
		Scan(&backlog.rows, &backlog.items); err != nil {
		t.Fatalf("count search_items_queue: %v", err)
	}
	return backlog
}

// awaitKeptCountsBacklog waits until the queue holds at least rows, and answers false where until
// came first.
func awaitKeptCountsBacklog(t *testing.T, ctx context.Context, pool *store.Pool, rows int, until time.Time) bool {
	t.Helper()
	for readKeptCountsBacklog(t, ctx, pool).rows < rows {
		if time.Now().After(until) {
			return false
		}
		time.Sleep(time.Second)
	}
	return true
}

// keptCountsBacklogPoint is the creates read at one backlog, with the backlog before and after.
type keptCountsBacklogPoint struct {
	before, after keptCountsBacklog
	readings      []relatedPickReading
}

func (p keptCountsBacklogPoint) gatePickMedian() time.Duration {
	picks := make([]time.Duration, 0, len(p.readings))
	for _, reading := range p.readings {
		picks = append(picks, reading.gatePick)
	}
	return relatedSpreadOf(picks).p50
}

// logKeptCountsCurve prints the backlog against each step's median and slowest reading over the
// creates read at it.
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
		{"keyword legs", func(r relatedPickReading) (time.Duration, bool) { return r.keyword, r.keywordRan }},
		{"fill", func(r relatedPickReading) (time.Duration, bool) { return r.fill, true }},
		{"gate read", func(r relatedPickReading) (time.Duration, bool) { return r.gateRead, true }},
		{"together", func(r relatedPickReading) (time.Duration, bool) { return r.together(), true }},
	}
	var table strings.Builder
	columns := tabwriter.NewWriter(&table, 0, 0, 2, ' ', 0)
	header := "queue rows\titems"
	for _, step := range steps {
		header += "\t" + step.name + " p50 / slowest"
	}
	_, _ = fmt.Fprintln(columns, header)
	for _, point := range curve {
		line := fmt.Sprintf("%d-%d\t%d-%d", point.before.rows, point.after.rows, point.before.items, point.after.items)
		for _, step := range steps {
			times := []time.Duration{}
			for _, reading := range point.readings {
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
	if err := columns.Flush(); err != nil {
		t.Fatalf("write the backlog curve: %v", err)
	}
	t.Logf("the backlog against each step's time, %d creates at each backlog:\n%s", keptCountsBacklogCreates, table.String())
}

// keptCountsLockClock is the walk's pool's tracer. It times each hold of the search items lock on
// a connection, from the end of the statement that took it to the end of the commit or rollback
// that let it go, and hands every statement and release on to the tracer the store's own pool runs.
type keptCountsLockClock struct {
	pgx.QueryTracer
	mu     sync.Mutex
	locked map[*pgx.Conn]time.Time
	held   []time.Duration
}

// keptCountsLockStatement marks a statement's context with whether it takes the lock or ends a
// transaction, from TraceQueryStart, which reads the statement, to TraceQueryEnd, which does not.
type keptCountsLockStatement struct{}

const (
	keptCountsTakesLock = "takes the lock"
	keptCountsEndsTx    = "ends the transaction"
)

func (c *keptCountsLockClock) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if c.QueryTracer != nil {
		ctx = c.QueryTracer.TraceQueryStart(ctx, conn, data)
	}
	switch {
	case strings.Contains(data.SQL, keptCountsLockText):
		ctx = context.WithValue(ctx, keptCountsLockStatement{}, keptCountsTakesLock)
	case data.SQL == "commit" || data.SQL == "rollback":
		ctx = context.WithValue(ctx, keptCountsLockStatement{}, keptCountsEndsTx)
	}
	return ctx
}

func (c *keptCountsLockClock) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	now := time.Now()
	c.mu.Lock()
	switch ctx.Value(keptCountsLockStatement{}) {
	case keptCountsTakesLock:
		if data.Err == nil {
			c.locked[conn] = now
		}
	case keptCountsEndsTx:
		if at, held := c.locked[conn]; held {
			c.held = append(c.held, now.Sub(at))
			delete(c.locked, conn)
		}
	}
	c.mu.Unlock()
	if c.QueryTracer != nil {
		c.QueryTracer.TraceQueryEnd(ctx, conn, data)
	}
}

// TraceRelease hands a release on to the store's own tracer, as relatedStatementClock does.
func (c *keptCountsLockClock) TraceRelease(pool *pgxpool.Pool, data pgxpool.TraceReleaseData) {
	if releases, ok := c.QueryTracer.(pgxpool.ReleaseTracer); ok {
		releases.TraceRelease(pool, data)
	}
}

func (c *keptCountsLockClock) taken() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.held)
}

// keptCountsLagTracker reads the two ends of each write's lag from the database's commit
// timestamps: the commit of the queue rows that name its item (search_items_queue, which only the
// writer inserts and only the worker deletes), seen by a watcher that reads the whole queue every
// keptCountsQueueEvery and by a read of the item's rows as soon as the write answered; and the
// commit of each version of the item's search_items row, seen by a watcher that reads the rows of
// the items still open every keptCountsRowsEvery. An item is open from its write until a version
// of its row committed after that write's queue row has been seen.
type keptCountsLagTracker struct {
	pool  *store.Pool
	mu    sync.Mutex
	queue map[store.SearchItemKey][]time.Time
	rows  map[store.SearchItemKey][]time.Time
	open  map[store.SearchItemKey]keptCountsOpen
}

// keptCountsOpen is an open item's newest write: when it was sent and whether its item is new.
type keptCountsOpen struct {
	started time.Time
	fresh   bool
}

// keptCountsFresh says whether a write of kind makes a new item: every kind the load writes but a
// document version, which writes over a document the load made.
func keptCountsFresh(kind string) bool { return kind != "document" }

// readQueued opens the item of a write sent at sent and reads its queue rows.
func (l *keptCountsLagTracker) readQueued(key store.SearchItemKey, sent time.Time) {
	l.mu.Lock()
	l.open[key] = keptCountsOpen{started: sent, fresh: keptCountsFresh(key.Kind)}
	l.mu.Unlock()
	rows, err := l.pool.Query(context.Background(), `
		select kind, item_id, pg_xact_commit_timestamp(xmin) from search_items_queue where kind = $1 and item_id = $2`,
		key.Kind, key.ID)
	if err == nil {
		l.note(l.queue, rows)
	}
}

// watch runs the two watchers until ctx ends, and answers a channel closed once both have stopped.
func (l *keptCountsLagTracker) watch(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	var watchers sync.WaitGroup
	watchers.Add(2)
	go func() {
		defer watchers.Done()
		for ctx.Err() == nil {
			if rows, err := l.pool.Query(ctx, `select kind, item_id, pg_xact_commit_timestamp(xmin) from search_items_queue`); err == nil {
				l.note(l.queue, rows)
			}
			keptCountsSleep(ctx, keptCountsQueueEvery)
		}
	}()
	go func() {
		defer watchers.Done()
		for ctx.Err() == nil {
			l.readOpenRows(ctx)
			keptCountsSleep(ctx, keptCountsRowsEvery)
		}
	}()
	go func() {
		watchers.Wait()
		close(done)
	}()
	return done
}

func keptCountsSleep(ctx context.Context, wait time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(wait):
	}
}

// readOpenRows reads the search_items rows of the open items, and closes each whose newest write's
// row it has now seen.
func (l *keptCountsLagTracker) readOpenRows(ctx context.Context) {
	l.mu.Lock()
	kinds, ids := make([]string, 0, len(l.open)), make([]string, 0, len(l.open))
	for key := range l.open {
		kinds, ids = append(kinds, key.Kind), append(ids, key.ID)
	}
	l.mu.Unlock()
	if len(kinds) == 0 {
		return
	}
	rows, err := l.pool.Query(ctx, `
		select s.kind, s.id, pg_xact_commit_timestamp(s.xmin)
		  from search_items s join unnest($1::text[], $2::text[]) as k(kind, id) on s.kind = k.kind and s.id = k.id`,
		kinds, ids)
	if err != nil {
		return
	}
	l.note(l.rows, rows)
	l.mu.Lock()
	defer l.mu.Unlock()
	for key, open := range l.open {
		if _, _, resolved := l.resolveLocked(key, open.started, open.fresh); resolved {
			delete(l.open, key)
		}
	}
}

// note records, in seen, each distinct commit timestamp rows answers for an item, and closes rows.
func (l *keptCountsLagTracker) note(seen map[store.SearchItemKey][]time.Time, rows pgx.Rows) {
	defer rows.Close()
	l.mu.Lock()
	defer l.mu.Unlock()
	for rows.Next() {
		var key store.SearchItemKey
		var committed *time.Time
		if rows.Scan(&key.Kind, &key.ID, &committed) != nil || committed == nil {
			continue
		}
		if !slices.ContainsFunc(seen[key], committed.Equal) {
			seen[key] = append(seen[key], *committed)
		}
	}
}

// resolveLocked answers a write's two ends: its writer's commit, the earliest queue row of its item
// seen (for a new item, every queue row of which is its write's or later), or the earliest committed
// after the write was sent (for a document version); and the worker's, the earliest version of the
// item's row committed at or after that. Called with l.mu held.
func (l *keptCountsLagTracker) resolveLocked(key store.SearchItemKey, started time.Time, fresh bool) (queued, wrote time.Time, resolved bool) {
	for _, committed := range l.queue[key] {
		if (fresh || !committed.Before(started)) && (queued.IsZero() || committed.Before(queued)) {
			queued = committed
		}
	}
	if queued.IsZero() {
		return queued, wrote, false
	}
	for _, committed := range l.rows[key] {
		if !committed.Before(queued) && (wrote.IsZero() || committed.Before(wrote)) {
			wrote = committed
		}
	}
	return queued, wrote, !wrote.IsZero()
}

// awaitClosed waits until no item is open, or longest has passed.
func (l *keptCountsLagTracker) awaitClosed(longest time.Duration) {
	deadline := time.Now().Add(longest)
	for time.Now().Before(deadline) {
		l.mu.Lock()
		open := len(l.open)
		l.mu.Unlock()
		if open == 0 {
			return
		}
		time.Sleep(keptCountsRowsEvery)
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

// logKeptCountsLag prints the lag of the writes sent during the walk that answered, with how many
// of them showed no queue row to the tracker (drained before a watcher read the queue) or no row of
// the worker's written after it.
func logKeptCountsLag(t *testing.T, tracker *keptCountsLagTracker, writes []keptCountsWrite, from, to time.Time) {
	t.Helper()
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	lags := []time.Duration{}
	during, unqueued, unwritten := 0, 0, 0
	for _, write := range writes {
		if write.failure != "" || write.started.Before(from) || write.started.After(to) {
			continue
		}
		during++
		queued, wrote, resolved := tracker.resolveLocked(store.SearchItemKey{Kind: write.kind, ID: write.id}, write.started, keptCountsFresh(write.kind))
		switch {
		case queued.IsZero():
			unqueued++
		case !resolved:
			unwritten++
		default:
			lags = append(lags, wrote.Sub(queued))
		}
	}
	logKeptCountsSpread(t, fmt.Sprintf("the lag from a write's commit to the worker's commit of its search_items row, of the %d writes during the walk", during), lags)
	t.Logf("of those writes, %d showed the tracker no queue row of their item and %d no row of it written after their commit within %v of the writes' end",
		unqueued, unwritten, keptCountsSettle)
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
