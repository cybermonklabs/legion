package store

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/envoy/pgdsn"
)

// SearchWriteCommittedLine is the line a process writes for each item a transaction of its own
// queued on search_items_queue, once that transaction's commit has returned: the item's kind and
// id, and committed_at, the moment the commit returned (RFC 3339 with nanoseconds, UTC).
// SearchWriteTakenLine is the line a process writes for each item that one batch of
// DrainSearchItemsQueueIn applied to search_items, once the caller's commit has returned, with the
// same attributes and read_at, the moment before the batch read its first item's text. A write pairs
// with the first taken line of its item whose read_at is after the write's committed_at, and where
// there is none, once search_items_queue holds no row of the item, with the last whose committed_at
// is. That line's committed_at less the write's is how long the keyword index took to answer it, or
// longer. An edit that commits after a batch read its item is not in that batch's row, though the
// batch commits after it, so it pairs with a later batch. The rule assumes that each line reaches the
// log, but a full log queue drops lines: envoy_dispatch_diagnostic_lines_total{outcome="dropped"}
// counts them, and the WARN "dispatch: a full queue dropped log writes" reports them. A write whose
// committed line was dropped has no answer. A write whose taken line was dropped pairs with another
// batch of its item, so its lag can read shorter or longer than it is, or it has no answer when there
// is no other batch.
const (
	SearchWriteCommittedLine = "dispatch: committed a searchable write"
	SearchWriteTakenLine     = "dispatch: the keyword index took a write"
)

const searchWriteStampsSetting = "dispatch.search_write_stamps"

const queuedSearchItemNotice = "dispatch: queued a searchable item"

const (
	queuedSearchItemsKey = "dispatch.store.queuedSearchItems"
	takenSearchItemsKey  = "dispatch.store.takenSearchItems"
)

type takenSearchItems struct {
	items  []SearchItemKey
	readAt time.Time
}

func stampSearchWrites(config *pgx.ConnConfig) {
	pgdsn.SetRuntimeParam(config.RuntimeParams, searchWriteStampsSetting, "on")
	pgdsn.SetRuntimeParam(config.RuntimeParams, "client_min_messages", "notice")
	onNotice := config.OnNotice
	config.OnNotice = func(conn *pgconn.PgConn, notice *pgconn.Notice) {
		noteQueuedSearchItem(conn, notice)
		if onNotice != nil {
			onNotice(conn, notice)
		}
	}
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

func settleQueuedSearchItems(conn *pgconn.PgConn, tag pgconn.CommandTag, err error) {
	custom := conn.CustomData()
	queued, _ := custom[queuedSearchItemsKey].([]SearchItemKey)
	taken, _ := custom[takenSearchItemsKey].([]takenSearchItems)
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
	for _, batch := range taken {
		logSearchItems(SearchWriteTakenLine, batch.items, at, "read_at", searchWriteStamp(batch.readAt))
	}
}

func searchWriteStamp(at time.Time) string {
	return at.UTC().Format(time.RFC3339Nano)
}

func logSearchItems(line string, items []SearchItemKey, at time.Time, more ...any) {
	committedAt := searchWriteStamp(at)
	logged := make(map[SearchItemKey]bool, len(items))
	for _, item := range items {
		if logged[item] {
			continue
		}
		logged[item] = true
		slog.Info(line, append([]any{"kind", item.Kind, "id", item.ID, "committed_at", committedAt}, more...)...)
	}
}
