package streamsink

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// Config names the stream and the durable consumer Run reads, and how it batches.
type Config struct {
	// Stream is the stream's name.
	Stream string
	// Durable is the durable consumer's name. Run creates it with ConsumerConfig, or updates it to
	// that configuration, at its start and whenever the server reports it missing.
	Durable string
	// Filters are the consumer's filter subjects; none reads every subject of the stream. Reconcile
	// walks the stream with the same filters.
	Filters []string
	// BatchSize is the most messages one Apply carries.
	BatchSize int
	// BatchWait is the longest Run waits for a batch to fill before it applies what it has.
	BatchWait time.Duration
	// AckWait is how long the server waits for an acknowledgement before it delivers a message
	// again. It bounds how long a message whose Apply never returned waits for its redelivery.
	AckWait time.Duration
	// ReconcileEvery is how often Run calls Reconcile.
	ReconcileEvery time.Duration
	// PassTimeout, when above zero, bounds one reconcile pass that Run starts: a pass that reaches
	// it stops, keeping what it applied, and a later pass goes on from the sequences left. A pass
	// reports the lag at its start, so with it the reports come at most ReconcileEvery plus
	// PassTimeout apart.
	PassTimeout time.Duration
	// RetryWait is how long Run waits after an Apply error before it reads again; the server
	// delivers the refused batch again after it.
	RetryWait time.Duration
	// ReportLag, when set, is handed the sink's lag behind the stream at each reconcile pass,
	// whether or not the sink accepts writes. A program exports it as a metric, so a sink that
	// refuses writes for longer than the stream keeps its messages is seen before any is lost.
	ReportLag func(Lag)
	// HistoryBefore, when set, declares one stream incarnation's history before the store's first
	// read of it, which the store need not hold: Reconcile records a range of it the stream no
	// longer holds as LostBeforeFirstRead, and every other such range as a loss. Unset, every
	// such range is a loss.
	HistoryBefore *HistoryBefore
	// HistoryBeforeSource names where HistoryBefore came from (a program's setting, such as an
	// environment variable), so the log of a refused declaration tells an operator what to
	// change. Unset, the log names Config.HistoryBefore.
	HistoryBeforeSource string
	// ReportHistoryRefused, when set, is told at each reconcile pass whether HistoryBefore names
	// an incarnation other than the stream's, which the pass then refuses (it treats the
	// declaration as unset and logs the refusal once per incarnation). A program exports it as a
	// metric, so a stale declaration is seen without reading the log.
	ReportHistoryRefused func(refused bool)
}

// HistoryBefore declares the sequences below Seq of the stream incarnation created at Created to
// be history before the store's first read of it. It is taken once, from one reading of the
// stream's state (its creation time and its first sequence) before the store first reads that
// incarnation, and never changed afterwards: not on a restart, a restore of the database or of
// the stream, a durable's deletion or the stream's retention, any of which would let a later
// value cover sequences the store had read. A stream restored from a snapshot is another
// incarnation, which the declaration does not name.
type HistoryBefore struct {
	Created time.Time
	Seq     uint64
}

// Lag is how far the sink is behind the stream.
type Lag struct {
	// Messages is the number the consumer has not had acknowledged: those it has not delivered
	// and those it delivered and awaits the acknowledgement of.
	Messages uint64
	// Oldest is when the stream stored the first message above the consumer's acknowledgement
	// floor, the oldest the sink may lack; zero when Messages is 0, or when the read failed.
	Oldest time.Time
}

// ConsumerConfig is the durable consumer c reads: every message the stream holds and every one it
// stores later, each acknowledged on its own, delivered again until it is, with no limit on
// deliveries. Run creates it, so a stream restored from a snapshot that carries no consumer, or a
// consumer an operator deleted, is made again with no step of anyone's.
func (c Config) ConsumerConfig() jetstream.ConsumerConfig {
	return jetstream.ConsumerConfig{
		Durable:         c.Durable,
		Description:     "streamsink: applied to a sink, acknowledged after the sink commits",
		DeliverPolicy:   jetstream.DeliverAllPolicy,
		AckPolicy:       jetstream.AckExplicitPolicy,
		AckWait:         c.AckWait,
		MaxDeliver:      -1,
		FilterSubjects:  c.Filters,
		ReplayPolicy:    jetstream.ReplayInstantPolicy,
		MaxAckPending:   4 * c.BatchSize,
		MaxRequestBatch: c.BatchSize,
	}
}

func (c Config) check() error {
	switch {
	case c.Stream == "" || c.Durable == "":
		return errors.New("streamsink: Stream and Durable are required")
	case c.BatchSize < 1:
		return errors.New("streamsink: BatchSize must be at least 1")
	case c.BatchWait <= 0 || c.AckWait <= 0 || c.ReconcileEvery <= 0 || c.RetryWait <= 0:
		return errors.New("streamsink: BatchWait, AckWait, ReconcileEvery and RetryWait must be positive")
	}
	return nil
}

// Run makes c's durable consumer (ConsumerConfig), reads it and applies each batch to sink until
// ctx ends, and runs a Reconcile pass every c.ReconcileEvery on a goroutine of its own, so a pass
// that waits never holds up the consumer; sink's methods may therefore run at once. Run
// acknowledges a batch's messages only after Apply returns nil; after an error it acknowledges
// none of them, asks the server to deliver them again after c.RetryWait, and waits before it
// reads again: c.RetryWait after one error, twice as long after each further one in a row, up to
// 16 times c.RetryWait, so a sink that refuses for hours is asked every half minute or so, not
// every few seconds. When the server reports the consumer or the stream missing, Run waits for the
// stream and makes the consumer again, then goes on; the new consumer delivers the stream from its
// first sequence, which Apply's idempotence makes harmless. While the JetStream API does not
// answer, as while the connection is down, Run waits and asks again. It returns ctx's error once
// ctx ends, or an error that stops it: the connection closed, or the server refused the consumer.
func Run(ctx context.Context, js jetstream.JetStream, c Config, sink Sink, log *slog.Logger) error {
	if err := c.check(); err != nil {
		return err
	}
	consumer, err := makeConsumer(ctx, js, c, log)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	reconciled := make(chan struct{})
	go func() {
		defer close(reconciled)
		(&reconciler{js: js, c: c, sink: sink, log: log}).loop(ctx)
	}()
	defer func() {
		cancel()
		<-reconciled
	}()
	r := &reconciler{js: js, c: c, sink: sink, log: log}
	refusals := 0
	for ctx.Err() == nil {
		err := r.consumeOnce(ctx, consumer)
		switch {
		case ctx.Err() != nil:
		case err == nil:
			refusals = 0
		case missing(err) || fetchUnanswered(err):
			log.Warn("streamsink: the consumer, the stream or the server did not answer; making the consumer again", "stream", c.Stream, "consumer", c.Durable, "error", err)
			if consumer, err = makeConsumer(ctx, js, c, log); err != nil {
				return err
			}
		case errors.Is(err, nats.ErrConnectionClosed):
			return err
		default:
			wait := c.RetryWait << min(refusals, 4)
			refusals++
			log.Error("streamsink: batch", "stream", c.Stream, "error", err, "in_a_row", refusals, "next_read_in", wait.String())
			pause(ctx, wait)
		}
	}
	return ctx.Err()
}

// loop runs a Reconcile pass every c.ReconcileEvery until ctx ends, and the next pass at once
// after one that stopped at its bound; each pass within c.PassTimeout when it is set.
func (r *reconciler) loop(ctx context.Context) {
	for ctx.Err() == nil {
		passCtx, cancel := ctx, context.CancelFunc(func() {})
		if r.c.PassTimeout > 0 {
			passCtx, cancel = context.WithTimeout(ctx, r.c.PassTimeout)
		}
		res, err := r.pass(passCtx)
		cancel()
		if err != nil && ctx.Err() == nil {
			r.log.Error("streamsink: reconcile", "stream", r.c.Stream, "error", err)
		}
		if err == nil && res.More {
			continue
		}
		pause(ctx, r.c.ReconcileEvery)
	}
}

// makeConsumer creates c's durable consumer, or updates it to c's configuration, and binds it.
// While the stream is missing, as between a stream's deletion and its restore, or while the
// JetStream API does not answer, it waits c.RetryWait and asks again, until ctx ends.
func makeConsumer(ctx context.Context, js jetstream.JetStream, c Config, log *slog.Logger) (jetstream.Consumer, error) {
	for {
		consumer, err := js.CreateOrUpdateConsumer(ctx, c.Stream, c.ConsumerConfig())
		switch {
		case err == nil:
			return consumer, nil
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case errors.Is(err, jetstream.ErrStreamNotFound):
			log.Warn("streamsink: the stream is missing; waiting for it", "stream", c.Stream, "error", err)
			pause(ctx, c.RetryWait)
		case unanswered(err):
			log.Warn("streamsink: the JetStream API did not answer; asking again", "stream", c.Stream, "error", err)
			pause(ctx, c.RetryWait)
		default:
			return nil, fmt.Errorf("streamsink: make consumer %s of stream %s: %w", c.Durable, c.Stream, err)
		}
	}
}

// unanswered reports whether err says the JetStream API gave no answer: the connection is down,
// being made again or not yet made (a bus connection buffers nothing then, so a request fails at
// once), no server answered, or none answered in time.
func unanswered(err error) bool {
	for _, target := range []error{nats.ErrTimeout, context.DeadlineExceeded, nats.ErrNoResponders, jetstream.ErrJetStreamNotEnabled, nats.ErrConnectionReconnecting, nats.ErrDisconnected, nats.ErrReconnectBufExceeded} {
		if errors.Is(err, target) {
			return true
		}
	}
	return false
}

// fetchError is a fetch of the consumer that failed.
type fetchError struct{ err error }

func (e *fetchError) Error() string { return "fetch: " + e.err.Error() }
func (e *fetchError) Unwrap() error { return e.err }

// fetchUnanswered reports whether err is a fetch the JetStream API gave no answer to: the server
// is down or the connection reconnecting, or the consumer is gone from a stream made again, whose
// pull requests no server answers. Run then makes the consumer again, which waits while the server
// does not answer. An Apply that timed out is no fetch, and Run backs off from it.
func fetchUnanswered(err error) bool {
	var fe *fetchError
	return errors.As(err, &fe) && unanswered(fe.err)
}

// missing reports whether err says the server no longer has the consumer or the stream.
func missing(err error) bool {
	return errors.Is(err, jetstream.ErrConsumerNotFound) || errors.Is(err, jetstream.ErrConsumerDeleted) ||
		errors.Is(err, jetstream.ErrConsumerDoesNotExist) || errors.Is(err, jetstream.ErrStreamNotFound)
}

// consumeOnce fetches one batch, waiting at most c.BatchWait, applies it and
// acknowledges it. It labels the batch with the stream's incarnation read after the fetch, and
// refuses the batch when that differs from the incarnation read before it: a consumer handle names
// its stream and durable, not their creation, so a stream and durable made again under their names
// during the fetch would otherwise have the new stream's messages stored as the old one's. It reads
// the incarnation again after Apply and acknowledges nothing when it changed: an acknowledgement
// names the stream, the durable and a sequence, so one sent for the old stream's message could
// acknowledge the message a new stream holds at that sequence, which the sink never applied. The
// moment between that read and the acknowledgements is left open; the deployment runs one store
// at a time, so no second reader of a durable made again in that moment exists.
func (r *reconciler) consumeOnce(ctx context.Context, consumer jetstream.Consumer) error {
	if r.stream.Name == "" {
		if _, err := r.incarnation(ctx); err != nil {
			return err
		}
	}
	batch, err := consumer.Fetch(r.c.BatchSize, jetstream.FetchMaxWait(max(r.c.BatchWait, 10*time.Millisecond)))
	if err != nil {
		return &fetchError{err}
	}
	var got []jetstream.Msg
	for m := range batch.Messages() {
		got = append(got, m)
	}
	if err := batch.Error(); err != nil && !errors.Is(err, jetstream.ErrNoMessages) && len(got) == 0 {
		return &fetchError{err}
	}
	if len(got) == 0 {
		return nil
	}
	if r.afterFetch != nil {
		r.afterFetch()
	}
	before := r.stream
	stream, err := r.incarnation(ctx)
	if err != nil {
		nakAll(got, r.c.RetryWait)
		return err
	}
	if !stream.Created.Equal(before.Created) {
		nakAll(got, r.c.RetryWait)
		return fmt.Errorf("the stream was made again while a batch was fetched (created %s, before %s); the batch is read again", stream.Created.Format(time.RFC3339Nano), before.Created.Format(time.RFC3339Nano))
	}
	b, err := batchOf(stream, got)
	if err != nil {
		nakAll(got, r.c.RetryWait)
		return err
	}
	if err := r.sink.Apply(ctx, b); err != nil {
		nakAll(got, r.c.RetryWait)
		return fmt.Errorf("apply %d messages at sequences %d-%d: %w", len(b.Messages), b.Messages[0].Sequence, b.Messages[len(b.Messages)-1].Sequence, err)
	}
	after, err := r.incarnation(ctx)
	if err != nil {
		return fmt.Errorf("read the stream after a batch was applied; its acknowledgements are withheld: %w", err)
	}
	if !after.Created.Equal(stream.Created) {
		// The batch is stored under the incarnation that held it; the stream that held it is gone,
		// so nothing is left to acknowledge it to.
		return fmt.Errorf("the stream was made again while a batch was applied (created %s, before %s); its acknowledgements are withheld", after.Created.Format(time.RFC3339Nano), stream.Created.Format(time.RFC3339Nano))
	}
	for _, m := range got {
		// An acknowledgement the server does not receive is a redelivery, which Apply's
		// idempotence makes harmless, so Run does not wait for the server's answer.
		if err := m.Ack(); err != nil {
			r.log.Warn("streamsink: acknowledge", "stream", r.c.Stream, "error", err)
		}
	}
	return nil
}

// batchOf is the Batch of the delivered messages got: one message per sequence, in sequence
// order, each sequence covered.
func batchOf(stream Stream, got []jetstream.Msg) (Batch, error) {
	b := Batch{Stream: stream, Messages: make([]Message, 0, len(got))}
	for _, m := range got {
		meta, err := m.Metadata()
		if err != nil {
			return Batch{}, fmt.Errorf("message metadata: %w", err)
		}
		b.Messages = append(b.Messages, Message{
			Sequence:  meta.Sequence.Stream,
			Subject:   m.Subject(),
			Published: meta.Timestamp,
			Header:    m.Headers(),
			Data:      m.Data(),
		})
	}
	slices.SortFunc(b.Messages, func(x, y Message) int { return cmp.Compare(x.Sequence, y.Sequence) })
	b.Messages = slices.CompactFunc(b.Messages, func(x, y Message) bool { return x.Sequence == y.Sequence })
	seqs := make([]uint64, len(b.Messages))
	for i, m := range b.Messages {
		seqs[i] = m.Sequence
	}
	b.Covered = rangesOf(seqs)
	return b, nil
}

func nakAll(got []jetstream.Msg, delay time.Duration) {
	for _, m := range got {
		_ = m.NakWithDelay(delay)
	}
}

func pause(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// rangesOf is the ascending, sorted sequences seqs as ascending, disjoint, non-adjacent ranges.
func rangesOf(seqs []uint64) []Range {
	var out []Range
	for _, s := range seqs {
		if n := len(out); n > 0 && out[n-1].Last+1 >= s {
			out[n-1].Last = max(out[n-1].Last, s)
			continue
		}
		out = append(out, Range{First: s, Last: s})
	}
	return out
}
