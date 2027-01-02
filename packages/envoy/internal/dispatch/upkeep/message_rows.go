package upkeep

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const (
	messageWindow    = "message_block"
	messageItem      = "message/"
	messageBatchSize = 500
	messagePause     = pollInterval
	messageStart     = time.Minute
)

type messageRows struct {
	batchSize int
	tried     time.Time
	table     int
	after     []string
	deleted   int
	done      bool
}

type messageTable struct {
	name       string
	ofMessages string
	item       string
	key        []string
	references bool
}

var messageTables = []messageTable{
	{name: "embeddings", ofMessages: "t.kind = '" + messageWindow + "'", item: "t.id", key: []string{"id"}},
	{name: "embedding_queue", ofMessages: "t.kind = '" + messageWindow + "'", item: "t.id", key: []string{"id"}},
	{name: "embedding_window_states", ofMessages: "t.kind = '" + messageWindow + "'", item: "t.owner_key", key: []string{"owner_key"}},
	{name: "meaning_vectors", ofMessages: "t.kind = '" + messageWindow + "'", item: "t.id", key: []string{"id", "project_key"}},
	{name: "refs", ofMessages: "t.from_kind = 'message'", item: "'" + messageItem + "' || t.from_id", key: []string{"from_id", "to_kind", "to_id"}, references: true},
}

type messageRow struct {
	key  []string
	item string
}

func (t messageTable) columns(format string) string {
	columns := make([]string, len(t.key))
	for i, column := range t.key {
		columns[i] = strings.NewReplacer("{column}", column, "{n}", fmt.Sprint(i+1)).Replace(format)
	}
	return strings.Join(columns, ", ")
}

func (t messageTable) page(ctx context.Context, tx pgx.Tx, after []string, limit int) ([]messageRow, error) {
	if after == nil {
		after = make([]string, len(t.key))
	}
	rows, err := tx.Query(ctx, `select array[`+t.columns("t.{column}")+`], `+t.item+` from public.`+t.name+` t
		where `+t.ofMessages+` and (`+t.columns("t.{column}")+`) > (`+t.columns("($1::text[])[{n}]")+`)
		order by `+t.columns("t.{column}")+` limit $2`, after, limit)
	if err != nil {
		return nil, fmt.Errorf("read the rows of messages in %s: %w", t.name, err)
	}
	page, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (messageRow, error) {
		var r messageRow
		err := row.Scan(&r.key, &r.item)
		return r, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the rows of messages in %s: %w", t.name, err)
	}
	return page, nil
}

func (t messageTable) deleteFree(ctx context.Context, tx pgx.Tx, page []messageRow) (int, error) {
	kinds, items := make([]string, len(page)), make([]string, len(page))
	for i, row := range page {
		kinds[i], items[i] = messageWindow, row.item
	}
	kept, err := TakeItems(ctx, tx, kinds, items)
	if err != nil || len(kept) == 0 {
		return 0, err
	}
	keys := make([]any, len(t.key))
	for i := range t.key {
		column := make([]string, len(kept))
		for n, row := range kept {
			column[n] = page[row].key[i]
		}
		keys[i] = column
	}
	rows, err := tx.Query(ctx, `with free as materialized (
			select `+t.columns("t.{column} as k{n}")+` from public.`+t.name+` t
			join unnest(`+t.columns("${n}::text[]")+`) w(`+t.columns("k{n}")+`) on (`+t.columns("t.{column}")+`) = (`+t.columns("w.k{n}")+`)
			where `+t.ofMessages+` for update of t skip locked
		)
		delete from public.`+t.name+` t using free
		where `+t.ofMessages+` and (`+t.columns("t.{column}")+`) = (`+t.columns("free.k{n}")+`)
		returning `+t.item, keys...)
	if err != nil {
		return 0, fmt.Errorf("delete the rows of messages in %s: %w", t.name, err)
	}
	deleted, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, fmt.Errorf("delete the rows of messages in %s: %w", t.name, err)
	}
	if t.references {
		messages := make([]string, len(deleted))
		for i, item := range deleted {
			messages[i] = strings.TrimPrefix(item, messageItem)
		}
		slices.Sort(messages)
		if err := refs.SettleGoneSources(ctx, tx, "message", slices.Compact(messages)); err != nil {
			return 0, err
		}
	}
	return len(deleted), nil
}

const (
	messageRowsWait = `select to_regclass('public.embeddings_cosine_message_block') is not null,
		$1 and to_regclass('public.moved_posts_copy') is not null`
	messageWindowsUnmarked = `select exists (select from public.moved_posts_copy where windows_cursor is not null)`
)

func (r *runner) messageRowsWait(ctx context.Context) (bool, error) {
	alone, err := processes.EveryLiveServes(ctx, r.Leases, r.Commit)
	if err != nil || !alone {
		return true, err
	}
	var waits, marks bool
	if err := r.Leases.QueryRow(ctx, messageRowsWait, r.Embeds).Scan(&waits, &marks); err != nil {
		return true, fmt.Errorf("read whether the rows of messages can go: %w", err)
	}
	if waits || !marks {
		return waits, nil
	}
	if err := r.Leases.QueryRow(ctx, messageWindowsUnmarked).Scan(&waits); err != nil {
		return true, fmt.Errorf("read whether the windows of the copied posts are marked: %w", err)
	}
	return waits, nil
}

func (r *runner) deleteMessageRows(ctx context.Context) error {
	m := &r.messages
	m.tried = time.Now()
	if waits, err := r.messageRowsWait(ctx); err != nil || waits {
		return err
	}
	table, after, deleted, none := m.table, m.after, 0, false
	if err := r.write(ctx, func(tx pgx.Tx) error {
		for range len(messageTables) + 1 {
			page, err := messageTables[table].page(ctx, tx, after, cmp.Or(m.batchSize, messageBatchSize))
			if err != nil {
				return err
			}
			if len(page) != 0 {
				after = page[len(page)-1].key
				deleted, err = messageTables[table].deleteFree(ctx, tx, page)
				return err
			}
			table, after = (table+1)%len(messageTables), nil
		}
		none = true
		return errNoBatchWrites
	}); err != nil {
		return err
	}
	m.table, m.after, m.deleted, m.done = table, after, m.deleted+deleted, none
	if m.done && m.deleted != 0 {
		r.Logger.Info("dispatch upkeep: deleted the search windows and the references of messages", "rows", m.deleted)
	}
	return nil
}
