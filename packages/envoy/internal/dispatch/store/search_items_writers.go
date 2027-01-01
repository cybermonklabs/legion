package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// SearchItemsWritersMost is the most writers of search items that the worker of one process runs.
const SearchItemsWritersMost = 8

// SearchItemsBatchBytes is how many bytes of text, as the source tables store it, one batch of the
// worker takes. One writer writes as much in about half a second. A batch takes at least one item,
// however long its text.
const SearchItemsBatchBytes = 400_000

type searchItemsSizes struct {
	searchItemsQueueRows       atomic.Int64
	searchItemsQueueOldest     atomic.Int64
	searchItemsQueueFiles      atomic.Int64
	searchItemsQueueFilesFirst atomic.Bool
}

// SearchItemsWriter is one writer of search items of a process's worker. It sizes its batches by its own.
//
// The only writer of a process holds the search items lock alone. Several writers of one process
// (NewSearchItemsWriters) share it. Each of them then locks every item before it reads the item's text
// and holds that lock until its commit, and so does each writer of another process, so a text read
// earlier never lands over one read later. It tries for an item's lock and never waits for it: an item
// that another writer holds stays in the queue.
//
// Several writers choose their items one after the other, each from what the others left, and write
// them at the same time. The worker's lease covers all of them: a batch runs where its own transaction
// took the lease, or where the transaction of another writer of the process holds it.
type SearchItemsWriter struct {
	*searchItemsSizes
	store      *Store
	oldestNext *atomic.Bool
	group      *searchItemsWriters
	woken      chan struct{}
}

func (s *Store) onlySearchItemsWriter() *SearchItemsWriter {
	return &SearchItemsWriter{searchItemsSizes: &s.searchItemsSizes, store: s, oldestNext: &s.searchItemsOldestNext}
}

func (s *Store) searchItemsShared() bool { return s.SearchItemsWriters > 1 }

// NewSearchItemsWriters makes the writers of search items of this process, as many as
// s.SearchItemsWriters says.
func (s *Store) NewSearchItemsWriters() []*SearchItemsWriter {
	if !s.searchItemsShared() {
		return []*SearchItemsWriter{s.onlySearchItemsWriter()}
	}
	group := &searchItemsWriters{choosing: make(chan struct{}, 1), held: map[SearchItemKey]bool{}, listed: map[*SearchItemsWriter][]SearchItemKey{}}
	for range min(s.SearchItemsWriters, SearchItemsWritersMost) {
		group.writers = append(group.writers, &SearchItemsWriter{
			searchItemsSizes: &searchItemsSizes{}, store: s, oldestNext: &group.oldestNext, group: group, woken: make(chan struct{}, 1),
		})
	}
	return group.writers
}

type searchItemsWriters struct {
	writers    []*SearchItemsWriter
	oldestNext atomic.Bool
	choosing   chan struct{}

	mu     sync.Mutex
	leases int
	held   map[SearchItemKey]bool
	listed map[*SearchItemsWriter][]SearchItemKey
}

// Rests answers whether this writer starts nothing now: it is not the process's first, and no batch of
// the process holds the worker's lease. So a process that is refused the lease asks for it on one
// connection.
func (w *SearchItemsWriter) Rests() bool {
	return w.group != nil && w.group.writers[0] != w && !w.group.leased()
}

// Woken is signalled when rows wait that another writer of the process left, and by Wake. It is nil for
// the only writer of a process.
func (w *SearchItemsWriter) Woken() <-chan struct{} { return w.woken }

// Wake tells the process's other writers that rows joined the queue, where one of its writers holds the
// worker's lease.
func (w *SearchItemsWriter) Wake() {
	if w.group != nil && w.group.leased() {
		w.group.wakeOthers(w)
	}
}

func (g *searchItemsWriters) leased() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.leases > 0
}

func (g *searchItemsWriters) wakeOthers(than *SearchItemsWriter) {
	for _, writer := range g.writers {
		if writer == than {
			continue
		}
		select {
		case writer.woken <- struct{}{}:
		default:
		}
	}
}

func (g *searchItemsWriters) besideOf(w *SearchItemsWriter, own []SearchItemKey) []SearchItemKey {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.listed[w] = slices.Clone(own)
	beside := slices.Clone(own)
	for writer, listed := range g.listed {
		if writer != w {
			beside = append(beside, listed...)
		}
	}
	for item := range g.held {
		beside = append(beside, item)
	}
	return beside
}

func (w *SearchItemsWriter) lockSearchItems(ctx context.Context, tx pgx.Tx) error {
	if w.group == nil {
		return lockSearchItems(ctx, tx)
	}
	return shareSearchItems(ctx, tx)
}

func shareSearchItems(ctx context.Context, tx pgx.Tx) error {
	if _, err := advisorystore.ShareSearchItems().Exec(ctx, tx); err != nil {
		return fmt.Errorf("share the search items lock: %w", err)
	}
	return nil
}

func (w *SearchItemsWriter) passTurn(ask SearchItemsAsk, taken int, said searchItemsSaid) {
	if taken > 0 && !said.ofFiles && (ask.only == SearchItemKey{}) {
		w.oldestNext.Store(said.crowded && ask.oldest == 0)
	}
}

type searchItemsTurn struct {
	writer   *SearchItemsWriter
	choosing bool
	lease    bool
	claimed  []SearchItemKey
}

func (w *SearchItemsWriter) takeTurn(ctx context.Context) (*searchItemsTurn, error) {
	turn := &searchItemsTurn{writer: w}
	if w.group == nil {
		return turn, nil
	}
	select {
	case w.group.choosing <- struct{}{}:
		turn.choosing = true
		return turn, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("wait for this process's other writers of search items to choose: %w", ctx.Err())
	}
}

func (t *searchItemsTurn) chose() {
	if t.choosing {
		t.choosing = false
		<-t.writer.group.choosing
	}
}

func (t *searchItemsTurn) end() {
	g := t.writer.group
	if g == nil {
		return
	}
	t.chose()
	g.mu.Lock()
	defer g.mu.Unlock()
	if t.lease {
		g.leases--
	}
	for _, item := range t.claimed {
		delete(g.held, item)
	}
}

func (t *searchItemsTurn) leased(own bool) bool {
	g := t.writer.group
	if g == nil {
		return own
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if own {
		t.lease = true
		g.leases++
	}
	return g.leases > 0
}

func (t *searchItemsTurn) list(item SearchItemKey) {
	if g := t.writer.group; g != nil {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.listed[t.writer] = append(g.listed[t.writer], item)
	}
}

func (t *searchItemsTurn) unlist(item SearchItemKey) {
	g := t.writer.group
	g.mu.Lock()
	defer g.mu.Unlock()
	g.listed[t.writer] = slices.DeleteFunc(g.listed[t.writer], func(listed SearchItemKey) bool { return listed == item })
}

type searchItemsClaim struct {
	items []SearchItemKey
	ids   []int64
	said  searchItemsSaid
}

func (c *searchItemsClaim) takeQuery() (string, []any) {
	return deleteSearchItemsQueueRowsQuery, []any{c.ids, c.said.ofFiles, c.said.filesWait, c.said.othersWait, c.said.crowded}
}

func (t *searchItemsTurn) claim(ctx context.Context, tx pgx.Tx, form versions.Form, fileText bool, ask SearchItemsAsk) (*searchItemsClaim, error) {
	w := t.writer
	if w.group == nil {
		return nil, nil
	}
	defer t.chose()
	query, asked := readSearchItemQuery, []any{ask.only.Kind, ask.only.ID}
	if (ask.only == SearchItemKey{}) {
		ask.Beside = w.group.besideOf(w, ask.Beside)
		query = searchItemsChoiceOf(form, fileText).read
	} else {
		t.unlist(ask.only)
	}
	for {
		if (ask.only == SearchItemKey{}) {
			asked = ask.arguments()
		}
		claim := &searchItemsClaim{}
		ids := map[SearchItemKey][]int64{}
		rows, err := tx.Query(ctx, query, asked...)
		if err != nil {
			return nil, fmt.Errorf("choose from the search items queue: %w", err)
		}
		var item SearchItemKey
		var queued []int64
		if _, err := pgx.ForEachRow(rows, []any{&item.Kind, &item.ID, &claim.said.ofFiles, &claim.said.filesWait, &claim.said.othersWait, &claim.said.crowded, &queued}, func() error {
			ids[item] = slices.Clone(queued)
			return nil
		}); err != nil {
			return nil, fmt.Errorf("choose from the search items queue: %w", err)
		}
		if len(ids) == 0 {
			return claim, nil
		}
		if claim.items, err = lockEachSearchItem(ctx, tx, ids); err != nil {
			return nil, err
		}
		if len(claim.items) == 0 && (ask.only == SearchItemKey{}) {
			for refused := range ids {
				ask.Beside = append(ask.Beside, refused)
			}
			continue
		}
		for _, held := range claim.items {
			claim.ids = append(claim.ids, ids[held]...)
		}
		t.hold(claim, ask)
		return claim, nil
	}
}

func (t *searchItemsTurn) hold(claim *searchItemsClaim, ask SearchItemsAsk) {
	w := t.writer
	w.passTurn(ask, len(claim.ids), claim.said)
	w.group.mu.Lock()
	t.claimed = claim.items
	for _, item := range claim.items {
		w.group.held[item] = true
	}
	w.group.mu.Unlock()
	if claim.said.othersWait || claim.said.filesWait {
		w.group.wakeOthers(w)
	}
}

func lockEachSearchItem(ctx context.Context, tx pgx.Tx, items map[SearchItemKey][]int64) ([]SearchItemKey, error) {
	names := make([]string, 0, len(items))
	for item := range items {
		names = append(names, item.Kind+" "+item.ID)
	}
	lock := advisorystore.TrySearchItems()
	try, _ := lock.Fragment()
	rows, err := lock.Embed(`select item from unnest($1::text[]) as chosen (item) where `+try, names).Query(ctx, tx)
	if err != nil {
		return nil, fmt.Errorf("lock %d search items: %w", len(names), err)
	}
	held, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (item SearchItemKey, err error) {
		var name string
		err = row.Scan(&name)
		item.Kind, item.ID, _ = strings.Cut(name, " ")
		return item, err
	})
	if err != nil {
		return nil, fmt.Errorf("lock %d search items: %w", len(names), err)
	}
	return held, nil
}

func lockSearchItemsUpToAHeldOne(ctx context.Context, tx pgx.Tx, kinds, ids []string) (free int, err error) {
	wanted := make(map[SearchItemKey][]int64, len(ids))
	for at, id := range ids {
		wanted[SearchItemKey{kinds[at], id}] = nil
	}
	held, err := lockEachSearchItem(ctx, tx, wanted)
	if err != nil {
		return 0, err
	}
	for free < len(ids) && slices.Contains(held, SearchItemKey{kinds[free], ids[free]}) {
		free++
	}
	return free, nil
}

// searchItemsAloneWait is how long the word counts' walk and a recount wait for the search items lock
// alone where several writers share it, since a writer's next batch waits behind them meanwhile, and
// searchItemsAloneRest is how long they leave the writers before they ask again.
const (
	searchItemsAloneWait = 200 * time.Millisecond
	searchItemsAloneRest = time.Second
)

var errSearchItemsBusy = errors.New("the writers of search items left no gap for a transaction that needs the search items lock alone")

func (s *Store) lockSearchItemsAlone(ctx context.Context, tx pgx.Tx) error {
	if !s.searchItemsShared() {
		return lockSearchItems(ctx, tx)
	}
	if _, err := tx.Exec(ctx, `select set_config('lock_timeout', $1, true)`, strconv.FormatInt(searchItemsAloneWait.Milliseconds(), 10)); err != nil {
		return fmt.Errorf("bound the wait for the search items lock: %w", err)
	}
	err := lockSearchItems(ctx, tx)
	if ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		return errSearchItemsBusy
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `set local lock_timeout to default`); err != nil {
		return fmt.Errorf("end the bound on lock waits: %w", err)
	}
	return nil
}

func untilSearchItemsAlone[T any](ctx context.Context, attempt func() (T, error)) (T, error) {
	for {
		answer, err := attempt()
		if !errors.Is(err, errSearchItemsBusy) {
			return answer, err
		}
		if err := clock.Real().Sleep(ctx, searchItemsAloneRest); err != nil {
			return answer, err
		}
	}
}

var lockSearchWordCountsOfItems = func() string {
	lock, _ := advisorystore.LockSearchWordCounts().Fragment()
	return `
	select ` + lock + `
	  from (select distinct hashtext(project_key) as project from counted where project_key is not null order by project offset 0) projects`
}()

const storedProjectsOfSearchItems = `
	  select s.project_key from search_items s join unnest($1::text[], $2::text[]) as k (kind, id) on s.kind = k.kind and s.id = k.id`

// The triggers of search_items count words at the end of the statement that changes it, so a lock that
// the statement's own select takes stands between its rows and its counts. The rows of several writers
// are written at the same time, and the counts of one project one writer after the other, to its commit.
var upsertSearchItemsBesideQuery = `
	with written as (` + upsertSearchItemsQuery + `
	  returning project_key),
	counted as (
	  select project_key from written
	  union all
	  select s.project_key from search_items s
	    join unnest($1::text[] || $12::text[], $2::text[] || $13::text[]) as k (kind, id) on s.kind = k.kind and s.id = k.id)` +
	lockSearchWordCountsOfItems

var lockSearchItemCountsQuery = `
	with counted as (` + storedProjectsOfSearchItems + `)` + lockSearchWordCountsOfItems

func upsertSearchItemsBeside(ctx context.Context, tx pgx.Tx, items []searchItem, goneKinds, goneIDs []string) error {
	if _, err := tx.Exec(ctx, upsertSearchItemsBesideQuery, append(searchItemColumnsOf(items), goneKinds, goneIDs)...); err != nil {
		return fmt.Errorf("write %d search items beside other writers: %w", len(items), err)
	}
	return nil
}

func (w *SearchItemsWriter) deleteObsoleteFileItem(ctx context.Context, tx pgx.Tx, file SearchItemKey) error {
	if w.group != nil {
		if _, err := tx.Exec(ctx, lockSearchItemCountsQuery, []string{file.Kind}, []string{file.ID}); err != nil {
			return fmt.Errorf("lock the word counts of the file %s: %w", file.ID, err)
		}
	}
	if _, err := tx.Exec(ctx, deleteObsoleteFileItemQuery, file.ID); err != nil {
		return fmt.Errorf("delete the search item that an older version of the file %s left: %w", file.ID, err)
	}
	return nil
}
