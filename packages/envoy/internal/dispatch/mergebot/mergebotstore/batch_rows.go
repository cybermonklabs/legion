package mergebotstore

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Each is SQL of a jsonb array of every pull request number that a row holds.
const (
	groupPullRequests = `jsonb_path_query_array(members, '$[*].number') || jsonb_path_query_array(members, '$[*].lower')
		|| jsonb_path_query_array(left_out, '$[*].number') || jsonb_path_query_array(left_out, '$[*].behind')
		|| jsonb_path_query_array(verdicts, '$[*].number')`
	queueReadPullRequests = `jsonb_path_query_array(groups, '$[*].entries[*].number')
		|| jsonb_path_query_array(coalesce(entries, '[]'::jsonb), '$[*].number')`
)

// admitted stands in a statement on merge_bot_groups or merge_bot_queue_reads where the condition of its reader goes.
// Each level of the statement that reads a row needs it, or the answer would come from a row that the reader may not see.
const admitted = "<admitted>"

// readBatches runs statement on rows whose pull requests numbers lists. Requests have no right on the two tables, so a
// Reader reads them as their owner and leaves out each row that lists a pull request its caller may not read. The answer
// is then the one that a record without those rows gives.
func (s *Store) readBatches(ctx context.Context, repo, statement, numbers string, args []any, read func(pgx.Rows) error) error {
	run := func(q store.Queryer, condition string) error {
		rows, err := q.Query(ctx, strings.ReplaceAll(statement, admitted, condition), args...)
		if err != nil {
			return err
		}
		return read(rows)
	}
	if s.sight == nil {
		return run(s.q, "")
	}
	sight, err := s.sight(ctx, repo)
	if err != nil {
		return err
	}
	if sight.Server {
		return run(s.q, "")
	}
	condition := ""
	if !sight.Everything {
		admits, values := sight.Admits(numbers, len(args)+1)
		condition, args = " and "+admits, slices.Concat(args, values)
	}
	return store.AsOwnerIn(ctx, s.q, store.OwnerReadsMergeBatches, func(q store.Queryer) error { return run(q, condition) })
}

func (s *Store) readQueueReadTime(ctx context.Context, repo, statement string, args ...any) (at time.Time, found bool, err error) {
	err = s.readBatches(ctx, repo, statement, queueReadPullRequests, args, func(rows pgx.Rows) error {
		times, err := pgx.CollectRows(rows, pgx.RowTo[time.Time])
		if found = len(times) != 0; found {
			at = times[0]
		}
		return err
	})
	return at, found, err
}

// LastQueueRead scans the entries of the newest read of repo's merge queue that holds any into entries, and answers when
// that read began.
func (s *Store) LastQueueRead(ctx context.Context, repo string, entries any) (at time.Time, found bool, err error) {
	err = s.readBatches(ctx, repo, `select read_at, entries from merge_bot_queue_reads where repo = $1`+admitted+` and entries is not null order by read_at desc limit 1`,
		queueReadPullRequests, []any{repo}, func(rows pgx.Rows) error {
			_, err := pgx.ForEachRow(rows, []any{&at, entries}, func() error {
				found = true
				return nil
			})
			return err
		})
	return at, found, err
}
