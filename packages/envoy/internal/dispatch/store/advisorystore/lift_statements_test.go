package advisorystore

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type sentTexts struct {
	pgx.Tx
	sent []string
}

func (s *sentTexts) SendBatch(_ context.Context, batch *pgx.Batch) pgx.BatchResults {
	for _, queued := range batch.QueuedQueries {
		s.sent = append(s.sent, queued.SQL)
	}
	return closedResults{}
}

type closedResults struct{ pgx.BatchResults }

func (closedResults) Close() error { return nil }

func TestATakeThatWaitsSendsOneStatementBesideItsLock(t *testing.T) {
	t.Parallel()
	sql := func(lock Take) string {
		text, _ := lock.SQL()
		return text
	}
	rank, terms, link := LockIssueRank("ONE"), LockSpecTerms("ONE-1"), LockProjectArtifacts("ONE")
	owners := OwnerLocks(Exclusive, []string{"issue:ONE-1"})
	for _, row := range []struct {
		name  string
		takes []Take
		want  []string
	}{
		{"one lock", []Take{rank}, []string{clockSQL, liftWithClock, sql(rank)}},
		{"a run of three", []Take{rank, terms, link}, []string{clockSQL, liftWithClock, sql(rank), liftWithClock, sql(terms), liftWithClock, sql(link)}},
		{"a statement that can answer no row", []Take{owners}, []string{clockSQL, liftWithClock, sql(owners), RestoreStatementTimeout}},
	} {
		var locks Batch
		batch, sender := &pgx.Batch{}, &sentTexts{}
		for _, lock := range row.takes {
			locks.Queue(batch, lock)
		}
		if err := locks.Send(t.Context(), sender, batch).Close(); err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		if !slices.Equal(sender.sent, row.want) {
			t.Errorf("%s sent %d statements %q, want %d %q", row.name, len(sender.sent), sender.sent, len(row.want), row.want)
		}
	}
}

//nolint:paralleltest // every statement of each row runs under a 200 ms default that the load of parallel tests could push a statement past.
func TestTheStatementAfterATakeRunsUnderTheDefaultHoweverManyRowsTheTakeAnswers(t *testing.T) {
	slow := slowPool(t, testPool(t, true))
	for _, row := range []struct {
		name string
		lock Take
	}{
		{"one row", LockIssueRank("AFTER")},
		{"no owner", LockSessionOwners(nil)},
		{"no key", OwnerLocks(Exclusive, []string{})},
		{"two keys", OwnerLocks(Exclusive, []string{"issue:AFTER-1", "issue:AFTER-2"})},
		{"no pull request", LockPullRequestLinkReads("acme/after", []int64{})},
	} {
		t.Run(row.name, func(t *testing.T) {
			tx, err := slow.Begin(t.Context())
			must(t, err)
			t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
			must(t, takeOf(row.lock)(t.Context(), tx))
			_, err = tx.Exec(t.Context(), `select pg_sleep(2)`)
			var ended *pgconn.PgError
			if !errors.As(err, &ended) || ended.Code != pgerrcode.QueryCanceled {
				t.Errorf("a statement of 2 s after the take answered %v, want %s: the default of 200 ms is in force again", err, pgerrcode.QueryCanceled)
			}
		})
	}
}
