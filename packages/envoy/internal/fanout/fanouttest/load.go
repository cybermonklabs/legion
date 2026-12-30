package fanouttest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// LoadConfig bounds what Load writes.
type LoadConfig struct {
	Until    time.Duration
	InFlight int
}

// Loaded is what Load wrote: the log's numbers that the replay took and, for each message of the
// day in log order, its stored time in the day and its number in the rig's log, and the sessions
// the listener had for it.
type Loaded struct {
	Header            ReplayHeader
	End               time.Time
	FirstSeq, LastSeq uint64
	Messages, Lists   int64
	Grown             int64
	Seconds           float64
	Times             []int64
	Seqs              []uint64
	ToStart           []int32
	To                []int32
}

var errLoaded = errors.New("loaded up to the bound")

// Load writes the replay into the rig's log in order, with each publish acknowledged. Fixture
// list entries precede the messages they govern. Envelope messages keep their stored size, source,
// subject, forwarding class and header names. Records with no source remain unreadable at their
// stored size; the capture also includes control objects that are not message envelopes.
func Load(ctx context.Context, conn *nats.Conn, replay io.Reader, cfg LoadConfig) (*Loaded, error) {
	if cfg.InFlight <= 0 {
		cfg.InFlight = 4096
	}
	js, err := jetstream.New(conn, jetstream.WithPublishAsyncMaxPending(cfg.InFlight))
	if err != nil {
		return nil, err
	}
	log, err := js.Stream(ctx, bus.Stream)
	if err != nil {
		return nil, err
	}
	if err := awaitLists(ctx, js); err != nil {
		return nil, err
	}
	info, err := log.Info(ctx)
	if err != nil {
		return nil, err
	}
	loaded := &Loaded{FirstSeq: info.State.LastSeq + 1, LastSeq: info.State.LastSeq, ToStart: []int32{0}}
	began := time.Now()
	lastOn := map[string]uint64{}
	var queue []jetstream.PubAckFuture
	var cutoff int64
	settle := func(keep int) error {
		for len(queue) > keep {
			future := queue[0]
			queue = queue[1:]
			select {
			case ack := <-future.Ok():
				want := loaded.LastSeq - uint64(len(queue))
				if ack.Stream != bus.Stream || ack.Sequence != want {
					return fmt.Errorf("the log stored %s at %s %d, want %s %d", future.Msg().Subject, ack.Stream, ack.Sequence, bus.Stream, want)
				}
			case err := <-future.Err():
				return fmt.Errorf("publish %s: %w", future.Msg().Subject, err)
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	}
	send := func(msg *nats.Msg) error {
		if err := settle(cfg.InFlight - 1); err != nil {
			return err
		}
		future, err := js.PublishMsgAsync(msg, jetstream.WithRetryAttempts(0))
		if err != nil {
			return fmt.Errorf("publish %s: %w", msg.Subject, err)
		}
		queue = append(queue, future)
		loaded.LastSeq++
		lastOn[msg.Subject] = loaded.LastSeq
		return nil
	}
	pad := bytes.Repeat([]byte{'x'}, 2<<20)
	writes := map[string]string{}
	header, _, err := ReadReplay(replay, func(r ReplayRecord) error {
		switch {
		case r.Header != nil:
			if cfg.Until > 0 {
				cutoff = r.Header.From.Add(cfg.Until).UnixNano()
			}
			return nil
		case r.List != nil:
			if cutoff != 0 && r.List.Time.UnixNano() >= cutoff {
				return nil
			}
			write := fmt.Sprintf("%032x", loaded.Lists+1)
			msg, err := listMessage(*r.List, write, writes[r.List.Session])
			if err != nil {
				return err
			}
			writes[r.List.Session] = write
			loaded.Lists++
			return send(msg)
		default:
			m := *r.Message
			if cutoff != 0 && m.Time.UnixNano() >= cutoff {
				return errLoaded
			}
			msg, grown, err := dayMessage(m, lastOn, pad)
			if err != nil {
				return err
			}
			if last := lastOn[m.Subject]; last != 0 && msg.Header.Get(native.HeaderNatsExpectedLastSubjectSequence) != "" {
				if err := settle(int(loaded.LastSeq - last)); err != nil {
					return err
				}
			}
			if grown {
				loaded.Grown++
			}
			if err := send(msg); err != nil {
				return err
			}
			loaded.Messages++
			loaded.Times = append(loaded.Times, m.Time.UnixNano())
			loaded.Seqs = append(loaded.Seqs, loaded.LastSeq)
			loaded.To = append(loaded.To, m.To...)
			loaded.ToStart = append(loaded.ToStart, int32(len(loaded.To)))
			return nil
		}
	})
	if err != nil && !errors.Is(err, errLoaded) {
		return nil, err
	}
	if err := settle(0); err != nil {
		return nil, err
	}
	loaded.Header = header
	loaded.End = header.To
	if cfg.Until > 0 && header.From.Add(cfg.Until).Before(header.To) {
		loaded.End = header.From.Add(cfg.Until)
	}
	loaded.Seconds = time.Since(began).Seconds()
	return loaded, nil
}

const (
	listsPoll                                  = 50 * time.Millisecond
	expectedStreamMismatch jetstream.ErrorCode = 10060
)

// awaitLists returns once the log answers a session's list published on js, with a publish that
// names another stream, which the log refuses and does not store. MakeStores adds the lists'
// subjects last, and a server that has not heard of a new subject answers that nobody takes it. The
// client library would publish such a message again later, behind the ones that followed it.
func awaitLists(ctx context.Context, js jetstream.JetStream) error {
	for {
		_, err := js.Publish(ctx, native.SessionListPrefix+"load", nil, jetstream.WithExpectStream(bus.Stream+"_OTHER"), jetstream.WithRetryAttempts(0))
		var refused *jetstream.APIError
		switch {
		case errors.As(err, &refused) && refused.ErrorCode == expectedStreamMismatch:
			return nil
		case !errors.Is(err, jetstream.ErrNoStreamResponse):
			return fmt.Errorf("ask whether %s takes a session's list: %w", bus.Stream, err)
		}
		select {
		case <-time.After(listsPoll):
		case <-ctx.Done():
			return fmt.Errorf("%s takes no session's list: %w", bus.Stream, ctx.Err())
		}
	}
}

func listMessage(list ReplayList, write, before string) (*nats.Msg, error) {
	body, err := json.Marshal(FixtureListEntry{Session: list.Session, Kind: list.Kind, Topics: list.Topics, Context: FixtureContext(list.Session), Change: 1, WriteBefore: before})
	if err != nil {
		return nil, err
	}
	msg := nats.NewMsg(native.SessionListPrefix + list.Session)
	msg.Header.Set(FixtureListWriteHeader, write)
	msg.Data = body
	return msg, nil
}

const deadLetterKeyPrefix = "envoy.dead-letter."

func dayMessage(m ReplayMessage, lastOn map[string]uint64, pad []byte) (*nats.Msg, bool, error) {
	id := "pace-" + strconv.FormatUint(m.Seq, 10)
	envelope := listenerwire.Envelope{EventID: id, Source: m.Source, SourceEventID: id, Topic: m.Subject, DedupeKey: id, IssuedAt: m.Time.UnixMilli(), PayloadSummary: "x", TraceID: id}
	switch m.RoleForward {
	case "":
	case "role":
		envelope.Topic = contracts.RoleTopicPrefix + "pace"
	default:
		envelope.Topic = "notifications.pace.forward"
	}
	if m.DeadLetter {
		envelope.DedupeKey = deadLetterKeyPrefix + id
	}
	var data []byte
	if m.Source == "" {
		if m.DataBytes < 0 {
			return nil, false, fmt.Errorf("message %d has negative stored size %d", m.Seq, m.DataBytes)
		}
		data = bytes.Repeat([]byte{'x'}, m.DataBytes)
	} else {
		encoded, err := json.Marshal(envelope)
		if err != nil {
			return nil, false, err
		}
		if len(encoded) > m.DataBytes {
			return nil, false, fmt.Errorf("message %d needs %d envelope bytes at its stored size %d", m.Seq, len(encoded), m.DataBytes)
		}
		summary := []byte(`"payload_summary":"`)
		at := bytes.Index(encoded, summary) + len(summary)
		padding := m.DataBytes - len(encoded)
		data = make([]byte, m.DataBytes)
		copy(data, encoded[:at])
		copy(data[at:at+padding], pad[:padding])
		copy(data[at+padding:], encoded[at:])
	}
	msg := nats.NewMsg(m.Subject)
	msg.Data = data
	for _, name := range m.HeaderNames {
		switch name {
		case native.HeaderNatsMsgID:
			msg.Header.Set(name, id)
		case jetstream.ExpectedStreamHeader:
			msg.Header.Set(name, bus.Stream)
		case native.HeaderNatsExpectedLastSubjectSequence:
			msg.Header.Set(name, strconv.FormatUint(lastOn[m.Subject], 10))
		case bus.KeptSinceHeader:
			msg.Header.Set(name, strconv.FormatInt(m.Time.UnixMilli(), 10))
		default:
			return nil, false, fmt.Errorf("message %d has header %s, which the loader cannot make", m.Seq, name)
		}
	}
	return msg, false, nil
}
