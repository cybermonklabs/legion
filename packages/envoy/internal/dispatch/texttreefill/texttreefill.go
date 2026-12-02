// Package texttreefill bounds the table of stored display trees by parser version and age.
// Each pass deletes trees of versions older than the newest fill that has been done for a day
// at or below this build's version, then trees stored more than 30 days ago. It then fills this
// build's version with the trees of non-document texts written in the last 30 days, newest first.
//
// The fill stores each text in the mode its readers use (texttrees.ModeOfKind). It uses
// pmdoc.DisplayBody for comment, message and broadcast bodies and pmdoc.DisplayLatest for the
// other texts. A finished fill does not run again. A new display mode needs a new parser version
// so the fill can store recent texts in that mode.
//
// Writes and the fill do not store document version trees. A read can parse and store a missing
// tree, including a document version's tree, unless the read is at a cut.
//
// The pass reads the stored rows directly because no one API lists them all. It uses
// docs.ReviewOrder for review reasons, as every read of artifact_reviews does.
package texttreefill

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// fillLease keeps two processes from deleting or filling at once. fillPeriod paces both
// retentions, including after this build's fill has finished.
const (
	fillLease  = "text-tree-fill"
	fillPeriod = time.Hour
)

// Retention bounds each delete by rows and stored tree bytes so it commits promptly.
// Tests can lower the bounds to exercise multiple batches.
var (
	retainBatch      = 200
	retainBatchBytes = 8 << 20
)

// A newly finished parser version keeps older versions' trees for a day to cover a rolling
// deploy. The age bound applies to all versions.
const (
	retainAfterFill = 24 * time.Hour
	treeRetention   = 30 * 24 * time.Hour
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
// workers balance on. Fifty texts at a time limits both the size of an insert and the
// number of round trips needed to store a batch.
const fillChunk = 50

// fillBatch is how many stored texts one batch aims to take. Each batch reads the
// candidate tables twice and holds its markdown in memory, so the size trades scans
// against memory.
//
// It is a variable only so a test can make a pass take several batches over a handful of texts.
var fillBatch = 1000

// The fill reads comments, messages and broadcasts in body mode. It reads asks (including their
// options, answer and resolution), review reasons, check results and component prose in latest mode.
// It does not read document versions.
const (
	kindComment   = "comment"
	kindMessage   = "message"
	kindBroadcast = "broadcast"
	kindAsk       = "ask"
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
// It orders nothing. The fill takes the whole range as it finds it.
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

// headOfKind lists the newest fillBatch moments of one kind between the horizon and the
// cursor. Reading keys here would read them twice: the batch gets its keys from wholeBatch.
// Each statement sorts one table. Reviews must use docs.ReviewOrder, the order their events
// committed: artifact_reviews.created_at is the start of the transaction and its id is random.
// TestEveryReviewReadOrdersByReviewOrder holds every read of that table to that order.
//
// What the heads decide is only where to cut. The batch itself is wholeBatch, every stored text
// in the range the cut opens, so a kind whose head is ordered by something other than time
// leaves nothing behind: a row of it the head did not name is still in that range.
var headOfKind = map[string]string{
	kindComment: `select created_at from comments
		 where body <> '' and created_at < $1 and created_at >= $2 order by created_at desc limit $3`,
	kindMessage: `select created_at from messages
		 where body <> '' and created_at < $1 and created_at >= $2 order by created_at desc limit $3`,
	kindBroadcast: `select created_at from broadcasts
		 where body <> '' and created_at < $1 and created_at >= $2 order by created_at desc limit $3`,
	kindAsk: `select created_at from asks
		 where created_at < $1 and created_at >= $2 order by created_at desc limit $3`,
	kindReview: `select created_at from artifact_reviews
		 where reason is not null and reason <> '' and created_at < $1 and created_at >= $2
		 order by ` + docs.ReviewOrder + ` limit $3`,
	kindResult: `select created_at from check_results
		 where observed <> '' and created_at < $1 and created_at >= $2 order by created_at desc limit $3`,
	kindComponent: `select snapshot.imported_at
		  from components component
		  join architecture_snapshots snapshot on snapshot.id = component.snapshot_id
		 where component.prose <> '' and snapshot.imported_at < $1 and snapshot.imported_at >= $2
		 order by snapshot.imported_at desc limit $3`,
}

// wholeBatch takes every candidate between the cut (or the horizon for the last batch)
// and the cursor. The heads say where to cut; this takes every row
// at or after that moment, the rest of the rows written in the same microsecond as the cut
// included, so the cursor can move past that moment knowing nothing at it was left behind. A
// cursor that moved to a moment it had only half covered would strand the other half, and one
// that stopped short of a moment whose rows fill a whole batch would never move at all.
const wholeBatch = storedTexts + ` where created_at < $1 and created_at >= $2`

// Run applies version retention, age retention and the fill once an aligned hour across
// every process that serves the database, starting at boot and running until ctx ends.
// A pass that takes longer than an hour holds the lease until it finishes, and drops the
// ticks it overran. A deploy with a new parser version starts its fill on the first tick.
func Run(ctx context.Context, pool *store.Pool, leases duty.Leases) {
	ctx = store.WithTransactionTracking(ctx)
	duty.RunLeased(ctx, leases, fillLease, fillPeriod, duty.TickAtStart, func(ctx context.Context) {
		RunOnce(ctx, pool)
	})
}

// RunOnce applies version retention, then age retention, then fills the recent non-document
// texts at this build's parser version. Outside tests, the caller must hold the
// "text-tree-fill" lease before calling RunOnce.
func RunOnce(ctx context.Context, pool *store.Pool) {
	started := time.Now()
	horizon := started.Add(-treeRetention)
	fill, err := pool.TextTrees()
	if err != nil {
		slog.Error("dispatch: display tree fill could not open its pool", "error", err)
		return
	}
	version := pmdoc.DisplayTreeVersionNow()
	// A failed retention step must not stop the next step or leave readers waiting for the fill.
	trees, cursors, err := retainVersions(ctx, fill, version)
	if err != nil && ctx.Err() == nil {
		slog.Error("dispatch: display tree version retention", "error", err, "trees", trees, "version", version)
	} else if err == nil {
		slog.Info("dispatch: display tree version retention", "trees", trees, "cursors", cursors, "version", version)
	}
	trees, err = deleteTreeBatches(ctx, fill, deleteOldTrees, horizon)
	if err != nil && ctx.Err() == nil {
		slog.Error("dispatch: display tree age retention", "error", err, "trees", trees, "horizon", horizon)
	} else if err == nil {
		slog.Info("dispatch: display tree age retention", "trees", trees, "horizon", horizon)
	}
	fillStarted := time.Now()
	done, err := fillVersion(ctx, fill, version, started, horizon)
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("dispatch: display tree fill", "error", err, "texts", done.texts, "batches", done.batches)
		}
		return
	}
	if ctx.Err() != nil && done.texts == 0 {
		return
	}
	slog.Info("dispatch: display tree fill", "version", version, "texts", done.texts,
		"batches", done.batches, "finished", done.finished, "seconds", time.Since(fillStarted).Seconds())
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

// fillVersion stores the display trees of non-document texts written between the horizon
// and its cursor, newest first. A fill that was stopped resumes at its last committed
// cursor, and a finished fill takes no more batches. New non-document texts are above
// the cursor: their write or the first read that misses their tree stores it.
func fillVersion(ctx context.Context, fill *store.Pool, version int, started, horizon time.Time) (filled, error) {
	through, finished, err := openCursor(ctx, fill, version, started)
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
		batch, err := fillOneBatch(ctx, fill, table, version, through, horizon)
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

// batched is what one batch did: how many texts it took, the moment its cursor now stands at,
// and whether it was the last batch there is to take.
type batched struct {
	texts   int
	through time.Time
	last    bool
}

// fillOneBatch stores the newest batch of trees between the cursor and horizon before it
// moves the cursor. A stopped process can take the batch again without leaving texts
// behind, and the insert keeps trees already stored. The last batch records when the fill
// finished so version retention can wait a day before deleting older versions.
func fillOneBatch(ctx context.Context, fill *store.Pool, table texttrees.Table, version int, through, horizon time.Time) (batched, error) {
	texts, cut, last, err := nextBatch(ctx, fill, through, horizon)
	if err != nil {
		return batched{through: through}, err
	}
	if err := storeTexts(ctx, table, texts); err != nil {
		return batched{through: through}, err
	}
	done := batched{texts: len(texts), through: cut, last: last}
	if last {
		if _, err := fill.Exec(ctx,
			`update text_tree_rebuild set done = true, done_at = now() where version = $1`, version); err != nil {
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

// openCursor records the pass's start for a parser version with no cursor and returns the
// cursor and whether its fill is done. The lease keeps two processes out of one fill.
func openCursor(ctx context.Context, fill *store.Pool, version int, started time.Time) (through time.Time, done bool, err error) {
	if _, err := fill.Exec(ctx, `
		insert into text_tree_rebuild (version, through) values ($1, $2) on conflict do nothing
	`, version, started); err != nil {
		return time.Time{}, false, fmt.Errorf("open the display tree fill of version %d: %w", version, err)
	}
	if err := fill.QueryRow(ctx,
		`select through, done from text_tree_rebuild where version = $1`, version,
	).Scan(&through, &done); err != nil {
		return time.Time{}, false, fmt.Errorf("read the display tree fill's cursor at version %d: %w", version, err)
	}
	return through, done, nil
}

// nextBatch reads the newest whole batch between the horizon and the cursor. It returns each
// text with its display mode, the next cursor and whether the fill reached the end of the range.
func nextBatch(ctx context.Context, fill *store.Pool, through, horizon time.Time) (texts []texttrees.ModeText, cut time.Time, last bool, err error) {
	head, err := headMoments(ctx, fill, through, horizon)
	if err != nil {
		return nil, time.Time{}, false, err
	}
	if len(head) < fillBatch {
		last, cut = true, horizon
	} else {
		cut = head[fillBatch-1]
	}
	whole, err := readCandidates(ctx, fill, wholeBatch, through, cut)
	if err != nil {
		return nil, time.Time{}, false, err
	}
	texts, err = textsOf(ctx, fill, whole)
	return texts, cut, last, err
}

// headMoments lists the moments of all the heads between the horizon and the cursor,
// newest first across the kinds. The fillBatch-th moment marks a cut about one batch below
// the cursor. It is strictly below the cursor, so the fill always advances.
//
// A kind whose head is ordered by something other than time - the reviews' is - can name a row
// older than that cut and leave a newer one out. Neither matters here: the rows the batch takes
// are wholeBatch's, every stored text in the range the cut opens.
func headMoments(ctx context.Context, fill *store.Pool, through, horizon time.Time) ([]time.Time, error) {
	var head []time.Time
	for _, query := range headOfKind {
		rows, err := fill.Query(ctx, query, through, horizon, fillBatch)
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

// candidate is one row that holds a stored text: the kind of row it is and the key that reads it
// back - the row's id, and for a component the project it belongs to too.
type candidate struct {
	kind  string
	owner string
	id    string
}

// readCandidates lists a batch from every kind and drains the query before the fill reads
// the matching texts and stores their trees.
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

// textsOfKind reads the selected non-document texts of one kind by key. A row deleted
// between listing and reading the batch is absent, and so is the text it held.
func textsOfKind(ctx context.Context, fill *store.Pool, kind string, owners, ids []string) ([]string, error) {
	switch kind {
	case kindComment:
		return textColumn(ctx, fill, kind, `select body from comments where id = any($1::uuid[])`, ids)
	case kindMessage:
		return textColumn(ctx, fill, kind, `select body from messages where id = any($1::uuid[])`, ids)
	case kindBroadcast:
		return textColumn(ctx, fill, kind, `select body from broadcasts where id = any($1::uuid[])`, ids)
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

// textColumn reads one text column of one kind of row.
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

// retainVersions deletes trees below the newest eligible finished fill. A null done_at
// means the previous release finished it. Keep the newest cursor below the bound so a
// rollback parses misses on demand instead of restarting its fill.
func retainVersions(ctx context.Context, fill *store.Pool, version int) (trees, cursors int64, err error) {
	var bound *int
	if err := fill.QueryRow(ctx, `
		select max(version) from text_tree_rebuild
		where done and version <= $1 and (done_at is null or done_at <= now() - $2::interval)
	`, version, retainAfterFill).Scan(&bound); err != nil {
		return 0, 0, fmt.Errorf("read the display tree version bound: %w", err)
	}
	if bound == nil {
		return 0, 0, nil
	}
	trees, err = deleteTreeBatches(ctx, fill, deleteOlderVersions, *bound)
	if err != nil {
		return trees, 0, err
	}
	tag, err := fill.Exec(ctx, `
		delete from text_tree_rebuild
		where version < (select max(version) from text_tree_rebuild where version < $1)
	`, *bound)
	if err != nil {
		return trees, 0, fmt.Errorf("prune old display tree fill cursors: %w", err)
	}
	return trees, tag.RowsAffected(), nil
}

// A retention step uses its index first without a cursor, then seeks from the last
// deleted key. The final unbounded search catches eligible inserts behind the cursor.
type treeDeleteQuery struct {
	first, next string
	byAge       bool
}

var deleteOlderVersions = treeDeleteQuery{
	first: pickVersions + deleteVersionBatch,
	next:  pickVersions + ` and (version, mode, sum) > ($4, $5, $6)` + deleteVersionBatch,
}

var deleteOldTrees = treeDeleteQuery{
	first: pickAges + deleteAgeBatch,
	next: pickAges + `
		and created_at >= $4 and (created_at, version, mode, sum) > ($4, $5, $6, $7)` + deleteAgeBatch,
	byAge: true,
}

// The windows sum only the first $2 candidates, using the stored size without fetching
// the tree from TOAST. Always take the first row even if it alone exceeds $3. The TIDs
// from this statement's snapshot let the delete visit only the selected rows.
const pickVersions = `
	with picked as (
		select ctid, version, mode, sum, pg_column_size(tree) as bytes
		from text_trees where version < $1`

const deleteVersionBatch = `
		order by version, mode, sum limit $2
	), sized as (
		select ctid, row_number() over batch as position, sum(bytes) over batch as total
		from picked window batch as (order by version, mode, sum rows unbounded preceding)
	), deleted as (` + deleteSizedTrees + ` returning version, mode, sum)
	select count(*) over (), version, mode, sum from deleted
	order by version desc, mode desc, sum desc limit 1`

const pickAges = `
	with picked as (
		select ctid, created_at, version, mode, sum, pg_column_size(tree) as bytes
		from text_trees where created_at < $1`

const deleteAgeBatch = `
		order by created_at, version, mode, sum limit $2
	), sized as (
		select ctid, row_number() over batch as position, sum(bytes) over batch as total
		from picked window batch as (order by created_at, version, mode, sum rows unbounded preceding)
	), deleted as (` + deleteSizedTrees + ` returning created_at, version, mode, sum)
	select count(*) over (), created_at, version, mode, sum from deleted
	order by created_at desc, version desc, mode desc, sum desc limit 1`

const deleteSizedTrees = `
	delete from text_trees
	where ctid = any(array(select ctid from sized where position = 1 or total <= $3))`

// deleteTreeBatches commits each deletion separately, then seeks from its last key
// instead of walking the dead index entries from earlier batches.
func deleteTreeBatches(ctx context.Context, fill *store.Pool, query treeDeleteQuery, bound any) (trees int64, err error) {
	args := [7]any{bound, retainBatch, int64(retainBatchBytes)}
	n := 3
	for {
		sql := query.first
		if n > 3 {
			sql = query.next
		}
		var deleted int64
		var created time.Time
		var version int32
		var mode int16
		var sum []byte
		row := fill.QueryRow(ctx, sql, args[:n]...)
		if query.byAge {
			err = row.Scan(&deleted, &created, &version, &mode, &sum)
		} else {
			err = row.Scan(&deleted, &version, &mode, &sum)
		}
		if errors.Is(err, pgx.ErrNoRows) {
			if n == 3 {
				return trees, nil
			}
			n = 3
			continue
		}
		if err != nil {
			return trees, fmt.Errorf("delete a batch of display trees: %w", err)
		}
		trees += deleted
		offset := 3
		if query.byAge {
			args[offset] = created
			offset++
		}
		args[offset], args[offset+1], args[offset+2] = version, mode, sum
		n = offset + 3
	}
}
