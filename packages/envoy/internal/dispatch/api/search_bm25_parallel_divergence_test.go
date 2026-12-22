package api

// The split read's order against the single statement's under concurrent writes (INFRA-8556).
//
// pg_textsearch 1.5.1 takes a bm25 index's statistics - the document count, the average length and
// the memtable's totals - once per executor, at a statement's first scoring call, and not from the
// transaction's snapshot. The single statement therefore scores every kind on one set of
// statistics: two items of different kinds holding identical text score identically, and the tie
// always goes by (written_at desc, kind, id). The split read (search_bm25_parallel.go) runs one
// statement per kind, each on its own connection, so each part scores against the statistics
// current at its own start: a write to search_items between two parts' starts can give identical
// texts different scores, and their order can then follow the score difference. Near-tied, not
// identical, texts can swap that way too, and the single statement can swap them between two runs
// of its own.
//
// This file measures how often that happens. It changes no production code and loosens no test.
// It is gated: it runs only under DISPATCH_SPLIT_DIVERGENCE=1, so no CI run executes it, and
// BUILD.bazel lists it among CORPUS_MEASUREMENTS, the manual target's tests.
//
// It reads its corpus from INFRA8556_DIVERGENCE_DATABASE_URL, a restored scale-1.9 dump in a build
// Job, which it writes to (that database is disposable); with the variable unset it seeds a
// database of its own with cmd/dispatch-seed at INFRA8556_DIVERGENCE_SEED_SCALE, for development
// on a dev box.

import (
	"context"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	// divergenceGateEnv must be "1" for this measurement to run at all.
	divergenceGateEnv = "DISPATCH_SPLIT_DIVERGENCE"
	// divergenceDatabaseEnv names the corpus the measurement reads and writes.
	divergenceDatabaseEnv = "INFRA8556_DIVERGENCE_DATABASE_URL"
	// divergenceRateEnv is the rows a second the writer changes while the measured families run.
	// Its default is production's own rate with a margin: over 120 s on the primary on
	// 2026-12-21 production changed 49 rows (0.41/s) of 1,101,795, and over 24 hours a median of
	// 766 rows an hour (0.21/s) and a peak of 1,140 (0.32/s).
	divergenceRateEnv = "INFRA8556_DIVERGENCE_WRITE_RATE"
	// divergenceBoostRateEnv is the rate of the instrument control's own family: a rate far above
	// production's, which shows the measurement can see a divergence at all, so that a zero at
	// production's rate is a real absence and not a blind instrument.
	divergenceBoostRateEnv = "INFRA8556_DIVERGENCE_BOOST_RATE"
	// divergenceNEnv is how many searches each measured family runs, divergenceSettledNEnv the
	// settled-index control's and divergenceBoostNEnv the instrument control's.
	divergenceNEnv        = "INFRA8556_DIVERGENCE_N"
	divergenceSettledNEnv = "INFRA8556_DIVERGENCE_SETTLED_N"
	divergenceBoostNEnv   = "INFRA8556_DIVERGENCE_BOOST_N"
	// divergenceGroupsEnv is how many exact cross-kind tie groups the fixture plants, and
	// divergenceSeedScaleEnv the scale of the seed the measurement writes when it is given no
	// corpus.
	divergenceGroupsEnv    = "INFRA8556_DIVERGENCE_TIE_GROUPS"
	divergenceSeedScaleEnv = "INFRA8556_DIVERGENCE_SEED_SCALE"
)

// divergenceBound is the bound each read of the measurement runs under. It is far above the
// product's own bound: a read this test ends at a timeout measures nothing, and the measurement
// cares about the order a read answers, never its time.
const divergenceBound = 2 * time.Minute

// divergenceTopRows is how many of the keyword list's first rows the "top" fraction compares: the
// rows a reader sees first on the page. The page fuses the keyword list with the meaning list, so
// this is the keyword leg's own head, not the page's.
const divergenceTopRows = 3

// divergenceFixturePrefix begins every token this test plants and every id its writer inserts, so
// a reader of the corpus afterwards can tell this measurement's rows from the corpus's own.
const divergenceFixturePrefix = "infra8556divergence"

// divergenceRoundedMergeSQL is searchKindMergeSQL ordering on scores rounded to float4 - the
// precision the bm25 index itself keeps - before the tie keys, the merge arm the owner asked to
// price. It is test-only: no production read runs it.
var divergenceRoundedMergeSQL = strings.Replace(searchKindMergeSQL,
	"order by list, first, second, written_at desc, kind, id",
	"order by list, first::float4, second::float4, written_at desc, kind, id", 1)

// divergenceMergeCapture records the arguments of each merge a split read runs
// (searchKindMergeSQL), so the measurement can run the reduced-precision merge over the very rows
// that split's parts answered rather than reading them again. runs counts the merges since the
// last reset, which is how the measurement knows a search split rather than falling back to the
// one statement.
type divergenceMergeCapture struct {
	mu   sync.Mutex
	runs int
	args []any
}

func (c *divergenceMergeCapture) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == searchKindMergeSQL {
		c.mu.Lock()
		c.runs, c.args = c.runs+1, slices.Clone(data.Args)
		c.mu.Unlock()
	}
	return ctx
}

func (*divergenceMergeCapture) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (c *divergenceMergeCapture) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.runs, c.args = 0, nil
}

func (c *divergenceMergeCapture) taken() (int, []any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.runs, c.args
}

// divergenceOrder is one read's answer as the comparison reads it: its rows' (list, kind, id) in
// the read's own order. The written time is not part of it: it is a tie key, not an answer.
type divergenceOrder struct{ keys []string }

func divergenceOrderOf(read searchBM25Read) divergenceOrder {
	order := divergenceOrder{keys: make([]string, len(read.ids))}
	for i := range read.ids {
		order.keys[i] = read.lists[i] + "\x1f" + read.kinds[i] + "\x1f" + read.ids[i]
	}
	return order
}

// head is order's first n rows of the keyword list.
func (o divergenceOrder) head(n int) []string {
	top := make([]string, 0, n)
	for _, key := range o.keys {
		if strings.HasPrefix(key, searchListKeyword+"\x1f") {
			if top = append(top, key); len(top) == n {
				break
			}
		}
	}
	return top
}

// divergenceDisplacement is the mean places a row of a moved between the two orders, over the rows
// both hold, and whether the two hold the same rows. Both reads of a comparison run in one
// snapshot, so the rows must be the same; a difference there is a fault of the measurement, not a
// reordering, and is counted apart.
func divergenceDisplacement(a, b divergenceOrder) (displacement float64, sameRows bool) {
	places := make(map[string]int, len(b.keys))
	for i, key := range b.keys {
		places[key] = i
	}
	shared, sum := 0, 0.0
	for i, key := range a.keys {
		place, ok := places[key]
		if !ok {
			continue
		}
		shared++
		sum += math.Abs(float64(i - place))
	}
	sameRows = shared == len(a.keys) && shared == len(b.keys)
	if shared == 0 {
		return 0, sameRows
	}
	return sum / float64(shared), sameRows
}

// divergenceArm is one comparison over a family's searches: how many of them answered a different
// order, how many a different keyword head, how many a different set of rows (a fault), and the
// sum of their mean displacements.
type divergenceArm struct {
	searches, differs, headDiffers, rowDiffers int
	displacement                               float64
}

func (a *divergenceArm) add(reference, other divergenceOrder) {
	a.searches++
	if !slices.Equal(reference.keys, other.keys) {
		a.differs++
	}
	if !slices.Equal(reference.head(divergenceTopRows), other.head(divergenceTopRows)) {
		a.headDiffers++
	}
	displacement, sameRows := divergenceDisplacement(reference, other)
	a.displacement += displacement
	if !sameRows {
		a.rowDiffers++
	}
}

func (a divergenceArm) fraction(of int) float64 {
	if a.searches == 0 {
		return 0
	}
	return float64(of) / float64(a.searches)
}

func (a divergenceArm) meanDisplacement() float64 {
	if a.searches == 0 {
		return 0
	}
	return a.displacement / float64(a.searches)
}

// divergenceFamily is one measured population: the queries its searches run, how many searches,
// and the rate the writer changes rows at while they run (zero: the writer is stopped, the settled
// control).
type divergenceFamily struct {
	name    string
	queries []string
	n       int
	rate    float64
	// scored says whether each search also reads the single statement with its ordering scores
	// exposed, which the collapsed-near-tie count needs.
	scored bool
}

// divergenceReport is what one family measured.
type divergenceReport struct {
	family                      string
	n                           int
	full, round, single         divergenceArm
	splits, fallbacks, empty    int
	rows                        int
	collapsed, adjacent         int
	rateRequested, rateAchieved float64
	writes, writeErrors         int
}

func TestSplitKindScansOrderUnderConcurrentWrites(t *testing.T) {
	// Not parallel: it measures order under a writer of its own and takes the process-wide kind
	// scan slots (searchKindScanSlots) for every search.
	if os.Getenv(divergenceGateEnv) != "1" {
		t.Skipf("set %s=1 to run the split read's divergence measurement (INFRA-8556)", divergenceGateEnv)
	}
	// The reduced-precision arm is the production merge with one line changed: a merge whose
	// final order by moved would leave the arm running the production merge and reading as "the
	// rounding changes nothing".
	if divergenceRoundedMergeSQL == searchKindMergeSQL {
		t.Fatal("the reduced-precision merge equals the production merge: searchKindMergeSQL's final order by has moved")
	}
	run := newDivergenceRun(t)
	tokens := run.plantExactTies(t)
	vocabulary := run.corpusVocabulary(t)

	settled := make([]string, 0, len(tokens)+len(vocabulary))
	for i := 0; i < len(tokens) || i < len(vocabulary); i++ {
		if i < len(tokens) {
			settled = append(settled, tokens[i])
		}
		if i < len(vocabulary) {
			settled = append(settled, vocabulary[i])
		}
	}
	families := []divergenceFamily{
		{name: "settled", queries: settled, n: divergenceInt(t, divergenceSettledNEnv, 50), rate: 0},
		{name: "tie", queries: tokens, n: run.n, rate: run.rate, scored: true},
		{name: "near", queries: vocabulary, n: run.n, rate: run.rate, scored: true},
		{name: "tie-boost", queries: tokens, n: divergenceInt(t, divergenceBoostNEnv, 50), rate: run.boostRate},
	}
	reports := make(map[string]divergenceReport, len(families))
	for _, family := range families {
		report := run.measure(t, family)
		reports[family.name] = report
		report.log(t)
	}

	// The settled-index control: with no writer, every part of a split takes the same statistics,
	// so the split must answer the single statement's order on every search.
	if settledReport := reports["settled"]; settledReport.full.differs > 0 {
		t.Errorf("INFRA8556_DIVERGENCE control=settled FAILED: %d of %d searches answered a different order with the writer stopped",
			settledReport.full.differs, settledReport.full.searches)
	} else {
		t.Logf("INFRA8556_DIVERGENCE control=settled result=PASS n=%d split_vs_single_differs=0", settledReport.full.searches)
	}
	// The instrument check: a zero in the exact-tie family under production's write rate means
	// something only if the same measurement sees a difference when the statistics certainly move
	// between the parts, which the boosted family is for.
	tie, boost := reports["tie"], reports["tie-boost"]
	switch {
	case tie.full.differs > 0:
		t.Logf("INFRA8556_DIVERGENCE control=instrument result=SEEN family=tie differs=%d of %d at %.2f rows/s",
			tie.full.differs, tie.full.searches, tie.rateAchieved)
	case boost.full.differs > 0:
		t.Logf("INFRA8556_DIVERGENCE control=instrument result=UNKNOWN family=tie differs=0 of %d at %.2f rows/s; "+
			"the same measurement saw %d of %d at the boosted %.2f rows/s, so the instrument is not blind: "+
			"at production's rate no write changed the statistics between two parts of a search",
			tie.full.searches, tie.rateAchieved, boost.full.differs, boost.full.searches, boost.rateAchieved)
	default:
		t.Logf("INFRA8556_DIVERGENCE control=instrument result=UNKNOWN family=tie differs=0 of %d and family=tie-boost differs=0 of %d: "+
			"this measurement saw no divergence at any rate, so it says nothing about the split's order; "+
			"the writer may not have changed the statistics between parts, or no planted tie reached the wide path",
			tie.full.searches, boost.full.searches)
	}
}

// divergenceRun is the measurement: the corpus, the server that reads it, the merge capture and
// the writer.
type divergenceRun struct {
	database  *store.Store
	server    *server
	capture   *divergenceMergeCapture
	writer    *divergenceWriter
	random    *rand.Rand
	n         int
	rate      float64
	boostRate float64
}

// divergenceTieGroup is one planted group of identical texts of different kinds: the token its
// query is, the rows holding that text, and whether a decoy row of a third kind holds the token
// more often, which puts the group below the first place.
type divergenceTieGroup struct {
	token   string
	members []divergenceItem
	decoy   bool
	// rank is where the group's first member stood in the keyword list of a single-statement read
	// taken once the fixture was planted, counting from 1.
	rank int
}

type divergenceItem struct{ kind, id string }

func newDivergenceRun(t *testing.T) *divergenceRun {
	t.Helper()
	capture := &divergenceMergeCapture{}
	databaseURL := os.Getenv(divergenceDatabaseEnv)
	if databaseURL == "" {
		databaseURL = divergenceSeededCorpus(t)
	}
	database := divergenceStore(t, databaseURL, capture)
	// Every extra kind scan acquires its connection within searchKindScanAcquireWait (5 ms), which
	// a connection the pool has yet to open does not meet: a cold pool would make every search
	// fall back to the one statement and the measurement compare a read with itself.
	warmKindScanPool(t, database, 8)
	run := &divergenceRun{
		database:  database,
		server:    &server{deps: Deps{Store: database}, lifetime: context.Background()},
		capture:   capture,
		writer:    newDivergenceWriter(t, databaseURL),
		random:    rand.New(rand.NewPCG(8556, 11289)),
		n:         divergenceInt(t, divergenceNEnv, 200),
		rate:      divergenceFloat(t, divergenceRateEnv, 0.5),
		boostRate: divergenceFloat(t, divergenceBoostRateEnv, 200),
	}
	run.requireIndexesBuilt(t)
	return run
}

// requireIndexesBuilt fails unless every search index is built: with the index over every kind
// missing the read takes the narrow path and splits nothing, so the measurement would compare the
// one statement with itself and report a clean zero.
func (r *divergenceRun) requireIndexesBuilt(t *testing.T) {
	t.Helper()
	missing, err := r.database.MissingSearchIndexes(t.Context())
	if err != nil {
		t.Fatalf("read which search indexes are built: %v", err)
	}
	if missing != 0 {
		t.Fatalf("the corpus is missing search indexes (%d): a read of it takes the narrow path and runs no split", missing)
	}
	var rows int
	if err := r.database.Pool.QueryRow(t.Context(), "select count(*) from search_items").Scan(&rows); err != nil {
		t.Fatalf("count the corpus's search items: %v", err)
	}
	if rows == 0 {
		t.Fatal("the corpus holds no search item: this measurement would read nothing")
	}
	t.Logf("INFRA8556_DIVERGENCE corpus rows=%d search_indexes=built", rows)
}

// divergenceStore opens the corpus with the merge capture on every connection. It builds the pool
// from store.PoolConfig, as every pool of a shape of its own is built, with room for the search's
// own connection and the four extra kind scans of several searches.
func divergenceStore(t *testing.T, databaseURL string, capture *divergenceMergeCapture) *store.Store {
	t.Helper()
	config, err := store.PoolConfig(databaseURL)
	if err != nil {
		t.Fatalf("read the corpus's pool configuration: %v", err)
	}
	// A split read takes its own connection and four more, each within searchKindScanAcquireWait
	// (5 ms), which a connection the pool must still open does not meet: the pool holds eight open
	// and idle, so a search falls back to the one statement only when the machine is busy, and the
	// family runs another search in its place (divergenceRun.measure).
	config.MaxConns = 16
	config.MinConns = 8
	config.MinIdleConns = 8
	config.ConnConfig.Tracer = capture
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatalf("open the corpus: %v", err)
	}
	testcleanup.Add(t, pool.Close)
	database := &store.Store{Pool: store.NewPool(pool)}
	if err := pool.Ping(t.Context()); err != nil {
		t.Fatalf("reach the corpus: %v", err)
	}
	return database
}

// divergenceSeededCorpus is a database of this test's own, seeded with cmd/dispatch-seed at
// divergenceSeedScaleEnv's scale: the development path, for a box with no restored dump. The build
// Job gives the dump's database in divergenceDatabaseEnv and never reaches here.
func divergenceSeededCorpus(t *testing.T) string {
	t.Helper()
	databaseURL := storetest.Empty(t)
	scale := os.Getenv(divergenceSeedScaleEnv)
	if scale == "" {
		scale = "0.01"
	}
	t.Logf("%s is unset: seeding a corpus of this test's own at scale %s", divergenceDatabaseEnv, scale)
	started := time.Now()
	countedWalkCommand(t, "seed the divergence corpus", nil, "go", "run", "../../../cmd/dispatch-seed",
		"--database-url", databaseURL, "--scale", scale)
	t.Logf("INFRA8556_DIVERGENCE seeded scale=%s took=%v", scale, time.Since(started).Round(time.Second))
	return databaseURL
}

// plantExactTies writes the exact cross-kind tie fixture into the corpus and answers each group's
// query. A group is two or three rows of different kinds whose text, and written time, are
// identical, so the single statement scores them the same and orders them by (kind, id) alone, at
// any run and under any write. Most groups are a document and an issue: of the 25 exact tie groups
// in production's 107 labelled queries' keyword top tens, 23 were a document quoting an issue's
// text. Half the groups carry a decoy of a third kind holding the token more often, which scores
// better and puts the group below the first place; the rest start at the first place, as 6 of
// production's 25 groups did.
//
// It writes the fixture over rows the corpus already holds, rather than inserting new ones: the
// read's owner filter and visibility test read the live item behind each row (searchBM25OwnerFilter),
// which a row this test invented would have none of, and would then be in no read's answer.
func (r *divergenceRun) plantExactTies(t *testing.T) []string {
	t.Helper()
	groups := divergenceInt(t, divergenceGroupsEnv, 20)
	documents := r.corpusItems(t, "document", 2*groups)
	issues := r.corpusItems(t, "issue", 2*groups)
	comments := r.corpusItems(t, "comment", 2*groups)
	if len(documents) < 2 || len(issues) < 2 {
		t.Fatalf("the corpus holds %d document and %d issue rows: too few to plant a cross-kind tie",
			len(documents), len(issues))
	}
	// Two groups must never write over one row: the second text would take the first group's tie
	// away, so the fixture plants as many groups as the corpus has rows of each kind to give.
	if most := min(len(documents), len(issues)); groups > most {
		t.Logf("the corpus gives %d document and %d issue rows: planting %d tie groups, not %d",
			len(documents), len(issues), most, groups)
		groups = most
	}
	planted := make([]divergenceTieGroup, 0, groups)
	for i := range groups {
		token := fmt.Sprintf("%s%02d", divergenceFixturePrefix, i)
		group := divergenceTieGroup{token: token, decoy: i%2 == 1 && len(comments) > groups}
		switch {
		case i%10 == 9 && i < len(comments):
			// One group in ten is a triple, as one of production's 25 groups was.
			group.members = []divergenceItem{documents[i], issues[i], comments[i]}
			group.decoy = false
		case i%10 == 4 && i < len(comments):
			group.members = []divergenceItem{issues[i], comments[i]}
		default:
			group.members = []divergenceItem{documents[i], issues[i]}
		}
		text := fmt.Sprintf("%s the sextant drifts by a degree and the keeper logs the tide at dawn, "+
			"with the roster filed and the lamp trimmed before the watch changes.", token)
		written := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC).Add(time.Duration(i) * time.Minute)
		for _, member := range group.members {
			r.writeFixtureRow(t, member, text, written)
		}
		if group.decoy {
			decoy := comments[groups+(i%(len(comments)-groups))]
			if !slices.Contains(group.members, decoy) {
				r.writeFixtureRow(t, decoy, fmt.Sprintf("%s %s %s the lamp is trimmed.", token, token, token), written)
			}
		}
		planted = append(planted, group)
	}
	verified := r.verifyTieGroups(t, planted)
	tokens := make([]string, 0, len(verified))
	first := 0
	for _, group := range verified {
		tokens = append(tokens, group.token)
		if group.rank == 1 {
			first++
		}
	}
	t.Logf("INFRA8556_DIVERGENCE fixture tie_groups=%d of %d planted, at_rank_1=%d, pairs_and_triples=%s",
		len(verified), groups, first, divergenceGroupShapes(verified))
	return tokens
}

// divergenceGroupShapes is each verified group's kinds, so the report says what was compared.
func divergenceGroupShapes(groups []divergenceTieGroup) string {
	shapes := make(map[string]int, 4)
	for _, group := range groups {
		kinds := make([]string, 0, len(group.members))
		for _, member := range group.members {
			kinds = append(kinds, member.kind)
		}
		shapes[strings.Join(kinds, "+")]++
	}
	named := make([]string, 0, len(shapes))
	for shape, count := range shapes {
		named = append(named, fmt.Sprintf("%s=%d", shape, count))
	}
	slices.Sort(named)
	return strings.Join(named, ",")
}

// corpusItems is count rows of kind, chosen the same way at every run, that the fixture may write
// over: rows of a project, whose live item the read's owner filter can find.
func (r *divergenceRun) corpusItems(t *testing.T, kind string, count int) []divergenceItem {
	t.Helper()
	rows, err := r.database.Pool.Query(t.Context(), `
		select kind, id from search_items
		 where kind = $1 and project_key is not null and text <> '' and id not like $2
		 order by md5(kind || id)
		 limit $3`, kind, divergenceFixturePrefix+"%", count)
	if err != nil {
		t.Fatalf("read the corpus's %s rows: %v", kind, err)
	}
	defer rows.Close()
	var items []divergenceItem
	for rows.Next() {
		var item divergenceItem
		if err := rows.Scan(&item.kind, &item.id); err != nil {
			t.Fatalf("scan a corpus %s row: %v", kind, err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the corpus's %s rows: %v", kind, err)
	}
	return items
}

// writeFixtureRow gives one item the fixture's text, its vector and its written time. The vector
// is what every scan tests first (searchBM25AnyWord), so it must be written with the text.
func (r *divergenceRun) writeFixtureRow(t *testing.T, item divergenceItem, text string, written time.Time) {
	t.Helper()
	if _, err := r.database.Pool.Exec(t.Context(), `
		update search_items
		   set text = $3, search = to_tsvector('english', $3), written_at = $4
		 where kind = $1 and id = $2`, item.kind, item.id, text, written); err != nil {
		t.Fatalf("plant the fixture text on %s %s: %v", item.kind, item.id, err)
	}
}

// verifyTieGroups keeps the groups a single-statement read of their token answers whole: a row
// whose live owner the read cannot see, or that another narrowing drops, is in no answer, and a
// group missing a member is no cross-kind tie. It records where each kept group stands in the
// keyword list. A corpus that leaves too few groups fails the test rather than measuring a family
// of two.
func (r *divergenceRun) verifyTieGroups(t *testing.T, planted []divergenceTieGroup) []divergenceTieGroup {
	t.Helper()
	kept := make([]divergenceTieGroup, 0, len(planted))
	for _, group := range planted {
		read := r.singleRead(t, group.token)
		places := make(map[divergenceItem]int, len(read.ids))
		for i := range read.ids {
			if read.lists[i] != searchListKeyword {
				continue
			}
			item := divergenceItem{read.kinds[i], read.ids[i]}
			if _, seen := places[item]; !seen {
				places[item] = len(places) + 1
			}
		}
		whole := true
		for _, member := range group.members {
			place, found := places[member]
			if !found {
				whole = false
				break
			}
			if group.rank == 0 || place < group.rank {
				group.rank = place
			}
		}
		if whole {
			kept = append(kept, group)
		}
	}
	if len(kept) < 4 {
		t.Fatalf("only %d of %d planted tie groups are answered whole by the single statement: the fixture is not in the read's answer",
			len(kept), len(planted))
	}
	return kept
}

// corpusVocabulary is the near-tie family's queries: words the corpus's own texts hold, read from
// a sample of its rows that is the same at every run. Words too common would make every read walk
// most of the index's postings and measure the machine rather than the order, so the sample keeps
// the middle of the range.
func (r *divergenceRun) corpusVocabulary(t *testing.T) []string {
	t.Helper()
	rows, err := r.database.Pool.Query(t.Context(), `
		select word from (
		  select word, count(*) as held from (
		    select unnest(regexp_split_to_array(lower(regexp_replace(left(text, 400), '[^a-zA-Z]+', ' ', 'g')), ' +')) as word
		      from (select text from search_items where id not like $1 order by md5(kind || id) limit 3000) sampled
		  ) words
		  where length(word) between 5 and 14 and numnode(plainto_tsquery('english', word)) > 0
		  group by word having count(*) between 3 and 60
		) held
		 order by word
		 limit 400`, divergenceFixturePrefix+"%")
	if err != nil {
		t.Fatalf("read the corpus's vocabulary: %v", err)
	}
	defer rows.Close()
	var words []string
	for rows.Next() {
		var word string
		if err := rows.Scan(&word); err != nil {
			t.Fatalf("scan a vocabulary word: %v", err)
		}
		words = append(words, word)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the corpus's vocabulary: %v", err)
	}
	if len(words) < 20 {
		t.Fatalf("the corpus's sample holds %d usable words: too few for the near-tie family", len(words))
	}
	// Two words in three of the queries are one word, the rest a pair, as a reader writes them.
	queries := make([]string, 0, 200)
	for range 200 {
		query := words[r.random.IntN(len(words))]
		if r.random.IntN(3) == 0 {
			query += " " + words[r.random.IntN(len(words))]
		}
		queries = append(queries, query)
	}
	t.Logf("INFRA8556_DIVERGENCE vocabulary words=%d queries=%d", len(words), len(queries))
	return queries
}

// divergenceReads is one search's four answers in one snapshot: the split read, the same split's
// rows merged at reduced precision, and the single statement twice. rows is how many rows the
// split answered, zero where the read found nothing; fellBack says the plan reserved no extra
// connection and ran the one statement in the split's place, which compares nothing.
type divergenceReads struct {
	split, rounded, singleA, singleB divergenceOrder
	scored                           []scoredSearchRow
	rows                             int
	fellBack                         bool
}

// measure runs one family's searches and answers what they showed. Each search opens one
// REPEATABLE READ READ ONLY transaction and reads the split, the rounded merge of that split's own
// rows, and the single statement twice inside it, so every answer of a search reads one snapshot's
// rows and differs only by the statistics each scoring statement took at its own start.
func (r *divergenceRun) measure(t *testing.T, family divergenceFamily) divergenceReport {
	t.Helper()
	report := divergenceReport{family: family.name, n: family.n, rateRequested: family.rate}
	if family.rate > 0 {
		// The writer changes rows holding this family's own query words, so every write moves the
		// statistics the family's searches are scored on, as production's writes move the
		// statistics of the words its readers search for.
		r.writer.start(t, family.rate, family.queries)
	} else {
		// A settled index is one no write has touched for a moment: pg_textsearch's statistics
		// move with the memtable, so the control waits after the fixture's own writes.
		time.Sleep(2 * time.Second)
	}
	// A search whose plan finds no free connection within searchKindScanAcquireWait runs the one
	// statement and compares nothing, so the family runs another search in its place: the family's
	// n is the searches it compared, never the searches it attempted, and the attempts it lost are
	// reported beside them. The cap keeps a corpus that never splits from looping.
	for attempt := 0; report.splits+report.empty < family.n && attempt < 4*family.n; attempt++ {
		query := family.queries[(report.splits+report.empty)%len(family.queries)]
		reads, err := r.read(t, query, family.scored)
		if err != nil {
			t.Fatalf("family %s search %d (%q): %v", family.name, report.splits+report.empty, query, err)
		}
		switch {
		case reads.fellBack:
			report.fallbacks++
			continue
		case reads.rows == 0:
			report.empty++
			continue
		}
		report.splits++
		report.rows += reads.rows
		report.full.add(reads.singleA, reads.split)
		report.round.add(reads.singleA, reads.rounded)
		report.single.add(reads.singleA, reads.singleB)
		if family.scored {
			collapsed, adjacent := divergenceCollapsedNearTies(reads.scored)
			report.collapsed += collapsed
			report.adjacent += adjacent
		}
	}
	if family.rate > 0 {
		report.rateAchieved, report.writes, report.writeErrors = r.writer.stop(t)
	}
	return report
}

// read runs one search's reads. It answers rows=0 for a search whose plan could not reserve its
// extra connections, which ran the one statement in the split's place and measures nothing.
func (r *divergenceRun) read(t *testing.T, text string, scored bool) (divergenceReads, error) {
	t.Helper()
	ctx := t.Context()
	parameters := searchParameters{text: text, limit: searchMaxLimit, viewer: everyProjectViewer}
	// The marks the split's extra connections take are minted before the transaction takes this
	// context's own, as a search mints them (runKeywordSearch).
	kinds := r.server.prepareSearchKindRead(ctx, parameters)
	if kinds == nil {
		return divergenceReads{}, fmt.Errorf("the read of %q splits no kind scan: the corpus or the parameters make no wide split", text)
	}
	tx, err := r.server.beginKeywordRead(ctx, parameters, divergenceBound)
	if err != nil {
		kinds.close()
		return divergenceReads{}, fmt.Errorf("begin the read: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	defer kinds.close()

	plan := planBM25(ctx, tx, parameters, kinds, r.database.Pool)
	if plan.err != nil {
		return divergenceReads{}, fmt.Errorf("plan the read: %w", plan.err)
	}
	if plan.path != searchBM25Wide {
		return divergenceReads{}, fmt.Errorf("the read took the %s path, which runs no split", plan.path)
	}
	if plan.split == nil {
		return divergenceReads{fellBack: true}, nil
	}
	r.capture.reset()
	split, err := readBM25Planned(ctx, tx, parameters, divergenceBound, plan)
	if err != nil {
		return divergenceReads{}, fmt.Errorf("the split read: %w", err)
	}
	merges, arguments := r.capture.taken()
	if merges != 1 {
		return divergenceReads{}, fmt.Errorf("the split read ran %d merges; want exactly one", merges)
	}
	reads := divergenceReads{split: divergenceOrderOf(split), rows: len(split.ids)}
	if reads.rows == 0 {
		return reads, nil
	}

	if err := r.settings(ctx, tx); err != nil {
		return divergenceReads{}, err
	}
	rows, err := tx.Query(ctx, divergenceRoundedMergeSQL, arguments...)
	if err != nil {
		return divergenceReads{}, fmt.Errorf("the reduced-precision merge: %w", err)
	}
	rounded, err := scanBM25Read(rows, plan.engine)
	if err != nil {
		return divergenceReads{}, fmt.Errorf("the reduced-precision merge's rows: %w", err)
	}
	reads.rounded = divergenceOrderOf(rounded)

	for _, into := range []*divergenceOrder{&reads.singleA, &reads.singleB} {
		if err := r.settings(ctx, tx); err != nil {
			return divergenceReads{}, err
		}
		single, err := readBM25Planned(ctx, tx, parameters, divergenceBound,
			searchBM25Plan{engine: plan.engine, path: plan.path, started: time.Now()})
		if err != nil {
			return divergenceReads{}, fmt.Errorf("the single statement: %w", err)
		}
		*into = divergenceOrderOf(single)
	}
	if scored {
		if err := r.settings(ctx, tx); err != nil {
			return divergenceReads{}, err
		}
		reads.scored = r.scoredSingleRead(t, ctx, tx, parameters, plan)
	}
	return reads, nil
}

// settings puts the read's plan settings and a whole bound back on the transaction. Each read
// resets them when it ends (readBM25Planned) and leaves the statement timeout at what its own
// deadline had left, which the next read of the same transaction must not inherit.
func (r *divergenceRun) settings(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, searchBM25ReadPlanSettings+"; "+store.StatementTimeoutSetting(divergenceBound)); err != nil {
		return fmt.Errorf("set the read's plan settings: %w", err)
	}
	return nil
}

// scoredSingleRead is the single statement with its ordering scores exposed, the read the
// collapsed-near-tie count needs. It is the production read's own text with its projection widened,
// as TestSearchParallelReadAnswersTheSingleStatementRows widens it.
func (r *divergenceRun) scoredSingleRead(t *testing.T, ctx context.Context, tx pgx.Tx, parameters searchParameters, plan searchBM25Plan) []scoredSearchRow {
	t.Helper()
	statement, names := parameters.bm25Read(plan.path)
	scoredSQL := strings.Replace(statement, "select list, kind, id, written_at\n  from (", "select list, kind, id, written_at, first, second\n  from (", 1)
	if scoredSQL == statement {
		t.Fatal("the single-statement read has no score projection to expose")
	}
	rows, err := tx.Query(ctx, scoredSQL, searchBM25ReadArguments(parameters, plan.engine, names)...)
	if err != nil {
		t.Fatalf("the scored single statement: %v", err)
	}
	return readScoredSearchRows(t, rows)
}

// divergenceCollapsedNearTies counts the genuine near-ties the reduced-precision merge would
// collapse: pairs adjacent in the single statement's order, in one list, whose ordering scores
// differ at full precision and are equal once rounded to float4. adjacent is how many adjacent
// pairs were read, the denominator that says how large that count is.
func divergenceCollapsedNearTies(scored []scoredSearchRow) (collapsed, adjacent int) {
	for i := 1; i < len(scored); i++ {
		before, after := scored[i-1], scored[i]
		if before.list != after.list {
			continue
		}
		adjacent++
		if divergenceScoresEqual(before, after) {
			continue
		}
		if divergenceRounded(before.first) == divergenceRounded(after.first) &&
			divergenceRounded(before.second) == divergenceRounded(after.second) {
			collapsed++
		}
	}
	return collapsed, adjacent
}

func divergenceScoresEqual(a, b scoredSearchRow) bool {
	return divergenceScore(a.first) == divergenceScore(b.first) && divergenceScore(a.second) == divergenceScore(b.second)
}

// divergenceScoreOf is a row's ordering score with a missing one apart from every number: the read
// orders NULL last, so it is no near-tie with any score. It is a value, so two of them compare.
type divergenceScoreOf struct {
	score float64
	held  bool
}

func divergenceScore(score *float64) divergenceScoreOf {
	if score == nil {
		return divergenceScoreOf{}
	}
	return divergenceScoreOf{score: *score, held: true}
}

// divergenceRoundedOf is a score as the reduced-precision merge compares it: float4, the precision
// the bm25 index itself keeps.
type divergenceRoundedOf struct {
	score float32
	held  bool
}

func divergenceRounded(score *float64) divergenceRoundedOf {
	if score == nil {
		return divergenceRoundedOf{}
	}
	return divergenceRoundedOf{score: float32(*score), held: true}
}

// singleRead reads text with the one statement alone, for the fixture's check.
func (r *divergenceRun) singleRead(t *testing.T, text string) searchBM25Read {
	t.Helper()
	ctx := t.Context()
	parameters := searchParameters{text: text, limit: searchMaxLimit, viewer: everyProjectViewer}
	tx, err := r.server.beginKeywordRead(ctx, parameters, divergenceBound)
	if err != nil {
		t.Fatalf("begin the fixture's read: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	read, err := readBM25(ctx, tx, parameters, divergenceBound)
	if err != nil {
		t.Fatalf("the fixture's read of %q: %v", text, err)
	}
	return read
}

// log writes the family's machine-readable lines, one per merge arm.
func (r divergenceReport) log(t *testing.T) {
	t.Helper()
	for _, arm := range []struct {
		name string
		divergenceArm
	}{{"full", r.full}, {"round", r.round}} {
		t.Logf("INFRA8556_DIVERGENCE family=%s arm=%s n=%d split_vs_single_frac=%.4f single_vs_single_frac=%.4f "+
			"split_vs_single_disp=%.4f single_vs_single_disp=%.4f split_vs_single_top%d_frac=%.4f single_vs_single_top%d_frac=%.4f "+
			"write_rate_requested=%.2f write_rate_achieved=%.2f writes=%d splits=%d fallbacks=%d empty=%d rows_mean=%.1f "+
			"collapsed_near_ties=%d adjacent_pairs=%d row_set_differs=%d",
			r.family, arm.name, arm.searches,
			arm.fraction(arm.differs), r.single.fraction(r.single.differs),
			arm.meanDisplacement(), r.single.meanDisplacement(),
			divergenceTopRows, arm.fraction(arm.headDiffers), divergenceTopRows, r.single.fraction(r.single.headDiffers),
			r.rateRequested, r.rateAchieved, r.writes, r.splits, r.fallbacks, r.empty, r.meanRows(),
			r.collapsed, r.adjacent, arm.rowDiffers)
	}
	// A search that fell back costs the family nothing, since another ran in its place
	// (divergenceRun.measure); a family that could not reach its n of compared searches, because
	// its queries answered nothing or because it never split, compared too little to read as a
	// zero.
	if r.splits < r.n {
		t.Errorf("family %s: %d of %d searches compared a split read (%d answered no row, %d reserved no extra connection and ran the one statement)",
			r.family, r.splits, r.n, r.empty, r.fallbacks)
	}
	if r.writeErrors > 0 {
		t.Errorf("family %s: the writer failed %d times, so its rate is not the rate the reads ran under", r.family, r.writeErrors)
	}
}

func (r divergenceReport) meanRows() float64 {
	if r.splits == 0 {
		return 0
	}
	return float64(r.rows) / float64(r.splits)
}

// divergenceWriter changes search_items rows holding the queries' words at a requested rate, on a
// pool of its own so it never takes a connection a split read's kind scan waits for. Its rows are
// its own: it inserts, updates and deletes rows under ids of its own, so the corpus's rows stay as
// they are, and a row it writes after a search's snapshot is in no read's answer and moves only
// the index's statistics, which is what this measurement is about.
type divergenceWriter struct {
	pool  *pgxpool.Pool
	words []string

	mu      sync.Mutex
	running bool
	halt    chan struct{}
	done    chan struct{}
	writes  int
	errors  int
	started time.Time
	ran     time.Duration
	ids     []string
	next    int
}

func newDivergenceWriter(t *testing.T, databaseURL string) *divergenceWriter {
	t.Helper()
	config, err := store.PoolConfig(databaseURL)
	if err != nil {
		t.Fatalf("read the writer's pool configuration: %v", err)
	}
	config.MaxConns = 2
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatalf("open the writer's pool: %v", err)
	}
	testcleanup.Add(t, func() {
		// The rows the writer left are its own, named by their id, and the corpus is disposable;
		// it still takes them back, so a reader of the dump afterwards sees the corpus it restored.
		if _, err := pool.Exec(context.Background(), "delete from search_items where id like $1", divergenceFixturePrefix+"-%"); err != nil {
			t.Logf("take the writer's rows back: %v", err)
		}
		pool.Close()
	})
	return &divergenceWriter{pool: pool}
}

// divergenceWriterRing is how many rows the writer keeps in the corpus at once: it deletes its
// oldest row once it holds more, so its own population does not grow through a long family. Until
// it is full the writer inserts and updates in turn, the shape production's own writes have (23
// inserts and 26 updates over 120 s on 2026-12-21, no delete), and deletes after it.
const divergenceWriterRing = 512

// divergenceWriterWords is each word of queries, once, in the order the queries hold them: the
// words the writer's rows must hold for its writes to move the statistics these searches read.
func divergenceWriterWords(queries []string) []string {
	seen := make(map[string]bool, len(queries))
	words := make([]string, 0, len(queries))
	for _, query := range queries {
		for word := range strings.SplitSeq(query, " ") {
			if word != "" && !seen[word] {
				seen[word] = true
				words = append(words, word)
			}
		}
	}
	return words
}

func (w *divergenceWriter) start(t *testing.T, rate float64, queries []string) {
	t.Helper()
	if rate <= 0 {
		t.Fatalf("the writer's rate is %v; want rows a second above zero", rate)
	}
	w.mu.Lock()
	if w.running {
		w.mu.Unlock()
		t.Fatal("the writer is already running")
	}
	w.running, w.halt, w.done, w.writes, w.errors, w.started = true, make(chan struct{}), make(chan struct{}), 0, 0, time.Now()
	w.words = divergenceWriterWords(queries)
	halt, done := w.halt, w.done
	w.mu.Unlock()
	interval := time.Duration(float64(time.Second) / rate)
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-halt:
				return
			case <-ticker.C:
				w.write()
			}
		}
	}()
}

// stop ends the writer and answers the rate it achieved, the rows it changed and how many of its
// statements failed. The rate is measured, from its own start and end, never the rate it was asked
// for.
func (w *divergenceWriter) stop(t *testing.T) (achieved float64, writes, errors int) {
	t.Helper()
	w.mu.Lock()
	if !w.running {
		w.mu.Unlock()
		t.Fatal("the writer is not running")
	}
	w.running = false
	halt, done := w.halt, w.done
	w.ran = time.Since(w.started)
	w.mu.Unlock()
	close(halt)
	<-done
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.ran > 0 {
		achieved = float64(w.writes) / w.ran.Seconds()
	}
	return achieved, w.writes, w.errors
}

// write makes one change: an insert, an update of a row it inserted, or a delete of its oldest,
// each holding a word the measured queries ask for, so the statistics the query's own terms are
// scored on move.
func (w *divergenceWriter) write() {
	w.mu.Lock()
	word := divergenceFixturePrefix
	if len(w.words) > 0 {
		word = w.words[w.next%len(w.words)]
	}
	id := fmt.Sprintf("%s-%d", divergenceFixturePrefix, w.next)
	held := slices.Clone(w.ids)
	turn := w.next
	w.next++
	w.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	text := fmt.Sprintf("%s %s the keeper logs the tide at dawn and files the roster of the watch.", word, word)
	var err error
	var wrote, took string
	switch {
	case len(held) >= divergenceWriterRing:
		took = held[0]
		_, err = w.pool.Exec(ctx, "delete from search_items where kind = 'comment' and id = $1", took)
	case turn%2 == 1 && len(held) > 0:
		_, err = w.pool.Exec(ctx, `
			update search_items set text = $2, search = to_tsvector('english', $2), written_at = now()
			 where kind = 'comment' and id = $1`, held[len(held)-1], text)
	default:
		wrote = id
		_, err = w.pool.Exec(ctx, `
			insert into search_items (kind, id, project_key, written_at, node_kind, node_id, name, text, search)
			 values ('comment', $1, null, now(), 'comment', $1, '', $2, to_tsvector('english', $2))`, id, text)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if err != nil {
		w.errors++
		return
	}
	w.writes++
	if wrote != "" {
		w.ids = append(w.ids, wrote)
	}
	if took != "" {
		w.ids = w.ids[1:]
	}
}

func divergenceInt(t *testing.T, name string, byDefault int) int {
	t.Helper()
	value := os.Getenv(name)
	if value == "" {
		return byDefault
	}
	read, err := strconv.Atoi(value)
	if err != nil || read <= 0 {
		t.Fatalf("%s is %q; want a whole number above zero", name, value)
	}
	return read
}

func divergenceFloat(t *testing.T, name string, byDefault float64) float64 {
	t.Helper()
	value := os.Getenv(name)
	if value == "" {
		return byDefault
	}
	read, err := strconv.ParseFloat(value, 64)
	if err != nil || read <= 0 {
		t.Fatalf("%s is %q; want a number above zero", name, value)
	}
	return read
}
