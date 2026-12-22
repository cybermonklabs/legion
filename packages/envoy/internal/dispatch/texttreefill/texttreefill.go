// Package texttreefill is the background pass that gives every stored text written before its
// display tree was stored one, and the retention that keeps the versions read by this build and
// the build that served before it, and the two newest table versions as well while the build
// before it is not known (retainBoundQuery).
//
// Every path of the server that stores a text but a document version stores that text's display
// tree beside it (api/text_trees.go, architecture/importer.go), so a read of it copies the stored
// bytes instead of reading the markdown again. Four sets of texts have no row even so: the ones
// written before their path stored trees; the lens catalogue's, which its migrations and
// `envoy-dispatch lens-kind-add` write with no tree; a document's versions, whose write stores no
// tree (docs/ledger.go); and, after a parser change raises pmdoc.DisplayTreeVersion, every text
// there is, since a stored tree is served only at the version that stored it. A read of one of
// those still reads the markdown and stores what it read, which is the fallback this pass does not
// touch; what the pass adds is that no reader has to be the first to open a text written before
// the pass's time bound for its tree to exist. A version written after that bound gets its tree
// from its first display read, or from the pass after the next raise.
//
// Each text is stored in the display mode its reader is shown it in (texttrees.ModeOfKind): a
// comment's, a message's and a broadcast's body in pmdoc.DisplayBody, which drops the HTML
// comments a document keeps, and every other kind in pmdoc.DisplayLatest. Only a version's first
// pass reads every stored text, so a new display mode raises pmdoc.DisplayTreeVersion: that raise
// is what gives the texts stored before the mode existed their trees in it.
//
// A version's pass runs once (fillVersion returns at once for a version openCursor reads as done),
// so a stored text that holds no tree at a version whose pass has run gets one from this pass only
// at the next raise of pmdoc.DisplayTreeVersion. Until then a read that answers the whole text
// stores its tree, the fallback above: the results read of an issue does so for a result's
// observed text (api/results.go), and the lens read, the constraint list and the block schema
// read, with `Dispatch-Trees: 1`, for the node model's texts in graph_nodes. No read answers a
// run's words whole, so those wait for that raise.
//
// It is a package of its own for the reason texttrees is: the texts it reads back belong to api
// (comments, messages, broadcasts, asks, reviews, results and node-model texts), to docs (document
// versions) and to architecture (component prose), and no one of those three can import the
// other two. It reads the rows directly, which also reaches texts no API list answers.
package texttreefill

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/poolguard"
)

// fillLease names the lease one pass runs under, and fillPeriod the period one pass serves
// (duty.Exclusive): a pass reads every stored text that has no tree at this build's display
// parser version, so two envoy-dispatch processes filling, or one filling again after a restart,
// inside one aligned hour would be that whole reading twice. The period is also what paces the
// retention, which runs on every tick once this build's fill has finished.
const (
	fillLease  = "text-tree-fill"
	fillPeriod = time.Hour
)

// fillWorkers is how many of the batch's texts are read for display at once. A reading is the
// markdown parse this pass exists to spare a reader, and it is CPU the process owes its requests
// first: the pass takes a processor only where the process has one to spare, which is one worker
// on the pod the deployment's default gives it (appCpu "1", infra/gcp/dispatch.go, so
// GOMAXPROCS is 1), one on a two-core pod, and two on any pod with three cores or more - never
// more than two, which is also the number of connections its pool holds (PoolSize).
var fillWorkers = min(2, max(1, runtime.GOMAXPROCS(0)-1))

// PoolSize bounds the pool the background display tree fill reads and writes through
// (PoolPurpose). A pass reads its next batch of texts only once the batch before it has been
// stored, and stores a batch with at most two readings in flight (fillWorkers, which is fewer on a
// pod with fewer than three cores), so two connections are every connection it can use.
const PoolSize = 2

// PoolPurpose is where the background display tree fill takes its connections: the reads that take
// a batch's rows and texts by key, the count of the rows left that a pass makes as it begins, the
// inserts of the trees and the retention's detaches and drops of partitions. The fill is
// housekeeping that runs for hours - its first pass of a version ends only once every stored text
// has a tree - so on the shared pool it would hold a connection every request reads through for
// that whole time, and on the compaction pool (docs.CompactionPurpose) it would queue a document's
// fold behind a batch of markdown readings. Run opens it beside the shared pool and closes it when
// it returns. Unlike the rooms and compaction pools it is inside the nested-acquire guard, because
// the fill reaches it through a store.Pool and stores its trees through texttrees.Table, which
// takes one: the fill drains each batch's cursor before it stores anything, so it never asks for a
// second connection while it holds one. That store.Pool serves under the shared pool's decorators
// (store.WithSameDecorators). For the same reason a test process's connection budget keeps it at
// one connection at least (store.Purpose.MinSize). Its partitions are made and checked against the
// database's one set of the display-tree versions known to have a partition of text_trees, which
// Run is given (store.TextTreeVersions).
var PoolPurpose = store.Purpose{Name: "display tree fill", Size: PoolSize, MinSize: 1, Settings: map[string]string{
	"statement_timeout": strconv.FormatInt(store.StatementTimeout(StatementTimeout).Milliseconds(), 10),
}}

// StatementTimeout is the statement_timeout of every connection of the fill's pool (PoolPurpose),
// sent in each connection's startup message as a bare number of milliseconds, which Postgres holds
// each of the fill's statements to and ends with 57014 past it. The reads that take a batch's rows
// and texts by key and the inserts of the trees are each sized to take seconds (fillBatch and
// fillChunk), so one still running after a minute is one the database is too loaded to answer, and
// the pass that sent it is better ended - its next tick starts again at its cursor - than left
// holding a backend for as long as the load lasts. The count of the rows left that a pass makes as
// it begins grows with the tables instead (rowsLeft): one past the minute is logged as a warning
// and the pass goes on without it. The retention sets its own bounds: on a detach, 14 s on each
// lock wait and 55 s on the statement, set on its connection and reset to this one after it
// (store's withDetachTimeouts), and 10 min on a DROP, local to its transaction
// (store.DropTextTreePartitionsBelow). The requests' reads and stores of trees run on the shared
// pool, which this does not bound.
const StatementTimeout = time.Minute

// fillChunk is how many texts one worker reads and stores in one statement. The chunk is the unit
// the workers balance on: a batch split in two halves would leave one worker holding the half
// that happened to carry the 3 MB document versions, and a chunk per text would be a round trip
// per text. Fifty of them is an insert of a couple of megabytes at the corpus's average length.
const fillChunk = 50

// fillBatch is how many rows that hold stored texts one batch takes. A batch holds its texts in
// memory while they are read, and the corpus averages 41 KB a text, so a large one holds hundreds
// of megabytes; a small one pays a statement per kind it reads and a cursor write for every few
// texts. A thousand is about 41 MB of markdown. The limit bounds the rows returned, but not the
// work of findingSource, whose lookup may examine every finding for each batch.
//
// It is a variable only so a test can make a pass take several batches over a handful of texts.
var fillBatch = 1000

// progressEvery bounds the fill's progress line to one each 30 s of the pass's time, the keyword
// fill's bound on its own (textversions' progressEvery).
const progressEvery = 30 * time.Second

// The lines the fill logs while it works: as it begins and as it goes. pass logs the last line.
const (
	fillBeganMessage    = "dispatch: display tree fill began"
	fillProgressMessage = "dispatch: display tree fill progress"
)

// pacer is how the fill spends the database's time: each batch is timed on now, from the moment
// the rest before it ended, and followed by a rest as long as it ran, so it works at most half of
// the time it runs for, the keyword fill's pace (textversions' filler.rest). A batch holds at most
// fillWorkers connections at once, so the fill takes at most that many backends for half of its
// time, which is one backend's time at two workers. A batch the database is slow to answer, because
// it is loaded by anything else, is followed by a rest as long, so under load the pass does less
// work a second rather than taking more of the database's time. Where it stands goes to logger.
// The retention reads no row and needs no pace (retain).
type pacer struct {
	now    func() time.Time
	rest   func(ctx context.Context, d time.Duration) error
	logger *slog.Logger
}

// newPacer is the pace on c, logging to logger: batches timed on c.Now, and rests waited on
// c.Sleep, which ends with ctx.
func newPacer(c clock.Clock, logger *slog.Logger) pacer {
	return pacer{now: c.Now, rest: c.Sleep, logger: logger}
}

// The kinds of row that hold a stored text, one per write path: comments and messages
// (api/comment_create.go, api/messages.go), broadcasts (api/broadcasts.go), asks - the question,
// each option's label and description, the text of the answer and the reason of the resolution
// (api/asks.go, api/ask_transitions.go) - document versions (docs/ledger.go), review reasons
// (api/reviews.go), a result's observed text (api/results.go) and component prose
// (architecture/importer.go). Each of those writes stores its texts' trees but a document
// version's, whose tree the first display read of it stores (api/text_trees.go). The first three
// are bodies, whose trees are stored in the body mode (texttrees.ModeOfKind).
//
// The last six are rows of graph_nodes, each named by the kind the graph addresses it by, whose
// texts are read in the latest mode: a risk, a constraint, a lens, a run of the command bar (an
// interaction) and a lens kind, each holding its texts in its row's attributes
// (nodeTextAttributes; api/reasoning_routes.go, api/constraint_routes.go, api/going.go, and the
// lens catalogue's migrations and graphstore.AddLensKind), and a finding of a lens, found from its
// lens through its part_of tuple, whose text is the newest value of its `text` tuple
// (findingSource, refs.FindingTextSQL; api/reasoning_routes.go).
const (
	kindComment     = "comment"
	kindMessage     = "message"
	kindBroadcast   = "broadcast"
	kindAsk         = "ask"
	kindVersion     = "version"
	kindReview      = "review"
	kindResult      = "result"
	kindComponent   = "component"
	kindRisk        = graphstore.KindRisk
	kindConstraint  = graphstore.KindConstraint
	kindLens        = graphstore.KindLens
	kindInteraction = graphstore.KindInteraction
	kindLensKind    = graphstore.KindLensKind
	kindFinding     = graphstore.KindLensBlock
)

// treeSource is one kind of row that holds stored texts, as the pass walks it: by keyset over the
// table's primary key, the one index every such table has. No time index covers all rows the pass
// reads. The cursor narrows the primary-key range for ordinary sources. For findingSource the
// planner may instead build the full set of findings from lenses and probe once per finding on
// every batch; the cursor then filters those probes rather than pruning the set.
// The pass walks the kinds in treeSources' order and records its kind and last key in
// text_tree_rebuild (after_owner and after_id, migration 20261210035042).
//
// A row is left out where its text is empty, which has no tree and no row to fill
// (pmdoc.DisplayJSON), and where it was written at or after the pass's time bound $1
// (text_tree_rebuild.through): the write that stored such a row stored its tree - but for a
// document version, whose write stores none and whose first display read stores it - and a pass
// of the release before that moved the bound down stored every row it passed. Components carry no
// time of their own - an import replaces a project's whole set - so their bound is the import's,
// and their key is a pair.
type treeSource struct {
	kind string
	// columns are what a batch reads of each row: the owner part of its key ('' for every kind
	// but a component), the rest of its key, both as text, and then what scan reads its texts
	// from. Reading the texts in the statement that picks the rows costs no sort over the
	// markdown: the index gives the order and the limit stops the read.
	columns, from, filter string
	// key is the primary key in its index's order, and after the rows past the last key stored:
	// past $2, or past the pair ($2, $3) where pair is set. Each names its table's columns by the
	// row's alias, stored, because an order by of a bare name takes the output column of that name
	// first: `order by id` beside `id::text` in columns would sort by the text, which no index
	// holds and which a collation can order otherwise than the key.
	key, after string
	pair       bool
	// scan reads one row's key and the texts it holds.
	scan func(rows pgx.Rows) (owner, id string, texts []string, err error)
	// firstQuery reads the first $2 rows of the kind, afterQuery the rows past the key, at most
	// the last parameter's count, and the two counts the rows each would read with no limit.
	firstQuery, afterQuery, countFirstQuery, countAfterQuery string
}

// nodeTextAttributes names the text attributes answered by node-model readers.
var nodeTextAttributes = map[string][]string{
	kindRisk:        {graphstore.AttributeHeading, graphstore.AttributeEarlyWarning, graphstore.AttributePrevention},
	kindConstraint:  {graphstore.AttributeStandard, graphstore.AttributeReference, graphstore.AttributeMeasurement, graphstore.AttributeValue, graphstore.AttributeTakenWhere},
	kindLens:        {graphstore.AttributeVerdict},
	kindInteraction: {graphstore.AttributeWords},
	kindLensKind:    {graphstore.AttributeWords},
}

// nodeSource walks a fixed graph kind by the id suffix of its (kind, id) primary key.
func nodeSource(kind string) treeSource {
	attributes := nodeTextAttributes[kind]
	quoted := make([]string, 0, len(attributes))
	for _, attribute := range attributes {
		quoted = append(quoted, "'"+attribute+"'")
	}
	keys := `array[` + strings.Join(quoted, ",") + `]::text[]`
	texts := `array(select held.value from jsonb_each_text(stored.attributes) held where held.key = any(` + keys + `) and held.value <> '')`
	return treeSource{kind: kind, columns: `'', stored.id, ` + texts, from: `graph_nodes stored`,
		filter: `stored.kind = '` + kind + `' and stored.made_at < $1 and cardinality(` + texts + `) > 0`,
		key:    `stored.id`, after: `stored.id > $2::text`, scan: scanNodeTexts}
}

// findingSource finds findings through lenses and their part_of tuples. Under the database's
// collation no graph_nodes index serves FindingIDSQL's id-prefix test alone, so that test would
// walk every block node, including document blocks. The prefix test remains as a guard over the
// nodes found through the tuples. The planner can build that entire set and probe each finding on
// every batch, even past the last cursor; the batch limit does not bound that work.
func findingSource() treeSource {
	text := refs.FindingTextSQL("stored")
	filter := `stored.kind = '` + refs.BlockNodeKind + `' and stored.id in (
		select placed.from_id from graph_nodes lens
		join graph_tuples placed on placed.to_kind = '` + graphstore.KindLens + `' and placed.to_id = lens.id
		 and placed.kind = '` + graphstore.TuplePartOf + `' and placed.from_kind = '` + refs.BlockNodeKind + `'
		 and placed.to_kind <> '` + graphstore.KindValue + `'
		where lens.kind = '` + graphstore.KindLens + `'
	) and ` + graphstore.FindingIDSQL("stored.id") + ` and ` + text + ` <> '' and stored.made_at < $1`
	return treeSource{kind: kindFinding, columns: `'', stored.id, ` + text, from: `graph_nodes stored`,
		filter: filter, key: `stored.id`, after: `stored.id > $2::text`, scan: scanText}
}

func scanNodeTexts(rows pgx.Rows) (owner, id string, texts []string, err error) {
	err = rows.Scan(&owner, &id, &texts)
	return
}

// treeSources is every kind of row that holds stored texts, in the order the pass walks them.
var treeSources = withTreeStatements([]treeSource{
	textSource(kindComment, "comments", "body"),
	textSource(kindMessage, "messages", "body"),
	textSource(kindBroadcast, "broadcasts", "body"),
	{kind: kindAsk, columns: `'', stored.id::text, stored.question, stored.options, stored.answer, stored.resolution`,
		from: `asks stored`, filter: `stored.created_at < $1`,
		key: `stored.id`, after: `stored.id > $2::uuid`, scan: scanAsk},
	versionSource(),
	textSource(kindReview, "artifact_reviews", "reason"),
	textSource(kindResult, "check_results", "observed"),
	{kind: kindComponent, columns: `stored.project_key, stored.id, stored.prose`,
		from:   `components stored join architecture_snapshots snapshot on snapshot.id = stored.snapshot_id`,
		filter: `stored.prose <> '' and snapshot.imported_at < $1`,
		key:    `stored.project_key, stored.id`, after: `(stored.project_key, stored.id) > ($2, $3)`,
		pair: true, scan: scanText},
	nodeSource(kindRisk),
	nodeSource(kindConstraint),
	nodeSource(kindLens),
	nodeSource(kindInteraction),
	nodeSource(kindLensKind),
	findingSource(),
})

// textSource is the source of a kind whose rows each hold one text, in column, keyed by a uuid id,
// and timed by created_at. The filter's test against the empty string leaves out a null text
// with an empty one, because a comparison with null is never true.
func textSource(kind, table, column string) treeSource {
	return treeSource{kind: kind, columns: `'', stored.id::text, stored.` + column, from: table + ` stored`,
		filter: `stored.` + column + ` <> '' and stored.created_at < $1`,
		key:    `stored.id`, after: `stored.id > $2::uuid`, scan: scanText}
}

// versionSource is the source of document versions, the one kind whose text this pass reads
// through the accessor: a version is one that holds document text (versions.IsDocument) of more
// than no bytes (versions.DocumentSizeOf), which reads the row's size and not its text, and its
// text is read with versions.TextOf, which answers a whole row's and a delta row's alike. It is
// keyed and timed as textSource's sources are.
func versionSource() treeSource {
	return treeSource{kind: kindVersion, columns: `'', stored.id::text, ` + versions.TextOf("stored"), from: `artifact_versions stored`,
		filter: versions.IsDocument("stored") + ` and ` + versions.DocumentSizeOf("stored") + ` > 0 and stored.created_at < $1`,
		key:    `stored.id`, after: `stored.id > $2::uuid`, scan: scanText}
}

// withTreeStatements sets each source's statements from its parts and answers the sources.
func withTreeStatements(sources []treeSource) []treeSource {
	for at := range sources {
		source := &sources[at]
		limit := "$3"
		if source.pair {
			limit = "$4"
		}
		read := `select ` + source.columns + ` from ` + source.from + ` where ` + source.filter
		source.firstQuery = read + ` order by ` + source.key + ` limit $2`
		source.afterQuery = read + ` and ` + source.after + ` order by ` + source.key + ` limit ` + limit
		count := `select count(*) from ` + source.from + ` where ` + source.filter
		source.countFirstQuery = count
		source.countAfterQuery = count + ` and ` + source.after
	}
	return sources
}

// treeSourceAt is the place in treeSources of kind; the empty kind, a pass that has stored no
// batch by key, is the first.
func treeSourceAt(kind string) (int, error) {
	if kind == "" {
		return 0, nil
	}
	at := slices.IndexFunc(treeSources, func(source treeSource) bool { return source.kind == kind })
	if at < 0 {
		return 0, fmt.Errorf("the display tree fill's cursor names %q, no kind of row this build reads", kind)
	}
	return at, nil
}

// RecordBuild records this build before it serves or runs a retention pass. Every start refreshes
// its version and start time, so a rollback is the newest build when the next deploy begins. It
// then records each build of unknown version that served (recordUnknownBuilds), so a release that
// does not record itself is known as the build before this one even when none of its processes
// runs beside this one.
func RecordBuild(ctx context.Context, pool *store.Pool, commit string) error {
	if _, err := pool.Exec(ctx, `insert into text_tree_builds (build_commit, version) values ($1, $2)
		on conflict (build_commit) do update set version = excluded.version, last_started = now()`, commit, pmdoc.DisplayTreeVersionNow()); err != nil {
		return err
	}
	return recordUnknownBuilds(ctx, pool)
}

// recordUnknownBuildsQuery records each build with no recorded version that served, as a
// text_tree_builds row whose version is null: a release that predates text_tree_builds, as after
// a rollback to one. A row with a recorded version is never touched, and a later sighting moves an
// unknown build's last_started only forward, writing no row whose start would not move, since a
// boot and every hourly pass record again. It takes such builds from two records:
//   - server_build_announcements, where every server process of every release since the registry
//     (internal/dispatch/startup's announcer, this release's and the ones before it) writes the
//     commit the whole fleet serves, once it serves it alone and the latest row names another;
//     rows are never deleted. Its last_started is its latest announced_at. This is what records a
//     build whose processes all stopped before this one started: a one-pod stack's Recreate roll,
//     or a deploy through the stop path at zero replicas.
//   - server_processes, for a build in the fleet that no announcement names yet, such as one still
//     rolling beside another. Its last_started is when its newest process in the fleet started. A
//     process is in the fleet while its row has heartbeated within $1 seconds of the database's
//     now(): store.OwnerLockLegacyWindow, the window in which processes.EarlierLegionIntake and
//     the owner lock count a process of an earlier build. It is wider than processes.LiveWindow,
//     so a heartbeat that lapses while the database is loaded does not hide a build that still
//     serves; the row of a process that died counts only until its heartbeat is that old.
const recordUnknownBuildsQuery = `
	insert into text_tree_builds (build_commit, version, last_started)
	select served.commit, null, max(served.started)
	  from (
	    select a.commit, a.announced_at as started from server_build_announcements a
	    union all
	    select p.commit, p.started_at from server_processes p
	     where p.heartbeat_at > now() - make_interval(secs => $1)
	  ) served
	 where not exists (select from text_tree_builds b where b.build_commit = served.commit and b.version is not null)
	 group by served.commit
	on conflict (build_commit) do update set last_started = excluded.last_started
	 where text_tree_builds.version is null and excluded.last_started > text_tree_builds.last_started`

// recordUnknownBuilds runs recordUnknownBuildsQuery over the fleet's window.
func recordUnknownBuilds(ctx context.Context, pool *store.Pool) error {
	if _, err := pool.Exec(ctx, recordUnknownBuildsQuery, store.OwnerLockLegacyWindow.Seconds()); err != nil {
		return fmt.Errorf("record the builds of unknown display tree version that served: %w", err)
	}
	return nil
}

// Run fills the display trees of the stored texts that have none at this build's display parser
// version, and then retains the versions retainBoundQuery keeps, once an aligned hour across every
// process that serves the database and across restarts (duty.Exclusive, fillLease), at the pace
// newPacer gives it on the wall clock, logging to the default logger. It runs until ctx ends, on a
// pool of its own beside pool (PoolPurpose) at the size budget gives it, which it closes as it
// returns, making and checking partitions against versions, the database's set of ensured versions.
//
// Its ticks are duty.RunLeased's, a ticker's of fillPeriod, the first at the moment it starts: a
// deploy that ships a parser change begins storing the new version's trees as soon as a process
// of it boots, because the pass keys on pmdoc.DisplayTreeVersionNow and finds no finished row for
// it. A pass that runs longer than the period - the first one over a filled database does, since
// it ends only when every text is stored - holds the lease for its whole length, and the ticks it
// overran are dropped. leases is required, as it is of every leased loop.
//
// A process that must not fill - DISPATCH_TEXT_TREE_FILL=off, which cmd/dispatch reads at boot -
// does not call Run. A pass it would have run is left where its cursor stands, and the next
// process that runs Run takes the batch past that cursor.
func Run(ctx context.Context, pool *store.Pool, versions *store.TextTreeVersions, budget store.Budget, leases duty.Leases, commit string) {
	ctx = poolguard.WithTransactionTracking(ctx)
	purpose := store.NewPurposePool(pool, budget.Of(PoolPurpose))
	defer purpose.Close()
	pace := newPacer(clock.Real(), slog.Default())
	duty.RunLeased(ctx, leases, fillLease, fillPeriod, duty.TickAtStart, func(ctx context.Context) {
		pass(ctx, pool, versions, purpose, pace, commit)
	})
}

// pass is one tick: the fill, and then, once the fill of this build's version has finished, the
// retention. A pass whose fill is unfinished - stopped, failed, or cut short by ctx - leaves every
// version where it is, and a version is dropped only once the version this build reads has a tree
// of every stored text. Every tick after the fill has finished runs the retention, because it is a
// deploy of another build and not this pass's own work that leaves a version behind. It works
// through purpose, under shared's decorators, and with versions, the database's set of ensured
// display-tree versions.
func pass(ctx context.Context, shared *store.Pool, versions *store.TextTreeVersions, purpose *store.PurposePool, pace pacer, commit string) {
	opened, err := purpose.Open()
	if err != nil {
		pace.logger.Error("dispatch: display tree fill could not open its pool", "error", err)
		return
	}
	fill := store.NewPool(opened, store.WithSameDecorators(shared))
	version := pmdoc.DisplayTreeVersionNow()
	// The partition of this build's version is made, and repaired where a newer build's retention
	// left it detach-pending, before the pass's first store: a store never repairs one
	// (store.InsertTextTrees), since its FINALIZE waits for every older snapshot in the database.
	// A repair another process holds the partition key for ends this pass, logged at INFO as an
	// expected skip: that process repairs the partition, and the next pass tries again.
	if err := store.EnsureTextTreePartition(ctx, fill, versions, version); err != nil {
		switch {
		case ctx.Err() != nil:
		case errors.Is(err, store.ErrTextTreePartitionRepairBusy):
			pace.logger.Info("dispatch: display tree fill skipped its pass: another process holds the display tree partition key, repairing the partition of its version", "error", err, "version", version)
		default:
			pace.logger.Error("dispatch: display tree fill could not make the partition of its version", "error", err, "version", version)
		}
		return
	}
	started := pace.now()
	done, err := fillVersion(ctx, fill, versions, version, pace)
	if err != nil {
		if ctx.Err() == nil {
			pace.logger.Error("dispatch: display tree fill", "error", err, "version", version,
				"rows", done.rows, "texts", done.texts, "batches", done.batches)
		}
		return
	}
	if done.batches > 0 {
		pace.logger.Info("dispatch: display tree fill", "version", version, "rows", done.rows, "texts", done.texts,
			"batches", done.batches, "finished", done.finished, "seconds", pace.now().Sub(started).Seconds(),
			"rested_seconds", done.rested.Seconds())
	}
	if !done.finished {
		return
	}
	retained, err := retain(ctx, fill, version, commit)
	switch {
	case err != nil && ctx.Err() == nil:
		pace.logger.Error("dispatch: display tree retention", "error", err, "version", version,
			"kept_from", retained.keptFrom, "partitions", retained.dropped, "skipped", retained.skipped)
	case len(retained.dropped) > 0 || len(retained.skipped) > 0 || retained.cursors > 0:
		pace.logger.Info("dispatch: display tree retention dropped older versions",
			"version", version, "kept_from", retained.keptFrom, "partitions", retained.dropped,
			"skipped", retained.skipped, "cursors", retained.cursors)
	}
}

// filled is what one call of fillVersion did: the rows that hold stored texts it took and the
// texts it read back from them and stored the trees of, the batches it took them in, how long it
// rested between them, and whether it reached the end of the corpus rather than being stopped. An
// ask's row holds several texts, every other row one. texts counts the texts the pass took, not
// the rows it wrote: a text whose row another process wrote meanwhile is one this pass took and
// the insert dropped.
type filled struct {
	rows     int
	texts    int
	batches  int
	rested   time.Duration
	finished bool
}

// fillVersion stores the display tree of every stored text that has none at version, kind by kind
// and key by key (treeSources), until it runs out of texts, ctx ends, or a rest of pace's ends with
// an error. Each batch is followed by a rest as long as it ran (pacer), the last one included, so a
// retention that follows the fill starts a rest after the fill's last batch; the reading of the
// cursor and the count of the rows left are the first batch's work. It logs once as it begins,
// with the rows left past the cursor, and then at most once each progressEvery
// (fillProgressMessage).
//
// The cursor is the pass's row of text_tree_rebuild: its time bound, through, and the kind and the
// last key it stored, so a process that starts again after a restart, a deploy or a shutdown takes
// the next batch past that key instead of reading the whole corpus again. A text written while the
// pass runs is at or after the bound and no batch of this pass takes it: the write that stored it
// stored its tree, and a write by a process of the build before this one - which a rolling deploy
// runs beside it - is stored by the first read of it, exactly as it was before this pass existed.
func fillVersion(ctx context.Context, fill *store.Pool, versions *store.TextTreeVersions, version int, pace pacer) (filled, error) {
	began := pace.now()
	at, err := openCursor(ctx, fill, version)
	if err != nil {
		return filled{}, err
	}
	if at.done {
		return filled{finished: true}, nil
	}
	progress := fillProgress{pace: pace, version: version, began: began, logged: began, left: -1}
	if progress.left, err = rowsLeft(ctx, fill, at); err != nil {
		if ctx.Err() != nil {
			return filled{}, nil
		}
		pace.logger.Warn("dispatch: display tree fill could not count the rows left", "version", version, "error", err)
		progress.left = -1
	}
	pace.logger.Info(fillBeganMessage, append([]any{"version", version, "through", at.through, "kind", at.kind},
		progress.leftAttrs(0, 0)...)...)
	table := texttrees.New(fill, versions)
	var done filled
	started := began
	for {
		if ctx.Err() != nil {
			return done, nil
		}
		batch, err := fillOneBatch(ctx, fill, table, version, at)
		done.texts += batch.texts
		if err != nil {
			return done, err
		}
		done.rows += batch.rows
		done.batches++
		done.finished = batch.next.done
		ended := pace.now()
		progress.log(ended, done)
		took := ended.Sub(started)
		if err := pace.rest(ctx, took); err != nil {
			return done, nil
		}
		done.rested += took
		if done.finished {
			return done, nil
		}
		at = batch.next
		started = pace.now()
	}
}

// fillProgress is where one fillVersion stands for its lines: when it began and last logged, and
// the rows that held a stored text past its cursor as it began, -1 where it could not count them.
type fillProgress struct {
	pace          pacer
	version       int
	began, logged time.Time
	left          int64
}

// log writes the progress line at now once progressEvery has passed since the last line or the
// beginning: the rows and texts done stored, the batches, the seconds since the pass began and
// its rate over them, rests included, and the rows left with the seconds that rate leaves them.
func (p *fillProgress) log(now time.Time, done filled) {
	if now.Sub(p.logged) < progressEvery {
		return
	}
	p.logged = now
	seconds := now.Sub(p.began).Seconds()
	rate := float64(done.rows) / seconds
	p.pace.logger.Info(fillProgressMessage, append([]any{"version", p.version, "rows", done.rows, "texts", done.texts,
		"batches", done.batches, "seconds", seconds, "rows_per_second", rate, "rested_seconds", done.rested.Seconds()},
		p.leftAttrs(done.rows, rate)...)...)
}

// leftAttrs are the rows left after rows were taken, and the seconds rate leaves them, where the
// pass counted the rows at its beginning and rate is above zero: none where it could not count
// them, and the rows alone where it has no rate yet.
func (p *fillProgress) leftAttrs(rows int, rate float64) []any {
	if p.left < 0 {
		return nil
	}
	left := max(p.left-int64(rows), 0)
	if rate <= 0 {
		return []any{"rows_left", left}
	}
	return []any{"rows_left", left, "left_seconds", float64(left) / rate}
}

// cursor is where a pass stands, as its row of text_tree_rebuild holds it: the time bound its rows
// are read under, the kind it walks ("" before its first batch by key, which is the first kind)
// and the last key it stored of that kind (owner and id, "" before the kind's first row), and
// whether it has finished.
type cursor struct {
	through   time.Time
	kind      string
	owner, id string
	done      bool
}

type batched struct {
	rows  int
	texts int
	// next is the cursor the batch moved its row to.
	next cursor
}

// fillOneBatch takes the next fillBatch rows that hold stored texts past at, stores the display
// tree of each of their texts, and only then moves the cursor past them, so a process that stops
// anywhere inside the batch takes that same batch again rather than leaving a text behind it with
// no tree. Writing a row twice costs the reading and nothing else: the insert keeps the row already
// stored.
func fillOneBatch(ctx context.Context, fill *store.Pool, table texttrees.Table, version int, at cursor) (batched, error) {
	texts, rows, next, err := nextBatch(ctx, fill, at)
	if err != nil {
		return batched{next: at}, err
	}
	if err := storeTexts(ctx, table, texts); err != nil {
		return batched{next: at}, err
	}
	done := batched{rows: rows, texts: len(texts), next: next}
	if _, err := fill.Exec(ctx, `
		update text_tree_rebuild set kind = $2, after_owner = $3, after_id = $4, done = $5 where version = $1
	`, version, next.kind, next.owner, next.id, next.done); err != nil {
		return done, fmt.Errorf("move the display tree fill's cursor to %s %q: %w", next.kind, next.id, err)
	}
	return done, nil
}

// openCursor writes the pass's row for version where there is none and answers where that pass
// stands. A new row's bound is the moment it is written, not the newest text: every text written
// from then on has its tree stored by the write that stored it, so the pass has nothing to do at or
// after that moment and everything before it.
//
// It takes no lock on the row. The lease is what keeps two processes out of one pass
// (duty.Exclusive, fillLease), and a second process reading this row has already lost it.
func openCursor(ctx context.Context, fill *store.Pool, version int) (cursor, error) {
	if _, err := fill.Exec(ctx, `
		insert into text_tree_rebuild (version, through) values ($1, now()) on conflict do nothing
	`, version); err != nil {
		return cursor{}, fmt.Errorf("open the display tree fill of version %d: %w", version, err)
	}
	var at cursor
	if err := fill.QueryRow(ctx, `
		select through, coalesce(kind, ''), coalesce(after_owner, ''), coalesce(after_id, ''), done
		  from text_tree_rebuild where version = $1
	`, version).Scan(&at.through, &at.kind, &at.owner, &at.id, &at.done); err != nil {
		return cursor{}, fmt.Errorf("read the display tree fill's cursor at version %d: %w", version, err)
	}
	return at, nil
}

// rowsLeft counts the rows that hold a stored text past at: the rest of its kind past its key, and
// every row of the kinds after it, each under the bound. It is one statement a kind, and the one
// read of a pass whose cost grows with the tables rather than with a batch.
func rowsLeft(ctx context.Context, fill *store.Pool, at cursor) (int64, error) {
	first, err := treeSourceAt(at.kind)
	if err != nil {
		return 0, err
	}
	var left int64
	for index := first; index < len(treeSources); index++ {
		source := treeSources[index]
		query, args := source.countFirstQuery, []any{at.through}
		if index == first && at.id != "" {
			query, args = source.countAfterQuery, source.afterArgs(at)
		}
		var count int64
		if err := fill.QueryRow(ctx, query, args...).Scan(&count); err != nil {
			return 0, fmt.Errorf("count the rows left of %q: %w", source.kind, err)
		}
		left += count
	}
	return left, nil
}

// afterArgs are the bound and the key past which at's next rows of the source are read, the
// arguments of afterQuery but its limit, and of countAfterQuery.
func (source treeSource) afterArgs(at cursor) []any {
	if source.pair {
		return []any{at.through, at.owner, at.id}
	}
	return []any{at.through, at.id}
}

// nextBatch reads the texts of the next fillBatch rows past at, each with the mode it is stored in,
// the rows that held them and the cursor past them. It reads the cursor's kind past its key, and
// where that kind runs out before the batch is full, the next kind from its first key, and so on: a
// statement a kind it reaches, each a read of a key range of the kind's primary key. The cursor
// past the batch is the last key read, or the start of the next kind where the batch ended with a
// kind, or done where the batch ran out of kinds.
func nextBatch(ctx context.Context, fill *store.Pool, at cursor) (texts []texttrees.ModeText, rows int, next cursor, err error) {
	index, err := treeSourceAt(at.kind)
	if err != nil {
		return nil, 0, at, err
	}
	next = at
	next.kind = treeSources[index].kind
	for rows < fillBatch {
		source := treeSources[index]
		limit := fillBatch - rows
		var read int
		texts, read, next, err = readSource(ctx, fill, source, next, limit, texts)
		if err != nil {
			return nil, 0, at, err
		}
		rows += read
		if read == limit {
			break
		}
		if index++; index == len(treeSources) {
			next.done = true
			break
		}
		next.kind, next.owner, next.id = treeSources[index].kind, "", ""
	}
	return texts, rows, next, nil
}

// readSource reads at most limit rows of source past at, in key order, appends the texts they hold
// to texts in the source's mode, and answers the texts, the rows it read and at moved to the last
// key it read. It drains the rows before it answers, so no cursor of this pool is open while the
// texts are stored.
func readSource(ctx context.Context, fill *store.Pool, source treeSource, at cursor, limit int, texts []texttrees.ModeText) ([]texttrees.ModeText, int, cursor, error) {
	query, args := source.firstQuery, []any{at.through, limit}
	if at.id != "" {
		query, args = source.afterQuery, append(source.afterArgs(at), limit)
	}
	rows, err := fill.Query(ctx, query, args...)
	if err != nil {
		return nil, 0, at, fmt.Errorf("read the stored texts of %q: %w", source.kind, err)
	}
	defer rows.Close()
	mode := texttrees.ModeOfKind(source.kind)
	read := 0
	for rows.Next() {
		owner, id, held, err := source.scan(rows)
		if err != nil {
			return nil, 0, at, fmt.Errorf("read the stored texts of %q: %w", source.kind, err)
		}
		for _, text := range held {
			texts = append(texts, texttrees.ModeText{Mode: mode, Text: text})
		}
		at.owner, at.id = owner, id
		read++
	}
	if err := rows.Err(); err != nil {
		return nil, 0, at, fmt.Errorf("read the stored texts of %q: %w", source.kind, err)
	}
	return texts, read, at, nil
}

// scanText reads a row of a kind that holds one text: the owner and id of its key, and the text.
func scanText(rows pgx.Rows) (owner, id string, texts []string, err error) {
	var text string
	if err := rows.Scan(&owner, &id, &text); err != nil {
		return "", "", nil, err
	}
	return owner, id, []string{text}, nil
}

// scanAsk reads an ask's row and every stored text it holds: its question, the label and
// description of each of its options, the text of the answer it carries and the reason it was
// resolved with. The list itself is texttrees.VisitAskTexts, the one walk every path over an ask's
// texts makes (api's shapedAsk.shape is the read's), so the pass stores the trees that read answers
// and no others. The three jsonb columns are decoded here rather than read as columns because that
// is how the row holds them.
//
// A column this process cannot decode is logged and skipped, and the rest of the ask is stored:
// the pass must not stop on one row, since a pass that fails on it would take the same batch
// again on every tick and never reach the texts past it.
func scanAsk(rows pgx.Rows) (owner, id string, texts []string, err error) {
	var question string
	var options, answer, resolution []byte
	if err := rows.Scan(&owner, &id, &question, &options, &answer, &resolution); err != nil {
		return "", "", nil, err
	}
	var carried []model.AskOption
	if _, err := decodeAskPart(options, &carried); err != nil {
		slog.Warn("dispatch: display tree fill read an ask's options", "ask", id, "error", err)
		// Skipped whole, as the answer and the resolution are: a half-decoded slice holds
		// whichever options the decode reached, which is no part of what a reader is shown.
		carried = nil
	}
	var given model.AskAnswer
	var carriedAnswer *model.AskAnswer
	if _, err := decodeAskPart(answer, &given); err != nil {
		slog.Warn("dispatch: display tree fill read an ask's answer", "ask", id, "error", err)
	} else {
		carriedAnswer = &given
	}
	var resolved model.AskResolution
	var carriedResolution *model.AskResolution
	if held, err := decodeAskPart(resolution, &resolved); err != nil {
		slog.Warn("dispatch: display tree fill read an ask's resolution", "ask", id, "error", err)
	} else if held {
		carriedResolution = &resolved
	}
	return owner, id, texttrees.AppendAskTexts(nil, texttrees.AskContent{
		Question:   question,
		Options:    carried,
		Answer:     carriedAnswer,
		Resolution: carriedResolution,
	}), nil
}

// decodeAskPart decodes one of an ask's jsonb columns and reports whether the column held one:
// an unanswered ask's answer and an open ask's resolution are null, and the value it was given
// is left alone for those.
func decodeAskPart(encoded []byte, into any) (bool, error) {
	if len(encoded) == 0 || string(encoded) == "null" {
		return false, nil
	}
	return true, json.Unmarshal(encoded, into)
}

// storeTexts reads the display tree of each of texts in the mode it carries and stores it in that
// mode, fillWorkers readings at a time, in chunks of fillChunk, so a body's row is the body-mode
// row a reader of it asks for. The reading is pmdoc.DisplayTreeToStore, which fills no cache of
// this process's: the display cache holds the trees readers were served, and a pass that put its
// own 140,000 readings through it would evict every one of them. What that reading does take from
// the cache is a tree the cache already holds, which costs a reader nothing and saves this pass
// the parse of a text a reader of this process has been shown.
func storeTexts(ctx context.Context, table texttrees.Table, texts []texttrees.ModeText) error {
	if len(texts) == 0 {
		return nil
	}
	chunks := make(chan []texttrees.ModeText)
	group, groupCtx := errgroup.WithContext(ctx)
	for range fillWorkers {
		group.Go(func() error {
			for chunk := range chunks {
				if err := table.StoreModes(groupCtx, chunk); err != nil {
					return fmt.Errorf("store a batch of display trees: %w", err)
				}
			}
			return nil
		})
	}
	group.Go(func() error {
		defer close(chunks)
		for start := 0; start < len(texts); start += fillChunk {
			select {
			case chunks <- texts[start:min(start+fillChunk, len(texts))]:
			case <-groupCtx.Done():
				return nil
			}
		}
		return nil
	})
	return group.Wait()
}

// retainBoundQuery is the oldest version retention keeps. It keeps this build's version ($1) and
// the version of the build that served before it, the most recently started other build recorded
// in text_tree_builds (not $2): a rolling deploy runs both builds at once, and a rollback starts
// the older build again. While that build is not known, the bound keeps the two newest table
// versions as well: no other build is recorded, as on the first release that records builds; or
// the most recently started other build is one recordUnknownBuilds recorded with no version, a
// release that does not record itself, as after a rollback to one. It keeps them too while the
// newest fleet-wide announcement of another build names a build of unknown version: a rollback
// writes no new announcement when the latest already names it, and this build's own later
// announcement must not make that predecessor known.
// The same fallback holds while a process of an unknown build is in the fleet ($3, as in
// recordUnknownBuildsQuery), even one that started before the build that served last. A read that
// misses a deleted tree parses and stores it again. The bound never rises above this build's version.
const retainBoundQuery = `
	with fallback as (
	  select coalesce(
	    (select max(version) from text_trees where version < (select max(version) from text_trees)),
	    (select max(version) from text_trees),
	    $1::integer) as version)
	select least($1::integer,
	  coalesce(
	    (select version from text_tree_builds where build_commit <> $2 order by last_started desc, build_commit desc limit 1),
	    fallback.version),
	  case when exists (
	    select from server_processes p
	     where p.heartbeat_at > now() - make_interval(secs => $3)
	       and not exists (select from text_tree_builds b where b.build_commit = p.commit and b.version is not null))
	  then fallback.version end,
	  case when (
	    select b.version is null from server_build_announcements a
	    left join text_tree_builds b on b.build_commit = a.commit
	    where a.commit <> $2
	    order by a.seq desc limit 1)
	  then fallback.version end)
	  from fallback`

// retainCursorsQuery deletes the cursor of each version below $1, which no running build reads. A
// version's rows in the legacy partition stay until the bound passes the legacy partition's upper
// bound and retention drops it whole.
const retainCursorsQuery = `delete from text_tree_rebuild where version < $1`

// retained is what one call of retain did: the oldest version it kept, the tables it dropped and
// the ones whose drop it skipped (store.DropTextTreePartitionsBelow), and the cursors it deleted.
type retained struct {
	keptFrom         int
	dropped, skipped []string
	cursors          int64
}

// retain records the builds of unknown version in the fleet (recordUnknownBuilds), reads the
// retention bound (retainBoundQuery), drops every partition of text_trees whose versions are all
// below it (store.DropTextTreePartitionsBelow), which reads none of their rows, and then deletes the
// cursors of the versions below it. A drop the pass skipped, or a detach it did not finish, is
// taken up by the next pass, whose bound is the same.
func retain(ctx context.Context, fill *store.Pool, version int, commit string) (retained, error) {
	var done retained
	if err := recordUnknownBuilds(ctx, fill); err != nil {
		return done, err
	}
	if err := fill.QueryRow(ctx, retainBoundQuery, version, commit, store.OwnerLockLegacyWindow.Seconds()).Scan(&done.keptFrom); err != nil {
		return done, fmt.Errorf("read the oldest display tree version to keep: %w", err)
	}
	var err error
	if done.dropped, done.skipped, err = store.DropTextTreePartitionsBelow(ctx, fill, done.keptFrom); err != nil {
		return done, fmt.Errorf("drop the display tree partitions below version %d: %w", done.keptFrom, err)
	}
	tag, err := fill.Exec(ctx, retainCursorsQuery, done.keptFrom)
	if err != nil {
		return done, fmt.Errorf("drop the cursors of the display tree versions before %d: %w", done.keptFrom, err)
	}
	done.cursors = tag.RowsAffected()
	return done, nil
}
