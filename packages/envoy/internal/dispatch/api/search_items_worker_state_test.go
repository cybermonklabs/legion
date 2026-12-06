package api

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// The search table's worker's state table (RunSearchItemsIndex), one test a row. Each test runs
// the worker as a serving process runs it, on a store of the test's own, beside the writes it is
// to take; a row that needs a wait the worker's own clock decides runs the worker on a fake clock
// (SearchItemsIndexConfig.clock) the test moves.

// indexStart is where a worker's fake clock starts.
var indexStart = time.Date(2026, time.December, 2, 0, 0, 0, 0, time.UTC)

// searchItemsQueueTriggers are 20261201082432's six triggers, each with its table.
var searchItemsQueueTriggers = [][2]string{
	{"artifacts_search_items_queue", "artifacts"}, {"asks_search_items_queue", "asks"},
	{"comments_search_items_queue", "comments"}, {"issues_search_items_queue", "issues"},
	{"messages_search_items_queue", "messages"}, {"document_search_items_queue", "document_search"},
}

// dropSearchItemsQueueTriggers drops the six triggers that fill search_items_queue in database,
// as the contract step will, and empties the queue, so the event log and the `keyword` marks
// alone carry each later write to the worker.
func dropSearchItemsQueueTriggers(t *testing.T, database *store.Store) {
	t.Helper()
	for _, trigger := range searchItemsQueueTriggers {
		if _, err := database.Pool.Exec(context.Background(), fmt.Sprintf(`drop trigger %s on %s`, trigger[0], trigger[1])); err != nil {
			t.Fatalf("drop the trigger %s: %v", trigger[0], err)
		}
	}
	if _, err := database.Pool.Exec(context.Background(), `delete from search_items_queue`); err != nil {
		t.Fatalf("empty the search items queue: %v", err)
	}
}

// indexDatabase is a database with the project and the issue every item below is written in,
// and, where queued is false, no search_items_queue trigger (dropSearchItemsQueueTriggers).
func indexDatabase(t *testing.T, queued bool) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	seedSearchItemsParent(t, database)
	if !queued {
		dropSearchItemsQueueTriggers(t, database)
	}
	return database
}

// indexWorker is the search table's worker one serving process runs (RunSearchItemsIndex), on a
// store of the test's own: its events wake, the log it writes, and how often it began to wait for
// its next pass.
type indexWorker struct {
	db      *store.Store
	horizon *events.Horizon
	events  chan struct{}
	logs    *logtest.Buffer
	waits   atomic.Int64
	// wokenAtWait is whether a wake stood on events as the worker last began to wait, which
	// ends that wait at once.
	wokenAtWait atomic.Bool
	cancel      context.CancelFunc
	done        chan struct{}
	once        sync.Once
}

// startIndexWorker runs the worker on db, serving at once, with configure's change to its config,
// and stops it when the test ends.
func startIndexWorker(t *testing.T, db *store.Store, configure func(*SearchItemsIndexConfig)) *indexWorker {
	t.Helper()
	w := &indexWorker{db: db, horizon: events.NewHorizon(db.Pool), events: make(chan struct{}, 1), logs: &logtest.Buffer{}, done: make(chan struct{})}
	serving := make(chan struct{})
	close(serving)
	config := SearchItemsIndexConfig{
		Store:   db,
		Horizon: w.horizon,
		Serving: serving,
		Events:  w.events,
		Logger:  slog.New(slog.NewTextHandler(w.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		waiting: func() {
			w.wokenAtWait.Store(len(w.events) > 0)
			w.waits.Add(1)
		},
	}
	if configure != nil {
		configure(&config)
	}
	ctx, cancel := context.WithCancel(context.Background())
	w.cancel = cancel
	go func() {
		defer close(w.done)
		if err := RunSearchItemsIndex(ctx, config); err != nil {
			t.Errorf("run the search table's worker: %v", err)
		}
	}()
	t.Cleanup(func() { w.Stop(t) })
	return w
}

// Wake signals the worker's events wake, as a commit that wrote an event does.
func (w *indexWorker) Wake() {
	select {
	case w.events <- struct{}{}:
	default:
	}
}

// Stop stops the worker as a serving process stops, by its context, and waits for it to return.
func (w *indexWorker) Stop(t *testing.T) {
	w.once.Do(func() {
		w.cancel()
		testwait.Receive(t, "the search table's worker to return", w.done)
	})
}

// awaitPass wakes the worker and waits for it to begin to wait again after a pass that started
// once the call was made.
func (w *indexWorker) awaitPass(t *testing.T, what string) {
	t.Helper()
	before := w.waits.Load()
	w.Wake()
	testwait.Until(t, what, func() (string, bool) {
		return fmt.Sprintf("the worker began to wait %d times", w.waits.Load()), w.waits.Load() > before
	})
}

// awaitIdle waits until the worker, on the fake clock the test never moves past its tick, waits
// for its next pass with no wake standing: so it runs no pass until the test wakes it or moves
// the clock. The test sends no wake meanwhile; a wake sent before is taken by a pass whose wait
// after it is the one this reads.
func (w *indexWorker) awaitIdle(t *testing.T, fake *clocktest.Fake) {
	t.Helper()
	testwait.Until(t, "the worker to wait for its next pass with no wake standing", func() (string, bool) {
		armed := slices.ContainsFunc(fake.Armed(), fake.Now().Add(searchItemsIndexTick).Equal)
		return fmt.Sprintf("its tick armed %v, a wake standing at its last wait %v, %d wakes standing", armed, w.wokenAtWait.Load(), len(w.events)),
			armed && !w.wokenAtWait.Load() && len(w.events) == 0
	})
}

// liveIndexHolder is the holder duty_holds names live for the worker's hold, or "" for none.
func liveIndexHolder(t *testing.T, database *store.Store) string {
	t.Helper()
	var holder string
	if err := database.Pool.QueryRow(t.Context(), `
		select coalesce((select holder::text from duty_holds where name = $1 and expires_at > now()), '')`,
		store.SearchItemsIndexHold).Scan(&holder); err != nil {
		t.Fatalf("read the worker's hold: %v", err)
	}
	return holder
}

// awaitLiveIndexHolder waits until the worker's hold names a live holder other than than not, and
// answers it.
func awaitLiveIndexHolder(t *testing.T, database *store.Store, not, what string) string {
	t.Helper()
	return testwait.Until(t, what, func() (string, bool) {
		holder := liveIndexHolder(t, database)
		return holder, holder != "" && holder != not
	})
}

// plantIndexHoldExpiry sets the expiry of the worker's hold, while its row names holder, to the
// database's now() plus left: a day keeps live the hold of a worker whose clock the test does not
// move to its renewals.
func plantIndexHoldExpiry(t *testing.T, database *store.Store, holder string, left time.Duration) {
	t.Helper()
	tag, err := database.Pool.Exec(t.Context(),
		`update duty_holds set expires_at = now() + make_interval(secs => $3) where name = $1 and holder::text = $2`,
		store.SearchItemsIndexHold, holder, left.Seconds())
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("plant the worker's hold's expiry %v after now() for holder %s: %v (%d rows)", left, holder, err, tag.RowsAffected())
	}
}

// indexCursor is the worker's cursor row: its cursor and the holder it names, "" for none.
func indexCursor(t *testing.T, database *store.Store) (int64, string) {
	t.Helper()
	var cursor int64
	var holder string
	if err := database.Pool.QueryRow(t.Context(),
		`select event_id, coalesce(holder::text, '') from search_items_cursor where id = 1`).Scan(&cursor, &holder); err != nil {
		t.Fatalf("read the worker's cursor: %v", err)
	}
	return cursor, holder
}

// indexEvent is the event a write of an item of kind on SRCH-1 appends, of type typ, naming the
// item by id as its route's payload does.
func indexEvent(typ, id string) model.Event {
	issue := "SRCH-1"
	return model.Event{IssueKey: &issue, Type: typ, Actor: searchItemsAuthor,
		Payload: map[string]any{"id": id, "issue_key": issue}}
}

// commitIndexed runs statements and appends each of appended, in one transaction, as a route's
// write does, and answers the ids the events were given.
func commitIndexed(t *testing.T, database *store.Store, broker *events.Broker, statements []searchItemsStatement, appended ...model.Event) []int64 {
	t.Helper()
	var ids []int64
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if err := searchItemsRun(t.Context(), tx, statements); err != nil {
			return err
		}
		for _, e := range appended {
			written, err := broker.Append(t.Context(), tx, e)
			if err != nil {
				return fmt.Errorf("append %s: %w", e.Type, err)
			}
			ids = append(ids, written.ID)
		}
		return nil
	}); err != nil {
		t.Fatalf("commit a write with its events: %v", err)
	}
	return ids
}

// commitComment writes a comment of body on SRCH-1 with its comment.created, and answers the
// comment's key and the event's id.
func commitComment(t *testing.T, database *store.Store, broker *events.Broker, body string) (searchItemKey, int64) {
	t.Helper()
	id := uuid.NewString()
	ids := commitIndexed(t, database, broker, []searchItemsStatement{insertSearchComment(id, body)}, indexEvent("comment.created", id))
	return searchItemKey{"comment", id}, ids[0]
}

// editComment rewrites comment key's body with its comment.edited, and answers the event's id.
func editComment(t *testing.T, database *store.Store, broker *events.Broker, key searchItemKey, body string) int64 {
	t.Helper()
	return commitIndexed(t, database, broker, []searchItemsStatement{
		searchItemsSQL(`update comments set body = $2, edited_at = now() where id = $1`, key.id, body),
	}, indexEvent("comment.edited", key.id))[0]
}

// awaitIndexed waits until the table's row of key is what the live tables give it, waking w
// before each read, and answers the row.
func awaitIndexed(t *testing.T, w *indexWorker, key searchItemKey) searchItemState {
	t.Helper()
	const where = `where kind = $1 and id = $2`
	return testwait.Until(t, fmt.Sprintf("search_items' row of %s %s to be what the live tables give it", key.kind, key.id),
		func() (searchItemState, bool) {
			w.Wake()
			live, wanted := expectedSearchItems(t, w.db, where, key.kind, key.id)[key]
			stored, held := storedSearchItems(t, w.db, where, key.kind, key.id)[key]
			return stored, wanted == held && stored == live
		})
}

// searchItemHeld answers whether search_items holds a row of key.
func searchItemHeld(t *testing.T, database *store.Store, key searchItemKey) bool {
	t.Helper()
	_, held := storedSearchItems(t, database, `where kind = $1 and id = $2`, key.kind, key.id)[key]
	return held
}

// searchTermsState is the search table's term statistics as text, one entry a row: each lexeme's
// ndoc, each project's totals and each counted item's project and lexemes.
type searchTermsState struct {
	terms, totals, counted map[string]string
}

// readSearchTerms reads every row of the three tables of the statistics.
func readSearchTerms(t *testing.T, database *store.Store) searchTermsState {
	t.Helper()
	read := func(query string) map[string]string {
		rows, err := database.Pool.Query(t.Context(), query)
		if err != nil {
			t.Fatalf("read the search table's statistics: %v", err)
		}
		held := map[string]string{}
		var key, value string
		if _, err := pgx.ForEachRow(rows, []any{&key, &value}, func() error {
			held[key] = value
			return nil
		}); err != nil {
			t.Fatalf("read the search table's statistics: %v", err)
		}
		return held
	}
	return searchTermsState{
		terms:   read(`select project_key || ' ' || lexeme, ndoc::text from search_items_terms`),
		totals:  read(`select project_key, items || ' items, ' || lexemes || ' lexemes' from search_items_term_totals`),
		counted: read(`select kind || ' ' || id, project_key || ' ' || lexemes::text from search_items_counted`),
	}
}

// requireTermsEqualTheirRebuild holds the statistics as the worker left them to what
// store.RebuildSearchItemsTerms makes of search_items for every project, table by table.
func requireTermsEqualTheirRebuild(t *testing.T, database *store.Store, when string) {
	t.Helper()
	held := readSearchTerms(t, database)
	rows, err := database.Pool.Query(t.Context(), `select key from projects`)
	if err != nil {
		t.Fatalf("list the projects: %v", err)
	}
	projects, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("list the projects: %v", err)
	}
	for _, project := range projects {
		if err := database.RebuildSearchItemsTerms(t.Context(), project); err != nil {
			t.Fatalf("rebuild project %s's statistics: %v", project, err)
		}
	}
	rebuilt := readSearchTerms(t, database)
	for _, table := range []struct {
		name       string
		held, want map[string]string
	}{
		{"search_items_terms", held.terms, rebuilt.terms},
		{"search_items_term_totals", held.totals, rebuilt.totals},
		{"search_items_counted", held.counted, rebuilt.counted},
	} {
		if !maps.Equal(table.held, table.want) {
			var differ []string
			for _, key := range slices.Sorted(maps.Keys(table.want)) {
				if table.held[key] != table.want[key] {
					differ = append(differ, fmt.Sprintf("%s: %q, rebuilt %q", key, table.held[key], table.want[key]))
				}
			}
			for _, key := range slices.Sorted(maps.Keys(table.held)) {
				if _, rebuiltToo := table.want[key]; !rebuiltToo {
					differ = append(differ, fmt.Sprintf("%s: %q, which the rebuild holds no row of", key, table.held[key]))
				}
			}
			t.Errorf("%s, %s differs from its rebuild: %s", when, table.name, strings.Join(differ, "; "))
		}
	}
	if len(rebuilt.totals) == 0 {
		t.Fatalf("%s, the rebuild wrote no totals row, so the comparison proves nothing", when)
	}
}

// keywordMarks answers how many marks of source `keyword` and of every other source the table
// holds.
func keywordMarks(t *testing.T, database *store.Store) (keyword, other int) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), `
		select count(*) filter (where source = 'keyword'), count(*) filter (where source is distinct from 'keyword')
		  from search_upkeep_marks`).Scan(&keyword, &other); err != nil {
		t.Fatalf("count the marks: %v", err)
	}
	return keyword, other
}

// listenForEvents runs a listener hub on db's listener pool and answers its wake on
// EventsChannel, as the server wires the worker's, once the hub listens.
func listenForEvents(t *testing.T, db *store.Store) <-chan struct{} {
	t.Helper()
	hub := &pglisten.Hub{Owner: "search items index test", Dial: db.Pool.Listener}
	wake := hub.Wake(EventsChannel)
	listening := make(chan struct{})
	hub.OnConnected(sync.OnceFunc(func() { close(listening) }))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		hub.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the events listener hub to return", done)
	})
	testwait.Receive(t, "the events listener hub to listen", listening)
	return wake
}

// releasedIndexWake runs a listener hub on db's listener pool, as the server runs its own, and
// answers a wake signalled by each notification on duty.HoldReleasedChannel that names the
// worker's hold, once the hub listens. Unlike the server's own wake, it is signalled by a
// notification alone, so a standby that takes the hold on it took it on the release's notice.
func releasedIndexWake(t *testing.T, db *store.Store) <-chan struct{} {
	t.Helper()
	hub := &pglisten.Hub{Owner: "search items index test", Dial: db.Pool.Listener}
	wake := make(chan struct{}, 1)
	hub.Handle(duty.HoldReleasedChannel, func(payload string) {
		if payload != store.SearchItemsIndexHold {
			return
		}
		select {
		case wake <- struct{}{}:
		default:
		}
	})
	listening := make(chan struct{})
	var once sync.Once
	hub.OnConnected(func() { once.Do(func() { close(listening) }) })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		hub.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the standby's listener hub to return", done)
	})
	testwait.Receive(t, "the standby's listener hub to listen", listening)
	return wake
}

// A standby takes a free hold at its first try, before its retry: the worker runs on a fake clock
// the test never moves, so its retry never comes, and it holds the hold all the same, says so, and
// never stood by. Its hold is then never renewed, so its expiry is planted a day ahead, and the
// worker it holds for writes the next comment and names itself in the cursor row.
//
// Negative control: a standBy that waits for its first tick before it tries never takes the hold
// on a clock that does not move; seen failing so.
func TestTheSearchTableWorkerTakesAFreeHoldAtOnce(t *testing.T) {
	t.Parallel()
	database := indexDatabase(t, false)
	broker := events.NewBroker()
	w := startIndexWorker(t, database, func(config *SearchItemsIndexConfig) { config.clock = clocktest.New(indexStart) })
	holder := awaitLiveIndexHolder(t, database, "", "the worker to take the free hold with its clock standing still")
	plantIndexHoldExpiry(t, database, holder, 24*time.Hour)
	logtest.AwaitLogged(t, w.logs, "the worker to say it took its hold", searchItemsIndexTookHoldLine)
	if strings.Contains(w.logs.String(), searchItemsIndexStandingByLine) {
		t.Fatalf("the worker stood by before it took a free hold:\n%s", w.logs.String())
	}
	key, _ := commitComment(t, database, broker, "A comment the holder takes.")
	awaitIndexed(t, w, key)
	if _, named := indexCursor(t, database); named != holder {
		t.Fatalf("the cursor row names holder %q; want the worker's, %s", named, holder)
	}
}

// A standby takes a released hold on the release's notice: the holder stops as a serving process
// stops, by its context, and releases its hold, which notifies HoldReleasedChannel, and the
// standby, on a fake clock the test never moves and with a released wake signalled by that
// notification alone (releasedIndexWake), takes the hold and writes the next comment.
//
// Negative control: a release that deletes the row without the notification leaves the standby
// standing by on its clock; seen failing so.
func TestTheSearchTableWorkerTakesAReleasedHoldOnItsNotice(t *testing.T) {
	t.Parallel()
	database := indexDatabase(t, false)
	broker := events.NewBroker()
	first := startIndexWorker(t, storetest.SecondProcess(t, database), nil)
	firstHolder := awaitLiveIndexHolder(t, database, "", "the first worker to take the hold")
	standbyStore := storetest.SecondProcess(t, database)
	released := releasedIndexWake(t, standbyStore)
	second := startIndexWorker(t, standbyStore, func(config *SearchItemsIndexConfig) {
		config.clock = clocktest.New(indexStart)
		config.Released = released
	})
	logtest.AwaitLogged(t, second.logs, "the second worker to stand by", searchItemsIndexStandingByLine)
	key, _ := commitComment(t, database, broker, "A comment the first holder takes.")
	awaitIndexed(t, first, key)

	first.Stop(t)
	logtest.AwaitLogged(t, first.logs, "the first worker to release its hold", searchItemsIndexReleasedHoldLine)
	standby := awaitLiveIndexHolder(t, database, firstHolder, "the standby to take the released hold on its notice")
	plantIndexHoldExpiry(t, database, standby, 24*time.Hour)
	next, _ := commitComment(t, database, broker, "A comment the standby takes.")
	awaitIndexed(t, second, next)
	if _, named := indexCursor(t, database); named != standby {
		t.Fatalf("the cursor row names holder %q; want the standby's, %s", named, standby)
	}
}

// A holder whose batch finds another holder in duty_holds writes nothing: the worker runs on a
// fake clock, so its hold is never renewed and its loss deadline never passes, and only its
// batch's check of the hold can find the hold gone. The test hands the hold to another holder
// (a row naming a holder of its own, live for a day), writes a comment and wakes the worker: its
// batch writes no row of the comment and leaves the cursor where it was, and the worker says its
// hold is lost and stands by.
//
// Negative control: a batch that does not check the hold (the holder check taken out of
// SearchItemsIndex.batch) writes the comment's row; seen failing so.
func TestASearchTableWorkerThatLostItsHoldWritesNothing(t *testing.T) {
	t.Parallel()
	database := indexDatabase(t, false)
	broker := events.NewBroker()
	w := startIndexWorker(t, database, func(config *SearchItemsIndexConfig) { config.clock = clocktest.New(indexStart) })
	holder := awaitLiveIndexHolder(t, database, "", "the worker to take the hold")
	plantIndexHoldExpiry(t, database, holder, 24*time.Hour)
	first, _ := commitComment(t, database, broker, "A comment written while the worker holds its hold.")
	awaitIndexed(t, w, first)
	cursor, _ := indexCursor(t, database)

	other := uuid.NewString()
	if _, err := database.Pool.Exec(t.Context(),
		`update duty_holds set holder = $2, expires_at = now() + interval '1 day' where name = $1`,
		store.SearchItemsIndexHold, other); err != nil {
		t.Fatalf("hand the hold to another holder: %v", err)
	}
	lost, _ := commitComment(t, database, broker, "A comment written once another holds the hold.")
	w.Wake()
	logtest.AwaitLogged(t, w.logs, "the worker to find its hold lost and stand by", searchItemsIndexLostHoldLine, searchItemsIndexStandingByLine)
	if searchItemHeld(t, database, lost) {
		t.Errorf("the worker wrote %s %s after its hold was another's", lost.kind, lost.id)
	}
	if moved, _ := indexCursor(t, database); moved != cursor {
		t.Errorf("the worker moved the cursor from %d to %d after its hold was another's", cursor, moved)
	}
	if live := liveIndexHolder(t, database); live != other {
		t.Errorf("the hold names %q; want the holder the test gave it, %s", live, other)
	}
}

// fixedHorizon is an event horizon that answers one safe H, as a horizon held below an open
// write does.
type fixedHorizon struct{ safe int64 }

func (h fixedHorizon) SafeOrAwait(context.Context) (int64, error) { return h.safe, nil }
func (fixedHorizon) HeldBack(int64) bool                          { return false }
func (fixedHorizon) Reset()                                       {}

// A batch takes no event above the safe horizon it read: three comments are written with their
// events, and a pass up to the first's event (a horizon that answers that id) writes the first
// and leaves the cursor there, with no row of the other two, which a pass up to the third's then
// writes.
//
// Negative control: an events read with no bound at the horizon (`e.id <= $2` taken out of
// searchItemsEventsQuery) writes all three in the first pass; seen failing so.
func TestTheSearchTableWorkerTakesNoEventAboveTheSafeHorizon(t *testing.T) {
	t.Parallel()
	database := indexDatabase(t, false)
	broker := events.NewBroker()
	var keys []searchItemKey
	var ids []int64
	for n := range 3 {
		key, id := commitComment(t, database, broker, fmt.Sprintf("Comment %d of three.", n+1))
		keys, ids = append(keys, key), append(ids, id)
	}
	index := &store.SearchItemsIndex{Store: database}
	if _, err := index.Pass(t.Context(), fixedHorizon{safe: ids[0]}); err != nil {
		t.Fatalf("a pass up to event %d: %v", ids[0], err)
	}
	if cursor, _ := indexCursor(t, database); cursor != ids[0] {
		t.Errorf("a pass up to event %d left the cursor at %d", ids[0], cursor)
	}
	if !searchItemHeld(t, database, keys[0]) {
		t.Errorf("a pass up to event %d wrote no row of the comment of that event", ids[0])
	}
	for n, key := range keys[1:] {
		if searchItemHeld(t, database, key) {
			t.Errorf("a pass up to event %d wrote the comment of event %d, above the horizon", ids[0], ids[n+1])
		}
	}
	if _, err := index.Pass(t.Context(), fixedHorizon{safe: ids[2]}); err != nil {
		t.Fatalf("a pass up to event %d: %v", ids[2], err)
	}
	for _, key := range keys {
		if !searchItemHeld(t, database, key) {
			t.Errorf("a pass up to event %d wrote no row of %s %s", ids[2], key.kind, key.id)
		}
	}
}

// Events are taken in the order they become final, not in id order: a write draws event 7 and
// stays open while a second write draws event 8 and commits. The worker's horizon reads 8 held
// back by the open 7 (an observation above H), and the passes it makes meanwhile write no row of
// 8's comment and keep the cursor below 7. Once 7 commits, both are written.
//
// Negative control: a worker that reads the events up to the newest committed id rather than the
// horizon writes 8's comment while 7 is open; seen failing so.
func TestTheSearchTableWorkerTakesEventsInTheOrderTheyBecomeFinal(t *testing.T) {
	t.Parallel()
	database := indexDatabase(t, false)
	broker := events.NewBroker()
	w := startIndexWorker(t, database, nil)
	seeded, _ := commitComment(t, database, broker, "A comment before the open write.")
	awaitIndexed(t, w, seeded)

	open, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the write that stays open: %v", err)
	}
	defer open.Rollback(context.Background())
	earlier := searchItemKey{"comment", uuid.NewString()}
	if err := searchItemsRun(t.Context(), open, []searchItemsStatement{insertSearchComment(earlier.id, "The comment of the open write.")}); err != nil {
		t.Fatalf("write the open write's comment: %v", err)
	}
	// The project's event, not the issue's: an append locks its owner's row until its commit, and
	// the write that commits meanwhile appends on the issue.
	drawn, err := broker.Append(t.Context(), open, searchItemsProjectEvent("comment.created", map[string]any{"id": earlier.id}))
	if err != nil {
		t.Fatalf("append the open write's event: %v", err)
	}
	later, laterID := commitComment(t, database, broker, "The comment that commits while the earlier write is open.")
	if laterID <= drawn.ID {
		t.Fatalf("the committed write drew event %d, not above the open write's %d", laterID, drawn.ID)
	}
	testwait.Until(t, fmt.Sprintf("the worker's horizon to see event %d above the open write's %d", laterID, drawn.ID), func() (events.Gap, bool) {
		w.Wake()
		return w.horizon.Gap(), w.horizon.Gap() != events.GapNone
	})
	w.awaitPass(t, "a pass of the worker after its horizon saw the event held back")
	if searchItemHeld(t, database, later) {
		t.Fatalf("the worker wrote the comment of event %d while event %d was open", laterID, drawn.ID)
	}
	if cursor, _ := indexCursor(t, database); cursor >= drawn.ID {
		t.Fatalf("the worker moved its cursor to %d, at or past the open event %d", cursor, drawn.ID)
	}

	if err := open.Commit(t.Context()); err != nil {
		t.Fatalf("commit the open write: %v", err)
	}
	awaitIndexed(t, w, earlier)
	awaitIndexed(t, w, later)
	testwait.Until(t, fmt.Sprintf("the cursor to reach event %d", laterID), func() (int64, bool) {
		w.Wake()
		cursor, _ := indexCursor(t, database)
		return cursor, cursor >= laterID
	})
}

// A worker that finds the event log reset under its cursor empties the table and its statistics
// and fills them again: the log is truncated with its ids restarted, as e2e/seed.ts resets it,
// under a table that holds a row of an item that no longer exists; the next comment's event, id 1
// of the new log, wakes the worker, which says the log was reset, holds every live item's row and
// no other, statistics equal to their rebuild, and a cursor on the new log.
//
// Negative control: a batch that does not check the log against its cursor stands past the new
// log's events and never writes the next comment; seen failing so.
func TestTheSearchTableWorkerFillsAgainAfterTheEventLogIsReset(t *testing.T) {
	t.Parallel()
	database := indexDatabase(t, false)
	broker := events.NewBroker()
	w := startIndexWorker(t, database, nil)
	var before []searchItemKey
	for n := range 3 {
		key, _ := commitComment(t, database, broker, fmt.Sprintf("Comment %d of the old log.", n+1))
		before = append(before, key)
	}
	for _, key := range before {
		awaitIndexed(t, w, key)
	}
	stray := searchItemKey{"comment", uuid.NewString()}
	if _, err := database.Pool.Exec(t.Context(), `
		insert into search_items (kind, id, project_key, written_at, node_kind, node_id, text, search)
		values ('comment', $1, 'SRCH', now(), 'comment', $1, 'gone', to_tsvector('simple', 'gone'))`, stray.id); err != nil {
		t.Fatalf("write a row of an item that no longer exists: %v", err)
	}
	if _, err := database.Pool.Exec(t.Context(), `truncate events restart identity cascade`); err != nil {
		t.Fatalf("reset the event log: %v", err)
	}
	next, nextID := commitComment(t, database, broker, "The first comment of the new log.")
	if nextID != 1 {
		t.Fatalf("the new log's first event is %d, want 1", nextID)
	}
	w.Wake()
	logtest.AwaitLogged(t, w.logs, "the worker to find the log reset", "the event log was reset under the search table's cursor")
	awaitIndexed(t, w, next)
	testwait.Until(t, "the table to hold every live item's row and no other", func() (string, bool) {
		w.Wake()
		stored, want := storedSearchItems(t, database, ""), expectedSearchItems(t, database, "")
		return fmt.Sprintf("%d rows, %d live items", len(stored), len(want)), maps.Equal(stored, want)
	})
	if searchItemHeld(t, database, stray) {
		t.Errorf("the table still holds the row of %s %s after the reset emptied it", stray.kind, stray.id)
	}
	awaitCursor(t, w, nextID)
	if cursor, _ := indexCursor(t, database); cursor != nextID {
		t.Errorf("the cursor is at %d, want the new log's event %d", cursor, nextID)
	}
	w.Stop(t)
	requireTermsEqualTheirRebuild(t, database, "after the reset")
}

// A `keyword` mark with no event is taken within one tick: the worker runs on a fake clock, and a
// write changes a comment's body with no event and marks it (store.MarkSearchItem), beside two
// marks of another source. With nothing waking it, the worker writes nothing until its clock
// reaches its next tick, which the test moves it to; then it writes the comment's new body and
// deletes the `keyword` mark, and leaves the other source's marks.
//
// Negative control: a tick that runs no pass (await's ticks taken out) never takes the mark;
// seen failing so.
func TestTheSearchTableWorkerTakesAKeywordMarkWithNoEvent(t *testing.T) {
	t.Parallel()
	database := indexDatabase(t, false)
	broker := events.NewBroker()
	fake := clocktest.New(indexStart)
	w := startIndexWorker(t, database, func(config *SearchItemsIndexConfig) { config.clock = fake })
	holder := awaitLiveIndexHolder(t, database, "", "the worker to take the hold")
	plantIndexHoldExpiry(t, database, holder, 24*time.Hour)
	key, _ := commitComment(t, database, broker, "The body before the mark.")
	awaitIndexed(t, w, key)

	w.awaitIdle(t, fake)
	tick := fake.Now().Add(searchItemsIndexTick)
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `update comments set body = 'The okapi, written with no event.' where id = $1`, key.id); err != nil {
			return err
		}
		if _, err := tx.Exec(t.Context(), `
			insert into search_upkeep_marks (source, kind, key, version_id)
			values ('embeddings', 'document', $1, gen_random_uuid()), ('embeddings', 'comment', $2, gen_random_uuid())`,
			uuid.NewString(), key.id); err != nil {
			return err
		}
		return store.MarkSearchItem(t.Context(), tx, key.kind, key.id)
	}); err != nil {
		t.Fatalf("write the comment's body with no event and mark it: %v", err)
	}
	if state, _ := storedSearchItems(t, database, `where kind = $1 and id = $2`, key.kind, key.id)[key]; strings.Contains(state.text, "okapi") {
		t.Fatal("the worker wrote the marked comment before its tick")
	}
	fake.Set(tick)
	testwait.Until(t, "the worker to take the mark at its tick", func() (string, bool) {
		state := storedSearchItems(t, database, `where kind = $1 and id = $2`, key.kind, key.id)[key]
		keyword, _ := keywordMarks(t, database)
		return fmt.Sprintf("%d keyword marks, the row's text %q", keyword, state.text), keyword == 0 && strings.Contains(state.text, "okapi")
	})
	if _, other := keywordMarks(t, database); other != 2 {
		t.Errorf("the worker left %d marks of another source, want the 2 written", other)
	}
}

// A worker that starts again goes on from its cursor: one worker writes a comment and stops, the
// comment's row is changed by hand, as no worker would write it, and a second comment is written
// while no worker runs. A worker of another process then takes the hold and writes the second
// comment, and leaves the first comment's row as the hand left it: it read no event at or below
// the cursor the first worker left.
//
// Negative control: a worker that starts from the first event (its cursor read as 0) writes the
// first comment's row again; seen failing so.
func TestTheSearchTableWorkerGoesOnFromItsCursorAfterARestart(t *testing.T) {
	t.Parallel()
	database := indexDatabase(t, false)
	broker := events.NewBroker()
	first := startIndexWorker(t, storetest.SecondProcess(t, database), nil)
	taken, takenID := commitComment(t, database, broker, "The comment the first worker takes.")
	awaitIndexed(t, first, taken)
	testwait.Until(t, fmt.Sprintf("the first worker's cursor to reach event %d", takenID), func() (int64, bool) {
		first.Wake()
		cursor, _ := indexCursor(t, database)
		return cursor, cursor >= takenID
	})
	first.Stop(t)
	left, _ := indexCursor(t, database)
	if _, err := database.Pool.Exec(t.Context(),
		`update search_items set text = 'written by hand' where kind = $1 and id = $2`, taken.kind, taken.id); err != nil {
		t.Fatalf("change the first comment's row by hand: %v", err)
	}
	next, nextID := commitComment(t, database, broker, "The comment written while no worker runs.")

	second := startIndexWorker(t, storetest.SecondProcess(t, database), nil)
	awaitIndexed(t, second, next)
	if state, _ := storedSearchItems(t, database, `where kind = $1 and id = $2`, taken.kind, taken.id)[taken]; state.text != "written by hand" {
		t.Errorf("the restarted worker wrote %s %s again (its text is %q): it read the events at or below its cursor %d",
			taken.kind, taken.id, state.text, left)
	}
	if cursor, _ := indexCursor(t, database); cursor < nextID {
		t.Errorf("the restarted worker's cursor is %d, below the event %d it wrote", cursor, nextID)
	}
}

// An item changed twice before a batch is written once, in its newest state: a comment is
// written and edited, each with its event, while no worker runs, and the first batch of the
// worker that then starts reads both events, claims the comment once, and writes its edited body.
// An item claimed twice would fail the batch's upsert (a row affected a second time). The worker
// logs its batch after the commit, so the test waits for that line.
//
// Negative control: a batch that claims an item once per event (claims.add's check of seen taken
// out) fails every batch on the upsert; seen failing so.
func TestTheSearchTableWorkerWritesAnItemsNewestState(t *testing.T) {
	t.Parallel()
	database := indexDatabase(t, false)
	broker := events.NewBroker()
	key, _ := commitComment(t, database, broker, "The first body.")
	editComment(t, database, broker, key, "The newest body, the narwhal's.")

	w := startIndexWorker(t, database, nil)
	state := awaitIndexed(t, w, key)
	if !strings.Contains(state.text, "narwhal") {
		t.Fatalf("the comment's row holds %q, not its newest body", state.text)
	}
	logtest.AwaitLogged(t, w.logs, "the worker to log its first batch", searchItemsIndexBatchLineForTest)
	if line := w.logs.Lines(searchItemsIndexBatchLineForTest); !strings.Contains(line, "events=2 marks=0 queued=0 items=1 ") {
		t.Errorf("the worker's first batch did not read both events and claim the comment once:\n%s", line)
	}
}

// searchItemsIndexBatchLineForTest is the line each batch that read events logs.
const searchItemsIndexBatchLineForTest = "dispatch: the search table's worker wrote a batch"

// A batch waits for the release before's queue drain, which holds the shared lock, and then
// writes the live state: the test takes the lock as that drain takes it, a comment's edit commits
// and wakes the worker, whose batch waits on the lock (pg_locks), and the drain writes the row
// from a read older than the edit and commits. The worker then writes the edited body over it.
//
// Negative control: a batch that takes no shared lock writes before the drain, and the drain's
// older row is left; seen failing so.
func TestTheSearchTableWorkerWritesAfterTheReleaseBeforesDrain(t *testing.T) {
	t.Parallel()
	database := indexDatabase(t, false)
	broker := events.NewBroker()
	w := startIndexWorker(t, database, nil)
	key, _ := commitComment(t, database, broker, "The body the drain read.")
	awaitIndexed(t, w, key)

	drain, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the release before's drain: %v", err)
	}
	defer drain.Rollback(context.Background())
	if _, err := drain.Exec(t.Context(), `select pg_advisory_xact_lock(hashtext('dispatch-search-items'), 0)`); err != nil {
		t.Fatalf("take the shared lock as the drain takes it: %v", err)
	}
	editComment(t, database, broker, key, "The body the edit wrote, the axolotl's.")
	w.Wake()
	testwait.Until(t, "the worker's batch to wait on the shared lock", func() (int, bool) {
		var waiting int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from pg_stat_activity
			where datname = current_database() and `+lockwaittest.WaitingOn("advisory")).Scan(&waiting); err != nil {
			t.Fatalf("read the backends waiting on an advisory lock: %v", err)
		}
		return waiting, waiting > 0
	})
	if state := storedSearchItems(t, database, `where kind = $1 and id = $2`, key.kind, key.id)[key]; strings.Contains(state.text, "axolotl") {
		t.Fatal("the worker wrote the edit while the drain held the shared lock")
	}
	if _, err := drain.Exec(t.Context(), `update search_items set text = 'The body the drain read, written late.' where kind = $1 and id = $2`,
		key.kind, key.id); err != nil {
		t.Fatalf("write the drain's older row: %v", err)
	}
	if err := drain.Commit(t.Context()); err != nil {
		t.Fatalf("commit the drain: %v", err)
	}
	if state := awaitIndexed(t, w, key); !strings.Contains(state.text, "axolotl") {
		t.Fatalf("the comment's row holds %q after the drain, not the edited body", state.text)
	}
}

// startQueuedIndexWorker runs the worker on a database whose queue triggers stand, on a fake clock
// the test never moves, so nothing but the test's wake runs a pass: no tick finds the queue rows
// the release before's drain is to take first. Its hold is planted live for a day.
func startQueuedIndexWorker(t *testing.T) (*store.Store, *indexWorker, *clocktest.Fake) {
	t.Helper()
	database := indexDatabase(t, true)
	fake := clocktest.New(indexStart)
	w := startIndexWorker(t, database, func(config *SearchItemsIndexConfig) { config.clock = fake })
	holder := awaitLiveIndexHolder(t, database, "", "the worker to take the hold")
	plantIndexHoldExpiry(t, database, holder, 24*time.Hour)
	return database, w, fake
}

// awaitCursor wakes w until its cursor reaches id.
func awaitCursor(t *testing.T, w *indexWorker, id int64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the worker's cursor to reach event %d", id), func() (int64, bool) {
		w.Wake()
		cursor, _ := indexCursor(t, w.db)
		return cursor, cursor >= id
	})
}

// The statistics stay right where the release before's drain writes an item's new vector before
// the worker takes the item's event: the worker counts a comment, the comment is edited, and the
// drain (store.DrainSearchItemsQueue, which moves no statistics) writes the edited row first. The
// worker's delta runs from the comment's counted row and not from search_items, so once it takes
// the edit's event the statistics equal their rebuild; and again once the comment's node is
// reserved for its author and the worker takes the write's mark.
//
// Negative control: a delta that starts from search_items' row (countSearchItemsQuery's before
// read from search_items) counts the old body's lexemes for good; seen failing so.
func TestTheSearchTableTermsStayRightWhenTheReleaseBeforesDrainWritesFirst(t *testing.T) {
	t.Parallel()
	database, w, fake := startQueuedIndexWorker(t)
	broker := events.NewBroker()
	key, createdID := commitComment(t, database, broker, "The pangolin's first body.")
	awaitCursor(t, w, createdID)
	requireTermsEqualTheirRebuild(t, database, "once the worker counted the comment")
	w.awaitIdle(t, fake)
	editedID := editComment(t, database, broker, key, "The quokka's edited body.")
	if taken, err := database.DrainSearchItemsQueue(t.Context()); err != nil || taken == 0 {
		t.Fatalf("the release before's drain took %d queue rows: %v", taken, err)
	}
	if state := storedSearchItems(t, database, `where kind = $1 and id = $2`, key.kind, key.id)[key]; !strings.Contains(state.text, "quokka") {
		t.Fatalf("the drain left the comment's row %q, not the edited body", state.text)
	}
	awaitCursor(t, w, editedID)
	requireTermsEqualTheirRebuild(t, database, "once the worker took the edit the drain wrote first")

	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if err := reserveSearchItemNode(t.Context(), tx, key.kind, key.id); err != nil {
			return err
		}
		return store.MarkSearchItem(t.Context(), tx, key.kind, key.id)
	}); err != nil {
		t.Fatalf("reserve the comment's node for its author and mark it: %v", err)
	}
	testwait.Until(t, "the worker to take the mark", func() (int, bool) {
		w.Wake()
		keyword, _ := keywordMarks(t, database)
		return keyword, keyword == 0
	})
	requireTermsEqualTheirRebuild(t, database, "once the comment was reserved for its author")
	if counted := readSearchTerms(t, database).counted["comment "+key.id]; counted != "" {
		t.Errorf("the statistics count the comment reserved for its author: %s", counted)
	}
}

// The statistics stay right where the release before's drain deletes an item's row before the
// worker takes the item's event: the worker counts a comment, the comment is deleted with its
// event, and the drain deletes its row of search_items first. The comment's counted row still
// holds what was counted, so the worker subtracts it once it takes the event, and the statistics
// equal their rebuild.
//
// Negative control: a delta that starts from search_items' row finds none and subtracts nothing;
// seen failing so.
func TestTheSearchTableTermsStayRightWhenTheReleaseBeforesDrainDeletesFirst(t *testing.T) {
	t.Parallel()
	database, w, fake := startQueuedIndexWorker(t)
	broker := events.NewBroker()
	key, createdID := commitComment(t, database, broker, "The wombat's body, counted.")
	awaitCursor(t, w, createdID)
	requireTermsEqualTheirRebuild(t, database, "once the worker counted the comment")
	w.awaitIdle(t, fake)
	deletedID := commitIndexed(t, database, broker, []searchItemsStatement{
		searchItemsSQL(`delete from comments where id = $1`, key.id),
	}, indexEvent("comment.deleted", key.id))[0]
	if taken, err := database.DrainSearchItemsQueue(t.Context()); err != nil || taken == 0 {
		t.Fatalf("the release before's drain took %d queue rows: %v", taken, err)
	}
	if searchItemHeld(t, database, key) {
		t.Fatal("the drain left the deleted comment's row")
	}
	awaitCursor(t, w, deletedID)
	requireTermsEqualTheirRebuild(t, database, "once the worker took the delete the drain wrote first")
	if counted := readSearchTerms(t, database).counted["comment "+key.id]; counted != "" {
		t.Errorf("the statistics still count the deleted comment: %s", counted)
	}
}
