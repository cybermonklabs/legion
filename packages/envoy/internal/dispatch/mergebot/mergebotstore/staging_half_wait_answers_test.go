package mergebotstore_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// If this test fails because it is brittle, delete it.
func TestAHalfIsNotRetiredOnceAHeadOfItMovedDuringTheWait(t *testing.T) {
	t.Parallel()
	ctx, database := t.Context(), storetest.Open(t)
	s, g := mergebotstore.New(database.Pool), group(t, database.Pool, "acme/widgets", day)
	record(t, s, g)
	parent := mergebot.Staging{Repo: g.Repo, ID: newID(t), Group: g.ID, BaseSHA: g.BaseSHA, Members: g.Members}
	if ok, err := s.StartStaging(ctx, parent, nil); err != nil || !ok {
		t.Fatal(ok, err)
	}
	half := []int{g.Members[0].Number, g.Members[1].Number}
	if ok, err := s.EndStaging(ctx, g.Repo, parent.ID, 0, 0, mergebot.StagingSplits, nil, [][]int{half, {g.Members[2].Number}}, mergebot.ModeLand); err != nil || !ok {
		t.Fatal(ok, err)
	}
	move := func(pool *store.Pool, number int, head string) error {
		read := time.Now()
		return delivery.UpsertPullRequestHead(ctx, pool, nil, delivery.PullRequestHead{
			Repo: g.Repo, Number: number, HeadSHA: head, HeadRef: "work", BaseRef: "main", State: "open", CheckedAt: &read,
		})
	}
	facts := make([]mergebot.StagingPullFact, len(half))
	for index, number := range half {
		if err := move(database.Pool, number, fmt.Sprintf("moved-%d", number)); err != nil {
			t.Fatal(err)
		}
		fact, err := s.RecordedStagingPull(ctx, g.Repo, number)
		if err != nil {
			t.Fatal(err)
		}
		facts[index] = fact
	}
	var first, last int
	if err := database.Pool.QueryRow(ctx, `select min(number) filter (where place = 1), min(number) filter (where place = 2)
		from (select number, row_number() over (order by `+store.PullRequestHeadLockKey+`) as place from unnest($2::bigint[]) as pr(number)) pulls`,
		g.Repo, half).Scan(&first, &last); err != nil {
		t.Fatal(err)
	}
	type answer struct {
		retired bool
		err     error
	}
	got := storetest.AnswerAfterWait(t, database, func(ctx context.Context, tx pgx.Tx) error {
		return store.LockAdvisory(ctx, tx, advisorystore.LockPullRequestLinkRead(g.Repo, last))
	}, func() answer {
		retired, err := s.RetireStagingHalf(ctx, g.Repo, parent.ID, half, facts)
		return answer{retired, err}
	}, func(other *store.Store) error { return move(other.Pool, first, "moved-again") })
	var consumed []int
	if err := database.Pool.QueryRow(ctx, `select consumed_halves from merge_bot_stagings where id = $1`, parent.ID).Scan(&consumed); err != nil {
		t.Fatal(err)
	}
	if got.err != nil || got.retired || len(consumed) != 0 {
		t.Errorf("the half is retired=%t (%v) and the staging has the consumed halves %v; want false and none, since #%d moved", got.retired, got.err, consumed, first)
	}
}
