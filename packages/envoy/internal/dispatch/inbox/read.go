package inbox

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

type importFirstKey struct{}

// WithImportFirst is ctx for a test that pins the statements of the list's import shape: Read
// holds its ask statement until the importer holds its connection, so the importer always imports
// the snapshot and reads the thread statement, which no race between the halves decides. Without
// it, the ask half reads the thread statement itself where its own statement ends first (Read).
// Only tests set it: on a pool whose every connection a read already holds, the ask half would
// wait for an importer that cannot get one.
func WithImportFirst(ctx context.Context) context.Context {
	return context.WithValue(ctx, importFirstKey{}, true)
}

func importsFirst(ctx context.Context) bool {
	first, _ := ctx.Value(importFirstKey{}).(bool)
	return first
}

// Read reads r's page of the reader's Inbox on pool and answers its rows. Its two halves (build)
// read one snapshot: the ask half's repeatable-read transaction exports its snapshot, and the
// thread half runs on a second connection that imports it, or, where that connection is not yet
// held when the ask statement ends, on the exporter's own transaction; Read refuses an answer
// whose halves report two snapshots. A read that counts runs its halves side by side on the pool
// with no transaction (readCounts). A read at the cut ctx carries is the ask half alone, one
// statement on the pool: it answers the asks open at the cut and no thread and no agent
// conversation, which user_threads and the agent marks keep no history of.
func Read(ctx context.Context, pool *store.Pool, r Request) (Page, error) {
	if cut, atCut := asof.CutFrom(ctx); atCut {
		built, err := statementOf(ctx, r, askHalf)
		if err != nil {
			return Page{}, err
		}
		page, err := readHalf(ctx, pool, built)
		if err != nil {
			return Page{}, err
		}
		page.AsOf = cut.Time()
		page.Absent = AbsentAtACut
		return page, nil
	}
	asks, err := statementOf(ctx, r, askHalf)
	if err != nil {
		return Page{}, err
	}
	threads, err := statementOf(ctx, r, threadHalf)
	if err != nil {
		return Page{}, err
	}
	if r.CountsOnly {
		return readCounts(ctx, pool, asks, threads)
	}
	exportCtx, err := poolguard.ForConcurrentRead(ctx)
	if err != nil {
		return Page{}, err
	}
	snapshotOptions := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	exporter, err := pool.BeginTx(exportCtx, snapshotOptions)
	if err != nil {
		return Page{}, fmt.Errorf("read the inbox: %w", err)
	}
	defer endReadOnly(exportCtx, exporter)
	var snapshot string
	if err := exporter.QueryRow(exportCtx, `select pg_export_snapshot()`).Scan(&snapshot); err != nil {
		return Page{}, fmt.Errorf("export the inbox read's snapshot: %w", err)
	}
	if !snapshotID.MatchString(snapshot) {
		return Page{}, fmt.Errorf("export the inbox read's snapshot: %q is no snapshot id", snapshot)
	}
	var askPage, threadPage Page
	const (
		importPending int32 = iota
		importHeld
		importDropped
	)
	var importState atomic.Int32
	imported := make(chan struct{})
	held := make(chan struct{})
	var heldOnce sync.Once
	markHeld := func() { heldOnce.Do(func() { close(held) }) }
	importerCtx, dropImporter := context.WithCancel(ctx)
	defer dropImporter()
	err = beside(importerCtx, func(ctx context.Context) error {
		var signal sync.Once
		done := func() { signal.Do(func() { close(imported) }) }
		defer done()
		defer markHeld()
		importCtx, err := poolguard.ForConcurrentRead(ctx)
		if err != nil {
			return err
		}
		importer, err := pool.BeginTx(importCtx, snapshotOptions)
		if !importState.CompareAndSwap(importPending, importHeld) {
			if err == nil {
				endReadOnly(importCtx, importer)
			}
			return nil
		}
		markHeld()
		if err != nil {
			return fmt.Errorf("read the inbox: %w", err)
		}
		defer endReadOnly(importCtx, importer)
		_, err = importer.Exec(importCtx, `set transaction snapshot '`+snapshot+`'`)
		done()
		if err != nil {
			return fmt.Errorf("import the inbox read's snapshot: %w", err)
		}
		threadPage, err = readHalf(importCtx, importer, threads)
		return err
	}, func(context.Context) error {
		var err error
		if importsFirst(ctx) {
			<-held
		}
		askPage, err = readHalf(exportCtx, exporter, asks)
		if importState.CompareAndSwap(importPending, importDropped) {
			dropImporter()
			if err == nil {
				threadPage, err = readHalf(exportCtx, exporter, threads)
			}
		} else {
			<-imported
		}
		endReadOnly(exportCtx, exporter)
		return err
	})
	if err != nil {
		return Page{}, err
	}
	if askPage.snapshot != threadPage.snapshot {
		return Page{}, fmt.Errorf("the inbox read's halves read two snapshots, %s and %s", askPage.snapshot, threadPage.snapshot)
	}
	return mergeHalves(askPage, threadPage), nil
}

func endReadOnly(ctx context.Context, tx pgx.Tx) {
	_ = tx.Rollback(context.WithoutCancel(ctx))
}

func readCounts(ctx context.Context, pool *store.Pool, asks, threads statement) (Page, error) {
	var askPage, threadPage Page
	readOn := func(built statement, page *Page) func(context.Context) error {
		return func(ctx context.Context) error {
			readCtx, err := poolguard.ForConcurrentRead(ctx)
			if err != nil {
				return err
			}
			*page, err = readHalf(readCtx, pool, built)
			return err
		}
	}
	if err := beside(ctx, readOn(threads, &threadPage), readOn(asks, &askPage)); err != nil {
		return Page{}, err
	}
	return mergeHalves(askPage, threadPage), nil
}

func beside(ctx context.Context, aside, here func(context.Context) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	asideDone := make(chan error, 1)
	go func() {
		err := aside(ctx)
		if err != nil {
			cancel()
		}
		asideDone <- err
	}()
	hereErr := here(ctx)
	if hereErr != nil {
		cancel()
	}
	if asideErr := <-asideDone; hereErr == nil {
		return asideErr
	}
	return hereErr
}

var snapshotID = regexp.MustCompile(`^[0-9A-F]+-[0-9A-F]+-[0-9]+$`)

func readHalf(ctx context.Context, q store.Queryer, built statement) (Page, error) {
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
	return page, nil
}

func mergeHalves(asks, threads Page) Page {
	page := asks
	page.Threads, page.Agents, page.Titles = threads.Threads, threads.Agents, threads.Titles
	page.Entries = make([]Entry, 0, len(asks.Entries)+len(threads.Entries))
	page.ids = make([]string, 0, cap(page.Entries))
	for a, t := 0, 0; a < len(asks.Entries) || t < len(threads.Entries); {
		if t == len(threads.Entries) || (a < len(asks.Entries) && newerEntry(asks.Entries[a], asks.ids[a], threads.Entries[t], threads.ids[t])) {
			page.Entries, page.ids = append(page.Entries, asks.Entries[a]), append(page.ids, asks.ids[a])
			a++
			continue
		}
		page.Entries, page.ids = append(page.Entries, threads.Entries[t]), append(page.ids, threads.ids[t])
		t++
	}
	page.Gates = Gates{
		Reviews:  append(asks.Gates.Reviews, threads.Gates.Reviews...),
		Requests: append(asks.Gates.Requests, threads.Gates.Requests...),
		Versions: append(asks.Gates.Versions, threads.Gates.Versions...),
	}
	page.Counts.AsksWaiting += threads.Counts.AsksWaiting
	page.Counts.ThreadsUnread += threads.Counts.ThreadsUnread
	page.Counts.NeedsYou = page.Counts.AsksWaiting + page.Counts.ThreadsUnread
	byType := make(map[string]int, len(asks.Counts.ByType)+len(threads.Counts.ByType))
	for _, counts := range []map[string]int{asks.Counts.ByType, threads.Counts.ByType} {
		for kind, count := range counts {
			byType[kind] += count
		}
	}
	page.Counts.ByType = byType
	page.Total += threads.Total
	return page
}

func newerEntry(a Entry, aID string, b Entry, bID string) bool {
	if !a.At.Equal(b.At) {
		return a.At.After(b.At)
	}
	return aID > bID
}

var errNoRow = errors.New("the inbox statement answered no row")

type columns struct {
	asOf                                  time.Time
	snapshot                              string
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
	head := []any{&c.asOf, &c.snapshot, &c.total, &c.asksWaiting, &c.threadsUnread, &c.byType}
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

func scanPage(rows pgx.Rows, built statement) (Page, error) {
	var c columns
	if err := rows.Scan(c.targets(built.counting)...); err != nil {
		return Page{}, fmt.Errorf("read the inbox: %w", err)
	}
	page := Page{
		Counts:   Counts{AsksWaiting: c.asksWaiting, ThreadsUnread: c.threadsUnread, NeedsYou: c.asksWaiting + c.threadsUnread, ByType: c.byType},
		Total:    c.total,
		AsOf:     c.asOf,
		snapshot: c.snapshot,
	}
	if page.Counts.ByType == nil {
		page.Counts.ByType = map[string]int{}
	}
	if built.counting {
		return page, nil
	}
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
		page.Entries, page.ids = append(page.Entries, entry), append(page.ids, id)
	}
	ask := func(id string) (*AskRow, error) {
		index, held := asks[id]
		if !held {
			return nil, fmt.Errorf("the inbox statement read a part of ask %s, which is no ask of its page", id)
		}
		return &page.Asks[index], nil
	}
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
