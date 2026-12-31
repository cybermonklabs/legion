package delivery

import (
	"context"
	"flag"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var pullRequestHeadsIndexOff = flag.Bool("pull-request-heads-index-off", false,
	"drop the unique index of pull_request_heads on (lower(repo), number) first, so the one-row tests must fail")

func oneRowPool(t *testing.T) (*store.Pool, context.Context) {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	if *pullRequestHeadsIndexOff {
		if _, err := pool.Exec(ctx, `drop index if exists pull_request_heads_one_row`); err != nil {
			t.Fatalf("drop the unique index: %v", err)
		}
	}
	return pool, ctx
}

func wantOneHeadRow(t *testing.T, ctx context.Context, pool *store.Pool, number int, spelling, head string) {
	t.Helper()
	rows, err := pool.Query(ctx, `select repo || ' at ' || head_sha from pull_request_heads
		where lower(repo) = lower($1) and number = $2 order by repo collate "C"`, spelling, number)
	if err != nil {
		t.Fatalf("read the rows of %s#%d: %v", spelling, number, err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the rows of %s#%d: %v", spelling, number, err)
	}
	if want := []string{spelling + " at " + head}; !slices.Equal(got, want) {
		t.Errorf("pull request %s#%d has %d rows, %q; want the one row %q", spelling, number, len(got), got, want)
	}
}

// Whatever the spelling of its repository, a pull request has one row of pull_request_heads, and the
// row keeps the spelling it was first written under. Each statement that inserts into the table lands
// on that row by itself, with no read of the stored spelling before it. The statement of the release
// before, whose conflict target is the exact spelling, is refused and leaves the row as it was.
func TestASecondSpellingWritesTheOneRowOfItsPullRequest(t *testing.T) {
	t.Parallel()
	const first, second, number = "Acme/Widgets", "acme/widgets", 611
	at, later := formerHeadsAt(0), formerHeadsAt(10)
	for _, writer := range []struct {
		name  string
		write func(ctx context.Context, pool *store.Pool) error
		head  string
	}{
		{"a webhook's write", func(ctx context.Context, pool *store.Pool) error {
			head := foldHead(second, number, formerH2)
			head.EventAt, head.FromEvent, head.Before = &later, true, formerH1
			return UpsertPullRequestHead(ctx, pool, nil, head)
		}, formerH2},
		{"a read-through's write", func(ctx context.Context, pool *store.Pool) error {
			head := foldHead(second, number, formerH2)
			head.EventAt, head.CheckedAt = &later, &later
			return UpsertPullRequestHead(ctx, pool, nil, head)
		}, formerH2},
		{"the upsert alone", func(ctx context.Context, pool *store.Pool) error {
			head := foldHead(second, number, formerH2)
			head.EventAt = &later
			_, _, _, err := upsertHeadRow(ctx, pool, head)
			return err
		}, formerH2},
		{"the insert before an attribution alone", func(ctx context.Context, pool *store.Pool) error {
			_, err := pool.Exec(ctx, insertHeadForAttribution, second, number, formerH2, "legion/work", "main", "open",
				later, AttributionRuleVersion, nil, "none", AttributionRuleVersion, true)
			return err
		}, formerH1},
		{"the previous release's upsert alone", func(ctx context.Context, pool *store.Pool) error {
			_, err := pool.Exec(ctx, previousReleaseHeadWrite, second, number, formerH2, later)
			if !store.ReadSQLState(err).Is(pgerrcode.UniqueViolation) {
				return fmt.Errorf("the index lets the statement of the release before write: %w", err)
			}
			return nil
		}, formerH1},
	} {
		t.Run(writer.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := oneRowPool(t)
			if _, err := pool.Exec(ctx, previousReleaseHeadWrite, first, number, formerH1, at); err != nil {
				t.Fatalf("write %s#%d first, as the previous release does: %v", first, number, err)
			}
			if err := writer.write(ctx, pool); err != nil {
				t.Errorf("write %s#%d in the second spelling: %v", second, number, err)
			}
			wantOneHeadRow(t, ctx, pool, number, first, writer.head)
		})
	}
}

func previousReleaseWriteOf(ctx context.Context, pool *store.Pool, repo string, number int, at time.Time) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := lockHeadLinkReadOf(ctx, tx, repo, number); err != nil {
			return err
		}
		stored, err := readStoredCredit(ctx, tx, repo, number, 0)
		if err != nil {
			return err
		}
		if stored.repo == "" {
			stored.repo = repo
		}
		_, err = tx.Exec(ctx, previousReleaseHeadWrite, stored.repo, number, formerH1, at)
		return err
	})
}

// The first writes of one pull request can come at once, in two spellings of its repository, and from
// this release and the one before it while a deploy rolls. None of them fails, and one row stands.
func TestFirstWritesAtOnceInTwoSpellingsLeaveOneRow(t *testing.T) {
	t.Parallel()
	pool, ctx := oneRowPool(t)
	at := formerHeadsAt(0)
	const pullRequests = 20
	start := make(chan struct{})
	var writes errgroup.Group
	for number := 1; number <= pullRequests; number++ {
		for _, repo := range []string{"Acme/Widgets", "acme/widgets"} {
			writes.Go(func() error {
				<-start
				head := foldHead(repo, number, formerH1)
				head.EventAt = &at
				if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
					return fmt.Errorf("write %s#%d: %w", repo, number, err)
				}
				return nil
			})
			writes.Go(func() error {
				<-start
				if err := previousReleaseWriteOf(ctx, pool, repo, number, at); err != nil {
					return fmt.Errorf("write %s#%d as the previous release does: %w", repo, number, err)
				}
				return nil
			})
		}
	}
	close(start)
	if err := writes.Wait(); err != nil {
		t.Error(err)
	}
	var rows, held int
	if err := pool.QueryRow(ctx, `select count(*), count(distinct number) from pull_request_heads`).Scan(&rows, &held); err != nil {
		t.Fatal(err)
	}
	if rows != pullRequests || held != pullRequests {
		t.Errorf("the table holds %d rows for %d pull requests, want one for each of the %d", rows, held, pullRequests)
	}
}
