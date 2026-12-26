//go:build natslive

package markcheck

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type ls11RetryEvidence struct {
	Version                   int
	Boundary                  ls11RetryBoundary
	Operation                 ls11RetryOperation
	OperationError            string
	After                     ls11Baseline
	SourceBefore, SourceAfter *jetstream.ConsumerInfo
	Writer                    ls11WriterEvidence
	Routed                    []fanouttest.SocketDelivery
}

// TestLongStop11FullRetryBoundary runs the production checkpoint commit against an envoy_fanout
// with one byte of room, so the owner's own refusal, guarded own-key read and fresh-ID retries
// form the operation the full eleventh case judges, without its long-stop schedule.
func TestLongStop11FullRetryBoundary(t *testing.T) {
	evidence := &ls11RetryEvidence{Version: 1}
	var observer *ls11Observer
	var routed *ls11RoutedObserver
	defer func() {
		if routed != nil {
			evidence.Routed = routed.Deliveries()
		}
		if observer != nil {
			evidence.Writer = observer.evidence(t)
		}
		t.Logf("LONGSTOP11_RETRY_RECEIPT attempts=%d error=%q", len(evidence.Operation.Attempts), evidence.OperationError)
		ls11WriteRetryEvidence(t, evidence)
	}()
	r := StartRig(t, RigOptions{MarksMaxBytes: 64 << 10})
	h := &heldRun{r: r, l: longStopOf(r.Settings), scraper: startLagScraper(t)}
	h.f = h.start(t, r.FanoutOptions(h.holder()))
	r.AwaitMarksOn(t, h.f)
	h.contexts = []*fanouttest.HeadContext{r.Context(heldSession, 1, 1), r.Context(heldSession, 2, 1)}
	registerContexts(t, r, h.contexts...)
	_, p := r.MarkApplied(t, heldSession, 1, 1)
	r.AwaitCheckpointPast(t, 0, p)
	routed = ls11StartRouted(t, h)
	h.stop(t)
	h.r.FillMarks(t)
	identity := h.r.StreamIdentity(t, "KV_"+native.MarksBucket) + "-2"
	fanouttest.Reidentify(t, h.r.Ops, native.MarksBucket, identity, "long-stop-"+identity)
	var ingress []*testnats.ClientIngress
	for _, server := range h.r.Servers {
		ingress = append(ingress, server.RecordClientPublishes(t, ls11Prefix))
	}
	turns := &longStopTurns{calls: make(chan func(context.Context, *scan.Partition), 1)}
	opts := h.quietOptions()
	opts.HoldHooks.Turn = turns.turn
	observer = ls11StartObserved(t, h, opts, ingress)
	h.awaitGate(t, "the reconcile to hold ends", false)
	boundary := &evidence.Boundary
	boundary.Frontier = awaitFrontier(t, h.r, "the held frontier to commit", 0)
	var next *testnats.Withheld
	var raise func()
	ls11Turn(t, turns, nil, func() uint64 {
		testwait.Until(t, "envoy_fanout to hold no TTL marker before its state is read", func() (int, bool) {
			b, err := ls11ReadBaseline(testnats.Context(t), h.r.Ops.Conn(ls11Stream))
			if err != nil {
				t.Fatal(err)
			}
			expiries, err := ls11Expiries(b)
			if err != nil {
				t.Fatal(err)
			}
			return len(expiries), len(expiries) == 0
		})
		raise = fanouttest.FillFanoutTo(t, h.r.Ops, 1)
		next = h.f.Proxy.Withhold(ls11Prefix+listenerwire.CheckpointKey(0), "Nats-Batch-Commit: 1")
		seq, err := h.r.Senders.Daemon(testnats.Context(t), "ses_longstop_11_unfollowed", []byte(`{"test":"refused checkpoint retry boundary"}`))
		if err != nil {
			t.Fatal(err)
		}
		boundary.FirstSource = seq
		boundary.RoutedFrom = ls11FlushBoundary(t, routed.conn, routed.SocketTrace)
		return seq
	})
	defer next.Release()
	defer raise()
	candidate := observer.held(t, next)
	boundary.Held = candidate
	boundary.PublishFrom, boundary.PublishHeld, boundary.HeldThrough = ls11HeldBoundary(t, observer, candidate)
	boundary.Before = ls11Read(t, h)
	boundary.Holder = h.f.Holder
	evidence.SourceBefore = ls11SourceBoundary(t, h, boundary.FirstSource)
	resume := ls11Pause(t, turns, next.Release)
	defer resume()
	ls11CloseRetryBoundary(t, boundary, observer, routed)
	var err error
	evidence.Operation, err = ls11RetryFamily(*boundary)
	if err != nil {
		evidence.OperationError = err.Error()
		t.Fatalf("the refused checkpoint operation: %v", err)
	}
	if len(evidence.Operation.Attempts) < 2 {
		t.Fatalf("the production retry path made %d fresh-ID attempt, want more than one", len(evidence.Operation.Attempts))
	}
	evidence.After = ls11Read(t, h)
	if !ls11SameBaseline(boundary.Before, evidence.After) {
		t.Fatal("the refused operation changed committed admission state")
	}
	evidence.SourceAfter = ls11SourceBoundary(t, h, boundary.FirstSource)
	if !ls11SameSource(evidence.SourceBefore, evidence.SourceAfter) {
		t.Fatal("the refused operation changed the consumer's delivered or acknowledged state")
	}
}

func ls11WriteRetryEvidence(t *testing.T, evidence *ls11RetryEvidence) {
	t.Helper()
	dir := os.Getenv("LONGSTOP11_RETRY_ARTIFACT_DIR")
	if dir == "" {
		return
	}
	if !filepath.IsAbs(dir) {
		t.Errorf("LONGSTOP11_RETRY_ARTIFACT_DIR %q is not an absolute directory", dir)
		return
	}
	raw, err := json.MarshalIndent(evidence, "", "  ")
	if err != nil {
		t.Errorf("encode the retry-boundary artifact: %v", err)
		return
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Errorf("create the retry-boundary artifact directory: %v", err)
		return
	}
	path := filepath.Join(dir, "retry-boundary.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Errorf("write the retry-boundary artifact: %v", err)
		return
	}
	t.Logf("LONGSTOP11_RETRY_ARTIFACT %s bytes=%d sha256=%x", path, len(raw), sha256.Sum256(raw))
}
