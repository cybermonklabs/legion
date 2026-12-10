// Package texttreefill is the background pass that gives every stored text written before its
// display tree was stored one, and the retention that keeps the text_trees table to the two
// newest display parser versions (texttrees, migration 20261105121325).
//
// Every path that stores a text has stored that text's display tree beside it since INFRA-635
// (api/text_trees.go, docs/ledger.go, architecture/importer.go), so a read of it copies the
// stored bytes instead of reading the markdown again. Two sets of texts have no row even so: the
// ones written before that change - 140,622 of them, holding 5.8 GB of markdown, when it shipped
// - and, after a parser change raises pmdoc.DisplayTreeVersion, every text there is, since a
// stored tree is served only at the version that stored it. A read of one of those still reads
// the markdown and stores what it read, which is the fallback this pass does not touch; what the
// pass adds is that no reader has to be the first to open a text for its tree to exist.
//
// Each text is stored in the display mode its reader is shown it in (texttrees.ModeOfKind): a
// comment's, a message's and a broadcast's body in pmdoc.DisplayBody, which drops the HTML
// comments a document keeps, and every other kind in pmdoc.DisplayLatest. Only a version's first
// pass reads every stored text, so a new display mode raises pmdoc.DisplayTreeVersion: that raise
// is what gives the texts stored before the mode existed their trees in it.
//
// A result's observed text is the one kind that joined the pass after a version's pass had run:
// that pass runs once (fillVersion returns at once for a version openCursor reads as done), so a
// result recorded before its write stored the tree gets one from this pass only once
// pmdoc.DisplayTreeVersion is raised again. Until then the first results read of its issue reads
// the text and stores its tree (api/results.go), the fallback above.
//
// It is a package of its own for the reason texttrees is: the texts it reads back belong to api
// (comments, messages, broadcasts, asks, reviews and results), to docs (document versions) and to
// architecture (component prose), and no one of those three can import the other two. It reads
// the rows directly, which is also the only way to reach the stored texts no API list answers -
// a broadcast's body and a direct message's are two of them. It imports docs for one constant,
// docs.ReviewOrder, the order every read of artifact_reviews in this module takes its rows in.
package texttreefill

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"runtime"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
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

// retainBatch is how many rows of the versions below the two newest one statement of the
// retention deletes. A version is every stored text's tree - 1.2 million rows and tens of GB of
// TOAST for one version on production - and one statement over all of it would hold its locks and
// its transaction, and write its whole share of the write-ahead log, as one; a thousand rows is
// about 40 MB of tree at production's average. It is a variable only so a test can make the
// retention take several batches over a handful of rows.
var retainBatch = 1000

// progressEvery bounds the fill's progress line, and the retention's, to one each 30 s of the
// pass's time, the keyword fill's bound on its own (textversions' progressEvery).
const progressEvery = 30 * time.Second

// The lines the pass logs while it works: the fill's as it begins and as it goes, and the
// retention's as it goes. pass logs the last line of each.
const (
	fillBeganMessage      = "dispatch: display tree fill began"
	fillProgressMessage   = "dispatch: display tree fill progress"
	retainProgressMessage = "dispatch: display tree retention progress"
)

// pacer is how the fill and the retention spend the database's time: each batch is timed on now,
// from the moment the rest before it ended, and followed by a rest as long as it ran, so each of
// them works at most half of the time it runs for, the keyword fill's pace (textversions'
// filler.rest). A batch of the fill holds at most fillWorkers connections at once, so the fill
// takes at most that many backends for half of its time, which is one backend's time at two
// workers; the retention holds one. A batch the database is slow to answer, because it is loaded
// by anything else, is followed by a rest as long, so under load the pass does less work a second
// rather than taking more of the database's time. Where it stands goes to logger.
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

// The kinds of row that hold a stored text, which is one per write path that stores a tree today:
// comments and messages (api/comment_create.go, api/messages.go), broadcasts
// (api/broadcasts.go), asks - the question, each option's label and description, the text of the
// answer and the reason of the resolution (api/asks.go, api/ask_transitions.go) - document
// versions (docs/ledger.go), review reasons (api/reviews.go), a result's observed text
// (api/results.go) and component prose (architecture/importer.go). The first three are bodies,
// whose trees are stored in the body mode (texttrees.ModeOfKind).
const (
	kindComment   = "comment"
	kindMessage   = "message"
	kindBroadcast = "broadcast"
	kindAsk       = "ask"
	kindVersion   = "version"
	kindReview    = "review"
	kindResult    = "result"
	kindComponent = "component"
)

// storedTexts lists every row that holds a stored text as the kind of row it is and the key that
// reads it back, inside a time range its caller names. It never projects the text itself: the
// batch is chosen by time alone and the texts are read back by key afterwards (textsOf), because
// a sort over a projection carrying the markdown would detoast the whole corpus - 5.8 GB of it -
// on every batch. It projects no moment either, the range having said all a batch needs of them
// (headOfKind is where a moment is read).
//
// A row whose text is empty is left out: an empty text has no tree and no row to fill
// (pmdoc.DisplayJSON), so counting it would leave every pass with work it can never finish.
// Components carry no time of their own - an import replaces a project's whole set - so they are
// ordered by the import that wrote them, and their key is a pair.
//
// It orders nothing. wholeBatch and restOfBatch are its two uses: the whole of a time range,
// which a batch takes as it finds it.
const storedTexts = `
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
	) stored (created_at, kind, owner, id)
`

// headOfKind is the moment each of the newest fillBatch stored texts of one kind written before
// the cursor was written. The moment is all it answers: the keys of the rows a batch takes come
// from wholeBatch, so a key read here would be a key read twice and eight batches of them sorted
// for nothing. One statement a kind rather than one over the union above, for two reasons: a
// kind's newest-first key is its own - the reviews' is docs.ReviewOrder, the order their events
// committed, because artifact_reviews.created_at is its transaction's start and its id is random
// (api's TestEveryReviewReadOrdersByReviewOrder holds every read of that table in the module to
// it) - and each statement then sorts one table's rows rather than an eight-way union's.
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
}

// wholeBatch is every stored text from the batch's cut moment up to the cursor. It and the heads
// together are how a batch is always whole: the heads say where to cut, and this takes every row
// at or after that moment, the rest of the rows written in the same microsecond as the cut
// included, so the cursor can move past that moment knowing nothing at it was left behind. A
// cursor that moved to a moment it had only half covered would strand the other half, and one
// that stopped short of a moment whose rows fill a whole batch would never move at all.
const wholeBatch = storedTexts + ` where created_at < $1 and created_at >= $2`

// restOfBatch is wholeBatch with no moment to cut at: every stored text left under the cursor,
// which is what the last batch takes once every kind's head came back shorter than a batch.
const restOfBatch = storedTexts + ` where created_at < $1`

// rowsLeftQuery counts the rows that hold a stored text under the cursor: the work a pass that
// begins there has left, which its progress lines count down. It is one more scan of those rows a
// pass, beside the two each batch makes.
const rowsLeftQuery = `select count(*) from (` + storedTexts + ` where created_at < $1) left_rows`

// Run fills the display trees of the stored texts that have none at this build's display parser
// version, and then keeps the table to the two newest versions, once an aligned hour across every
// process that serves the database and across restarts (duty.Exclusive, fillLease), at the pace
// newPacer gives it on the wall clock, logging to the default logger. It runs until ctx ends.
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
// process that runs Run takes the batch below that cursor.
func Run(ctx context.Context, pool *store.Pool, leases duty.Leases) {
	ctx = store.WithTransactionTracking(ctx)
	pace := newPacer(clock.Real(), slog.Default())
	duty.RunLeased(ctx, leases, fillLease, fillPeriod, duty.TickAtStart, func(ctx context.Context) {
		pass(ctx, pool, pace)
	})
}

// pass is one tick: the fill, and then, once the fill of this build's version has finished, the
// retention. A pass whose fill is unfinished - stopped, failed, or cut short by ctx - leaves every
// version where it is: the retention's deletes never run over the table beside the fill's inserts,
// and a version is dropped only once the version this build reads has a tree of every stored text.
// Every tick after the fill has finished runs the retention, because it is a deploy of another
// build and not this pass's own work that leaves a version behind.
func pass(ctx context.Context, pool *store.Pool, pace pacer) {
	fill, err := pool.TextTrees()
	if err != nil {
		pace.logger.Error("dispatch: display tree fill could not open its pool", "error", err)
		return
	}
	version := pmdoc.DisplayTreeVersionNow()
	started := pace.now()
	done, err := fillVersion(ctx, fill, version, pace)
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
	retained, err := retain(ctx, fill, version, pace)
	switch {
	case err != nil && ctx.Err() == nil:
		pace.logger.Error("dispatch: display tree retention", "error", err, "version", version,
			"kept_from", retained.keptFrom, "trees", retained.trees, "batches", retained.batches)
	case retained.trees > 0 || retained.cursors > 0:
		pace.logger.Info("dispatch: display tree retention dropped the versions before the two newest",
			"version", version, "kept_from", retained.keptFrom, "trees", retained.trees, "cursors", retained.cursors,
			"batches", retained.batches, "longest_batch_ms", retained.longest.Milliseconds(),
			"rested_seconds", retained.rested.Seconds())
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

// fillVersion stores the display tree of every stored text that has none at version, newest
// first, until it runs out of texts, ctx ends, or a rest of pace's ends with an error. Each batch
// is followed by a rest as long as it ran (pacer), the last one included, so a retention that
// follows the fill starts a rest after the fill's last batch; the reading of the cursor and the
// count of the rows left are the first batch's work. It logs once as it begins, with the rows left
// under the cursor, and then at most once each progressEvery (fillProgressMessage).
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
func fillVersion(ctx context.Context, fill *store.Pool, version int, pace pacer) (filled, error) {
	began := pace.now()
	through, finished, err := openCursor(ctx, fill, version)
	if err != nil {
		return filled{}, err
	}
	if finished {
		return filled{finished: true}, nil
	}
	progress := fillProgress{pace: pace, version: version, began: began, logged: began, left: -1}
	if err := fill.QueryRow(ctx, rowsLeftQuery, through).Scan(&progress.left); err != nil {
		if ctx.Err() != nil {
			return filled{}, nil
		}
		// The count only says how far the pass has to go, so the pass goes on without it, and its
		// lines leave out what the count would have told.
		pace.logger.Warn("dispatch: display tree fill could not count the rows left", "version", version, "error", err)
		progress.left = -1
	}
	pace.logger.Info(fillBeganMessage, append([]any{"version", version, "through", through}, progress.leftAttrs(0, 0)...)...)
	table := texttrees.New(fill)
	var done filled
	started := began
	for {
		if ctx.Err() != nil {
			return done, nil
		}
		batch, err := fillOneBatch(ctx, fill, table, version, through)
		done.texts += batch.texts
		if err != nil {
			return done, err
		}
		done.rows += batch.rows
		done.batches++
		done.finished = batch.last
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
		through = batch.through
		started = pace.now()
	}
}

// fillProgress is where one fillVersion stands for its lines: when it began and last logged, and
// the rows that held a stored text under its cursor as it began, -1 where it could not count them.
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

type batched struct {
	rows    int
	texts   int
	through time.Time
	last    bool
}

// fillOneBatch takes the newest batch of stored texts written before through, stores the display
// tree of each, and only then moves the cursor, so a process that stops anywhere inside the batch
// takes that same batch again rather than leaving a text behind it with no tree. Writing a row
// twice costs the reading and nothing else: the insert keeps the row already stored.
func fillOneBatch(ctx context.Context, fill *store.Pool, table texttrees.Table, version int, through time.Time) (batched, error) {
	texts, rows, cut, last, err := nextBatch(ctx, fill, through)
	if err != nil {
		return batched{through: through}, err
	}
	if err := storeTexts(ctx, table, texts); err != nil {
		return batched{through: through}, err
	}
	done := batched{rows: rows, texts: len(texts), through: cut, last: last}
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
// through, each with the mode it is stored in, the rows that hold them, the moment to move the
// cursor to, and whether this is the last batch there is.
func nextBatch(ctx context.Context, fill *store.Pool, through time.Time) (texts []texttrees.ModeText, rows int, cut time.Time, last bool, err error) {
	head, err := headMoments(ctx, fill, through)
	if err != nil {
		return nil, 0, time.Time{}, false, err
	}
	if len(head) < fillBatch {
		// Every head was shorter than a batch, so between them they hold every stored text left
		// and there is nothing below them to come back for: the batch is every row under the
		// cursor, taken with no moment to cut at (restOfBatch).
		rest, err := readCandidates(ctx, fill, restOfBatch, through)
		if err != nil {
			return nil, 0, time.Time{}, false, err
		}
		texts, err = textsOf(ctx, fill, rest)
		return texts, len(rest), through, true, err
	}
	cut = head[fillBatch-1]
	whole, err := readCandidates(ctx, fill, wholeBatch, through, cut)
	if err != nil {
		return nil, 0, time.Time{}, false, err
	}
	texts, err = textsOf(ctx, fill, whole)
	return texts, len(whole), cut, false, err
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
// the batch's listing and this read is simply absent, and so is the text it held.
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
// newest versions the table holds.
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
// deletes nothing of it, and a table of one version bounds it at the older of that version and
// this build's. Each max reads the version index (text_trees_version) from its top, so the bound
// costs a few index pages however many rows the versions below it hold.
const retainBoundQuery = `
	select least(
	         coalesce((select max(version) from text_trees
	                    where version < (select max(version) from text_trees)),
	                  (select max(version) from text_trees)),
	         $1::integer)`

// retainBatchQuery deletes at most $2 rows of the versions below $1: the first rows the version
// index holds below that bound, lowest version first, by their row addresses. The order by keeps
// the read on that index, whose rows of one version are together; a sequential scan stopped at $2
// rows, which the limit could make look as cheap, would read again on every batch the heap pages
// the batches before it had emptied.
const retainBatchQuery = `
	delete from text_trees
	 where ctid = any(array(select ctid from text_trees where version < $1 order by version limit $2))`

// retainCursorsQuery deletes the cursor of each version below $1, once every tree of those
// versions is gone.
const retainCursorsQuery = `delete from text_tree_rebuild where version < $1`

// retained is what one call of retain did: the oldest version it kept, the trees and cursors it
// deleted, the batches it deleted the trees in, the longest of those batches and how long it rested
// between them.
type retained struct {
	keptFrom        int
	trees, cursors  int64
	batches         int
	longest, rested time.Duration
}

// retain deletes every tree of the versions below the two newest (retainBoundQuery), in batches
// of at most retainBatch rows, one statement each, each but the last followed by a rest as long as
// it ran (pacer), and then the cursors of those versions. It logs at most once each progressEvery
// while it works (retainProgressMessage). Its first batch's time counts the read of the bound. A
// stop between two batches leaves the rest for the next pass, whose bound is the same; ctx ending
// or a rest of pace's that fails ends it with that error.
func retain(ctx context.Context, fill *store.Pool, version int, pace pacer) (retained, error) {
	began := pace.now()
	var done retained
	if err := fill.QueryRow(ctx, retainBoundQuery, version).Scan(&done.keptFrom); err != nil {
		return done, fmt.Errorf("read the oldest display tree version to keep: %w", err)
	}
	started, logged := began, began
	for {
		tag, err := fill.Exec(ctx, retainBatchQuery, done.keptFrom, retainBatch)
		if err != nil {
			return done, fmt.Errorf("drop a batch of the display trees of the versions before %d: %w", done.keptFrom, err)
		}
		ended := pace.now()
		took := ended.Sub(started)
		done.trees += tag.RowsAffected()
		done.batches++
		done.longest = max(done.longest, took)
		if tag.RowsAffected() < int64(retainBatch) {
			break
		}
		if ended.Sub(logged) >= progressEvery {
			logged = ended
			seconds := ended.Sub(began).Seconds()
			pace.logger.Info(retainProgressMessage, "version", version, "kept_from", done.keptFrom, "trees", done.trees,
				"batches", done.batches, "seconds", seconds, "trees_per_second", float64(done.trees)/seconds,
				"rested_seconds", done.rested.Seconds())
		}
		if err := pace.rest(ctx, took); err != nil {
			return done, err
		}
		done.rested += took
		started = pace.now()
	}
	tag, err := fill.Exec(ctx, retainCursorsQuery, done.keptFrom)
	if err != nil {
		return done, fmt.Errorf("drop the cursors of the display tree versions before %d: %w", done.keptFrom, err)
	}
	done.cursors = tag.RowsAffected()
	return done, nil
}
