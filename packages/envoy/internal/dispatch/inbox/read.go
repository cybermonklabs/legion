package inbox

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Read reads r's page of the reader's Inbox in one statement (build) on q and answers its rows.
// A read at the cut ctx carries answers the asks open at the cut and the ask counts at the cut,
// and no thread and no agent conversation, which user_threads and the agent marks keep no history
// of.
func Read(ctx context.Context, q store.Queryer, r Request) (Page, error) {
	built, err := build(ctx, r)
	if err != nil {
		return Page{}, err
	}
	rows, err := q.Query(ctx, built.text, built.args...)
	if err != nil {
		return Page{}, fmt.Errorf("read the inbox: %w", err)
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return Page{}, fmt.Errorf("read the inbox: %w", err)
		}
		return Page{}, errNoRow
	}
	page, err := scanPage(rows, built)
	if err != nil {
		return Page{}, err
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return Page{}, fmt.Errorf("read the inbox: %w", err)
	}
	if cut, atCut := asof.CutFrom(ctx); atCut {
		page.AsOf = cut.Time()
		page.Absent = AbsentAtACut
	}
	return page, nil
}

// errNoRow is a statement that answered no row, which it never does: its select reads no table.
var errNoRow = errors.New("the inbox statement answered no row")

// columns is what the statement's one row holds, in its select's order (build).
type columns struct {
	asOf                                  time.Time
	total, asksWaiting, threadsUnread     int
	byType                                map[string]int
	entries, asks, replies, sides         []pgtype.UndecodedBytes
	askBlocks, commentBlocks              []pgtype.UndecodedBytes
	edits, followers, reaches             []pgtype.UndecodedBytes
	parts, rewrites, backlinks            []pgtype.UndecodedBytes
	reviews, requests, versions           []pgtype.UndecodedBytes
	threads, answers, threadRanks, agents []pgtype.UndecodedBytes
	titles, trees                         []pgtype.UndecodedBytes
}

func (c *columns) targets(counting bool) []any {
	head := []any{&c.asOf, &c.total, &c.asksWaiting, &c.threadsUnread, &c.byType}
	if counting {
		return head
	}
	return append(head,
		&c.entries, &c.asks, &c.replies, &c.sides, &c.askBlocks, &c.commentBlocks,
		&c.edits, &c.followers, &c.reaches, &c.parts, &c.rewrites, &c.backlinks,
		&c.reviews, &c.requests, &c.versions,
		&c.threads, &c.answers, &c.threadRanks, &c.agents, &c.titles,
		&c.trees)
}

// scanPage reads the statement's one row into a page: the counts, and the page's rows with each
// part of what they draw kept by the row it belongs to.
func scanPage(rows pgx.Rows, built statement) (Page, error) {
	var c columns
	if err := rows.Scan(c.targets(built.counting)...); err != nil {
		return Page{}, fmt.Errorf("read the inbox: %w", err)
	}
	page := Page{
		Counts: Counts{AsksWaiting: c.asksWaiting, ThreadsUnread: c.threadsUnread, NeedsYou: c.asksWaiting + c.threadsUnread, ByType: c.byType},
		Total:  c.total,
		AsOf:   c.asOf,
	}
	if page.Counts.ByType == nil {
		page.Counts.ByType = map[string]int{}
	}
	if built.counting {
		return page, nil
	}
	// The records are decoded after the row's connection goes back to the pool, so they decode with
	// a type map of their own: a connection's map memoizes plans and is not safe to share.
	types := pgtype.NewMap()
	asks, threads, agents := map[string]int{}, map[string]int{}, map[string]int{}
	for _, record := range records(types, c.entries) {
		var entry Entry
		var id string
		if err := record.Scan(&entry.Kind, &id, &entry.Type, &entry.At); err != nil {
			return Page{}, fmt.Errorf("read an inbox entry: %w", err)
		}
		switch entry.Kind {
		case KindAsk:
			entry.Index, asks[id] = len(page.Asks), len(page.Asks)
			page.Asks = append(page.Asks, AskRow{ID: id})
		case KindThread:
			entry.Index, threads[id] = len(page.Threads), len(page.Threads)
			page.Threads = append(page.Threads, ThreadRow{ThreadID: id})
		case KindAgent:
			entry.Index, agents[id] = len(page.Agents), len(page.Agents)
			page.Agents = append(page.Agents, AgentRow{RootID: id})
		default:
			return Page{}, fmt.Errorf("read an inbox entry of kind %q, which is no kind", entry.Kind)
		}
		page.Entries = append(page.Entries, entry)
	}
	ask := func(id string) (*AskRow, error) {
		index, held := asks[id]
		if !held {
			return nil, fmt.Errorf("the inbox statement read a part of ask %s, which is no ask of its page", id)
		}
		return &page.Asks[index], nil
	}
	// each reads one column's records, each keyed by its field at (an index from the end where
	// negative), into the row of the page that key names.
	each := func(raw []pgtype.UndecodedBytes, at int, into func(key string, record Record) error) error {
		for _, record := range records(types, raw) {
			key, err := record.text(at)
			if err != nil {
				return err
			}
			if err := into(key, record); err != nil {
				return err
			}
		}
		return nil
	}
	ofAsk := func(set func(row *AskRow, record Record)) func(string, Record) error {
		return func(key string, record Record) error {
			row, err := ask(key)
			if err != nil {
				return err
			}
			set(row, record)
			return nil
		}
	}
	// A reply's own id is its first field and the ask it is under its last; its mentions, attempts
	// and block are keyed by the reply.
	replyAsk := map[string]string{}
	if err := each(c.asks, 0, ofAsk(func(row *AskRow, record Record) { row.Row = record })); err != nil {
		return Page{}, err
	}
	if err := each(c.replies, -1, func(key string, record Record) error {
		row, err := ask(key)
		if err != nil {
			return err
		}
		id, err := record.text(0)
		if err != nil {
			return err
		}
		replyAsk[id] = key
		row.Replies = append(row.Replies, record)
		return nil
	}); err != nil {
		return Page{}, err
	}
	ofReply := func(set func(row *AskRow, record Record)) func(string, Record) error {
		return func(key string, record Record) error {
			askID, held := replyAsk[key]
			if !held {
				return fmt.Errorf("the inbox statement read a part of reply %s, which is no reply of its page", key)
			}
			return ofAsk(set)(askID, record)
		}
	}
	parts := []struct {
		raw  []pgtype.UndecodedBytes
		into func(string, Record) error
	}{
		{c.sides, ofReply(func(row *AskRow, record Record) { row.ReplySides = append(row.ReplySides, record) })},
		{c.askBlocks, ofReply(func(row *AskRow, record Record) { row.AskBlocks = append(row.AskBlocks, record) })},
		{c.commentBlocks, ofReply(func(row *AskRow, record Record) { row.CommentBlocks = append(row.CommentBlocks, record) })},
		{c.edits, ofAsk(func(row *AskRow, record Record) { row.Edits = append(row.Edits, record) })},
		{c.followers, ofAsk(func(row *AskRow, record Record) { row.Followers = append(row.Followers, record) })},
		{c.reaches, ofAsk(func(row *AskRow, record Record) { row.Reach = record })},
		{c.parts, ofAsk(func(row *AskRow, record Record) { row.Parts = record })},
		{c.rewrites, ofAsk(func(row *AskRow, record Record) { row.Rewrite = record })},
		{c.backlinks, ofAsk(func(row *AskRow, record Record) { row.Backlinks = record })},
		{c.threads, ofIndex(threads, "thread", func(index int, record Record) { page.Threads[index].Row = record })},
		{c.answers, ofIndex(threads, "thread", func(index int, record Record) { page.Threads[index].Answer = record })},
		{c.threadRanks, ofIndex(threads, "thread", func(index int, record Record) { page.Threads[index].Rank = record })},
		{c.agents, ofIndex(agents, "agent conversation", func(index int, record Record) { page.Agents[index].Row = record })},
	}
	for _, part := range parts {
		if err := each(part.raw, 0, part.into); err != nil {
			return Page{}, err
		}
	}
	page.Gates = Gates{Reviews: records(types, c.reviews), Requests: records(types, c.requests), Versions: records(types, c.versions)}
	page.Titles = records(types, c.titles)
	page.Trees = records(types, c.trees)
	return page, nil
}

// ofIndex is a part's reader for the rows of one kind, keyed by id in index; what names a row that
// is not one of them.
func ofIndex(index map[string]int, what string, set func(int, Record)) func(string, Record) error {
	return func(key string, record Record) error {
		at, held := index[key]
		if !held {
			return fmt.Errorf("the inbox statement read a part of %s %s, which is no row of its page", what, key)
		}
		set(at, record)
		return nil
	}
}

// text is the record's field at, counted from the end where negative, as text.
func (record Record) text(at int) (string, error) {
	scanner := pgtype.NewCompositeBinaryScanner(record.types, record.raw)
	if at < 0 {
		at += scanner.FieldCount()
	}
	for index := 0; scanner.Next(); index++ {
		if index != at {
			continue
		}
		var value string
		if err := record.types.Scan(scanner.OID(), pgtype.BinaryFormatCode, scanner.Bytes(), &value); err != nil {
			return "", fmt.Errorf("read field %d of a record as its key: %w", at, err)
		}
		return value, nil
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}
	return "", fmt.Errorf("a record has no field %d to key it by", at)
}
