package fanouttest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// ErrAnswer is the log's own failure of a load: it refused a message, took it for one it had, stored it
// at another number or gave no answer.
var ErrAnswer = errors.New("the log failed the load")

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
	// Ended is when the log had stored the last message, or when an error ended the load, and Whole says
	// that none did.
	Ended time.Time
	Whole bool
	// Sent is when the last set of each message was written, in nanoseconds after Began, and Blocked how
	// many nanoseconds the client's publish calls had taken since the message before it.
	Sent, Blocked []int64
	// Held is how many nanoseconds the publish calls had taken since the last message in Sent when the load
	// ended.
	Held int64
	// Refused and Repeated are how many messages the log refused, and how many it took for ones it had.
	Refused, Repeated int64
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
	if err := l.checkHeaders(); err != nil {
		return nil, err
	}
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
	l.loaded.Ended, l.loaded.Whole, l.loaded.Held = time.Now(), err == nil, l.blocked.Nanoseconds()
	if err != nil {
		l.countRest()
	}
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
	blocked  time.Duration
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
			return fmt.Errorf("%w: no answer in %s to %s, which would be its number %d", ErrAnswer, answerWithin, future.Msg().Subject, l.loaded.LastSeq-uint64(len(l.queue)-1))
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
	l.queue = l.queue[1:]
	switch {
	case err != nil:
		l.loaded.Refused++
		return fmt.Errorf("%w: it refused %s, which would be its number %d: %w", ErrAnswer, future.Msg().Subject, want, err)
	case ack.Duplicate:
		l.loaded.Repeated++
		return fmt.Errorf("%w: it took %s, which would be its number %d, for the message at %d", ErrAnswer, future.Msg().Subject, want, ack.Sequence)
	case ack.Stream != bus.Stream || ack.Sequence != want:
		return fmt.Errorf("%w: it stored %s at %s %d, want %s %d", ErrAnswer, future.Msg().Subject, ack.Stream, ack.Sequence, bus.Stream, want)
	}
	return nil
}

// countRest counts the refused and repeated messages among those still without an answer when the load
// failed.
func (l *loader) countRest() {
	until := time.After(restWithin)
	for _, future := range l.queue {
		select {
		case ack := <-future.Ok():
			if ack.Duplicate {
				l.loaded.Repeated++
			}
		case <-future.Err():
			l.loaded.Refused++
		case <-until:
			return
		}
	}
}

func (l *loader) send(msg *nats.Msg) error {
	if err := l.settle(l.inFlight - 1); err != nil {
		return err
	}
	if err := l.collect(); err != nil {
		return err
	}
	began := time.Now()
	future, err := l.js.PublishMsgAsync(msg, jetstream.WithRetryAttempts(0))
	l.blocked += time.Since(began)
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
		of, id := m, messageID(m.Seq, set, sets)
		var err error
		if of.Subject, err = l.subject(m.Subject, set); err != nil {
			return fmt.Errorf("message %d: %w", m.Seq, err)
		}
		msg, grown, err := dayMessage(of, id, l.lastOn[of.Subject], l.w.Arrangement.NoConditions, l.pad)
		if err != nil {
			return err
		}
		if last := l.lastOn[of.Subject]; last != 0 && !l.w.Arrangement.Paced && msg.Header.Get(native.HeaderNatsExpectedLastSubjectSequence) != "" {
			if err := l.settle(int(l.loaded.LastSeq - last)); err != nil {
				return err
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
	l.loaded.Blocked = append(l.loaded.Blocked, l.blocked.Nanoseconds())
	l.blocked = 0
	return nil
}

func messageID(seq uint64, set, sets int) string {
	if sets == 1 {
		return "pace-" + strconv.FormatUint(seq, 10)
	}
	return "p" + strconv.Itoa(set) + "-" + strconv.FormatUint(seq, 10)
}

// checkHeaders refuses a window with two messages of one Nats-Msg-Id, of which the log would store only
// one, and a load without conditions with a message that carries one.
func (l *loader) checkHeaders() error {
	a := l.w.Arrangement
	seen := map[string]bool{}
	for _, r := range l.w.Records {
		if r.Message == nil {
			continue
		}
		for set := range a.Sets {
			header, err := dayHeader(*r.Message, messageID(r.Message.Seq, set, a.Sets), 1, a.NoConditions)
			if err != nil {
				return err
			}
			if id := header.Get(native.HeaderNatsMsgID); id != "" {
				if seen[id] {
					return fmt.Errorf("the load holds two messages with the Nats-Msg-Id %s", id)
				}
				seen[id] = true
			}
			for name := range header {
				if a.NoConditions && strings.HasPrefix(name, expectedPrefix) && name != jetstream.ExpectedStreamHeader && header.Get(name) != "" {
					return fmt.Errorf("message %d carries the condition %s: %s", r.Message.Seq, name, header.Get(name))
				}
			}
		}
	}
	return nil
}

func (l *loader) subject(subject string, set int) (string, error) {
	return setSubject(subject, set, l.w.Arrangement.Sets, func(token string) bool { return l.sessions[token] })
}

// answerWithin is far above the time in which a server that runs answers a write, and restWithin how
// long the answers still open when a load failed are waited for.
const (
	answerWithin = time.Minute
	restWithin   = 5 * time.Second
)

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

const (
	deadLetterKeyPrefix = "envoy.dead-letter."
	// expectedPrefix starts the names of the headers by which the log compares what it holds.
	expectedPrefix = "Nats-Expected-"
)

func dayHeader(m ReplayMessage, id string, last uint64, noConditions bool) (nats.Header, error) {
	header := nats.Header{}
	for _, name := range m.HeaderNames {
		switch {
		case name == native.HeaderNatsMsgID:
			header.Set(name, id)
		case name == jetstream.ExpectedStreamHeader:
			header.Set(name, bus.Stream)
		case noConditions && strings.HasPrefix(name, expectedPrefix):
			header.Set(name, "")
		case name == native.HeaderNatsExpectedLastSubjectSequence:
			header.Set(name, strconv.FormatUint(last, 10))
		case name == bus.KeptSinceHeader:
			header.Set(name, strconv.FormatInt(m.Time.UnixMilli(), 10))
		default:
			return nil, fmt.Errorf("message %d has header %s, which the loader cannot make", m.Seq, name)
		}
	}
	return header, nil
}

func dayMessage(m ReplayMessage, id string, last uint64, noConditions bool, pad []byte) (*nats.Msg, bool, error) {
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
	header, err := dayHeader(m, id, last, noConditions)
	if err != nil {
		return nil, false, err
	}
	msg.Header = header
	return msg, false, nil
}
