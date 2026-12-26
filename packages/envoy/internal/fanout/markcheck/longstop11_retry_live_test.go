//go:build natslive

package markcheck

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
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
	Tail                      ls11RetryTailEvidence
	TailError                 string
	Gate                      ls11CommitLedger
	After                     ls11Baseline
	SourceBefore, SourceAfter *jetstream.ConsumerInfo
	Writer                    ls11WriterEvidence
	Routed                    []fanouttest.SocketDelivery
}

// TestLongStop11FullRetryBoundary runs the production checkpoint commit against an envoy_fanout
// with one byte of room, so the owner's own refusal, guarded own-key read and fresh-ID retries
// form the operation the full eleventh case judges, without its long-stop schedule.
func TestLongStop11FullRetryBoundary(t *testing.T) {
	t.Parallel()
	evidence := &ls11RetryEvidence{Version: 2}
	var observer *ls11Observer
	var routed *ls11RoutedObserver
	gate := ls11NewCommitGate(nil)
	defer func() {
		if routed != nil {
			evidence.Routed = routed.Deliveries()
		}
		if observer != nil {
			evidence.Writer = observer.evidence(t)
			evidence.Gate = gate.ledger()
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
	observer = ls11StartObserved(t, h, opts, ingress, gate)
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
		ls11ArmCommitGate(t, gate)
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
	paused := ls11CommitPoint{Mark: observer.trace.Mark(), At: time.Now()}
	testwait.Until(t, "the independent ticker to hit the closed gate while the partition stays paused", func() (ls11CommitLedger, bool) {
		ledger := gate.ledger()
		for _, invocation := range ledger.Invocations {
			if invocation.Admission == "refused" && invocation.Entered.Mark >= paused.Mark && !invocation.Entered.At.Before(paused.At) {
				return ledger, true
			}
		}
		return ledger, false
	})
	ls11CloseRetryBoundary(t, boundary, observer, routed, gate)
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
	evidence.Gate = gate.ledger()
	closed := *boundary
	closed.Gate = evidence.Gate
	if err := ls11RetryLedger(closed, evidence.Operation); err != nil {
		t.Fatal(err)
	}
	ls11WriteRetryEvidence(t, evidence)
	gate.open()
	testwait.Until(t, "a distinct real ticker invocation to return after opening while the partition stays paused", func() (ls11CommitLedger, bool) {
		ledger := gate.ledger()
		for _, invocation := range ledger.Invocations {
			if invocation.Admission == "opened" && len(invocation.Returns) != 0 {
				return ledger, true
			}
		}
		return ledger, false
	})
	evidence.Gate = gate.ledger()
	evidence.Tail, err = ls11RetryTail(*boundary, evidence.Operation, evidence.Gate, observer.evidence(t))
	if err != nil {
		evidence.TailError = err.Error()
		t.Fatalf("the independent ticker's real open-gate tail: %v", err)
	}
}

type ls11RetryTailEvidence struct {
	Invocation ls11CommitInvocation
	Batches    []ls11Batch
	Outcomes   []string
}

func ls11RetryTail(boundary ls11RetryBoundary, selected ls11RetryOperation, ledger ls11CommitLedger, writer ls11WriterEvidence) (ls11RetryTailEvidence, error) {
	var out ls11RetryTailEvidence
	if ledger.State != "open" || ledger.Opened == nil || ledger.Selected != boundary.Gate.Selected ||
		ledger.Opened.Mark < boundary.PausedThrough || ledger.Opened.At.Before(boundary.RoutedThrough.ReadAt) ||
		len(ledger.Invocations) <= len(boundary.Gate.Invocations) ||
		!reflect.DeepEqual(ledger.Invocations[:len(boundary.Gate.Invocations)], boundary.Gate.Invocations) {
		return out, errors.New("ticker tail lacks the saved closed ledger followed by an explicit open")
	}
	for _, invocation := range ledger.Invocations[len(boundary.Gate.Invocations):] {
		if invocation.Admission == "opened" {
			out.Invocation = invocation
			break
		}
		if invocation.Admission != "refused" || len(invocation.Returns) != 0 {
			return out, errors.New("ticker tail hides another admitted invocation before opening")
		}
	}
	invocation := out.Invocation
	if invocation.ID == 0 || invocation.ID == ledger.Selected || invocation.Partition != 0 || len(invocation.Returns) != 1 ||
		invocation.Entered.Mark < ledger.Opened.Mark || invocation.Entered.At.Before(ledger.Opened.At) {
		return out, errors.New("ticker tail has no distinct completed invocation admitted after opening")
	}
	terminal := invocation.Returns[0]
	if terminal.Mark <= invocation.Entered.Mark || terminal.At.Before(invocation.Entered.At) || terminal.Stopped || terminal.Cancelled ||
		writer.Server != boundary.Writer.Server || writer.Client != boundary.Writer.Client || writer.Connections != 1 ||
		writer.Reconnects != 0 || writer.Ended || !writer.CutAt.IsZero() || len(writer.Publishes) != len(writer.Ingress) ||
		len(writer.Publishes) <= len(boundary.Writer.Publishes) {
		return out, errors.New("ticker tail crosses its real invocation or writer lifetime")
	}
	traced, err := ls11TracePublishes(writer.Publishes, writer.Exchanges)
	if err != nil {
		return out, err
	}
	var raw []testnats.Publish
	var ingress []testnats.IngressPublish
	for i := len(boundary.Writer.Publishes); i < len(writer.Publishes); i++ {
		publish, in := writer.Publishes[i], writer.Ingress[i]
		if !publish.At.Before(terminal.At) {
			break
		}
		if publish.At.Before(invocation.Entered.At) || in.At.Before(invocation.Entered.At) || in.At.After(terminal.At) ||
			publish.Subject != in.Subject || !bytes.Equal(publish.Data, in.Data) || in.Server != writer.Server || in.Client != writer.Client {
			return out, errors.New("ticker tail publish has no invocation-local raw and ingress occurrence")
		}
		if exchange, found := traced[i]; found {
			if exchange.Wrote < invocation.Entered.Mark || exchange.Wrote >= terminal.Mark {
				return out, errors.New("ticker tail write falls outside its admitted invocation")
			}
			for _, reply := range exchange.Replies {
				if reply.Read < invocation.Entered.Mark || reply.Read >= terminal.Mark {
					return out, errors.New("ticker tail reply falls outside its admitted invocation")
				}
			}
		}
		raw, ingress = append(raw, publish.Publish), append(ingress, in)
	}
	var exchanges []fanouttest.Exchange
	for _, exchange := range writer.Exchanges {
		if strings.HasPrefix(exchange.Subject, ls11Prefix) && exchange.Wrote >= invocation.Entered.Mark && exchange.Wrote < terminal.Mark {
			exchanges = append(exchanges, exchange)
		}
	}
	out.Batches, err = ls11JoinBatches(raw, ingress, exchanges)
	if err != nil {
		return out, fmt.Errorf("ticker tail's real checkpoint batches: %w", err)
	}
	if len(out.Batches) == 0 {
		return out, errors.New("ticker tail has no complete real checkpoint batches")
	}
	ids := map[string]bool{}
	for _, attempt := range selected.Attempts {
		ids[attempt.Batch.ID] = true
	}
	for _, batch := range out.Batches {
		if ids[batch.ID] || len(batch.Entries) != len(boundary.Held.Entries) {
			return out, errors.New("ticker tail reuses a selected-family batch identity or changes membership")
		}
		ids[batch.ID] = true
		if _, _, err := ls11Admission(batch, ls11RetryRevision(boundary.Held)); err != nil {
			return out, err
		}
		for i, entry := range batch.Entries {
			held := boundary.Held.Entries[i]
			header, err := natsgo.DecodeHeadersMsg(entry.Header)
			if err != nil {
				return out, err
			}
			expected, err := natsgo.DecodeHeadersMsg(held.Header)
			if err != nil {
				return out, err
			}
			header.Del("Nats-Batch-Id")
			expected.Del("Nats-Batch-Id")
			if !reflect.DeepEqual(header, expected) {
				return out, errors.New("ticker tail changes the pending checkpoint's non-ID header semantics")
			}
			if entry.Subject != held.Subject || !bytes.Equal(entry.Data, held.Data) {
				return out, errors.New("ticker tail no longer writes the pending selected checkpoint")
			}
		}
		outcome, _ := ls11Outcome(batch)
		if outcome == "unresolved" {
			return out, errors.New("ticker tail has no classified real server outcome")
		}
		out.Outcomes = append(out.Outcomes, outcome)
	}
	last := out.Outcomes[len(out.Outcomes)-1]
	if (last == "admitted") != (terminal.Error == "") || last != "admitted" && !terminal.Unavailable {
		return out, errors.New("ticker tail's real batch outcome disagrees with its terminal callback")
	}
	return out, nil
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
