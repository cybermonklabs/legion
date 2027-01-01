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

type segmentsRead func(ctx context.Context) ([]store.SearchIndexLevels, error)

func answers(indexes []store.SearchIndexLevels, err error) segmentsRead {
	return func(context.Context) ([]store.SearchIndexLevels, error) { return indexes, err }
}

func startSearchIndexReport(t *testing.T, fake *clocktest.Fake, reads ...segmentsRead) (log *writesLog, stop func()) {
	t.Helper()
	log = &writesLog{}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := make(chan struct{})
	go func() {
		defer close(done)
		search.RunSearchIndexReportOnForTest(ctx, fake, func(ctx context.Context) ([]store.SearchIndexLevels, error) {
			if len(reads) == 0 {
				return nil, errors.New("the report has one round more than the test")
			}
			read := reads[0]
			reads = reads[1:]
			return read(ctx)
		}, log)
	}()
	return log, func() {
		t.Helper()
		cancel()
		testwait.Receive(t, "the report to end with its context", done)
	}
}

// A round writes a line for each index, with its segments below the fourth level and
// those on it or above, and then a line that says that the round is whole. More than 100 of the first
// kind make the line a warning, on whichever levels they are; the others have no limit. All lines of a
// round are one write, so none can be lost beside a last line that vouches for it. A round that could
// not read says that alone, and the next one comes all the same, five minutes later.
//
// Negative controls: a limit that counts as over it makes the second line a warning; a count of the
// first level alone makes none of the third; a report that writes each line by itself, or that ends at
// a failed read, has other writes than these.
func TestTheSearchIndexReportSaysHowManySegmentsEachIndexHas(t *testing.T) {
	t.Parallel()
	start := time.Unix(0, 0)
	fake := clocktest.New(start)
	usual := store.SearchIndexLevels{Index: "usual", Levels: []int32{3, 7, 2, 4, 0, 0, 0, 0}}
	log, stop := startSearchIndexReport(t, fake,
		answers([]store.SearchIndexLevels{
			usual,
			{Index: "at_the_limit", Levels: []int32{40, 51, 9, 4, 1, 0, 0, 0}},
			{Index: "over_it", Levels: []int32{5, 94, 2, 0, 0, 0, 0, 0}},
			{Index: "many_large", Levels: []int32{0, 0, 0, 8, 7, 0, 0, 0}},
		}, nil),
		answers(nil, errors.New("the database is away")),
		answers([]store.SearchIndexLevels{usual}, nil))
	for round := range 3 {
		next := start.Add(time.Duration(round+1) * 5 * time.Minute)
		if armed := fake.AwaitArmedAt(t, "the round after this one", next); len(armed) != 1 {
			t.Errorf("after round %d the report waits for %v, want for %s alone", round+1, armed, next)
		}
		if round < 2 {
			fake.Set(next)
		}
	}
	stop()

	const usualLine = `{"time":"2027-01-01T00:00:00Z","severity":"INFO","message":"dispatch: segments of a search index","index":"usual","small":12,"over_small":false,"large":4,"levels":[3,7,2,4,0,0,0,0]}
`
	want := []string{
		usualLine + `{"time":"2027-01-01T00:00:00Z","severity":"INFO","message":"dispatch: segments of a search index","index":"at_the_limit","small":100,"over_small":false,"large":5,"levels":[40,51,9,4,1,0,0,0]}
{"time":"2027-01-01T00:00:00Z","severity":"WARNING","message":"dispatch: segments of a search index","index":"over_it","small":101,"over_small":true,"large":0,"levels":[5,94,2,0,0,0,0,0]}
{"time":"2027-01-01T00:00:00Z","severity":"INFO","message":"dispatch: segments of a search index","index":"many_large","small":0,"over_small":false,"large":15,"levels":[0,0,0,8,7,0,0,0]}
{"time":"2027-01-01T00:00:00Z","severity":"INFO","message":"dispatch: segments of the search indexes reported","indexes":4}
`,
		`{"time":"2027-01-01T00:00:00Z","severity":"ERROR","message":"dispatch: segments of the search indexes not reported","error":"the database is away"}
`,
		usualLine + `{"time":"2027-01-01T00:00:00Z","severity":"INFO","message":"dispatch: segments of the search indexes reported","indexes":1}
`,
	}
	if got := log.written(); !slices.Equal(got, want) {
		t.Errorf("the rounds wrote\n%s\nwant\n%s", strings.Join(got, "---\n"), strings.Join(want, "---\n"))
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
	log, stop := startSearchIndexReport(t, fake, func(ctx context.Context) ([]store.SearchIndexLevels, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}, answers(nil, nil))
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
		`{"time":"2027-01-01T00:00:00Z","severity":"INFO","message":"dispatch: segments of the search indexes reported","indexes":0}
`,
	}
	if got := log.written(); !slices.Equal(got, want) {
		t.Errorf("the rounds wrote\n%s\nwant\n%s", strings.Join(got, "---\n"), strings.Join(want, "---\n"))
	}
}

// The report of a real database names each of its bm25 indexes. One that ranks without them has
// none of the functions that count segments, and there a round is whole too, with no index.
//
// Negative control: a report that does not read the ranking says there that it could not report.
func TestTheSearchIndexReportIsWholeWithAndWithoutBM25Indexes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, setup, last string
		indexes           int
	}{
		{name: "with", setup: `select 1`, last: "\"indexes\":9}\n", indexes: 9},
		{name: "without", setup: `drop extension pg_textsearch cascade`, last: "\"indexes\":0}\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			if _, err := database.Pool.Exec(testwait.Context(t), row.setup); err != nil {
				t.Fatal(err)
			}
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			log, done := &writesLog{}, make(chan struct{})
			go func() {
				defer close(done)
				search.RunSearchIndexReport(ctx, &store.Store{Pool: database.Pool}, log)
			}()
			testwait.Eventually(t, "the first round", func() bool { return len(log.written()) == 1 })
			stop()
			testwait.Receive(t, "the report to end with its context", done)
			round := log.written()[0]
			if lines := strings.Count(round, `"message":"dispatch: segments of a search index","index":"search_items_`); lines != row.indexes || !strings.HasSuffix(round, row.last) {
				t.Errorf("the round names %d indexes, want %d, and %q at its end:\n%s", lines, row.indexes, row.last, round)
			}
		})
	}
}
