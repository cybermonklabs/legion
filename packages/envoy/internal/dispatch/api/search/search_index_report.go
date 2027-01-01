package search

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/platform/serverlog"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	searchIndexReportInterval = 5 * time.Minute
	searchIndexReportTimeout  = 30 * time.Second
	searchIndexSmallMost      = 100
	searchIndexLargeLevel     = 3
	searchItemsUnwrittenMost  = 2000
)

const (
	searchIndexReportLine       = "dispatch: segments of a search index"
	searchItemsUnwrittenLine    = "dispatch: saved rows that the search indexes have not written out"
	searchItemsQueueLine        = "dispatch: the queue of changed search items"
	searchIndexReportedLine     = "dispatch: segments of the search indexes reported"
	searchIndexReportFailedLine = "dispatch: segments of the search indexes not reported"
)

// searchIndexRound is what one round of the report read. Unwritten is nil on a database that has no
// bm25 index or no table of the rows that the indexes have not written out.
type searchIndexRound struct {
	Indexes   []store.SearchIndexLevels
	Unwritten *int
	Queue     store.SearchItemsQueueHead
}

type searchIndexRoundRead func(ctx context.Context) (searchIndexRound, error)

// RunSearchIndexReport writes to log what makes searches slow or late without an error, at the start
// and then every five minutes until ctx ends:
//   - a line for each bm25 index of search_items with the number of its segments, a warning above
//     searchIndexSmallMost small ones;
//   - a line with the number of saved rows that the indexes have not written out, a warning above
//     searchItemsUnwrittenMost where oneList says that searches read them;
//   - a line with the search items queue, a warning where its first row that names no text file is that
//     of the last round that could read it. The worker takes that row next, so none was taken since.
//     An item that a limit of the server ends again and again is no such row: each try moves it to the
//     queue's end, and the tries are a minute apart at most (RunSearchItemsWorker). Any other error
//     leaves the rows of the batch first, and the queue stands;
//   - a last line that says that the round is whole, and how many indexes it has.
//
// A database that ranks without these indexes (store.RankerBuiltin) has the last two lines alone. A
// round that gets no answer in 30 seconds, or an error, says that alone.
//
// Each process whose roles include worker reports for itself, with no lease. The report is a job
// beside the joins (RunSearchIndexCompaction), so it goes on where nobody makes any: while one step
// keeps that job busy for minutes, or while a session keeps the lease of the steps.
//
// log takes the lines of a round in one Write, so a log that can lose a write loses all of them or
// none, and the last line never vouches for a line that is gone. They have the form of the server's
// other lines (serverlog). The lines are written for an operator's alert rules, so a change of their
// words, levels or fields needs the rules changed first: dispatch/keywordindexreport.go in
// theorem-labs/agent-infra, whose test holds two rounds of this report's test word for word.
func RunSearchIndexReport(ctx context.Context, database *store.Store, oneList bool, log io.Writer) {
	runSearchIndexReportOn(ctx, clock.Real(), func(ctx context.Context) (searchIndexRound, error) {
		return readSearchIndexRound(ctx, database)
	}, oneList, log)
}

func readSearchIndexRound(ctx context.Context, database *store.Store) (round searchIndexRound, err error) {
	if round.Queue, err = database.SearchItemsQueueHead(ctx); err != nil {
		return round, err
	}
	ranking, err := database.SearchRanking(ctx, database.Pool)
	if err != nil || ranking.Ranker() == store.RankerBuiltin {
		return round, err
	}
	names, err := database.SearchIndexNames(ctx)
	if err != nil {
		return round, err
	}
	for _, name := range names {
		index, err := database.SearchIndexLevels(ctx, name)
		if err != nil {
			return round, err
		}
		round.Indexes = append(round.Indexes, index)
	}
	unwritten, err := database.SearchItemsUnwrittenRows(ctx)
	if errors.Is(err, store.ErrNoSearchItemsUnwritten) {
		return round, nil
	}
	round.Unwritten = &unwritten
	return round, err
}

func runSearchIndexReportOn(ctx context.Context, c clock.Clock, read searchIndexRoundRead, oneList bool, log io.Writer) {
	for first := int64(0); ; {
		bounded, cancel := c.WithTimeout(ctx, searchIndexReportTimeout)
		round, err := read(bounded)
		cancel()
		if ctx.Err() != nil {
			return
		}
		writeSearchIndexRound(ctx, round, err, first, oneList, log)
		if err == nil {
			first = round.Queue.First
		}
		if c.Sleep(ctx, searchIndexReportInterval) != nil {
			return
		}
	}
}

func writeSearchIndexRound(ctx context.Context, round searchIndexRound, err error, lastFirst int64, oneList bool, log io.Writer) {
	var lines bytes.Buffer
	logger := slog.New(serverlog.NewHandler(&lines))
	warnIf := func(bad bool, line string, fields ...any) {
		level := slog.LevelInfo
		if bad {
			level = slog.LevelWarn
		}
		logger.Log(ctx, level, line, fields...)
	}
	if err != nil {
		logger.Error(searchIndexReportFailedLine, "error", err)
	} else {
		for _, index := range round.Indexes {
			small, large := searchIndexSegments(index)
			over := small > searchIndexSmallMost
			warnIf(over, searchIndexReportLine, "index", index.Index, "small", small, "over_small", over, "large", large, "levels", index.Levels)
		}
		if round.Unwritten != nil {
			over := *round.Unwritten > searchItemsUnwrittenMost
			warnIf(over && oneList, searchItemsUnwrittenLine, "rows", *round.Unwritten, "over_most", over, "one_list", oneList)
		}
		stands := round.Queue.First > 0 && round.Queue.First == lastFirst
		warnIf(stands, searchItemsQueueLine, "rows", round.Queue.Rows, "first", round.Queue.First, "stands", stands)
		logger.Info(searchIndexReportedLine, "indexes", len(round.Indexes))
	}
	_, _ = log.Write(lines.Bytes())
}

func searchIndexSegments(index store.SearchIndexLevels) (small, large int32) {
	for level, segments := range index.Levels {
		if level < searchIndexLargeLevel {
			small += segments
		} else {
			large += segments
		}
	}
	return small, large
}
