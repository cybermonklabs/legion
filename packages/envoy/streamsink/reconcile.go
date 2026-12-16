package streamsink

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// Result is what one Reconcile pass did.
type Result struct {
	// Stream is the incarnation the pass reconciled.
	Stream Stream
	// Through is the consumer's acknowledgement floor, the last sequence the pass reconciled: every
	// message the consumer admits at or below it has been acknowledged, so the sink holds it unless
	// it lost it.
	Through uint64
	// Reapplied is the number of messages the pass read from the stream and applied.
	Reapplied int
	// Lost are the ranges the pass recorded as lost.
	Lost []LostRange
	// More reports that the pass stopped at its bound, passBatches batches applied from the
	// stream, with holes left; the next pass goes on from them, and Run starts it after one fetch.
	More bool
}

// passBatches bounds what one pass applies from the stream, in batches: each batch is one Apply
// and one read of the stream's state, whether it carries BatchSize messages or none (a hole of
// deleted or filtered-out sequences). So after a restore that left the store far behind, or with
// many small holes, Run goes on consuming between passes.
const passBatches = 16

// Reconcile runs one pass: it reads the stream's state and the consumer's acknowledgement floor,
// asks sink for the sequences up to that floor it has not accounted for, applies each message of
// them the stream holds (with the consumer's filters), accounts for the held sequences that hold
// no such message, and records the rest as lost. Run runs it every c.ReconcileEvery on a
// goroutine of its own.
func Reconcile(ctx context.Context, js jetstream.JetStream, c Config, sink Sink, log *slog.Logger) (Result, error) {
	if err := c.check(); err != nil {
		return Result{}, err
	}
	return (&reconciler{js: js, c: c, sink: sink, log: log}).pass(ctx)
}

type reconciler struct {
	js     jetstream.JetStream
	c      Config
	sink   Sink
	log    *slog.Logger
	stream Stream
	// refusedFor is the incarnation whose mismatch with c.HistoryBefore the reconciler last
	// logged, so it logs each refused incarnation once.
	refusedFor time.Time
	// afterFetch, when a test sets it, runs between a fetch that returned messages and the read
	// of the stream's incarnation that labels them.
	afterFetch func()
}

// incarnation reads the stream's incarnation now and keeps it as the one last read; consumeOnce
// compares the incarnations read before and after each fetch.
func (r *reconciler) incarnation(ctx context.Context) (Stream, error) {
	info, err := r.streamInfo(ctx, false)
	if err != nil {
		return Stream{}, err
	}
	r.stream = Stream{Name: info.Config.Name, Created: info.Created}
	return r.stream, nil
}

func (r *reconciler) streamInfo(ctx context.Context, deleted bool) (*jetstream.StreamInfo, error) {
	stream, err := r.js.Stream(ctx, r.c.Stream)
	if err != nil {
		return nil, fmt.Errorf("stream %s: %w", r.c.Stream, err)
	}
	if !deleted {
		return stream.CachedInfo(), nil
	}
	info, err := stream.Info(ctx, jetstream.WithDeletedDetails(true))
	if err != nil {
		return nil, fmt.Errorf("stream %s info: %w", r.c.Stream, err)
	}
	return info, nil
}

func (r *reconciler) pass(ctx context.Context) (Result, error) {
	info, err := r.streamInfo(ctx, false)
	if err != nil {
		return Result{}, err
	}
	r.stream = Stream{Name: info.Config.Name, Created: info.Created}
	cutoff := r.historyCutoff()
	consumer, err := r.js.Consumer(ctx, r.c.Stream, r.c.Durable)
	if err != nil {
		return Result{}, fmt.Errorf("consumer %s: %w", r.c.Durable, err)
	}
	ci, err := consumer.Info(ctx)
	if err != nil {
		return Result{}, fmt.Errorf("consumer %s info: %w", r.c.Durable, err)
	}
	r.reportLag(ctx, ci)
	res := Result{Stream: r.stream, Through: ci.AckFloor.Stream}
	// A consumer with nothing to deliver and nothing unacknowledged has acknowledged every message
	// it admits up to the stream's last sequence as the stream's info (read before the consumer's)
	// gave it, so a sequence above the floor that the stream deleted before delivery is
	// reconciled now, not when a later message moves the floor past it.
	if ci.NumPending == 0 && ci.NumAckPending == 0 && info.State.LastSeq > res.Through {
		res.Through = info.State.LastSeq
	}
	if res.Through == 0 {
		return res, nil
	}
	holes, err := r.sink.Uncovered(ctx, r.stream, Range{First: 1, Last: res.Through})
	if err != nil {
		return res, fmt.Errorf("uncovered: %w", err)
	}
	first := info.State.FirstSeq
	// Below cutoff is history the deployment declared for this incarnation; every other sequence
	// below the stream's first is one the store read, or could have, and lost. A stream that holds
	// no message reports its first sequence as one past its last.
	boundary := cutoff
	var below []LostRange
	var held []Range
	for _, h := range holes {
		if h.First < first {
			gone := Range{First: h.First, Last: min(h.Last, first-1)}
			if gone.First < boundary {
				history := Range{First: gone.First, Last: min(gone.Last, boundary-1)}
				below = append(below, LostRange{Range: history, Reason: LostBeforeFirstRead})
				gone.First = history.Last + 1
			}
			if gone.First <= gone.Last {
				below = append(below, LostRange{Range: gone, Reason: LostBelowFirst})
			}
			if h.Last < first {
				continue
			}
			h.First = first
		}
		held = append(held, h)
	}
	if len(below) > 0 {
		if err := r.sink.Apply(ctx, Batch{Stream: r.stream, Lost: below}); err != nil {
			return res, fmt.Errorf("apply lost ranges: %w", err)
		}
		res.Lost = append(res.Lost, below...)
		r.logLost(below)
	}
	w := walker{r: r, cache: map[string]walkHit{}, budget: passBatches}
	for _, h := range held {
		if w.budget <= 0 {
			res.More = true
			break
		}
		applied, lost, err := w.reconcile(ctx, h)
		res.Reapplied += applied
		res.Lost = append(res.Lost, lost...)
		if err != nil {
			return res, err
		}
	}
	res.More = res.More || w.budget <= 0
	return res, nil
}

// historyCutoff is the sequence below which the incarnation the pass reads holds declared history
// (c.HistoryBefore), and tells c.ReportHistoryRefused whether the declaration was refused: 0 when
// none is declared, and 0, refused, when the declaration names another incarnation, which it logs
// once per incarnation it refuses.
func (r *reconciler) historyCutoff() uint64 {
	h := r.c.HistoryBefore
	refused := h != nil && !h.Created.Equal(r.stream.Created)
	if r.c.ReportHistoryRefused != nil {
		r.c.ReportHistoryRefused(refused)
	}
	switch {
	case h == nil:
		return 0
	case refused:
		if !r.refusedFor.Equal(r.stream.Created) {
			r.refusedFor = r.stream.Created
			source := r.c.HistoryBeforeSource
			if source == "" {
				source = "Config.HistoryBefore"
			}
			r.log.Error("streamsink: the declared history names another stream incarnation, so none is history; every missing range of this one is recorded as a loss",
				"stream", r.stream.Name, "setting", source, "declared_created", h.Created.UTC().Format(time.RFC3339Nano), "declared_before", h.Seq,
				"stream_created", r.stream.Created.UTC().Format(time.RFC3339Nano))
		}
		return 0
	}
	return h.Seq
}

// reportLag hands c.ReportLag how far the sink is behind the stream, from the consumer's state ci:
// the messages it has not had acknowledged, and when the stream stored the oldest of them. A pass
// reports it before it reads the sink, so the lag is reported while the sink refuses every write.
// A failed read of the oldest message's time reports the count with no time.
func (r *reconciler) reportLag(ctx context.Context, ci *jetstream.ConsumerInfo) {
	if r.c.ReportLag == nil {
		return
	}
	lag := Lag{Messages: ci.NumPending + uint64(ci.NumAckPending)}
	if lag.Messages > 0 {
		filters := r.c.Filters
		if len(filters) == 0 {
			filters = []string{">"}
		}
		for _, f := range filters {
			m, err := r.getNext(ctx, ci.AckFloor.Stream+1, f)
			if err != nil {
				r.log.Warn("streamsink: read the oldest unacknowledged message", "stream", r.c.Stream, "error", err)
				continue
			}
			if m != nil && (lag.Oldest.IsZero() || m.Published.Before(lag.Oldest)) {
				lag.Oldest = m.Published
			}
		}
	}
	r.c.ReportLag(lag)
}

func (r *reconciler) logLost(lost []LostRange) {
	for _, l := range lost {
		r.log.Error("streamsink: lost sequences recorded", "stream", r.stream.Name, "first", l.First, "last", l.Last, "reason", string(l.Reason))
	}
}

// walker reads a stream's held messages in sequence order with the consumer's filters.
type walker struct {
	r *reconciler
	// cache holds, per filter, the last answer of the stream: the next message at or above from
	// that the filter admits, or none.
	cache map[string]walkHit
	// budget is how many more batches this pass may apply from the stream.
	budget int
}

type walkHit struct {
	from uint64
	msg  *Message
}

// reconcile applies the held range h: every message in it the filters admit, in batches of at
// most BatchSize. Each batch covers the sequences it read and the sequences it did not find
// that hold no message to store, and records as lost the ones the stream no longer holds. Which
// is which comes from the stream's state read after the batch's walk, so a message the stream
// removed while the pass ran is lost, not covered: a sequence the walk did not find held no
// admitted message when the walk passed it, and is now either deleted, below the stream's first
// sequence, or a message the filters do not admit. It stops after a batch that spends the
// walker's budget, leaving the rest of h unaccounted for, for the next pass.
func (w *walker) reconcile(ctx context.Context, h Range) (int, []LostRange, error) {
	applied := 0
	var lost []LostRange
	start := h.First
	var chunk []Message
	flush := func(end uint64) error {
		after, err := w.r.streamInfo(ctx, true)
		if err != nil {
			return err
		}
		if !after.Created.Equal(w.r.stream.Created) {
			// The stream was made again while the pass walked it: what the walk read and did not
			// find belongs to no one incarnation, so the pass applies none of it.
			return fmt.Errorf("the stream was made again while the pass walked it (created %s, before %s)", after.Created.Format(time.RFC3339Nano), w.r.stream.Created.Format(time.RFC3339Nano))
		}
		read := make([]uint64, len(chunk))
		for i, m := range chunk {
			read[i] = m.Sequence
		}
		b := Batch{Stream: w.r.stream, Messages: chunk, Lost: gone(subtract(Range{First: start, Last: end}, read), after)}
		b.Covered = complement(Range{First: start, Last: end}, b.Lost)
		if err := w.r.sink.Apply(ctx, b); err != nil {
			return fmt.Errorf("apply sequences %d-%d read from the stream: %w", start, end, err)
		}
		applied += len(chunk)
		w.budget--
		lost = append(lost, b.Lost...)
		w.r.logLost(b.Lost)
		chunk = nil
		start = end + 1
		return nil
	}
	for pos := h.First; pos <= h.Last; {
		m, err := w.next(ctx, pos)
		if err != nil {
			return applied, lost, err
		}
		if m == nil || m.Sequence > h.Last {
			break
		}
		chunk = append(chunk, *m)
		pos = m.Sequence + 1
		if len(chunk) == w.r.c.BatchSize {
			if err := flush(m.Sequence); err != nil {
				return applied, lost, err
			}
			if w.budget <= 0 {
				return applied, lost, nil
			}
		}
	}
	if start <= h.Last {
		if err := flush(h.Last); err != nil {
			return applied, lost, err
		}
	}
	return applied, lost, nil
}

// next is the first message at or above pos that the stream holds and the filters admit, or nil.
func (w *walker) next(ctx context.Context, pos uint64) (*Message, error) {
	filters := w.r.c.Filters
	if len(filters) == 0 {
		filters = []string{">"}
	}
	var best *Message
	for _, f := range filters {
		hit, ok := w.cache[f]
		if !ok || hit.from > pos || (hit.msg != nil && hit.msg.Sequence < pos) {
			m, err := w.r.getNext(ctx, pos, f)
			if err != nil {
				return nil, err
			}
			hit = walkHit{from: pos, msg: m}
			w.cache[f] = hit
		}
		if hit.msg != nil && (best == nil || hit.msg.Sequence < best.Sequence) {
			best = hit.msg
		}
	}
	return best, nil
}

// getNext reads the first message at or above seq whose subject subject matches, with the
// JetStream API's stored-message get, never the direct get, which a stream that allows direct
// gets would answer and a grant may withhold. It returns nil when the stream holds none.
func (r *reconciler) getNext(ctx context.Context, seq uint64, subject string) (*Message, error) {
	body, err := json.Marshal(struct {
		Seq     uint64 `json:"seq"`
		NextFor string `json:"next_by_subj"`
	}{seq, subject})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	reply, err := r.js.Conn().RequestWithContext(ctx, jetstream.DefaultAPIPrefix+"STREAM.MSG.GET."+r.c.Stream, body)
	if err != nil {
		return nil, fmt.Errorf("stored-message get at %d (%s): %w", seq, subject, err)
	}
	var resp struct {
		Error   *jetstream.APIError `json:"error"`
		Message *struct {
			Subject  string    `json:"subject"`
			Sequence uint64    `json:"seq"`
			Header   []byte    `json:"hdrs"`
			Data     []byte    `json:"data"`
			Time     time.Time `json:"time"`
		} `json:"message"`
	}
	if err := json.Unmarshal(reply.Data, &resp); err != nil {
		return nil, fmt.Errorf("stored-message get at %d: %w", seq, err)
	}
	if resp.Error != nil {
		if resp.Error.ErrorCode == jetstream.JSErrCodeMessageNotFound {
			return nil, nil
		}
		return nil, fmt.Errorf("stored-message get at %d (%s): %w", seq, subject, resp.Error)
	}
	if resp.Message == nil {
		return nil, fmt.Errorf("stored-message get at %d: an answer with no message and no error", seq)
	}
	var header nats.Header
	if len(resp.Message.Header) > 0 {
		if header, err = nats.DecodeHeadersMsg(resp.Message.Header); err != nil {
			return nil, fmt.Errorf("stored-message get at %d: headers: %w", seq, err)
		}
	}
	return &Message{Sequence: resp.Message.Sequence, Subject: resp.Message.Subject, Published: resp.Message.Time, Header: header, Data: resp.Message.Data}, nil
}

// gone is the sequences of the ascending, disjoint ranges unread that the stream, as after reads
// it, no longer holds: those below its first sequence, then those it reports deleted, as ascending,
// disjoint lost ranges.
func gone(unread []Range, after *jetstream.StreamInfo) []LostRange {
	first := after.State.FirstSeq
	deleted := slices.Sorted(slices.Values(after.State.Deleted))
	var out []LostRange
	for _, u := range unread {
		if u.First < first {
			out = append(out, LostRange{Range: Range{First: u.First, Last: min(u.Last, first-1)}, Reason: LostBelowFirst})
			if u.Last < first {
				continue
			}
			u.First = first
		}
		i, _ := slices.BinarySearch(deleted, u.First)
		j, _ := slices.BinarySearch(deleted, u.Last+1)
		for _, d := range rangesOf(deleted[i:j]) {
			out = append(out, LostRange{Range: d, Reason: LostDeleted})
		}
	}
	return out
}

// complement is within without the ascending, disjoint ranges of lost.
func complement(within Range, lost []LostRange) []Range {
	var out []Range
	next := within.First
	for _, l := range lost {
		if l.First > next {
			out = append(out, Range{First: next, Last: l.First - 1})
		}
		next = l.Last + 1
	}
	if next <= within.Last {
		out = append(out, Range{First: next, Last: within.Last})
	}
	return out
}

// subtract is want without the ascending sequences gone, as ascending, disjoint, non-adjacent
// ranges.
func subtract(want Range, gone []uint64) []Range {
	var out []Range
	next := want.First
	for _, g := range gone {
		if g > next {
			out = append(out, Range{First: next, Last: g - 1})
		}
		next = g + 1
	}
	if next <= want.Last {
		out = append(out, Range{First: next, Last: want.Last})
	}
	return out
}
