package mergebotstore_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestRecordGroupSerializesInterleavedJudgements(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	initial := group(t, pool, "acme/widgets", day)
	initial.Judgement = 1
	record(t, s, initial)
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	var held int64
	if err := tx.QueryRow(t.Context(), `select judgement from merge_bot_judgements where repo = $1 for update`, initial.Repo).Scan(&held); err != nil {
		t.Fatal(err)
	}
	type result struct {
		inserted bool
		err      error
	}
	recordBehindTheMarker := func(g mergebot.Group) (tryAgain func(), recorded <-chan result) {
		t.Helper()
		refused, again := make(chan struct{}), make(chan struct{})
		gate, tries := storetest.NewStatementGate(), 0
		gate.Arm(func(data pgx.TraceQueryStartData) bool {
			if strings.Contains(data.SQL, "from merge_bot_judgements where repo = $1 for update") {
				tries++
			}
			return tries == 2
		}, func(context.Context, *pgx.Conn) {
			close(refused)
			<-again
		})
		writer := mergebotstore.New(storetest.Traced(t, pool, gate, nil))
		tryAgain = sync.OnceFunc(func() { close(again) })
		t.Cleanup(tryAgain)
		results := make(chan result, 1)
		go func() {
			inserted, err := writer.RecordGroup(t.Context(), g)
			results <- result{inserted, err}
		}()
		testwait.Receive(t, "a judgement writer to find the marker locked and to try again", refused)
		return tryAgain, results
	}
	newest := initial
	newest.ID = newID(t)
	newest.Judgement = 3
	newest.PassAt = day.Add(-time.Hour)
	newest.BaseSHA = "newest"
	stale := initial
	stale.ID = newID(t)
	stale.Judgement = 2
	stale.PassAt = day.Add(time.Hour)
	stale.BaseSHA = "stale"
	newestTriesAgain, newestRecorded := recordBehindTheMarker(newest)
	staleTriesAgain, staleRecorded := recordBehindTheMarker(stale)
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	newestTriesAgain()
	if r := testwait.Receive(t, "the newest judgement's writer", newestRecorded); r.err != nil || !r.inserted {
		t.Fatalf("judgement 3 inserted=%t error=%v, want it inserted", r.inserted, r.err)
	}
	staleTriesAgain()
	if r := testwait.Receive(t, "the stale judgement's writer", staleRecorded); r.err != nil || r.inserted {
		t.Fatalf("judgement 2 inserted=%t error=%v, want it left out behind judgement 3", r.inserted, r.err)
	}
	if latest, err := s.LatestJudgement(t.Context(), initial.Repo); err != nil || latest != 3 {
		t.Fatalf("interleaved writes regressed marker: %d, %v", latest, err)
	}
	last, found, err := s.LastGroup(t.Context(), initial.Repo)
	if err != nil || !found || last.Judgement != 3 || last.BaseSHA != "newest" {
		t.Fatalf("interleaved writes regressed group: %+v, %t, %v", last, found, err)
	}
}
