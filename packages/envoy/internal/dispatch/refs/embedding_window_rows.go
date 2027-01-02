package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// DocumentWindowKind is the embeddings kind of a window of a document's blocks, as
// ItemKind.WindowKind is of a comment's, a message's or an ask's.
const DocumentWindowKind = "document_block"

// WindowKinds is every kind an embeddings window row is written under, as a literal SQL list. A
// statement naming them as literals is one the planner can prove embeddings_window_owner's
// partial predicate for, whatever a parameter holds (writeWindows).
const WindowKinds = `('document_block', 'comment_block', 'message_block', 'ask_part')`

// blockEmbeddingStatesStatement is the read BlockEmbeddingStates sends, and
// QueueBlockEmbeddingStates queues, of the windows of kind $1 under owner key $2: each block a
// window covers, and whether every window covering it holds a vector of its current text. While the
// kept triggers stand, embeddings holds each window's current text, and an embedder of the release
// before leaves the queue row of a window it stored, so the queue is read only once they do not.
const blockEmbeddingStatesStatement = `
		select covered.block_id, bool_and(w.current)
		from (
			select coalesce(q.covers, e.covers) as covers,
			       e.embedded_hash is not distinct from coalesce(q.content_hash, e.content_hash) as current
			from (
				select id, covers, content_hash, embedded_hash from embeddings
				where kind = $1 and kind in ` + WindowKinds + ` and split_part(id, '#', 1) = $2
			) e full join (
				select id, covers, content_hash from public.embedding_queue_windows($1, $2)
				where not public.search_upkeep_kept_triggers_stand()
			) q using (id)
		) w cross join unnest(w.covers) as covered(block_id)
		group by covered.block_id
	`

// BlockEmbeddingStates is where meaning search stands on each block of the owner whose windows
// are kind kind under ownerKey: model.BlockEmbedded for a block every window covering it holds
// a vector of its current text for, model.BlockEmbeddingPending while one of them waits for its
// vector. A block no window covers is in no entry of the map, which a reader of one block reads
// as model.BlockNotEmbedded - a block the indexer puts in no window, and every block of an owner
// whose windows are not written yet. The read names the window kinds as literals beside the
// parameter, as every read and write of a window does (writeWindows), so the planner can prove
// embeddings_window_owner's partial predicate and reach the owner's rows through that index.
//
// It lives here, with the writes of the rows it reads, so the list of window kinds is held in
// one place: this package's WindowKinds, migration 20261102233630's index predicate and the
// column the two of them name.
func BlockEmbeddingStates(ctx context.Context, q store.Queryer, kind, ownerKey string) (map[string]string, error) {
	rows, err := q.Query(ctx, blockEmbeddingStatesStatement, kind, ownerKey)
	if err != nil {
		return nil, fmt.Errorf("read the embedding state of the blocks of %s %s: %w", kind, ownerKey, err)
	}
	return scanBlockEmbeddingStates(rows, kind, ownerKey)
}

// QueueBlockEmbeddingStates queues in b the read BlockEmbeddingStates makes of the blocks of the
// owner whose windows are kind kind under ownerKey, for a caller that reads several owners' at
// once (api's describedTexts). Once b's results close with no error, *states holds what
// BlockEmbeddingStates answers; a failure of the read is the error the close answers, worded as
// BlockEmbeddingStates words it.
func QueueBlockEmbeddingStates(b *pgx.Batch, kind, ownerKey string, states *map[string]string) {
	b.Queue(blockEmbeddingStatesStatement, kind, ownerKey).Query(func(rows pgx.Rows) error {
		read, err := scanBlockEmbeddingStates(rows, kind, ownerKey)
		*states = read
		return err
	})
}

// scanBlockEmbeddingStates reads rows, the answer of blockEmbeddingStatesStatement for the windows
// of kind kind under ownerKey, into the states BlockEmbeddingStates answers.
func scanBlockEmbeddingStates(rows pgx.Rows, kind, ownerKey string) (map[string]string, error) {
	defer rows.Close()
	states := map[string]string{}
	for rows.Next() {
		var blockID string
		var current bool
		if err := rows.Scan(&blockID, &current); err != nil {
			return nil, fmt.Errorf("scan the embedding state of a block of %s %s: %w", kind, ownerKey, err)
		}
		states[blockID] = model.BlockEmbeddingPending
		if current {
			states[blockID] = model.BlockEmbedded
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the embedding state of the blocks of %s %s: %w", kind, ownerKey, err)
	}
	return states, nil
}

// EmbeddedTextVersion is the version of the text Dispatch embeds for meaning search: an issue's
// title and the head of its spec (issue_embedding_text), and the windows of blocks this file
// writes (DocumentWindows and the windows of comments, messages and asks). Today one text is
// embedded, version 1. A search's record names it beside the embedder's identity as the vector set
// that answered (api's search record), and it is an input of the search's pipeline version
// (api's searchPipelineInputs), so a change of the embedded text changes the version a record
// names.
const EmbeddedTextVersion = 1

// documentWindowBatch is the most windows that DocumentWindows writes or deletes in one transaction, which holds
// the document's owner. The first write of a window takes about 0.2 ms.
const documentWindowBatch = 2000

// DocumentWindows writes the windows of one read of a document in transactions of a bounded size, so that neither
// the blocks the document has nor those it lost decide how long its owner is held. The last batch alone stamps the
// state the blocks are in, so the window arm can tell these windows from ones an older build left behind, and clears
// the marker, so a document whose windows were begun and not ended stays owed them.
//
// The blocks are the document's in document order, each parent before its children, and the markdown is the text they
// index into. The context of each window is the document's own title and the heading above it
// (itemblocks.DocumentWindows). Each batch reads the title before its first write, so a transaction takes its
// transaction id at that write and holds it only to the commit.
//
// No batch looks again at what an earlier one wrote. So the caller checks under each lock that the document stands as
// it was read and that its document_block_versions row is the one that the batch before left: each batch writes that
// row, and a pass with another plan, which can delete these windows, shows there before it has ended.
type DocumentWindows struct {
	artifactID string
	markdown   string
	blocks     []pmdoc.BlockOffset

	// title is the document's name that unwritten and kept were planned with.
	title     *string
	unwritten []windowToWrite
	kept      []string
}

func NewDocumentWindows(artifactID, markdown string, blocks []pmdoc.BlockOffset) *DocumentWindows {
	return &DocumentWindows{artifactID: artifactID, markdown: markdown, blocks: blocks}
}

func (w *DocumentWindows) plan(title string) {
	w.title = &title
	w.unwritten, w.kept = windowsToWrite(w.artifactID, documentWindows(title, w.markdown, w.blocks))
}

// Write writes or deletes the next batch, for the caller to commit, and answers true where it was the last one. A
// document that got another name since the batch before starts again. The deletes come last, so a search in between
// still finds the text that stands.
func (w *DocumentWindows) Write(ctx context.Context, tx pgx.Tx) (last bool, err error) {
	title, err := documentTitle(ctx, tx, w.artifactID)
	if err != nil {
		return false, err
	}
	if w.title == nil || *w.title != title {
		w.plan(title)
	}
	if len(w.unwritten) > documentWindowBatch {
		return false, w.writeBatch(ctx, tx, documentWindowBatch)
	}
	rows, err := tx.Query(ctx, droppedWindows(storedOrQueuedWindows, "$3")+` limit $4`,
		DocumentWindowKind, w.artifactID, w.kept, documentWindowBatch+1)
	if err != nil {
		return false, fmt.Errorf("list the dropped windows of document %s: %w", w.artifactID, err)
	}
	dropped, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return false, fmt.Errorf("list the dropped windows of document %s: %w", w.artifactID, err)
	}
	switch {
	case len(dropped) <= documentWindowBatch:
		return true, w.writeLast(ctx, tx)
	case len(w.unwritten) > 0:
		return false, w.writeBatch(ctx, tx, len(w.unwritten))
	}
	return false, w.deleteBatch(ctx, tx, dropped[:documentWindowBatch])
}

// queueStart leaves the document's row with the values that it has.
func (w *DocumentWindows) queueStart(b *store.WriteBatch) (restore func()) {
	queueWindowLocks(b, DocumentWindowKind, w.artifactID)
	restore = b.QueueStatementTimeout(windowsStatementTimeout)
	b.Queue(fmt.Sprintf("write the row of document %s beside a batch of its windows", w.artifactID),
		`update document_block_versions set windows_owed_at = windows_owed_at where artifact_id = $1::uuid`, w.artifactID)
	return restore
}

func (w *DocumentWindows) writeBatch(ctx context.Context, tx pgx.Tx, size int) error {
	payload, err := json.Marshal(w.unwritten[:size])
	if err != nil {
		return fmt.Errorf("encode a batch of the windows of document %s: %w", w.artifactID, err)
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		restore := w.queueStart(b)
		b.Queue(fmt.Sprintf("write a batch of the windows of document %s", w.artifactID),
			`select embedding_windows_enqueue($1, $2, $3::jsonb)`, DocumentWindowKind, w.artifactID, payload)
		restore()
		return nil
	}); err != nil {
		return err
	}
	w.unwritten = w.unwritten[size:]
	return nil
}

func (w *DocumentWindows) deleteBatch(ctx context.Context, tx pgx.Tx, batch []string) error {
	return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		restore := w.queueStart(b)
		b.Queue(fmt.Sprintf("delete a batch of the dropped windows of document %s", w.artifactID),
			`delete from embeddings where kind = $1 and id = any($2::text[])`, DocumentWindowKind, batch)
		restore()
		queueDequeue(b, DocumentWindowKind, w.artifactID,
			`array(select id from public.embedding_queue_windows($1, $2) where id <> all($3::text[]))`, batch)
		return nil
	})
}

func (w *DocumentWindows) writeLast(ctx context.Context, tx pgx.Tx) error {
	// The state is read from document_block_versions inside the statement, which also clears the
	// marker that listed the document, so the clear and the windows it stands for cannot come
	// apart (DocumentsOwedWindows).
	state := blockState{
		query: `update document_block_versions v set windows_owed_at = null
		          where v.artifact_id = $5::uuid returning ` + documentBlockState + ` as block_state`,
		args: []any{w.artifactID},
	}
	return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		return queueWindowsBounded(b, DocumentWindowKind, w.artifactID, w.unwritten, w.kept, state, windowsStatementTimeout)
	})
}

// SettleUnindexedDocumentWindows settles the window marker (windows_owed_at) of document
// artifactID where it holds no indexed version and no block - its document_block_versions row's
// version null and no row of document_blocks - and answers whether it holds neither. It writes
// nothing else: no window row, no stamp of embedding_window_states, and nothing of the row but
// the marker, which it clears only where the marker stands. The window arm calls it under the
// document owner's lock, which every pass that indexes the document, and so writes its version
// and its block rows, takes, and for a retired document alone (docs.lockWindowOwner): a retired
// document takes no new text, so one with neither owes no windows, and no pass indexes it (docs'
// owedDocuments and indexOwedDocument).
func SettleUnindexedDocumentWindows(ctx context.Context, tx pgx.Tx, artifactID string) (bool, error) {
	var unindexed bool
	if err := tx.QueryRow(ctx, settleUnindexedDocumentWindowsStatement, artifactID).Scan(&unindexed); err != nil {
		return false, fmt.Errorf("settle the window marker of %s, which holds no block index: %w", artifactID, err)
	}
	return unindexed, nil
}

// settleUnindexedDocumentWindowsStatement is SettleUnindexedDocumentWindows' one statement: $1
// is the document. It reads the row and the document's first block row through their keys, and
// clears the marker in the same statement.
const settleUnindexedDocumentWindowsStatement = `
	with unindexed as (
		select v.artifact_id, v.windows_owed_at from document_block_versions v
		where v.artifact_id = $1::uuid and v.version is null
		  and not exists (select 1 from document_blocks b where b.artifact_id = v.artifact_id)
	),
	settled as (
		update document_block_versions v set windows_owed_at = null
		from unindexed u
		where v.artifact_id = u.artifact_id and u.windows_owed_at is not null
	)
	select exists (select 1 from unindexed)`

func documentWindows(title, markdown string, blocks []pmdoc.BlockOffset) []itemblocks.Window {
	nodes := versionNodes{blocks: blocks, repeated: repeatedBlockIDs(blocks)}
	return itemblocks.DocumentWindows(title, documentBlockTexts(markdown, nodes))
}

// documentTitle is the name document artifactID's artifacts row holds, which the windows of its
// blocks embed: the one reader of it is the window arm's write above, whose document is stored.
func documentTitle(ctx context.Context, q store.Queryer, artifactID string) (string, error) {
	var title string
	if err := q.QueryRow(ctx, `select name from artifacts where id = $1::uuid`, artifactID).Scan(&title); err != nil {
		return "", fmt.Errorf("read the title of %s for its windows: %w", artifactID, err)
	}
	return title, nil
}

// documentBlockTexts is each of nodes holding text of its own, in document order, with that text
// (markdown[From:To]): a block inside another is left out, since the window of its parent
// already holds its text and no window should embed one passage twice. The blocks are in
// document order, each parent before its children, so a block starting before the last kept one
// ended is inside it.
func documentBlockTexts(markdown string, nodes versionNodes) []itemblocks.WindowBlock {
	blocks := make([]itemblocks.WindowBlock, 0, len(nodes.blocks))
	end := 0
	for position, node := range nodes.blocks {
		if !nodes.node(position) || node.To <= node.From || node.From < end {
			continue
		}
		end = node.To
		blocks = append(blocks, itemblocks.WindowBlock{ID: node.ID, Type: node.Type, Text: markdown[node.From:node.To]})
	}
	return blocks
}

// blockState is how one write of an owner's windows (writeWindows) tells that write what state
// the blocks those windows cover are in: one query returning a single block_state column, which
// the write runs as a common table expression and stamps beside the windows. Both owners'
// queries are updates: an item's clears the marker that listed it on the kind's state row and
// returns the state that row holds (clearItemWindowsOwed), and a document's clears the same
// marker on document_block_versions and returns the version its blocks are indexed at
// (DocumentWindows). The query numbers its parameters from $5 and passes their values in
// args, since writeWindows holds $1 to $4.
type blockState struct {
	before, query string
	args          []any
}

// writeWindows writes windows as the windows of owner ownerKey, of kind kind, in the caller's
// transaction: each takes the id "<owner key>#<its id suffix>" through
// embedding_windows_enqueue, which rewrites a row only where the hash of its text moved, and the
// owner's rows of that kind the new set does not name are deleted. Rewriting an owner's windows
// when none of them changed therefore leaves every row's vector, attempts and wait as they
// stand, and an owner left with no block loses every window it had.
//
// One statement writes every window, sent with its locks before it and the delete of the owner's
// queued windows after it, once the first lock's lift has run (store.WriteBatch.Send), so a document
// of fifty windows costs two round trips, and the marker that listed the owner is settled with the
// write, an item's and a document's alike (clearItemWindowsOwed, DocumentWindows). The owner's
// slot (takeWindowSlot) goes before the rows (lockWindows), the order that the embedder and the
// activation of search upkeep take them in. These are the last statements of the transaction that
// sends them, and everything they write was decided before the locks, so the transaction takes its
// transaction id here and holds it only to the commit (DocumentWindows, WriteItemWindows).
//
// The state query, the stamp of what it returns and the delete are common table expressions, and
// Postgres runs a data-modifying one exactly once and to completion whether or not the select reads
// it. The delete cannot race the enqueue: it names only ids the new set does not hold, and the
// enqueue writes only ids it does.
//
// The stored windows meet the wanted ones in a full join (droppedWindows), which Postgres can run as
// a hash or a merge join alone, so no estimate makes the delete grow with the square of the windows. It
// stands in a materialized expression: the delete's own condition would else turn it into a join that
// a nested loop can run.
//
// The lock and the delete name the kind twice, as the parameter and in the literal list of every
// window kind, because a generic plan knows nothing of what the parameter holds: the literal list
// is what lets the planner prove embeddings_window_owner's partial predicate and read the owner's
// rows through that index.
func writeWindows(ctx context.Context, tx pgx.Tx, kind, ownerKey string, windows []itemblocks.Window, state blockState) error {
	return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		rows, ids := windowsToWrite(ownerKey, windows)
		return queueWindowsBounded(b, kind, ownerKey, rows, ids, state, windowsStatementTimeout)
	})
}

const windowsStatementTimeout = 150 * time.Second

const takeWindowSlot = `select public.search_upkeep_touch_slots(array[public.search_upkeep_slot($1, $2)])`

const lockWindows = `
	select from embeddings
	where kind = $1 and kind in ` + WindowKinds + ` and split_part(id, '#', 1) = $2
	order by kind, id
	for update`

// queueWindows is writeWindows' locks and statements queued on a write phase's batch, for a writer
// that decides the windows before it writes anything and sends its writes as one batch: the delete
// of a post, whose item is left with no block and so with no window (TombstoneItem).
func queueWindows(b *store.WriteBatch, kind, ownerKey string, windows []itemblocks.Window, state blockState) error {
	rows, ids := windowsToWrite(ownerKey, windows)
	return queueWindowsBounded(b, kind, ownerKey, rows, ids, state, 0)
}

// queueWindowsBounded writes rows and deletes each window of the owner that ids does not name.
func queueWindowsBounded(b *store.WriteBatch, kind, ownerKey string, rows []windowToWrite, ids []string, state blockState, bound time.Duration) error {
	statement, args, err := windowsStatement(kind, ownerKey, rows, ids, state)
	if err != nil {
		return err
	}
	queueWindowLocks(b, kind, ownerKey)
	restore := func() {}
	if bound > 0 {
		restore = b.QueueStatementTimeout(bound)
	}
	b.Queue(fmt.Sprintf("write the windows of %s %s", kind, ownerKey), statement, args...)
	restore()
	queueDroppedQueuedWindows(b, kind, ownerKey, ids)
	return nil
}

func queueWindowLocks(b *store.WriteBatch, kind, ownerKey string) {
	b.QueueLockWait("lock the window input tables", `lock table issues, embeddings in access share mode`)
	b.QueueLockWait(fmt.Sprintf("take the search upkeep slot of %s %s", kind, ownerKey), takeWindowSlot, kind, ownerKey)
	b.QueueLockWait(fmt.Sprintf("lock the windows of %s %s", kind, ownerKey), lockWindows, kind, ownerKey)
}

// queueDroppedQueuedWindows deletes the owner's queued windows that ids does not name.
func queueDroppedQueuedWindows(b *store.WriteBatch, kind, ownerKey string, ids []string) {
	queueDequeue(b, kind, ownerKey, `$3::text[]`, ids)
}

// queueDequeue deletes the owner's queued windows but those that the SQL of kept names, which reads ids as $3. The
// delete runs inside a function, whose generic plan would compare each queued window with every kept id, so it is
// planned for its values.
func queueDequeue(b *store.WriteBatch, kind, ownerKey, kept string, ids []string) {
	b.Queue("plan the delete of the dropped queued windows for its values", planForItsValues)
	b.Queue(fmt.Sprintf("delete the dropped queued windows of %s %s", kind, ownerKey),
		`select embedding_windows_dequeue($1, $2, `+kept+`)`, kind, ownerKey, ids)
	b.Queue("plan the statements after it as the session does", planAsTheSession)
}

const storedWindows = `
				select id from embeddings
				where kind = $1 and kind in ` + WindowKinds + ` and split_part(id, '#', 1) = $2`

const storedOrQueuedWindows = storedWindows + `
				union
				select id from public.embedding_queue_windows($1, $2)`

func droppedWindows(stored, wanted string) string {
	return `
			select stored.id
			from (` + stored + `
			) stored
			full join unnest(` + wanted + `::text[]) as wanted (id) on wanted.id = stored.id
			where wanted.id is null
		`
}

type windowToWrite struct {
	Suffix string   `json:"suffix"`
	Text   string   `json:"text"`
	Covers []string `json:"covers"`
}

func windowsToWrite(ownerKey string, windows []itemblocks.Window) (rows []windowToWrite, ids []string) {
	rows = make([]windowToWrite, 0, len(windows))
	ids = make([]string, 0, len(windows))
	places := make(map[string]int, len(windows))
	for _, window := range windows {
		written := windowToWrite{Suffix: window.IDSuffix, Text: window.Text, Covers: window.Covers}
		// A block can carry the very id that names a piece of a longer one (itemblocks.Windows), and
		// one insert cannot write a row twice.
		if place, named := places[window.IDSuffix]; named {
			rows[place] = written
			continue
		}
		places[window.IDSuffix] = len(rows)
		rows, ids = append(rows, written), append(ids, ownerKey+"#"+window.IDSuffix)
	}
	return rows, ids
}

func windowsStatement(kind, ownerKey string, rows []windowToWrite, ids []string, state blockState) (string, []any, error) {
	payload, err := json.Marshal(rows)
	if err != nil {
		return "", nil, fmt.Errorf("encode the windows of %s %s: %w", kind, ownerKey, err)
	}
	return `
		with ` + state.before + ` state as (
			` + state.query + `
		),
		stamped as (
			insert into embedding_window_states (kind, owner_key, block_state, written_at)
			select $1::text, $2::text, state.block_state, now() from state
			on conflict (kind, owner_key) do update
			  set block_state = excluded.block_state, written_at = excluded.written_at
		),
		gone as materialized (` + droppedWindows(storedWindows, "$4") + `),
		dropped as (
			delete from embeddings e using gone where e.kind = $1 and e.id = gone.id
		)
		select embedding_windows_enqueue($1, $2, $3::jsonb)
	`, append([]any{kind, ownerKey, payload, ids}, state.args...), nil
}

const documentBlockState = `coalesce(v.version::text, '')`

// DocumentsOwedWindows lists at most limit documents whose blocks the index holds - a document
// can hold none, and such a one is listed too - and whose windows do not stand for those
// blocks, and each marked retired document that holds no block index, in artifact id order past
// after (empty: from the start), for the block-index tick's window arm. A document written
// before meaning search moved to windows has blocks and no window; one whose version write
// failed after its blocks were written has the same; and every document written since this arm
// last windowed it is one too, because a version write records the blocks and leaves the
// windows here (BlockIndexing.Queue).
//
// The read is of the marker, windows_owed_at (migration 20261108070000), which is the
// question written down rather than asked of state, as the items' is (ItemsOwedWindows): the
// version write and 0122's trigger set it, a settlement and a rebuild
// that end without a new version set it (docs.oweDocumentWindows), rebuild-refs reaches it through the re-index, and
// migration 20261108070100 set it once for every document whose windows were already stale
// when the column arrived. The one statement that writes a document's windows clears it,
// beside the stamp of the version those windows were written from (DocumentWindows,
// writeWindows), so the clear and the windows cannot come apart; that statement's own
// `dropped` is the only delete of a window row in the server beside DocumentWindows' batches, which
// leave the marker standing, and a route that removes one otherwise marks its owner here, or this
// read will not see it. The marker of a retired document that holds no block index is cleared
// alone, with no window written (SettleUnindexedDocumentWindows).
//
// The reading this replaced decided owedness from state - whether a stamp stood at the
// version the blocks are indexed at, and whether a window row existed at all - which is two
// index probes for every row of document_block_versions: 112-122 ms a pass with 67,496 buffer
// hits over the load-test deployment's 9,881 documents, for an answer of no rows, and a tick
// runs it every 2 s while the arm has a full batch (INFRA-988).
func DocumentsOwedWindows(ctx context.Context, q store.Queryer, after string, limit int) ([]string, error) {
	rows, err := q.Query(ctx, documentsOwedWindowsQuery, uuidAfter(after), limit)
	if err != nil {
		return nil, fmt.Errorf("list the documents whose windows do not stand for their blocks: %w", err)
	}
	documents, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("list the documents whose windows do not stand for their blocks: %w", err)
	}
	return documents, nil
}

// documentsOwedWindowsQuery is the statement DocumentsOwedWindows sends: $1 is the id its
// batch starts after and $2 the most ids it answers. The tests read the statement from here
// rather than from a copy of it (document_windows_owed_test.go).
//
// The driving rows are the marked rows of document_block_versions, read through its partial
// index on windows_owed_at, whose key is the artifact id: the index holds the owed rows
// alone, in the order the batch pages by, so the keyset cursor and the limit are both the
// index's own and the read costs what the arm has to do rather than what the deployment has
// stored.
//
// Three kinds of marked row are this arm's, and the lateral joins are what tell them from the
// rows that are not:
//
//   - a document the block index has reached, whose row carries the version its blocks are
//     indexed at. A version holding no block is one of them: an issue created with no spec
//     carries a spec.md whose markdown is empty, so the index holds no row of
//     document_blocks for it to be found by. The arm windows such a document to no window,
//     which deletes whatever windows a version that did hold blocks left behind and clears
//     the marker in the one statement (DocumentWindows, writeWindows). The semi-join
//     this replaced dropped it, and since that statement is the only one that clears the
//     marker, the row stayed marked for ever: an entry in the partial index that every later
//     pass paid a probe for and no pass could ever remove (INFRA-988).
//   - a document owed a block index (version null) that holds the blocks of an earlier
//     version. Its stored version's windows are this arm's to write while the owed arm
//     cannot index it, which is what a document whose live text stays ahead of its latest
//     version needs (docs.windowDocument).
//   - a retired document (artifact_retirements) that holds neither an indexed version nor a
//     block. A retired document takes no new text, so it owes no windows: the arm settles its
//     marker under the owner's lock and writes nothing else for it
//     (SettleUnindexedDocumentWindows, docs.lockWindowOwner). The owed-document arm lists no
//     retired document and writes nothing for it (docs' owedDocuments and indexOwedDocument),
//     so no other pass settles that marker, and a listing that rejected such a row before its
//     limit would read it again on every pass, since a listing that is not full starts the
//     next one from the first row.
//
// A marked row with neither, of a document that is not retired - a document an older build
// wrote, owed a block index and holding no block yet - is not this arm's, as the items' is
// not: windows under no block are not its to write, the owed-document arm indexes it, and that
// index marks it here again.
//
// The blocks and the retirement are each read through a lateral join rather than as
// `v.version is not null or exists (…)`: an EXISTS under an OR is a correlated subplan the
// planner runs per marked row, which the plan test refuses. Each lateral join makes one keyed
// probe for each marked row read - of document_blocks by the document's id, and of
// artifact_retirements_pkey by the document's id, as DocumentRetired probes it - and its inner
// limit stops that probe at its first row.
const documentsOwedWindowsQuery = `
	select v.artifact_id::text from document_block_versions v
	left join lateral (
		select 1 from document_blocks b where b.artifact_id = v.artifact_id limit 1
	) held (block) on true
	left join lateral (
		select 1 from artifact_retirements r where r.artifact_id = v.artifact_id limit 1
	) retired (retirement) on true
	where v.windows_owed_at is not null
	  and v.artifact_id > $1::uuid
	  and (v.version is not null or held.block is not null or retired.retirement is not null)
	order by v.artifact_id limit $2`

// uuidAfter is a keyset cursor over uuids: the id a batch starts after, or the nil uuid, which
// is below every uuid a row holds, when a batch starts from the beginning.
func uuidAfter(after string) string {
	if after == "" {
		return "00000000-0000-0000-0000-000000000000"
	}
	return after
}
