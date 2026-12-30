package delivery

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMeasureReceiptCoverageAtSteadyRates(t *testing.T) {
	const window = 7 * time.Second
	for _, rate := range []float64{1, 5, 15, 30, 60} {
		t.Run(fmt.Sprintf("%v_receipts_a_second", rate), func(t *testing.T) {
			r := newCIRig(t, cievents.Default(), ciRigOptions{noDurable: true})
			r.tuning.fetchWait = ciFetchWait
			makeDedicatedTestStream(t, r.js, cievidence.ReceiptsStream, cievidence.ReceiptsSubjects)
			makeDedicatedTestConsumer(t, r.js, cievidence.ReceiptsStream, cievidence.ReceiptsDurable, cievidence.ReceiptsSubjects)
			const repo = "octo-org/other-repo"
			head := strings.Repeat("b", 40)
			cieventstest.New(t, r.pool).Head(cieventstest.Run{
				Repo: repo, SHA: head, Name: "unit", ID: 4001, SuiteID: 4101, Conclusion: "success",
			})
			client := r.connectIntake()
			t.Cleanup(client.Close)
			reader := cievents.NewServingReader(r.pool, client)
			ctx := testwait.Context(t)

			var batches, handled atomic.Int64
			fetched := func(n int) {
				if n > 0 {
					batches.Add(1)
					handled.Add(int64(n))
				}
			}
			r.tuning.fetched.Store(&fetched)
			r.startLane(cievidence.ReceiptsDurable)
			whole := func() bool {
				h, err := reader.Read(ctx, repo, head)
				if err != nil {
					t.Fatalf("read the unrelated head: %v", err)
				}
				return h.Known && h.Whole()
			}
			testwait.Until(t, "the unrelated head to read whole before any receipt", func() (string, bool) { return "", whole() })

			end := time.Now().Add(window)
			published := make(chan int, 1)
			go func() {
				n := 0
				defer func() { published <- n }()
				arrivals := rand.New(rand.NewPCG(9512, uint64(rate)))
				at := time.Now()
				for {
					at = at.Add(time.Duration(arrivals.ExpFloat64() / rate * float64(time.Second)))
					if at.After(end) {
						return
					}
					time.Sleep(time.Until(at))
					n++
					if _, err := r.js.PublishMsg(ciMessage(t, laneReceipt(fmt.Sprintf("rate-%d", n), 5000+n, n))); err != nil {
						t.Errorf("publish receipt %d: %v", n, err)
						return
					}
				}
			}()

			var reads, covered int
			var longest time.Duration
			var waits []time.Duration
			uncoveredSince := time.Time{}
			ticks := time.NewTicker(20 * time.Millisecond)
			defer ticks.Stop()
			for i := 0; time.Now().Before(end); i++ {
				<-ticks.C
				if i%10 == 9 {
					began := time.Now()
					state, err := client.CIStreamInfo(ctx, cievidence.ReceiptsStream)
					if err != nil {
						t.Fatal(err)
					}
					for {
						consumer, err := client.CIConsumerInfoOn(ctx, cievidence.ReceiptsStream, cievidence.ReceiptsDurable)
						if err != nil {
							t.Fatal(err)
						}
						position, err := readCIPosition(ctx, r.pool, cievidence.ReceiptsDurable, false)
						if err != nil {
							t.Fatal(err)
						}
						if consumer.AckFloorStreamSeq >= state.LastSeq && position.lastAppliedSeq >= state.LastSeq {
							break
						}
						time.Sleep(2 * time.Millisecond)
					}
					waits = append(waits, time.Since(began))
					continue
				}
				reads++
				if whole() {
					covered++
					uncoveredSince = time.Time{}
				} else if uncoveredSince.IsZero() {
					uncoveredSince = time.Now()
				} else {
					longest = max(longest, time.Since(uncoveredSince))
				}
			}
			sent := testwait.Receive(t, "the publisher to stop", published)
			testwait.Until(t, "the unrelated head to read whole once arrivals stop", func() (string, bool) { return "", whole() })
			slices.Sort(waits)
			at := func(q float64) time.Duration { return waits[int(q*float64(len(waits)-1))].Round(time.Millisecond) }
			t.Logf("MEASURED rate=%v/s published=%d batches=%d handled=%d reads=%d whole=%d (%.0f%%) longest_unread=%s; wait for one sampled tail: n=%d p50=%s p90=%s max=%s",
				rate, sent, batches.Load(), handled.Load(), reads, covered, 100*float64(covered)/float64(reads), longest.Round(time.Millisecond),
				len(waits), at(0.5), at(0.9), at(1))
		})
	}
}
