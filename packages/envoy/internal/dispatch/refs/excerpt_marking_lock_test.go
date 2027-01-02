//go:build testhooks

package refs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// staleDocuments are n documents, each with an owner of its own and one mention that is behind.
func staleDocuments(t *testing.T, database *store.Store, n int) (ids, mentions []string) {
	t.Helper()
	createMarkingProject(t, database)
	for index := range n {
		document := markedDocument{id: markedID(index + 1), state: excerptState{latest: 2, rows: []excerptRow{cutRow(1, "CORE-1")}}}
		writeMarkedDocuments(t, database, document)
		ids = append(ids, document.id)
		mentions = append(mentions, document.id+" -> issue/CORE-1")
	}
	return ids, mentions
}

func TestTheRepairOfStaleExcerptsEndsAtItsLimitAndIsTriedAgain(t *testing.T) {
	t.Parallel()
	const hold = 400 * time.Millisecond
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	limits := database.Pool.TurnLimits()
	limits.Hold = hold
	database.Pool.SetTurnLimitsForTest(limits)
	counts := metrics.New()
	database.Pool.RegisterTurnMetrics(counts)
	requireEnds := func(want int) {
		t.Helper()
		const metric = "envoy_dispatch_background_holds_ended_total"
		line := fmt.Sprintf("%s{step=\"stale-excerpts\"} %d\n", metric, want)
		if served := string(counts.Text(metric)); !strings.Contains(served, line) {
			t.Fatalf("the metrics lack %q:\n%s", line, served)
		}
	}
	documents, mentions := staleDocuments(t, database, 4)

	slowFrom := 1
	var batches [][]string
	repair := func() (int64, error) {
		return MarkStaleExcerpts(withStaleExcerptsSeams(ctx, staleExcerptsSeams{
			batch: 4,
			locked: func(_ pgx.Tx, batch []string) {
				if len(batch) >= slowFrom {
					testwait.Span(t, hold+50*time.Millisecond, "a batch holds its locks past its limit")
				}
			},
			between: func(batch []string) { batches = append(batches, batch) },
		}), database.Pool)
	}
	var ended *store.HoldEndedError
	if owed, err := repair(); !errors.As(err, &ended) || owed != 0 {
		t.Fatalf("a repair that is too slow at each size owed %d mentions (%v), want it to end at the limit", owed, err)
	}
	if owed := owedMentions(t, database.Pool); len(owed) != 0 || len(batches) != 0 {
		t.Fatalf("a repair that ended at the limit stored the owed mentions %v in the batches %v, want none", owed, batches)
	}
	requireEnds(3)

	slowFrom = 3
	if owed, err := repair(); err != nil || owed != 4 {
		t.Fatalf("the next try owed %d mentions (%v), want the 4 that are behind", owed, err)
	}
	if want := [][]string{documents[:2], documents[2:]}; !slices.EqualFunc(batches, want, slices.Equal[[]string]) {
		t.Errorf("after the end of its batch of 4 the repair wrote the batches %v, want %v", batches, want)
	}
	if owed := owedMentions(t, database.Pool); !slices.Equal(owed, mentions) {
		t.Errorf("the next try owes %v, want %v", owed, mentions)
	}
	requireEnds(4)
}

func TestARepairThatGetsHalfOfItsOwnersRepairsThose(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	limits := database.Pool.TurnLimits()
	limits.GiveWay, limits.Round = 50*time.Millisecond, 200*time.Millisecond
	database.Pool.SetTurnLimitsForTest(limits)
	documents, mentions := staleDocuments(t, database, 4)

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder of the third document's owner lock: %v", err)
	}
	defer func() { _ = holder.Rollback(context.WithoutCancel(ctx)) }()
	if err := store.LockOwner(ctx, holder, store.ArtifactOwner(documents[2])); err != nil {
		t.Fatalf("hold the third document's owner lock: %v", err)
	}
	var batches [][]string
	owed, err := MarkStaleExcerpts(withStaleExcerptsSeams(ctx, staleExcerptsSeams{
		batch: 4,
		between: func(batch []string) {
			batches = append(batches, batch)
			if len(batches) > 1 {
				return
			}
			if owed := owedMentions(t, database.Pool); !slices.Equal(owed, mentions[:2]) {
				t.Errorf("beside the held document the repair owes %v, want the first half, %v", owed, mentions[:2])
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Errorf("give the third document's owner lock back: %v", err)
			}
		},
	}), database.Pool)
	if err != nil || owed != 4 {
		t.Fatalf("the repair owed %d mentions (%v), want all 4 once the document was given back", owed, err)
	}
	if got := owedMentions(t, database.Pool); !slices.Equal(got, mentions) {
		t.Errorf("the repair owes %v, want %v", got, mentions)
	}
}

func TestALongListOfStaleExcerptsIsMarkedInPartsThatStand(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	documents, _ := staleDocuments(t, database, 2)
	const long = staleExcerptsPart + 1
	if _, err := database.Pool.Exec(ctx, `
		insert into refs (from_kind, from_id, to_kind, to_id, excerpt_version)
		select 'artifact', $1, 'issue', 'CORE-' || n, 1 from generate_series(2, $2::integer) n
	`, documents[0], long); err != nil {
		t.Fatalf("give the first document %d mentions that are behind: %v", long, err)
	}
	var marked []int
	owed, err := MarkStaleExcerpts(withStaleExcerptsSeams(ctx, staleExcerptsSeams{
		batch:   staleExcerptsBatch,
		between: func([]string) { marked = append(marked, len(owedMentions(t, database.Pool))) },
	}), database.Pool)
	if err != nil || owed != long+1 {
		t.Fatalf("the repair owed %d mentions (%v), want the %d of the first document and the one of the second", owed, err, long)
	}
	if want := []int{staleExcerptsPart + 1, long + 1}; !slices.Equal(marked, want) {
		t.Errorf("after each batch %v mentions are owed, want %v: a part of the first document beside the second one, then the rest", marked, want)
	}
}
