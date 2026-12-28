package envoyload

import (
	"iter"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
)

// The kinds of consumer that read the notifications stream, the keys of a phase's stream_reads.
// The programs under test own the session consumers, the listeners' durables and the services'
// durables. A stand-in is a consumer the harness runs in the place of a service that the run does
// not start, and is in no total.
const (
	StreamReadSession  = "session"
	StreamReadListener = "listener"
	StreamReadService  = "service"
	StreamReadStandIn  = "stand_in"
)

const harnessNamePrefix, standInPrefix = "load-", "load-profile-service-"

// StreamReads is what one kind of consumer read of a phase's stored messages: the consumers that
// were there in the measured window, the messages NATS delivered to them, how many of those
// deliveries were second ones, and the bytes of both (StoredMessage.Bytes).
type StreamReads struct {
	Consumers   int    `json:"consumers"`
	Deliveries  int    `json:"deliveries"`
	Redelivered int    `json:"redelivered"`
	Bytes       uint64 `json:"bytes"`
}

type consumerLifetime struct {
	name    string
	created int64
}

type consumerSpan struct {
	filters        []string
	after, through uint64
}

type consumerPosition struct {
	kind        string
	createdAt   time.Time
	readAt      time.Time
	spans       []consumerSpan
	base        *jetstream.SequenceInfo
	deliveries  uint64
	redelivered uint64
}

type streamReadTracker struct {
	mu         sync.Mutex
	consumers  map[consumerLifetime]*consumerPosition
	readAt     time.Time
	windowFrom time.Time
}

func streamReadKind(info *jetstream.ConsumerInfo) string {
	if strings.HasPrefix(info.Name, consumernames.SessionFixedPrefix) || info.Config.Metadata[consumernames.SessionIDMetadataKey] != "" {
		return StreamReadSession
	}
	return serviceReadKind(info.Name, info.Config.Durable)
}

func serviceReadKind(name, durable string) string {
	switch {
	case strings.HasPrefix(name, standInPrefix):
		return StreamReadStandIn
	case durable == "", strings.HasPrefix(name, harnessNamePrefix):
		return ""
	case strings.HasPrefix(name, consumernames.ListenerDurablePrefix):
		return StreamReadListener
	}
	return StreamReadService
}

func (t *streamReadTracker) observe(readAt time.Time, info *jetstream.ConsumerInfo) {
	kind := streamReadKind(info)
	if kind == "" {
		return
	}
	filters := info.Config.FilterSubjects
	if info.Config.FilterSubject != "" {
		filters = []string{info.Config.FilterSubject}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.consumers == nil {
		t.consumers = map[consumerLifetime]*consumerPosition{}
	}
	if readAt.After(t.readAt) {
		t.readAt = readAt
	}
	key := consumerLifetime{info.Name, info.Created.UnixNano()}
	position := t.consumers[key]
	if position == nil {
		position = &consumerPosition{kind: kind}
		first := consumerSpan{filters: slices.Clone(filters)}
		switch info.Config.DeliverPolicy {
		case jetstream.DeliverAllPolicy:
		case jetstream.DeliverByStartSequencePolicy:
			first.after = max(info.Config.OptStartSeq, 1) - 1
			first.through = first.after
		default:
			position.createdAt = info.Created
		}
		position.spans = []consumerSpan{first}
		t.consumers[key] = position
	}
	last := &position.spans[len(position.spans)-1]
	if !slices.Equal(last.filters, filters) {
		position.spans = append(position.spans, consumerSpan{filters: slices.Clone(filters), after: last.through, through: last.through})
		last = &position.spans[len(position.spans)-1]
	}
	last.through = max(last.through, info.Delivered.Stream)
	position.deliveries = max(position.deliveries, info.Delivered.Consumer)
	if readAt.After(position.readAt) {
		position.readAt = readAt
	}
	if position.base == nil && !readAt.Before(t.windowFrom) && info.Created.Before(t.windowFrom) {
		position.base = &jetstream.SequenceInfo{Consumer: info.Delivered.Consumer, Stream: info.Delivered.Stream}
	}
}

func (t *streamReadTracker) beginWindow(from time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.windowFrom = from
	for _, consumer := range t.consumers {
		consumer.base = nil
	}
}

func (t *streamReadTracker) through() time.Time {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.readAt
}

type spanReader struct {
	consumer *consumerPosition
	span     *consumerSpan
}

// filterIndex finds the values whose NATS filter takes a subject. Each session consumer has a
// wildcard filter of its own, so a wildcard is kept under the tokens before its first wildcard
// token, and a subject is compared only with the filters whose tokens it begins with.
type filterIndex[T any] struct {
	literal  map[string][]T
	wildcard map[string]map[string][]T
}

func newFilterIndex[T any]() filterIndex[T] {
	return filterIndex[T]{literal: map[string][]T{}, wildcard: map[string]map[string][]T{}}
}

func (x filterIndex[T]) add(filter string, value T) {
	at := 0
	for token := range strings.SplitSeq(filter, ".") {
		if token == "*" || token == ">" {
			under := strings.TrimSuffix(filter[:at], ".")
			if x.wildcard[under] == nil {
				x.wildcard[under] = map[string][]T{}
			}
			x.wildcard[under][filter] = append(x.wildcard[under][filter], value)
			return
		}
		at += len(token) + 1
	}
	x.literal[filter] = append(x.literal[filter], value)
}

func (x filterIndex[T]) matching(subject string) iter.Seq[T] {
	return func(yield func(T) bool) {
		for _, value := range x.literal[subject] {
			if !yield(value) {
				return
			}
		}
		for at := 0; at >= 0; {
			for filter, values := range x.wildcard[subject[:at]] {
				if !subjectMatches(filter, subject) {
					continue
				}
				for _, value := range values {
					if !yield(value) {
						return
					}
				}
			}
			next := strings.IndexByte(subject[min(at+1, len(subject)):], '.')
			if next < 0 {
				return
			}
			at += 1 + next
		}
	}
}

func (t *streamReadTracker) summarize(stored, all []StoredMessage) map[string]StreamReads {
	t.mu.Lock()
	defer t.mu.Unlock()
	readers := newFilterIndex[spanReader]()
	summary := map[string]StreamReads{StreamReadSession: {}, StreamReadListener: {}, StreamReadService: {}, StreamReadStandIn: {}}
	for _, consumer := range t.consumers {
		if !consumer.readAt.Before(t.windowFrom) {
			reads := summary[consumer.kind]
			reads.Consumers++
			summary[consumer.kind] = reads
		}
		for i := range consumer.spans {
			reader := spanReader{consumer, &consumer.spans[i]}
			filters := reader.span.filters
			if len(filters) == 0 {
				filters = []string{">"}
			}
			for _, filter := range filters {
				readers.add(filter, reader)
			}
		}
	}
	each := func(m StoredMessage, read func(*consumerPosition)) {
		seen := map[*consumerPosition]bool{}
		for r := range readers.matching(m.Subject) {
			if m.StreamSeq <= r.span.after || m.StreamSeq > r.span.through || m.StoredAt.Before(r.consumer.createdAt) || seen[r.consumer] {
				continue
			}
			seen[r.consumer] = true
			read(r.consumer)
		}
	}
	type size struct{ messages, bytes, atBase uint64 }
	firsts := make(map[*consumerPosition]size, len(t.consumers))
	for _, m := range all {
		each(m, func(consumer *consumerPosition) {
			first := firsts[consumer]
			first.messages++
			first.bytes += uint64(m.Bytes)
			if consumer.base != nil && m.StreamSeq <= consumer.base.Stream {
				first.atBase++
			}
			firsts[consumer] = first
		})
	}
	for _, m := range stored {
		each(m, func(consumer *consumerPosition) {
			reads := summary[consumer.kind]
			reads.Deliveries++
			reads.Bytes += uint64(m.Bytes)
			summary[consumer.kind] = reads
		})
	}
	for consumer, first := range firsts {
		if base := consumer.base; base != nil && base.Consumer > first.atBase {
			consumer.redelivered = max(consumer.redelivered, base.Consumer-first.atBase)
		}
		if consumer.readAt.Before(t.windowFrom) || consumer.deliveries <= first.messages+consumer.redelivered {
			continue
		}
		again := consumer.deliveries - first.messages - consumer.redelivered
		consumer.redelivered += again
		reads := summary[consumer.kind]
		reads.Deliveries += int(again)
		reads.Redelivered += int(again)
		reads.Bytes += uint64(math.Round(float64(again) * float64(first.bytes) / float64(first.messages)))
		summary[consumer.kind] = reads
	}
	return summary
}

func programStreamBytes(reads map[string]StreamReads) uint64 {
	return reads[StreamReadSession].Bytes + reads[StreamReadListener].Bytes + reads[StreamReadService].Bytes
}
