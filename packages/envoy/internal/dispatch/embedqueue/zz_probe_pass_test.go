package embedqueue

import (
	"context"
	"fmt"
	"math"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type probeTexts struct {
	bedrockShaped
	call func(ctx context.Context, texts []string) ([][]float32, error)
}

func (m *probeTexts) Embed(ctx context.Context, texts []string, _ embed.InputType) ([][]float32, error) {
	return m.call(ctx, texts)
}

func TestProbeTheHoldEndsSoonAfterTheLastPassedCheckThoughALaterOneHangs(t *testing.T) {
	t.Parallel()
	db := probeIssue(t)
	inFlight := make(chan struct{}, 9)
	a := &probeTexts{call: func(ctx context.Context, _ []string) ([][]float32, error) {
		inFlight <- struct{}{}
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	outage := &probeOutage{Leases: storetest.RawLeases(t, db.Pool)}
	probeRun(t, Deps{Store: db, Embedder: a, Leases: outage})
	testwait.Receive(t, "the first holder's call", inFlight)
	first := probeHolder(t, db)
	b := &probeModel{call: func(int, string) ([][]float32, error) { return probeVector(2), nil }}
	probeRun(t, Deps{Store: db, Embedder: b, Leases: storetest.RawLeases(t, db.Pool)})
	outage.reads.Store(true)
	began := time.Now()
	time.Sleep(8 * time.Second)
	failed := outage.failed.Load()
	outage.hangs.Store(true)
	probeUntil(t, "the second process to hold the queue", 50*time.Second, func() bool {
		now := probeHolder(t, db)
		return now != first && now != uuid.Nil
	})
	took := time.Since(began)
	probeUntil(t, "the second process to store the text", 20*time.Second, func() bool { return pendingCount(t, db) == 0 })
	n, by := probeStores(t, db)
	t.Logf("PROBE the queue changed hands %s after the first failed check (%d failed, then one hung), stores=%d by=%v", took.Round(100*time.Millisecond), failed, n, by)
	if took < 13*time.Second || took > 19*time.Second || n != 1 || by != 2 {
		t.Error("want the second process to hold the queue about 15 s after the last check that passed, and to store the text once")
	}
}

func TestProbeARefusedTextIsCountedThoughAnotherTextCannotBeWritten(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"the model refuses it", "its vector is unusable"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			db := storetest.Open(t)
			activateTestQueue(t, db)
			queueTestWindow(t, db, "bad#1", "BAD text")
			queueTestWindow(t, db, "good#1", "Good text")
			mustExec(t, db.Pool, `alter table embeddings add constraint probe_no_vector check (embedding is null)`)
			var asked, askedAlone atomic.Int32
			model := &probeTexts{call: func(_ context.Context, texts []string) ([][]float32, error) {
				vectors := fakeVectors(len(texts))
				for i, text := range texts {
					if !strings.Contains(text, "BAD") {
						continue
					}
					asked.Add(1)
					if len(texts) == 1 {
						askedAlone.Add(1)
					}
					if kind == "the model refuses it" {
						return nil, errProbe
					}
					vectors[i][0] = float32(math.NaN())
				}
				return vectors, nil
			}}
			probeRun(t, Deps{Store: db, Embedder: model, Leases: storetest.RawLeases(t, db.Pool)})
			time.Sleep(20 * time.Second)
			var bad, good string
			var confirmed int
			if err := db.Pool.QueryRow(t.Context(), `select b.attempt_count || '/' || b.confirmed_failures, b.confirmed_failures, g.attempt_count || '/' || g.confirmed_failures
				from embedding_queue b, embedding_queue g where b.id = 'bad#1' and g.id = 'good#1'`).Scan(&bad, &confirmed, &good); err != nil {
				t.Fatal(err)
			}
			times, alone := asked.Load(), askedAlone.Load()
			mustExec(t, db.Pool, `alter table embeddings drop constraint probe_no_vector`)
			took := probeUntil(t, "the good text to be stored once it can be written", 60*time.Second, func() bool {
				var n int
				if err := db.Pool.QueryRow(t.Context(), `select count(*) from embedding_queue where id = 'good#1'`).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n == 0
			})
			t.Log("PROBE", fmt.Sprintf("%s: after 20 s asked %d times, %d alone, attempts/confirmed %s, the good text %s; stored %s after its table took it", kind, times, alone, bad, good, took.Round(100*time.Millisecond)))
			if confirmed < 1 || int(times) > 2*confirmed+1 || good != "0/0" {
				t.Error("want each refusal counted, so that the text is not asked again without end, and the good text not charged")
			}
		})
	}
}
