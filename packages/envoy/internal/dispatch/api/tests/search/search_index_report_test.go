//go:build testhooks

package search_test

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var reportLineTime = regexp.MustCompile(`(?m)^\{"time":"[^"]+"`)

type writesLog struct {
	mu     sync.Mutex
	writes []string
}

func (l *writesLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.writes = append(l.writes, reportLineTime.ReplaceAllString(string(p), `{"time":"2027-01-01T00:00:00Z"`))
	return len(p), nil
}

func (l *writesLog) written() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.writes)
}

type roundRead func(ctx context.Context) (search.SearchIndexRoundForTest, error)

func answers(round search.SearchIndexRoundForTest, err error) roundRead {
	return func(context.Context) (search.SearchIndexRoundForTest, error) { return round, err }
}

func startSearchIndexReport(t *testing.T, fake *clocktest.Fake, oneList bool, reads ...roundRead) (log *writesLog, stop func()) {
	t.Helper()
	log = &writesLog{}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := make(chan struct{})
	go func() {
		defer close(done)
		search.RunSearchIndexReportOnForTest(ctx, fake, func(ctx context.Context) (search.SearchIndexRoundForTest, error) {
			if len(reads) == 0 {
				return search.SearchIndexRoundForTest{}, errors.New("the report has one round more than the test")
			}
			read := reads[0]
			reads = reads[1:]
			return read(ctx)
		}, oneList, log)
	}()
	return log, func() {
		t.Helper()
		cancel()
		testwait.Receive(t, "the report to end with its context", done)
	}
}

func awaitReportRounds(t *testing.T, fake *clocktest.Fake, rounds int) {
	t.Helper()
	start := fake.Now()
	for round := 1; round <= rounds; round++ {
		next := start.Add(time.Duration(round) * 5 * time.Minute)
		if armed := fake.AwaitArmedAt(t, "the round after this one", next); len(armed) != 1 {
			t.Errorf("after round %d the report waits for %v, want for %s alone", round, armed, next)
		}
		if round < rounds {
			fake.Set(next)
		}
	}
}

const reportUsualLine = `{"time":"2027-01-01T00:00:00Z","severity":"INFO","message":"dispatch: segments of a search index","index":"usual","small":12,"over_small":false,"large":4,"levels":[3,7,2,4,0,0,0,0]}
`

// A round writes a line for each index, with its segments below the fourth level and those on it or
// above, one for the rows that the indexes have not written out, one for the queue, and then one that
// says that the round is whole. Three of them can be a warning: more than 100 segments of the first
// kind, on whichever levels they are, while the others have no limit; more than 2,000 rows; and a
// queue whose first row is the one that the last round read. All lines of a round are one write, so
// none can be lost beside a last line that vouches for it. A round that could not read says that alone,
// and the next one comes all the same, five minutes later, and still knows the first row of the queue.
//
// The first and the third round stand word for word in the test of the alert rules
// (dispatch/keywordindexreport_test.go in theorem-labs/agent-infra).
//
// Negative controls: a limit that counts as over it makes the second line of an index or the 2,000
// rows a warning; a count of the first level alone makes none of the third; a report that writes each
// line by itself, or that ends at a failed read, has other writes than these; one that forgets the
// queue at a failed read, or never looks back, has no warning in the third round.
func TestTheSearchIndexReportSaysWhatMakesSearchesSlowOrLate(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Unix(0, 0))
	usual := store.SearchIndexLevels{Index: "usual", Levels: []int32{3, 7, 2, 4, 0, 0, 0, 0}}
	most, over := 2000, 2001
	log, stop := startSearchIndexReport(t, fake, true,
		answers(search.SearchIndexRoundForTest{Indexes: []store.SearchIndexLevels{
			usual,
			{Index: "at_the_limit", Levels: []int32{40, 51, 9, 4, 1, 0, 0, 0}},
			{Index: "over_it", Levels: []int32{5, 94, 2, 0, 0, 0, 0, 0}},
			{Index: "many_large", Levels: []int32{0, 0, 0, 8, 7, 0, 0, 0}},
		}, Unwritten: &most, Queue: store.SearchItemsQueueHead{Rows: 7, First: 41}}, nil),
		answers(search.SearchIndexRoundForTest{}, errors.New("the database is away")),
		answers(search.SearchIndexRoundForTest{Indexes: []store.SearchIndexLevels{usual}, Unwritten: &over, Queue: store.SearchItemsQueueHead{Rows: 9, First: 41}}, nil),
		answers(search.SearchIndexRoundForTest{Indexes: []store.SearchIndexLevels{usual}, Queue: store.SearchItemsQueueHead{Rows: 9, First: 48}}, nil))
	awaitReportRounds(t, fake, 4)
	stop()

	want := []string{
		reportUsualLine + `{"time":"2027-01-01T00:00:00Z","severity":"INFO","message":"dispatch: segments of a search index","index":"at_the_limit","small":100,"over_small":false,"large":5,"levels":[40,51,9,4,1,0,0,0]}
{"time":"2027-01-01T00:00:00Z","severity":"WARNING","message":"dispatch: segments of a search index","index":"over_it","small":101,"over_small":true,"large":0,"levels":[5,94,2,0,0,0,0,0]}
{"time":"2027-01-01T00:00:00Z","severity":"INFO","message":"dispatch: segments of a search index","index":"many_large","small":0,"over_small":false,"large":15,"levels":[0,0,0,8,7,0,0,0]}
{"time":"2027-01-01T00:00:00Z","severity":"INFO","message":"dispatch: saved rows that the search indexes have not written out","rows":2000,"over_most":false,"one_list":true}
{"time":"2027-01-01T00:00:00Z","severity":"INFO","message":"dispatch: the queue of changed search items","rows":7,"first":41,"stands":false}
{"time":"2027-01-01T00:00:00Z","severity":"INFO","message":"dispatch: segments of the search indexes reported","indexes":4}
`,
		`{"time":"2027-01-01T00:00:00Z","severity":"ERROR","message":"dispatch: segments of the search indexes not reported","error":"the database is away"}
`,
		reportUsualLine + `{"time":"2027-01-01T00:00:00Z","severity":"WARNING","message":"dispatch: saved rows that the search indexes have not written out","rows":2001,"over_most":true,"one_list":true}
{"time":"2027-01-01T00:00:00Z","severity":"WARNING","message":"dispatch: the queue of changed search items","rows":9,"first":41,"stands":true}
{"time":"2027-01-01T00:00:00Z","severity":"INFO","message":"dispatch: segments of the search indexes reported","indexes":1}
`,
		reportUsualLine + `{"time":"2027-01-01T00:00:00Z","severity":"INFO","message":"dispatch: the queue of changed search items","rows":9,"first":48,"stands":false}
{"time":"2027-01-01T00:00:00Z","severity":"INFO","message":"dispatch: segments of the search indexes reported","indexes":1}
`,
	}
	if got := log.written(); !slices.Equal(got, want) {
		t.Errorf("the rounds wrote\n%s\nwant\n%s", strings.Join(got, "---\n"), strings.Join(want, "---\n"))
	}
}

// With DISPATCH_SEARCH_KEYWORD_LIST=kinds no search reads the rows that the indexes have not written
// out, and the worker lets up to 5,000 gather, so their number is no warning there. A queue that is
// empty, or holds text files alone, has no first row, so two rounds that find it so do not find it
// standing.
//
// Negative control: a report that does not look at the setting, or not at whether there is a first row,
// warns.
func TestTheSearchIndexReportWarnsOfNothingThatNoSearchWaitsFor(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Unix(0, 0))
	kept := store.SearchItemsUnwrittenKept
	round := answers(search.SearchIndexRoundForTest{Unwritten: &kept}, nil)
	log, stop := startSearchIndexReport(t, fake, false, round, round)
	awaitReportRounds(t, fake, 2)
	stop()
	const want = `{"time":"2027-01-01T00:00:00Z","severity":"INFO","message":"dispatch: saved rows that the search indexes have not written out","rows":5000,"over_most":true,"one_list":false}
{"time":"2027-01-01T00:00:00Z","severity":"INFO","message":"dispatch: the queue of changed search items","rows":0,"first":0,"stands":false}
{"time":"2027-01-01T00:00:00Z","severity":"INFO","message":"dispatch: segments of the search indexes reported","indexes":0}
`
	if got := log.written(); !slices.Equal(got, []string{want, want}) {
		t.Errorf("the rounds wrote\n%s\nwant twice\n%s", strings.Join(got, "---\n"), want)
	}
}

// A read that never answers, as one that waits for a connection, ends after 30 seconds, and the
// report goes on.
//
// Negative control: a round without a limit never comes to its line.
func TestARoundOfTheSearchIndexReportThatGetsNoAnswerEnds(t *testing.T) {
	t.Parallel()
	start := time.Unix(0, 0)
	fake := clocktest.New(start)
	log, stop := startSearchIndexReport(t, fake, true, func(ctx context.Context) (search.SearchIndexRoundForTest, error) {
		<-ctx.Done()
		return search.SearchIndexRoundForTest{}, ctx.Err()
	}, answers(search.SearchIndexRoundForTest{}, nil))
	limit := start.Add(30 * time.Second)
	fake.AwaitArmedAt(t, "the limit of the round", limit)
	fake.Set(limit)
	next := limit.Add(5 * time.Minute)
	fake.AwaitArmedAt(t, "the round after the one without an answer", next)
	fake.Set(next)
	fake.AwaitArmedAt(t, "the wait after the second round", next.Add(5*time.Minute))
	stop()
	want := []string{
		`{"time":"2027-01-01T00:00:00Z","severity":"ERROR","message":"dispatch: segments of the search indexes not reported","error":"context deadline exceeded"}
`,
		`{"time":"2027-01-01T00:00:00Z","severity":"INFO","message":"dispatch: the queue of changed search items","rows":0,"first":0,"stands":false}
{"time":"2027-01-01T00:00:00Z","severity":"INFO","message":"dispatch: segments of the search indexes reported","indexes":0}
`,
	}
	if got := log.written(); !slices.Equal(got, want) {
		t.Errorf("the rounds wrote\n%s\nwant\n%s", strings.Join(got, "---\n"), strings.Join(want, "---\n"))
	}
}

// The report of a real database names each of its bm25 indexes, and counts the rows that they have not
// written out, also one that no write-out could clear yet because a transaction as old as it is open.
// It counts every row of the queue, and its first is the smallest id that names no text file: a text
// file waits while other rows come, so it says nothing of whether the worker takes any. One that ranks
// without these indexes has none of the functions that count segments, and there a round is whole too,
// with no index. One whose table of the rows not written out is gone, as its down file leaves it, has
// every other line.
//
// Negative controls: a report that does not read the ranking, or that takes the missing table for a
// failure, says that it could not report; one that counts only the rows that can be cleared
// (Store.SearchItemsUnwritten) finds none; one whose first row can be a text file finds 700.
func TestTheSearchIndexReportReadsARealDatabase(t *testing.T) {
	t.Parallel()
	const queued = `; insert into file_text (artifact_id, number, state, text) values ('00000000-0000-4000-8000-000000000001', 1, 'text', 'wombat');
		insert into search_items_queue (id, kind, item_id) values (900, 'issue', 'NONE-2'),
			(700, 'document', '00000000-0000-4000-8000-000000000001'), (800, 'document', '00000000-0000-4000-8000-000000000002')`
	const queueLine = `"message":"dispatch: the queue of changed search items","rows":3,"first":800,"stands":false}`
	for _, row := range []struct {
		name, setup string
		lines       []string
		indexes     int
	}{
		{name: "with bm25 indexes", setup: `insert into search_items_unwritten (kind, id, written) values ('issue', 'NONE-1', pg_current_xact_id())`,
			lines: []string{`"message":"dispatch: saved rows that the search indexes have not written out","rows":1,"over_most":false,"one_list":true}`, queueLine,
				`"message":"dispatch: segments of the search indexes reported","indexes":9}`}, indexes: 9},
		{name: "without the table of the rows", setup: `drop table search_items_unwritten cascade`,
			lines: []string{queueLine, `"message":"dispatch: segments of the search indexes reported","indexes":9}`}, indexes: 9},
		{name: "without bm25 indexes", setup: `drop extension pg_textsearch cascade`,
			lines: []string{queueLine, `"message":"dispatch: segments of the search indexes reported","indexes":0}`}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			open, err := database.Pool.Begin(testwait.Context(t))
			if err != nil {
				t.Fatal(err)
			}
			defer open.Rollback(context.Background())
			if _, err := open.Exec(testwait.Context(t), `select pg_current_xact_id()`); err != nil {
				t.Fatal(err)
			}
			seed, err := database.Pool.Begin(testwait.Context(t))
			if err != nil {
				t.Fatal(err)
			}
			defer seed.Rollback(context.Background())
			if _, err := seed.Exec(testwait.Context(t), `set local session_replication_role = replica; truncate search_items_queue; `+row.setup+queued); err != nil {
				t.Fatal(err)
			}
			if err := seed.Commit(testwait.Context(t)); err != nil {
				t.Fatal(err)
			}
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			log, done := &writesLog{}, make(chan struct{})
			go func() {
				defer close(done)
				search.RunSearchIndexReport(ctx, &store.Store{Pool: database.Pool}, true, log)
			}()
			testwait.Eventually(t, "the first round", func() bool { return len(log.written()) == 1 })
			stop()
			testwait.Receive(t, "the report to end with its context", done)
			round := strings.Split(strings.TrimSuffix(log.written()[0], "\n"), "\n")
			if len(round) != row.indexes+len(row.lines) {
				t.Fatalf("the round has %d lines, want %d indexes and %d others:\n%s", len(round), row.indexes, len(row.lines), strings.Join(round, "\n"))
			}
			for _, line := range round[:row.indexes] {
				if !strings.Contains(line, `"message":"dispatch: segments of a search index","index":"search_items_`) {
					t.Errorf("%s names no index", line)
				}
			}
			for i, want := range row.lines {
				if got := round[row.indexes+i]; !strings.HasSuffix(got, want) {
					t.Errorf("the line after the indexes is\n%s\nwant\n%s", got, want)
				}
			}
		})
	}
}
