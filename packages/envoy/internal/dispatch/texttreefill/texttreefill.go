// Package texttreefill is the background pass that gives every stored text written before its
// display tree was stored one, and the retention that keeps the text_trees table to the two
// newest display parser versions (texttrees, migration 20261105121325).
//
// Every path of the server that stores a text stores that text's display tree beside it
// (api/text_trees.go, docs/ledger.go, architecture/importer.go), so a read of it copies the stored
// bytes instead of reading the markdown again. Three sets of texts have no row even so: the ones
// written before their path stored trees; the lens catalogue's, which its migrations and
// `envoy-dispatch lens-kind-add` write with no tree; and, after a parser change raises
// pmdoc.DisplayTreeVersion, every text there is, since a stored tree is served only at the version
// that stored it. A read of one of those still reads the markdown and stores what it read, which
// is the fallback this pass does not touch; what the pass adds is that no reader has to be the
// first to open a text for its tree to exist.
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
// (comments, messages, broadcasts, asks, reviews, results and the node model's texts in
// graph_nodes), to docs (document versions) and to architecture (component prose), and no one of
// those three can import the other two. It reads the rows directly, which is also the only way to
// reach the stored texts no API list answers - a broadcast's body and a direct message's are two
// of them. It imports docs for one constant, docs.ReviewOrder, the order every read of
// artifact_reviews in this module takes its rows in, and graphstore and refs for the node store's
// kinds, attributes, test of a finding's id and reading of a finding's text.
package texttreefill

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// fillLease names the lease one pass runs under, and fillPeriod the period one pass serves
// (duty.Exclusive): a pass reads every stored text that has no tree at this build's display
// parser version, so two envoy-dispatch processes filling, or one filling again after a restart,
// inside one aligned hour would be that whole reading twice. The period is also what paces the
// retention, which runs on every tick whether or not the fill has anything left to do.
const (
	fillLease  = "text-tree-fill"
	fillPeriod = time.Hour
)

// fillWorkers is how many of the batch's texts are read for display at once. A reading is the
// markdown parse this pass exists to spare a reader, and it is CPU the process owes its requests
// first: the pass takes a processor only where the process has one to spare, which is one worker
// on the pod the deployment's default gives it (appCpu "1", infra/gcp/dispatch.go, so
// GOMAXPROCS is 1), one on a two-core pod, and two on any pod with three cores or more - never
// more than two, which is also the number of connections its pool holds
// (store.textTreePoolSize).
var fillWorkers = min(2, max(1, runtime.GOMAXPROCS(0)-1))

// fillChunk is how many texts one worker reads and stores in one statement. The chunk is the unit
// the workers balance on: a batch split in two halves would leave one worker holding the half
// that happened to carry the 3 MB document versions, and a chunk per text would be a round trip
// per text. Fifty of them is an insert of a couple of megabytes at the corpus's average length.
const fillChunk = 50

// fillBatch is how many stored texts one batch takes. Each batch costs two scans of the rows that
// hold stored texts (storedTexts), so a small batch pays those scans for every few texts; each
// also holds its texts in memory while they are read, and the corpus averages 41 KB a text, so a
// large one holds hundreds of megabytes. A thousand is about 41 MB of markdown and 141 batches
// over the corpus the change shipped against.
//
// It is a variable only so a test can make a pass take several batches over a handful of texts.
var fillBatch = 1000

// The kinds of row that hold a stored text, which is one per write path that stores a tree today:
// comments and messages (api/comment_create.go, api/messages.go), broadcasts
// (api/broadcasts.go), asks - the question, each option's label and description, the text of the
// answer and the reason of the resolution (api/asks.go, api/ask_transitions.go) - document
// versions (docs/ledger.go), review reasons (api/reviews.go), a result's observed text
// (api/results.go) and component prose (architecture/importer.go). The first three are bodies,
// whose trees are stored in the body mode (texttrees.ModeOfKind).
//
// The last six are rows of graph_nodes, each named by the kind the graph addresses it by, whose
// texts are read in the latest mode: a risk, a constraint, a lens, a run of the command bar (an
// interaction) and a lens kind, each holding its texts in its row's attributes
// (nodeTextAttributes; api/reasoning_routes.go, api/constraint_routes.go, api/going.go, and the
// lens catalogue's migrations and graphstore.AddLensKind), and a finding of a lens, found from its
// lens through its part_of tuple, whose text is the newest value of its `text` tuple
// (findingTextHeld, refs.FindingTextSQL; api/reasoning_routes.go).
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

// nodeTextAttributes is, for each kind of graph_nodes row that holds stored texts in its
// attributes, the attributes that hold them: a risk's heading, early warning and prevention, a
// constraint's standard and reference or its measurement, value and where it was taken (a
// constraint of the lens catalogue holds its kind's source and that source's reference so), a
// lens's verdict, and the words of a run and of a lens kind. Each is a text api answers with its
// tree under `Dispatch-Trees: 1`.
var nodeTextAttributes = map[string][]string{
	kindRisk: {graphstore.AttributeHeading, graphstore.AttributeEarlyWarning, graphstore.AttributePrevention},
	kindConstraint: {
		graphstore.AttributeStandard, graphstore.AttributeReference,
		graphstore.AttributeMeasurement, graphstore.AttributeValue, graphstore.AttributeTakenWhere,
	},
	kindLens:        {graphstore.AttributeVerdict},
	kindInteraction: {graphstore.AttributeWords},
	kindLensKind:    {graphstore.AttributeWords},
}

// nodeTextHeld is the SQL test that the graph_nodes row node is a row of kind holding a text in
// at least one of the attributes nodeTextAttributes names for kind: a row holding none, a lens
// with no verdict among them, is left out as an empty text of any other kind is (storedTexts).
func nodeTextHeld(kind string) string {
	held := make([]string, 0, len(nodeTextAttributes[kind]))
	for _, attribute := range nodeTextAttributes[kind] {
		held = append(held, `node.attributes->>'`+attribute+`' <> ''`)
	}
	return `node.kind = '` + kind + `' and (` + strings.Join(held, ` or `) + `)`
}

// findingTextHeld is the SQL test that the graph_nodes row node is a finding of a lens whose text
// holds something: refs.FindingTextSQL, the one reading of a finding's text, which answers the
// empty string where the finding holds none. The findings are found from the lenses, through the
// part_of tuple the finding write states from each finding's block node to its lens (api's
// writeReasoningNodes), which graph_tuples_as_of_in reads by its far end - the index of a node's
// inbound tuples, partial on the `to_kind <> 'value'` the lookup repeats: graph_nodes has no index
// that a test of a block's id prefix (graphstore.FindingIDSQL) could use under the database's
// collation, so that test alone would walk every block node, the documents' blocks among them, on
// each of a batch's two statements. Every such tuple, standing or retracted, names a finding the
// write placed, and the list holds each finding once however many it holds (in), so the rows are
// those the test of the id names; that test stays, as a guard over the rows the lookup found.
var findingTextHeld = `node.kind = '` + refs.BlockNodeKind + `' and node.id in (
			select placed.from_id
			  from graph_nodes lens
			  join graph_tuples placed on placed.to_kind = '` + graphstore.KindLens + `' and placed.to_id = lens.id
			   and placed.kind = '` + graphstore.TuplePartOf + `' and placed.from_kind = '` + refs.BlockNodeKind + `'
			   and placed.to_kind <> '` + graphstore.KindValue + `'
			 where lens.kind = '` + graphstore.KindLens + `'
		) and ` + graphstore.FindingIDSQL("node.id") + ` and ` + refs.FindingTextSQL("node") + ` <> ''`

// nodeRows is storedTexts' rows of graph_nodes that held tests true of, as the kind of row kind
// names, each keyed by its id and dated by its made_at, the moment its row was first written.
func nodeRows(kind, held string) string {
	return `select node.made_at, '` + kind + `', '', node.id from graph_nodes node where ` + held
}

// nodeHead is the head (headOfKind) of the graph_nodes rows that held tests true of.
func nodeHead(held string) string {
	return `select node.made_at from graph_nodes node
		 where ` + held + ` and node.made_at < $1 order by node.made_at desc limit $2`
}

// storedTexts lists every row that holds a stored text as the kind of row it is and the key that
// reads it back, inside a time range its caller names. It never projects the text itself: the
// batch is chosen by time alone and the texts are read back by key afterwards (textsOf), because
// a sort over a projection carrying the markdown would detoast the whole corpus - 5.8 GB of it -
// on every batch. It projects no moment either, the range having said all a batch needs of them
// (headOfKind is where a moment is read).
//
// A row whose text is empty is left out: an empty text has no tree and no row to fill
// (pmdoc.DisplayJSON), so counting it would leave every pass with work it can never finish; a row
// of graph_nodes is left out where none of its texts holds anything (nodeTextHeld,
// findingTextHeld). Components carry no time of their own - an import replaces a project's whole
// set - so they are ordered by the import that wrote them, and their key is a pair.
//
// It orders nothing. wholeBatch and restOfBatch are its two uses: the whole of a time range,
// which a batch takes as it finds it.
var storedTexts = `
	select kind, owner, id from (
		select created_at, '` + kindComment + `', '', id::text from comments where body <> ''
		union all
		select created_at, '` + kindMessage + `', '', id::text from messages where body <> ''
		union all
		select created_at, '` + kindBroadcast + `', '', id::text from broadcasts where body <> ''
		union all
		select created_at, '` + kindAsk + `', '', id::text from asks
		union all
		select created_at, '` + kindVersion + `', '', id::text from artifact_versions
		 where markdown is not null and markdown <> ''
		union all
		select created_at, '` + kindReview + `', '', id::text from artifact_reviews
		 where reason is not null and reason <> ''
		union all
		select created_at, '` + kindResult + `', '', id::text from check_results where observed <> ''
		union all
		select snapshot.imported_at, '` + kindComponent + `', component.project_key, component.id
		  from components component
		  join architecture_snapshots snapshot on snapshot.id = component.snapshot_id
		 where component.prose <> ''
		union all
		` + nodeRows(kindRisk, nodeTextHeld(kindRisk)) + `
		union all
		` + nodeRows(kindConstraint, nodeTextHeld(kindConstraint)) + `
		union all
		` + nodeRows(kindLens, nodeTextHeld(kindLens)) + `
		union all
		` + nodeRows(kindInteraction, nodeTextHeld(kindInteraction)) + `
		union all
		` + nodeRows(kindLensKind, nodeTextHeld(kindLensKind)) + `
		union all
		` + nodeRows(kindFinding, findingTextHeld) + `
	) stored (created_at, kind, owner, id)
`

// headOfKind is the moment each of the newest fillBatch stored texts of one kind written before
// the cursor was written. The moment is all it answers: the keys of the rows a batch takes come
// from wholeBatch, so a key read here would be a key read twice and fourteen batches of them
// sorted for nothing. One statement a kind rather than one over the union above, for two reasons:
// a kind's newest-first key is its own - the reviews' is docs.ReviewOrder, the order their events
// committed, because artifact_reviews.created_at is its transaction's start and its id is random
// (api's TestEveryReviewReadOrdersByReviewOrder holds every read of that table in the module to
// it) - and each statement then sorts one kind's rows rather than a fourteen-way union's.
//
// What the heads decide is only where to cut. The batch itself is wholeBatch, every stored text
// in the range the cut opens, so a kind whose head is ordered by something other than time
// leaves nothing behind: a row of it the head did not name is still in that range.
var headOfKind = map[string]string{
	kindComment: `select created_at from comments
		 where body <> '' and created_at < $1 order by created_at desc limit $2`,
	kindMessage: `select created_at from messages
		 where body <> '' and created_at < $1 order by created_at desc limit $2`,
	kindBroadcast: `select created_at from broadcasts
		 where body <> '' and created_at < $1 order by created_at desc limit $2`,
	kindAsk: `select created_at from asks
		 where created_at < $1 order by created_at desc limit $2`,
	kindVersion: `select created_at from artifact_versions
		 where markdown is not null and markdown <> '' and created_at < $1
		 order by created_at desc limit $2`,
	kindReview: `select created_at from artifact_reviews
		 where reason is not null and reason <> '' and created_at < $1
		 order by ` + docs.ReviewOrder + ` limit $2`,
	kindResult: `select created_at from check_results
		 where observed <> '' and created_at < $1 order by created_at desc limit $2`,
	kindComponent: `select snapshot.imported_at
		  from components component
		  join architecture_snapshots snapshot on snapshot.id = component.snapshot_id
		 where component.prose <> '' and snapshot.imported_at < $1
		 order by snapshot.imported_at desc limit $2`,
	kindRisk:        nodeHead(nodeTextHeld(kindRisk)),
	kindConstraint:  nodeHead(nodeTextHeld(kindConstraint)),
	kindLens:        nodeHead(nodeTextHeld(kindLens)),
	kindInteraction: nodeHead(nodeTextHeld(kindInteraction)),
	kindLensKind:    nodeHead(nodeTextHeld(kindLensKind)),
	kindFinding:     nodeHead(findingTextHeld),
}

// wholeBatch is every stored text from the batch's cut moment up to the cursor. It and the heads
// together are how a batch is always whole: the heads say where to cut, and this takes every row
// at or after that moment, the rest of the rows written in the same microsecond as the cut
// included, so the cursor can move past that moment knowing nothing at it was left behind. A
// cursor that moved to a moment it had only half covered would strand the other half, and one
// that stopped short of a moment whose rows fill a whole batch would never move at all.
var wholeBatch = storedTexts + ` where created_at < $1 and created_at >= $2`

// restOfBatch is wholeBatch with no moment to cut at: every stored text left under the cursor,
// which is what the last batch takes once every kind's head came back shorter than a batch.
var restOfBatch = storedTexts + ` where created_at < $1`

// Run fills the display trees of the stored texts that have none at this build's display parser
// version, and keeps the table to the two newest versions, once an aligned hour across every
// process that serves the database and across restarts (duty.Exclusive, fillLease). It runs until
// ctx ends.
//
// Its ticks are duty.RunLeased's, a ticker's of fillPeriod, the first at the moment it starts: a
// deploy that ships a parser change begins storing the new version's trees as soon as a process
// of it boots, because the pass keys on pmdoc.DisplayTreeVersionNow and finds no finished row for
// it. A pass that runs longer than the period - the first one over a filled database does, since
// it ends only when every text is stored - holds the lease for its whole length, and the ticks it
// overran are dropped. leases is required, as it is of every leased loop.
func Run(ctx context.Context, pool *store.Pool, leases duty.Leases) {
	ctx = store.WithTransactionTracking(ctx)
	duty.RunLeased(ctx, leases, fillLease, fillPeriod, duty.TickAtStart, func(ctx context.Context) {
		pass(ctx, pool)
	})
}

// pass is one tick: the retention first, then the fill. The retention runs on every tick, the
// ticks after the fill has finished included, because it is a deploy of another build and not
// this pass's own work that leaves a version behind.
func pass(ctx context.Context, pool *store.Pool) {
	fill, err := pool.TextTrees()
	if err != nil {
		slog.Error("dispatch: display tree fill could not open its pool", "error", err)
		return
	}
	version := pmdoc.DisplayTreeVersionNow()
	// A retention that fails is logged and the fill runs anyway: the retention deletes rows no
	// running build reads, and holding back the fill for it would leave the readers it is for
	// paying a markdown read apiece until the next tick.
	trees, cursors, err := retain(ctx, fill, version)
	switch {
	case err != nil && ctx.Err() == nil:
		slog.Error("dispatch: display tree retention", "error", err)
	case trees > 0 || cursors > 0:
		slog.Info("dispatch: display tree retention dropped the versions before the two newest",
			"trees", trees, "cursors", cursors, "version", version)
	}
	started := time.Now()
	done, err := fillVersion(ctx, fill, version)
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("dispatch: display tree fill", "error", err, "texts", done.texts, "batches", done.batches)
		}
		return
	}
	if done.texts == 0 {
		return
	}
	slog.Info("dispatch: display tree fill", "version", version, "texts", done.texts,
		"batches", done.batches, "finished", done.finished, "seconds", time.Since(started).Seconds())
}

// filled is what one call of fillVersion did: the texts it read back and stored the trees of, the
// batches it took them in, and whether it reached the end of the corpus rather than being cut
// short by ctx. texts counts the texts the pass took, not the rows it wrote: a text whose row
// another process wrote meanwhile is one this pass took and the insert dropped.
type filled struct {
	texts    int
	batches  int
	finished bool
}

// fillVersion stores the display tree of every stored text that has none at version, newest
// first, until it runs out of texts or ctx ends.
//
// Newest first is the order a reader is most likely to ask in: the comment written an hour ago is
// read today, and the one written two years ago is read when somebody opens that issue. It is
// also what makes the cursor one timestamp: text_tree_rebuild.through is the moment the pass has
// reached, every stored text written at or after it being stored already, so a process that
// starts again after a restart, a deploy or a shutdown takes the next batch below that moment
// instead of reading the whole corpus again.
//
// A text written while the pass runs is above the cursor and no batch of this pass takes it: the
// write that stored it stored its tree, and a write by a process of the build before this one -
// which a rolling deploy runs beside it - is stored by the first read of it, exactly as it was
// before this pass existed.
func fillVersion(ctx context.Context, fill *store.Pool, version int) (filled, error) {
	through, finished, err := openCursor(ctx, fill, version)
	if err != nil {
		return filled{}, err
	}
	if finished {
		return filled{finished: true}, nil
	}
	table := texttrees.New(fill)
	var done filled
	for {
		if ctx.Err() != nil {
			return done, nil
		}
		batch, err := fillOneBatch(ctx, fill, table, version, through)
		done.texts += batch.texts
		if err != nil {
			return done, err
		}
		done.batches++
		if batch.last {
			done.finished = true
			return done, nil
		}
		through = batch.through
	}
}

type batched struct {
	texts   int
	through time.Time
	last    bool
}

// fillOneBatch takes the newest batch of stored texts written before through, stores the display
// tree of each, and only then moves the cursor, so a process that stops anywhere inside the batch
// takes that same batch again rather than leaving a text behind it with no tree. Writing a row
// twice costs the reading and nothing else: the insert keeps the row already stored.
func fillOneBatch(ctx context.Context, fill *store.Pool, table texttrees.Table, version int, through time.Time) (batched, error) {
	texts, cut, last, err := nextBatch(ctx, fill, through)
	if err != nil {
		return batched{through: through}, err
	}
	if err := storeTexts(ctx, table, texts); err != nil {
		return batched{through: through}, err
	}
	done := batched{texts: len(texts), through: cut, last: last}
	if last {
		if _, err := fill.Exec(ctx,
			`update text_tree_rebuild set done = true where version = $1`, version); err != nil {
			return done, fmt.Errorf("record the display tree fill of version %d as finished: %w", version, err)
		}
		return done, nil
	}
	if _, err := fill.Exec(ctx,
		`update text_tree_rebuild set through = $2 where version = $1`, version, cut); err != nil {
		return done, fmt.Errorf("move the display tree fill's cursor to %s: %w", cut, err)
	}
	return done, nil
}

// openCursor writes the pass's row for version where there is none and answers how far that
// pass has reached and whether it has finished. A new row starts at the moment it is written,
// not at the oldest text: every text written from then on has its tree stored by the write that
// stored it, so the pass has nothing to do above that moment and everything below it.
//
// It takes no lock on the row. The lease is what keeps two processes out of one pass
// (duty.Exclusive, fillLease), and a second process reading this row has already lost it.
func openCursor(ctx context.Context, fill *store.Pool, version int) (through time.Time, done bool, err error) {
	if _, err := fill.Exec(ctx, `
		insert into text_tree_rebuild (version, through) values ($1, now()) on conflict do nothing
	`, version); err != nil {
		return time.Time{}, false, fmt.Errorf("open the display tree fill of version %d: %w", version, err)
	}
	if err := fill.QueryRow(ctx,
		`select through, done from text_tree_rebuild where version = $1`, version,
	).Scan(&through, &done); err != nil {
		return time.Time{}, false, fmt.Errorf("read the display tree fill's cursor at version %d: %w", version, err)
	}
	return through, done, nil
}

// nextBatch reads back the texts of the newest whole batch of stored texts written before
// through, each with the mode it is stored in, the moment to move the cursor to, and whether this
// is the last batch there is.
func nextBatch(ctx context.Context, fill *store.Pool, through time.Time) (texts []texttrees.ModeText, cut time.Time, last bool, err error) {
	head, err := headMoments(ctx, fill, through)
	if err != nil {
		return nil, time.Time{}, false, err
	}
	if len(head) < fillBatch {
		// Every head was shorter than a batch, so between them they hold every stored text left
		// and there is nothing below them to come back for: the batch is every row under the
		// cursor, taken with no moment to cut at (restOfBatch).
		rest, err := readCandidates(ctx, fill, restOfBatch, through)
		if err != nil {
			return nil, time.Time{}, false, err
		}
		texts, err = textsOf(ctx, fill, rest)
		return texts, through, true, err
	}
	cut = head[fillBatch-1]
	whole, err := readCandidates(ctx, fill, wholeBatch, through, cut)
	if err != nil {
		return nil, time.Time{}, false, err
	}
	texts, err = textsOf(ctx, fill, whole)
	return texts, cut, false, err
}

// headMoments is the moment of every row of every kind's head (headOfKind) under one cursor,
// newest first across the kinds. It is read for its fillBatch-th moment alone, the one to cut
// the batch at: a cut taken from the merged heads is a moment the batch below it is about a
// batch's worth of rows, and it is always below the cursor, which is what moves the pass on.
//
// A kind whose head is ordered by something other than time - the reviews' is - can name a row
// older than that cut and leave a newer one out. Neither matters here: the rows the batch takes
// are wholeBatch's, every stored text in the range the cut opens.
func headMoments(ctx context.Context, fill *store.Pool, through time.Time) ([]time.Time, error) {
	var head []time.Time
	for _, query := range headOfKind {
		rows, err := fill.Query(ctx, query, through, fillBatch)
		if err != nil {
			return nil, fmt.Errorf("list the stored texts to fill: %w", err)
		}
		found, err := pgx.CollectRows(rows, pgx.RowTo[time.Time])
		if err != nil {
			return nil, fmt.Errorf("list the stored texts to fill: %w", err)
		}
		head = append(head, found...)
	}
	slices.SortFunc(head, func(left, right time.Time) int { return right.Compare(left) })
	return head, nil
}

type candidate struct {
	kind  string
	owner string
	id    string
}

// readCandidates runs one batch query over every kind at once (wholeBatch, restOfBatch) and
// drains it, so no cursor of this pool is open while the batch's texts are read back and stored.
func readCandidates(ctx context.Context, fill *store.Pool, query string, args ...any) ([]candidate, error) {
	rows, err := fill.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list the stored texts to fill: %w", err)
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (candidate, error) {
		var found candidate
		return found, row.Scan(&found.kind, &found.owner, &found.id)
	})
	if err != nil {
		return nil, fmt.Errorf("list the stored texts to fill: %w", err)
	}
	return found, nil
}

// textsOf reads back every stored text the candidates name, one query a kind: the batch is chosen
// by time over every kind at once, and read back by primary key a kind at a time. Each text
// carries the mode its kind is stored in (texttrees.ModeOfKind).
func textsOf(ctx context.Context, fill *store.Pool, found []candidate) ([]texttrees.ModeText, error) {
	ids := map[string][]string{}
	owners := map[string][]string{}
	for _, one := range found {
		ids[one.kind] = append(ids[one.kind], one.id)
		owners[one.kind] = append(owners[one.kind], one.owner)
	}
	texts := make([]texttrees.ModeText, 0, len(found))
	for kind, keys := range ids {
		read, err := textsOfKind(ctx, fill, kind, owners[kind], keys)
		if err != nil {
			return nil, err
		}
		mode := texttrees.ModeOfKind(kind)
		for _, text := range read {
			texts = append(texts, texttrees.ModeText{Mode: mode, Text: text})
		}
	}
	return texts, nil
}

// textsOfKind reads back the stored texts of one kind of row by key. A row a delete took between
// the batch's listing and this read is simply absent, and so is the text it held. A row of
// graph_nodes answers each of its texts that holds something: each attribute nodeTextAttributes
// names for its kind, or a finding's text (refs.FindingTextSQL).
func textsOfKind(ctx context.Context, fill *store.Pool, kind string, owners, ids []string) ([]string, error) {
	switch kind {
	case kindComment:
		return textColumn(ctx, fill, kind, `select body from comments where id = any($1::uuid[])`, ids)
	case kindMessage:
		return textColumn(ctx, fill, kind, `select body from messages where id = any($1::uuid[])`, ids)
	case kindBroadcast:
		return textColumn(ctx, fill, kind, `select body from broadcasts where id = any($1::uuid[])`, ids)
	case kindVersion:
		return textColumn(ctx, fill, kind, `select markdown from artifact_versions where id = any($1::uuid[])`, ids)
	case kindReview:
		return textColumn(ctx, fill, kind, `select reason from artifact_reviews where id = any($1::uuid[])`, ids)
	case kindResult:
		return textColumn(ctx, fill, kind, `select observed from check_results where id = any($1::uuid[])`, ids)
	case kindComponent:
		return textColumn(ctx, fill, kind, `
			select prose from components
			 where (project_key, id) in (select * from unnest($1::text[], $2::text[]))
		`, owners, ids)
	case kindAsk:
		return askTexts(ctx, fill, ids)
	case kindRisk, kindConstraint, kindLens, kindInteraction, kindLensKind:
		return textColumn(ctx, fill, kind, `
			select held.value from graph_nodes node
			 cross join lateral jsonb_each_text(node.attributes) held
			 where node.kind = $1 and node.id = any($2::text[]) and held.key = any($3::text[]) and held.value <> ''
		`, kind, ids, nodeTextAttributes[kind])
	case kindFinding:
		return textColumn(ctx, fill, kind, `
			select finding.said from (
				select `+refs.FindingTextSQL("node")+` as said from graph_nodes node
				 where node.kind = '`+refs.BlockNodeKind+`' and node.id = any($1::text[])
			) finding
			 where finding.said <> ''
		`, ids)
	}
	return nil, fmt.Errorf("read the stored texts of %q: no such kind of row", kind)
}

func textColumn(ctx context.Context, fill *store.Pool, kind, query string, args ...any) ([]string, error) {
	rows, err := fill.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("read the stored texts of %q: %w", kind, err)
	}
	texts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the stored texts of %q: %w", kind, err)
	}
	return texts, nil
}

// askTexts reads back every stored text an ask holds: its question, the label and description of
// each of its options, the text of the answer it carries and the reason it was resolved with.
// The list itself is texttrees.VisitAskTexts, the one walk every path over an ask's texts makes
// (api's shapedAsk.shape is the read's), so the pass stores the trees that read answers and no
// others. The three jsonb columns are decoded here rather than read as columns because that is
// how the row holds them.
//
// A column this process cannot decode is logged and skipped, and the rest of the ask is stored:
// the pass must not stop on one row, since a pass that fails on it would take the same batch
// again on every tick and never reach the texts below it.
func askTexts(ctx context.Context, fill *store.Pool, ids []string) ([]string, error) {
	rows, err := fill.Query(ctx, `
		select id::text, question, options, answer, resolution from asks where id = any($1::uuid[])
	`, ids)
	if err != nil {
		return nil, fmt.Errorf("read the stored texts of %q: %w", kindAsk, err)
	}
	defer rows.Close()
	var texts []string
	for rows.Next() {
		var id, question string
		var options, answer, resolution []byte
		if err := rows.Scan(&id, &question, &options, &answer, &resolution); err != nil {
			return nil, fmt.Errorf("read the stored texts of %q: %w", kindAsk, err)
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
		texts = texttrees.AppendAskTexts(texts, texttrees.AskContent{
			Question:   question,
			Options:    carried,
			Answer:     carriedAnswer,
			Resolution: carriedResolution,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the stored texts of %q: %w", kindAsk, err)
	}
	return texts, nil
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

// retainBoundQuery is the oldest display parser version the retention keeps: the older of the two
// newest versions the table holds, or the newest where it holds one alone, and never a version
// above the one this build runs at ($1).
//
// Two versions, not one, because a rolling deploy runs two builds at once and a rollback runs the
// build before this one again. Rows of the version the other build reads are rows it would
// otherwise miss on, and every miss is stored back by the read that made it (api's display tree
// reader): deleting them would cost those pods a markdown read per text and undo the delete at
// the same time, and a pass of that build would start again and never end while this one kept
// deleting what it wrote.
// Older versions than those two no running build can ask for, since no deploy rolls back past the
// build before this one.
//
// The bound is never above the version this build runs at: a build two versions behind the newest
// rows in the table would otherwise delete the rows its own pass is writing, which is the endless
// pass again. least ignores a null, so an empty table bounds it at this build's version and
// deletes nothing of it.
//
// The planner runs each max as a backward scan of text_trees_version that stops at the first row
// it can see, so the bound costs two descents of the index and a heap page for each, however many
// rows the newest version holds: 6 blocks read on emptied shared buffers. A scan for the two
// highest distinct versions reads past every index entry of the newest version before it meets the
// second, which on a filled table is every one of that version's rows.
const retainBoundQuery = `
	with newest as (
		select max(version) as version from text_trees
	)
	select least(coalesce(
		(select max(version) from text_trees where version < (select version from newest)),
		(select version from newest)
	), $1::integer)
`

// retainBatchQuery deletes one batch of the trees of the versions below the bound ($1): the first
// rows of those versions in text_trees_version's order, at most retainBatchRows ($2) of them, and
// of those the ones that fit in retainBatchBytes ($3) of stored tree with every row before them,
// or the first row alone where its own tree is larger. A batch therefore deletes a row whenever
// one is left below the bound, and the retention runs batches until one deletes none.
//
// The rows are taken by ctid, so the delete reads back the heap pages the index scan has just
// read. Taken by primary key, each would cost a descent of an index that leads on the text's sum,
// on a leaf page of its own. pg_column_size is a tree's stored size, read from its TOAST pointer
// without fetching the tree.
const retainBatchQuery = `
	delete from text_trees where ctid = any(array(
		select ctid from (
			select ctid, stored, sum(stored) over (order by version, ctid) - stored as before
			from (
				select ctid, version, pg_column_size(tree) as stored
				from text_trees
				where version < $1
				order by version
				limit $2
			) head
		) sized
		where before = 0 or before + stored <= $3
	))
`

// retainBatchRows and retainBatchBytes bound one batch of the retention (retainBatchQuery). Each
// batch is a statement of its own, run outside any transaction, so each commits on its own and no
// statement or transaction of the retention holds more than one batch, however many rows the
// versions it drops hold: the whole of them in one statement is a version's every row, read and
// deleted in one transaction after the deploy that leaves it behind.
//
// What a batch costs on a cold cache is the blocks it reads, and it dirties nearly every block it
// reads, since a delete marks each tuple it takes: at most a heap page for each of its rows, and
// for each tree stored out of line a leaf of the TOAST index and the TOAST pages of its chunks,
// about 8 KB of stored tree a page. 500 rows and 4 MiB are at most 500 + 500 + 530 blocks, about
// 1,530, which at 0.687 ms a block read, production's, is 1.05 s: under half of the 2.5 s a
// statement may take while the database's cache is cold. A row whose tree alone is larger than
// 4 MiB is a batch of its own, its tree's pages and two more. On emptied shared buffers, over the
// corpus the fill's tests seed (corpusMix), a batch read 255 to 645 blocks and dirtied 235 to 632,
// at most 0.44 s at that rate. The dirtied pages are written later, by the checkpointer; what the
// batch's commit waits for is its WAL, at most a full-page image of each page it dirtied.
//
// A batch also passes the index entries of the rows the batches before it deleted, until vacuum
// removes them. The first scan to pass one after no snapshot can see its row marks it dead, and
// later scans skip it at the cost of its leaf, about 1,270 entries a block: the batch after the
// last of 900,000 deleted rows read 871 blocks, 0.6 s.
//
// They are variables only so a test can make a handful of rows take several batches.
var (
	retainBatchRows  = 500
	retainBatchBytes = 4 << 20
)

// retainCursorsQuery deletes the cursor of each version below the bound. It is one statement:
// text_tree_rebuild holds one row a version.
const retainCursorsQuery = `delete from text_tree_rebuild where version < $1`

// retain runs the retention and answers the trees and the cursors it deleted: it reads the bound
// (retainBoundQuery), deletes the trees below it a batch at a time (retainBatchQuery), and then
// their versions' cursors.
func retain(ctx context.Context, fill *store.Pool, version int) (trees, cursors int64, err error) {
	var bound int
	if err := fill.QueryRow(ctx, retainBoundQuery, version).Scan(&bound); err != nil {
		return 0, 0, fmt.Errorf("read the oldest display parser version to keep: %w", err)
	}
	for {
		batch, err := fill.Exec(ctx, retainBatchQuery, bound, retainBatchRows, retainBatchBytes)
		if err != nil {
			return 0, 0, fmt.Errorf("drop the display trees of the versions before %d, after %d of them: %w", bound, trees, err)
		}
		if batch.RowsAffected() == 0 {
			break
		}
		trees += batch.RowsAffected()
	}
	dropped, err := fill.Exec(ctx, retainCursorsQuery, bound)
	if err != nil {
		return 0, 0, fmt.Errorf("drop the cursors of the display parser versions before %d: %w", bound, err)
	}
	return trees, dropped.RowsAffected(), nil
}
