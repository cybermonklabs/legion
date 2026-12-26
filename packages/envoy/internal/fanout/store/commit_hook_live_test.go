//go:build natslive

package store_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestACheckpointHookKeepsConcurrentCallersOutsideTheObservationWindow(t *testing.T) {
	t.Parallel()
	w := startWorld(t)
	for _, row := range []struct {
		name string
		stop bool
	}{
		{"cancellation joins with admission closed", false},
		{"owner stop joins with admission closed", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := uint32(0)
			if row.stop {
				p = 1
			}
			start := time.Date(2026, 12, 21, 23, 0, 0, 0, time.UTC)
			fake := clocktest.New(start)
			trace := &fanouttest.SocketTrace{}
			logs := &logtest.Recorder{}
			var acked atomic.Int32
			type gateState uint8
			const (
				unarmed gateState = iota
				armed
				selected
				closed
				open
			)
			type invocation struct {
				partition             uint32
				state                 gateState
				entry, returned       int
				entryOrder, doneOrder int
				doneCalls             int
				ackedAtDone           int32
				refused               bool
				err                   error
			}
			type ledger struct {
				state          gateState
				active, chosen int
				order          int
				calls          []invocation
			}
			var mu sync.Mutex
			gate := ledger{state: unarmed, chosen: -1}
			gateRefused := errors.New("checkpoint observation admission is closed")
			snapshot := func() ledger {
				mu.Lock()
				defer mu.Unlock()
				out := gate
				out.calls = slices.Clone(gate.calls)
				return out
			}
			arm := func() bool {
				mu.Lock()
				defer mu.Unlock()
				if gate.state != unarmed || gate.active != 0 {
					return false
				}
				gate.state = armed
				return true
			}
			openGate := func() {
				mu.Lock()
				defer mu.Unlock()
				gate.state = open
			}
			closeGate := func() bool {
				mu.Lock()
				defer mu.Unlock()
				if gate.state != open || gate.active != 0 {
					return false
				}
				gate.state = closed
				return true
			}
			hook := func(partition uint32) (func(error), error) {
				mu.Lock()
				defer mu.Unlock()
				gate.order++
				i := len(gate.calls)
				call := invocation{partition: partition, state: gate.state, entry: trace.Mark(), entryOrder: gate.order}
				if gate.state == selected || gate.state == closed {
					call.refused, call.err = true, gateRefused
					gate.calls = append(gate.calls, call)
					return nil, gateRefused
				}
				gate.calls = append(gate.calls, call)
				gate.active++
				if gate.state == armed {
					gate.state, gate.chosen = selected, i
				}
				return func(err error) {
					mu.Lock()
					defer mu.Unlock()
					gate.order++
					call := &gate.calls[i]
					call.doneCalls++
					call.returned, call.doneOrder = trace.Mark(), gate.order
					call.err, call.ackedAtDone = err, acked.Load()
					if call.doneCalls == 1 {
						gate.active--
					}
					if gate.chosen == i && gate.state == selected {
						gate.state = closed
					}
				}, nil
			}
			var watchTick atomic.Bool
			tickTaken := make(chan struct{}, 1)
			cfg := config(p, holderA)
			cfg.CommitHook, cfg.Logger = hook, slog.New(logs)
			cfg.Clock = clocktest.WithNow(fake, func() time.Time {
				now := fake.Now()
				if watchTick.Load() && now.Equal(start.Add(time.Second)) {
					select {
					case tickTaken <- struct{}{}:
					default:
					}
				}
				return now
			})
			conn, proxy := w.rig.ConnectFanout(t, 0, append(reconnecting(), trace.Dialer())...)
			a, err := store.Acquire(testnats.Context(t), conn, cfg)
			if err != nil {
				t.Fatalf("acquire partition %d: %v", p, err)
			}
			checkpointSubject := stateSubject(listenerwire.CheckpointKey(p))
			publishes := proxy.RecordPublishEvidence(checkpointSubject)
			ctx, cancel := context.WithCancel(context.Background())
			var held *testnats.Withheld
			var directEnded, runEnded chan struct{}
			var restoreLimit func()
			t.Cleanup(func() {
				openGate()
				if held != nil {
					held.Release()
				}
				if restoreLimit != nil {
					restoreLimit()
				}
				cancel()
				if directEnded != nil {
					testwait.ReceiveInCleanup(t, "the direct checkpoint to join", directEnded)
				}
				if runEnded != nil {
					testwait.ReceiveInCleanup(t, "the owner's Run to join", runEnded)
				}
			})
			checkpoint := func() <-chan error {
				answer := make(chan error, 1)
				ended := make(chan struct{})
				directEnded = ended
				go func() {
					defer close(ended)
					answer <- a.Checkpoint(ctx)
				}()
				return answer
			}
			hold := func(seq uint64) {
				t.Helper()
				if err := a.Hold(seq, store.Delivery{Ack: func() error { acked.Add(1); return nil }}); err != nil {
					t.Fatalf("hold source %d: %v", seq, err)
				}
			}
			requireLedger := func() ledger {
				t.Helper()
				got := snapshot()
				for i, call := range got.calls {
					if call.partition != p || call.entryOrder <= 0 {
						t.Fatalf("invocation %d has the wrong partition or entry order: %+v", i, call)
					}
					if call.refused {
						if call.err != gateRefused || call.doneCalls != 0 {
							t.Fatalf("refused invocation %d acquired a done callback: %+v", i, call)
						}
					} else if call.doneCalls != 1 || call.doneOrder <= call.entryOrder {
						t.Fatalf("admitted invocation %d did not finish exactly once after entry: %+v", i, call)
					}
				}
				if got.active != 0 {
					t.Fatalf("%d invocations remain active: %+v", got.active, got.calls)
				}
				return got
			}

			s1, s2, s3 := w.operatorSource(t, p), w.operatorSource(t, p), w.operatorSource(t, p)
			if err := a.Advance(ctx, w.checkpointAt(t, s1), nil); err != nil {
				t.Fatalf("progress through the pre-arm source %d: %v", s1, err)
			}
			hold(s1)
			beforePrearm := snapshot()
			prearmIndex := len(beforePrearm.calls)
			held = proxy.Withhold(checkpointSubject, "Nats-Batch-Commit")
			prearmAnswer := checkpoint()
			testwait.Receive(t, "the unarmed invocation's held checkpoint", held.Held())
			prearm := snapshot()
			if prearm.state != unarmed || prearm.active != 1 || len(prearm.calls) != prearmIndex+1 || prearm.calls[prearmIndex].doneCalls != 0 {
				t.Fatalf("the unarmed real commit is not tracked until its return: %+v", prearm)
			}
			if arm() {
				t.Fatal("the gate armed across an active pre-arm commit")
			}
			held.Release()
			prearmErr := testwait.Receive(t, "the unarmed invocation's return", prearmAnswer)
			if prearmErr != nil {
				t.Fatalf("the unarmed checkpoint: %v", prearmErr)
			}
			prearm = requireLedger()
			if call := prearm.calls[prearmIndex]; call.err != prearmErr || call.ackedAtDone != 1 {
				t.Fatalf("the pre-arm done did not observe the true return after acknowledgement: %+v", call)
			}
			w.awaitCheckpoint(t, p, s1)
			if !arm() {
				t.Fatalf("the gate would not arm after the pre-arm invocation returned: %+v", snapshot())
			}

			key, value := contextKey(t, p), stateValue(t, s2)
			if err := a.Advance(ctx, w.checkpointAt(t, s2), map[string][]byte{key: value}); err != nil {
				t.Fatalf("progress through the selected source %d: %v", s2, err)
			}
			hold(s2)
			ran := make(chan error, 1)
			runEnded = make(chan struct{})
			go func() {
				defer close(runEnded)
				ran <- a.Run(ctx)
			}()
			fake.AwaitArmedAt(t, "the first independent checkpoint tick", start.Add(time.Second))
			fake.AwaitArmedAt(t, "the renewal after Run's initial renewal", start.Add(2*time.Second))
			held = proxy.Withhold(checkpointSubject, "Nats-Batch-Commit")
			selectedFrom := trace.Mark()
			selectedAnswer := checkpoint()
			testwait.Receive(t, "the selected invocation's held checkpoint", held.Held())
			selectedIndex := prearmIndex + 1
			chosen := snapshot()
			if chosen.state != selected || chosen.active != 1 || chosen.chosen != selectedIndex || len(chosen.calls) != selectedIndex+1 || chosen.calls[selectedIndex].state != armed || chosen.calls[selectedIndex].doneCalls != 0 {
				t.Fatalf("the first invocation after arming was not selected and kept active: %+v", chosen)
			}
			watchTick.Store(true)
			fake.Set(start.Add(time.Second))
			testwait.Receive(t, "Run to take its checkpoint tick while the selected commit holds the owner lock", tickTaken)
			watchTick.Store(false)
			if got := snapshot(); len(got.calls) != len(chosen.calls) || got.active != 1 {
				t.Fatalf("the queued ticker entered before the selected invocation returned: %+v", got)
			}
			restoreLimit = w.limitMessageSize(t, stateStream, 16)
			held.Release()
			selectedErr := testwait.Receive(t, "the real refused checkpoint's return", selectedAnswer)
			if !errors.Is(selectedErr, store.ErrWriteUnavailable) || errors.Is(selectedErr, gateRefused) || a.Err() != nil {
				t.Fatalf("the selected real commit returned %v with owner stop %v, want storage unavailability and no gate refusal or stop", selectedErr, a.Err())
			}
			fake.AwaitArmedCountAt(t, "the queued ticker's next tick beside the renewal, armed once Run reported its refusal", start.Add(2*time.Second), 2)
			frozen := requireLedger()
			if frozen.state != closed || frozen.chosen != selectedIndex || len(frozen.calls) != selectedIndex+2 {
				t.Fatalf("the queued ticker did not enter and leave admission closed: %+v", frozen)
			}
			selectedCall, refusedCall := frozen.calls[selectedIndex], frozen.calls[selectedIndex+1]
			if selectedCall.err != selectedErr || selectedCall.ackedAtDone != 1 || !refusedCall.refused || refusedCall.state != closed || refusedCall.entryOrder <= selectedCall.doneOrder || refusedCall.entry < selectedCall.returned {
				t.Fatalf("the selected return and queued refusal are not ordered around the real result: selected %+v, refused %+v; Checkpoint returned %v", selectedCall, refusedCall, selectedErr)
			}
			var tickerErr error
			for _, record := range logs.Records() {
				record.Attrs(func(attr slog.Attr) bool {
					if err, ok := attr.Value.Any().(error); ok && errors.Is(err, gateRefused) {
						tickerErr = err
					}
					return true
				})
			}
			if !reportedUnavailable(logs) || !errors.Is(tickerErr, store.ErrWriteUnavailable) || !errors.Is(tickerErr, gateRefused) {
				t.Fatalf("Run did not report a gate rejection wrapping both errors: %v", tickerErr)
			}
			if err := conn.Flush(); err != nil {
				t.Fatalf("flush the closed observation boundary: %v", err)
			}
			if got := publishes.Evidence(); len(got) != 2 {
				t.Fatalf("the pre-arm and selected invocations published %d checkpoints, want one each and none from the queued ticker: %+v", len(got), got)
			}
			batchWrites, ownerIndexes, ownerReads := 0, 0, 0
			lastBatch, lastOwnerRead := -1, -1
			var selectedBatchID string
			for _, exchange := range trace.Exchanges() {
				if exchange.Wrote < selectedFrom {
					continue
				}
				isBatch := bytes.Contains(exchange.Header, []byte("Nats-Batch-Id:"))
				isIndex := exchange.Subject == fanouttest.StreamInfo(stateStream) && bytes.Contains(exchange.Data, []byte(filterOf(stateSubject(store.OwnerKey(p)))))
				isOwnerRead := exchange.Subject == fanouttest.MessageGet(stateStream) && bytes.Contains(exchange.Data, []byte(lastBySubject(stateSubject(store.OwnerKey(p)))))
				if !isBatch && !isIndex && !isOwnerRead {
					continue
				}
				if exchange.Wrote < selectedCall.entry {
					t.Fatalf("a batch or guarded owner read preceded the selected entry: %+v; invocation %+v", exchange, selectedCall)
				}
				if exchange.Wrote >= selectedCall.returned {
					t.Fatalf("a batch or guarded owner read escaped the selected callback's return: %+v; invocation %+v", exchange, selectedCall)
				}
				for _, reply := range exchange.Replies {
					if reply.Read >= selectedCall.returned {
						t.Fatalf("a batch or guarded owner answer arrived after done: %+v; invocation %+v", reply, selectedCall)
					}
				}
				if isBatch {
					batchWrites++
					lastBatch = max(lastBatch, exchange.Wrote)
					if exchange.Subject == checkpointSubject {
						header, err := nats.DecodeHeadersMsg(exchange.Header)
						if err != nil {
							t.Fatalf("decode the selected checkpoint's batch header: %v", err)
						}
						selectedBatchID = header.Get("Nats-Batch-Id")
					}
				}
				if isIndex {
					ownerIndexes++
				}
				if isOwnerRead {
					ownerReads++
					answer, ok := exchange.Last()
					if !ok {
						t.Fatalf("the guarded owner read has no answer before done: %+v", exchange)
					}
					lastOwnerRead = max(lastOwnerRead, answer.Read)
				}
			}
			if batchWrites <= 1 || selectedBatchID == "" || ownerIndexes == 0 || ownerReads == 0 || lastOwnerRead <= lastBatch || selectedCall.returned <= lastOwnerRead {
				t.Fatalf("done did not follow the real retry family and its final guarded read: batches %d, batch id %q, indexes %d, reads %d, last batch %d, last read %d, invocation %+v", batchWrites, selectedBatchID, ownerIndexes, ownerReads, lastBatch, lastOwnerRead, selectedCall)
			}
			w.requireNothingPast(t, p, key, s1, &acked)

			restoreLimit()
			restoreLimit = nil
			openGate()
			fake.Set(start.Add(2 * time.Second))
			w.awaitCheckpoint(t, p, s2)
			fake.AwaitArmedAt(t, "the tick after the reopened real commit", start.Add(3*time.Second))
			testwait.Until(t, "the held source's acknowledgement after admission opens", func() (int32, bool) {
				return acked.Load(), acked.Load() == 2
			})
			if stored, _, ok := w.stateAt(t, key); !ok || !bytes.Equal(stored, value) {
				t.Fatalf("the reopened ticker did not commit the original pending state: %q, present %t; want %q", stored, ok, value)
			}
			resumed := requireLedger()
			if resumed.state != open || len(resumed.calls) != len(frozen.calls)+1 {
				t.Fatalf("opening admission did not admit exactly the next real invocation: %+v", resumed)
			}
			if call := resumed.calls[len(frozen.calls)]; call.refused || call.state != open || call.err != nil || call.entryOrder <= refusedCall.entryOrder || call.ackedAtDone != 2 {
				t.Fatalf("the reopened ticker's done did not follow its successful real commit and acknowledgement: %+v", call)
			}
			if err := conn.Flush(); err != nil {
				t.Fatalf("flush the resumed checkpoint: %v", err)
			}
			resumedPublishes := publishes.Evidence()
			if len(resumedPublishes) != 3 {
				t.Fatalf("opening admission produced %d checkpoint publishes, want the pre-arm, selected and resumed writes", len(resumedPublishes))
			}
			header, err := nats.DecodeHeadersMsg(resumedPublishes[2].Header)
			if err != nil || header.Get("Nats-Batch-Id") == "" || header.Get("Nats-Batch-Id") == selectedBatchID {
				t.Fatalf("the reopened ticker reused or omitted the selected batch's identity: %q, %v", resumedPublishes[2].Header, err)
			}
			if err := a.Err(); err != nil {
				t.Fatalf("the gate refusals stopped the owner: %v", err)
			}

			if !closeGate() {
				t.Fatalf("could not close admission before the join proof: %+v", snapshot())
			}
			if err := a.Advance(ctx, w.checkpointAt(t, s3), nil); err != nil {
				t.Fatalf("progress left pending at shutdown: %v", err)
			}
			hold(s3)
			fake.Set(start.Add(3 * time.Second))
			fake.AwaitArmedCountAt(t, "the next tick beside the renewal, armed once Run reported the shutdown gate refusal", start.Add(4*time.Second), 2)
			beforeJoin := requireLedger()
			if beforeJoin.state != closed || len(beforeJoin.calls) != len(resumed.calls)+1 || !beforeJoin.calls[len(resumed.calls)].refused {
				t.Fatalf("the shutdown gate did not refuse pending progress: %+v", beforeJoin)
			}
			if row.stop {
				b, _, _ := w.contender(t, 1, config(p, holderB))
				defer b.Close()
				takeKey(t, b)
				stop := requireStop(t, "the owner-key confirmation with admission closed", a.RefreshFences(testnats.Context(t)), store.ErrFenceWriteFailed)
				if got := testwait.Receive(t, "Run to join its renewals on owner stop without opening admission", ran); got != stop {
					t.Fatalf("Run returned %v, want the exact owner stop %v", got, stop)
				}
				if got := a.Checkpoint(ctx); got != stop {
					t.Fatalf("a stopped owner reached the gate instead of returning its stop: %v, want %v", got, stop)
				}
			} else {
				cancel()
				if got := testwait.Receive(t, "Run to join its renewals on cancellation without opening admission", ran); !errors.Is(got, context.Canceled) {
					t.Fatalf("Run returned %v, want its context's cancellation", got)
				}
				if err := a.Err(); err != nil {
					t.Fatalf("canceling Run stopped the owner: %v", err)
				}
			}
			joined := requireLedger()
			if joined.state != closed || len(joined.calls) != len(beforeJoin.calls) {
				t.Fatalf("joining required opening admission or admitted another commit: before %+v, after %+v", beforeJoin, joined)
			}
			if err := conn.Flush(); err != nil {
				t.Fatalf("flush after the closed-gate join: %v", err)
			}
			if got := publishes.Evidence(); len(got) != len(resumedPublishes) || acked.Load() != 2 {
				t.Fatalf("a closed-gate commit escaped during shutdown: %d checkpoint publishes and %d acknowledgements, want %d and 2", len(got), acked.Load(), len(resumedPublishes))
			}
			if checkpoint, ok := w.checkpoint(t, p); !ok || checkpoint.SourceSeq != s2 {
				t.Fatalf("shutdown committed pending source %d through a closed gate: %+v, present %t", s3, checkpoint, ok)
			}
		})
	}
}
