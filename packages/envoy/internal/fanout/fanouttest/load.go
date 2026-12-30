package fanouttest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// LoadConfig is how Load writes a window.
type LoadConfig struct {
	// InFlight is how many messages wait for the log's answer at a time, for a load that does not keep the
	// day's pace.
	InFlight int
	// Standing is called once the lists in force at the window's start are stored, and before its first
	// message, with the log's last number.
	Standing func(ctx context.Context, last uint64) error
}

// Loaded is what Load wrote: the numbers of the log that the window took and, for each of its
// messages in order, the log number of its first set, which the other sets' follow.
type Loaded struct {
	FirstSeq, LastSeq uint64
	Messages, Lists   int64
	Grown             int64
	Seconds           float64
	Seqs              []uint64
	// Ended is when the log had stored the last message, or when an error ended the load.
	Ended time.Time
	// Sent is when the last set of each message was written, in nanoseconds after Began.
	Sent []int64
	// Began is when the messages started, at the window's Start for a load that keeps the day's pace.
	Began time.Time
}

// Load writes the window into the rig's log in order, with each publish acknowledged. A load that keeps
// the day's pace waits for no answer before its next message. No message is sent again, since that would
// change the order of the log: a refused one, or one with no answer, ends the load, and Load gives what
// it wrote until then beside the error. It writes the lists in force at the start, and then each message
// and list as many times as the arrangement has sets.
// Envelope messages keep their stored size, source, subject, forwarding class and header names.
// Records with no source remain unreadable at their stored size; the capture also includes control
// objects that are not message envelopes.
func Load(ctx context.Context, conn *nats.Conn, w *Window, cfg LoadConfig) (*Loaded, error) {
	if cfg.InFlight <= 0 {
		cfg.InFlight = 4096
	}
	if w.Arrangement.Paced {
		cfg.InFlight = max(cfg.InFlight, w.Arrangement.Sets*(len(w.Standing)+len(w.Records)))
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
	l := newLoader(ctx, js, w, cfg.InFlight, info.State.LastSeq)
	if err := l.standing(); err != nil {
		return nil, err
	}
	if cfg.Standing != nil {
		if err := l.settle(0); err != nil {
			return nil, err
		}
		if err := cfg.Standing(ctx, l.loaded.LastSeq); err != nil {
			return nil, err
		}
	}
	err = l.records()
	l.loaded.Ended = time.Now()
	l.loaded.Seconds = l.loaded.Ended.Sub(l.loaded.Began).Seconds()
	return l.loaded, err
}

type loader struct {
	ctx      context.Context
	js       jetstream.JetStream
	w        *Window
	inFlight int
	queue    []jetstream.PubAckFuture
	lastOn   map[string]uint64
	writes   map[string]string
	sessions map[string]bool
	pad      []byte
	loaded   *Loaded
}

func newLoader(ctx context.Context, js jetstream.JetStream, w *Window, inFlight int, last uint64) *loader {
	l := &loader{ctx: ctx, js: js, w: w, inFlight: inFlight, lastOn: map[string]uint64{}, writes: map[string]string{},
		sessions: map[string]bool{}, pad: bytes.Repeat([]byte{'x'}, 2<<20), loaded: &Loaded{FirstSeq: last + 1, LastSeq: last}}
	for _, session := range w.Sessions {
		l.sessions[session] = true
	}
	return l
}

func (l *loader) standing() error {
	for _, list := range l.w.Standing {
		if err := l.list(list); err != nil {
			return err
		}
	}
	return nil
}

// records writes the window's messages and lists, each at its own time where the arrangement keeps the
// day's pace, and returns once the log stored them all.
func (l *loader) records() error {
	l.loaded.Began = time.Now()
	for _, r := range l.w.Records {
		if l.w.Arrangement.Paced {
			var at time.Time
			if r.List != nil {
				at = r.List.Time
			} else {
				at = r.Message.Time
			}
			select {
			case <-time.After(time.Until(l.loaded.Began.Add(at.Sub(l.w.Start)))):
			case <-l.ctx.Done():
				return l.ctx.Err()
			}
		}
		var err error
		if r.List != nil {
			err = l.list(*r.List)
		} else {
			err = l.message(*r.Message)
		}
		if err != nil {
			return err
		}
	}
	return l.settle(0)
}

// settle takes the log's answers in order until at most keep are open, and waits for them.
func (l *loader) settle(keep int) error {
	for len(l.queue) > keep {
		future := l.queue[0]
		select {
		case ack := <-future.Ok():
			if err := l.answered(future, ack, nil); err != nil {
				return err
			}
		case err := <-future.Err():
			return l.answered(future, nil, err)
		case <-time.After(answerWithin):
			return fmt.Errorf("the log gave no answer in %s to %s, which would be its number %d", answerWithin, future.Msg().Subject, l.loaded.LastSeq-uint64(len(l.queue)-1))
		case <-l.ctx.Done():
			return l.ctx.Err()
		}
	}
	return nil
}

// collect takes the answers that are there, and waits for none.
func (l *loader) collect() error {
	for len(l.queue) > 0 {
		future := l.queue[0]
		select {
		case ack := <-future.Ok():
			if err := l.answered(future, ack, nil); err != nil {
				return err
			}
		case err := <-future.Err():
			return l.answered(future, nil, err)
		default:
			return nil
		}
	}
	return nil
}

func (l *loader) answered(future jetstream.PubAckFuture, ack *jetstream.PubAck, err error) error {
	want := l.loaded.LastSeq - uint64(len(l.queue)-1)
	if err != nil {
		return fmt.Errorf("the log refused %s, which would be its number %d: %w", future.Msg().Subject, want, err)
	}
	if ack.Stream != bus.Stream || ack.Sequence != want {
		return fmt.Errorf("the log stored %s at %s %d, want %s %d", future.Msg().Subject, ack.Stream, ack.Sequence, bus.Stream, want)
	}
	l.queue = l.queue[1:]
	return nil
}

func (l *loader) send(msg *nats.Msg) error {
	if err := l.settle(l.inFlight - 1); err != nil {
		return err
	}
	if err := l.collect(); err != nil {
		return err
	}
	future, err := l.js.PublishMsgAsync(msg, jetstream.WithRetryAttempts(0))
	if err != nil {
		return fmt.Errorf("publish %s: %w", msg.Subject, err)
	}
	l.queue = append(l.queue, future)
	l.loaded.LastSeq++
	l.lastOn[msg.Subject] = l.loaded.LastSeq
	return nil
}

func (l *loader) list(list ReplayList) error {
	sets := l.w.Arrangement.Sets
	for set := range sets {
		of := ReplayList{Session: SetName(list.Session, set, sets), Kind: list.Kind, Topics: make([]string, len(list.Topics))}
		for i, topic := range list.Topics {
			var err error
			if of.Topics[i], err = l.subject(topic, set); err != nil {
				return fmt.Errorf("a topic of %s: %w", list.Session, err)
			}
		}
		l.loaded.Lists++
		write := fmt.Sprintf("%032x", l.loaded.Lists)
		msg, err := listMessage(of, write, l.writes[of.Session])
		if err != nil {
			return err
		}
		l.writes[of.Session] = write
		if err := l.send(msg); err != nil {
			return err
		}
	}
	return nil
}

func (l *loader) message(m ReplayMessage) error {
	sets := l.w.Arrangement.Sets
	for set := range sets {
		of, id := m, "pace-"+strconv.FormatUint(m.Seq, 10)
		if sets > 1 {
			id = "p" + strconv.Itoa(set) + "-" + strconv.FormatUint(m.Seq, 10)
		}
		var err error
		if of.Subject, err = l.subject(m.Subject, set); err != nil {
			return fmt.Errorf("message %d: %w", m.Seq, err)
		}
		msg, grown, err := dayMessage(of, id, l.lastOn[of.Subject], l.pad)
		if err != nil {
			return err
		}
		if msg.Header.Get(native.HeaderNatsExpectedLastSubjectSequence) != "" {
			if l.w.Arrangement.NoConditions {
				msg.Header.Set(native.HeaderNatsExpectedLastSubjectSequence, "")
			} else if last := l.lastOn[of.Subject]; !l.w.Arrangement.Paced && last != 0 {
				if err := l.settle(int(l.loaded.LastSeq - last)); err != nil {
					return err
				}
			}
		}
		if grown {
			l.loaded.Grown++
		}
		if err := l.send(msg); err != nil {
			return err
		}
		if set == 0 {
			l.loaded.Seqs = append(l.loaded.Seqs, l.loaded.LastSeq)
		}
	}
	l.loaded.Messages++
	l.loaded.Sent = append(l.loaded.Sent, time.Since(l.loaded.Began).Nanoseconds())
	return nil
}

func (l *loader) subject(subject string, set int) (string, error) {
	return setSubject(subject, set, l.w.Arrangement.Sets, func(token string) bool { return l.sessions[token] })
}

// answerWithin is far above the time in which a server that runs answers a write.
const answerWithin = time.Minute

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

func dayMessage(m ReplayMessage, id string, last uint64, pad []byte) (*nats.Msg, bool, error) {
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
			msg.Header.Set(name, strconv.FormatUint(last, 10))
		case bus.KeptSinceHeader:
			msg.Header.Set(name, strconv.FormatInt(m.Time.UnixMilli(), 10))
		default:
			return nil, false, fmt.Errorf("message %d has header %s, which the loader cannot make", m.Seq, name)
		}
	}
	return msg, false, nil
}
