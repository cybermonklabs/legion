package store

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgconn"
)

// SearchWriteCommittedLine is the line a process writes for each item a transaction of its own
// queued on search_items_queue, once that transaction's commit has returned: the item's kind and
// id, and committed_at, the moment the commit returned (RFC 3339 with nanoseconds, UTC).
// SearchWriteTakenLine is the line a process writes for each item DrainSearchItemsQueueIn applied
// to search_items, once the caller's commit has returned, with the same attributes. For a write, the
// first taken line of its item at or after its committed line, less that committed line, is how
// long the keyword index took to answer it.
const (
	SearchWriteCommittedLine = "dispatch: committed a searchable write"
	SearchWriteTakenLine     = "dispatch: the keyword index took a write"
)

// searchWriteStampsSetting is the setting on which search_items_queue_stamp (migration
// 20261224201702) sends a session, at the commit of a transaction that queued rows of
// search_items_queue, one notice for each such row it still holds (queuedSearchItemNotice).
const searchWriteStampsSetting = "dispatch.search_write_stamps"

// queuedSearchItemNotice is that notice's message; its detail is the row's kind and item id,
// separated by a space.
const queuedSearchItemNotice = "dispatch: queued a searchable item"

const (
	queuedSearchItemsKey = "dispatch.store.queuedSearchItems"
	takenSearchItemsKey  = "dispatch.store.takenSearchItems"
)

// stampSearchWrites has each connection that config opens set searchWriteStampsSetting in its
// startup message, keep the items its notices name (noteQueuedSearchItem), and write
// SearchWriteCommittedLine for them once the statement they came with has committed
// (settleQueuedSearchItems). The notices come with the commit's own statement, so a write sends no
// statement more. Every pool of the store copies the shared pool's config (openPoolLocked).
func stampSearchWrites(config *pgx.ConnConfig) {
	config.RuntimeParams[searchWriteStampsSetting] = "on"
	config.OnNotice = noteQueuedSearchItem
	config.Tracer = multitracer.New(config.Tracer, searchWriteStamps{})
}

func noteQueuedSearchItem(conn *pgconn.PgConn, notice *pgconn.Notice) {
	if notice.Message != queuedSearchItemNotice {
		return
	}
	kind, id, _ := strings.Cut(notice.Detail, " ")
	custom := conn.CustomData()
	queued, _ := custom[queuedSearchItemsKey].([]SearchItemKey)
	custom[queuedSearchItemsKey] = append(queued, SearchItemKey{Kind: kind, ID: id})
}

type searchWriteStamps struct{}

func (searchWriteStamps) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (searchWriteStamps) TraceQueryEnd(_ context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	settleQueuedSearchItems(conn.PgConn(), data.CommandTag, data.Err)
}

func (searchWriteStamps) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (searchWriteStamps) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (searchWriteStamps) TraceBatchEnd(_ context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	settleQueuedSearchItems(conn.PgConn(), pgconn.CommandTag{}, data.Err)
}

func (searchWriteStamps) TraceCopyFromStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceCopyFromStartData) context.Context {
	return ctx
}

func (searchWriteStamps) TraceCopyFromEnd(_ context.Context, conn *pgx.Conn, data pgx.TraceCopyFromEndData) {
	settleQueuedSearchItems(conn.PgConn(), data.CommandTag, data.Err)
}

// settleQueuedSearchItems runs as each statement, batch or copy of conn ends. Where it left no
// transaction open it ended one: queued and applied items are logged only where it succeeded and
// was no commit that rolled back (whose tag is ROLLBACK), and are forgotten otherwise.
func settleQueuedSearchItems(conn *pgconn.PgConn, tag pgconn.CommandTag, err error) {
	custom := conn.CustomData()
	queued, _ := custom[queuedSearchItemsKey].([]SearchItemKey)
	taken, _ := custom[takenSearchItemsKey].([]SearchItemKey)
	if (len(queued) == 0 && len(taken) == 0) || conn.TxStatus() != 'I' {
		return
	}
	delete(custom, queuedSearchItemsKey)
	delete(custom, takenSearchItemsKey)
	if err != nil || tag.String() == "ROLLBACK" {
		return
	}
	at := time.Now()
	logSearchItems(SearchWriteCommittedLine, queued, at)
	logSearchItems(SearchWriteTakenLine, taken, at)
}

// logSearchItems writes line once for each distinct item of items, with at as its committed_at.
func logSearchItems(line string, items []SearchItemKey, at time.Time) {
	committedAt := at.UTC().Format(time.RFC3339Nano)
	logged := make(map[SearchItemKey]bool, len(items))
	for _, item := range items {
		if logged[item] {
			continue
		}
		logged[item] = true
		slog.Info(line, "kind", item.Kind, "id", item.ID, "committed_at", committedAt)
	}
}
