package fanouttest

import (
	"bytes"
	"cmp"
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
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/unanswered"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// ErrAnswer is the log's own failure of a load: it refused a message, took it for one it had, stored it
// at another number or gave no answer.
var ErrAnswer = errors.New("the log failed the load")

// LoadConfig is how Load writes a window. Shared is a log that others write to as well, so Load takes the numbers that
// it gives, and leaves the sessions' lists to the read service. AnswerWithin is how long the log's answer to one
// message can take, which is a minute where it is 0. Began, where it is not nil, hears when the window's first record
// is due, before that record goes out.
type LoadConfig struct {
	Shared       bool
	InFlight     int
	AnswerWithin time.Duration
	Standing     func(ctx context.Context, last uint64) error
	Began        func(at time.Time)
}

// Loaded is what Load wrote: the numbers of the log that the window took and, for each of its
// messages in order, the log number of its first set, which the other sets' follow. In a log that is Shared
// they need not follow it, so Seqs then holds the number of each set of each message. ListSeqs holds that of each
// set of each of the window's lists where the read service wrote them, and 0 for one that is not there. FirstLists holds
// each session's first entry in the log after the load began, and ListTimes when the log stored each of all entries, also
// past LastSeq. A record holds the entries themselves, and not these.
//
// Judge takes a Shared load for a play beside services, where no harness asks fan-out anything: only the log and the
// mailboxes tell what it did. Fan-out has not just started there, so the time before the window counts as the window
// does, but for CopyWithin.
type Loaded struct {
	Shared            bool                       `json:",omitempty"`
	ListSeqs          []uint64                   `json:",omitempty"`
	FirstLists        map[string]route.ListEntry `json:"-"`
	ListTimes         map[uint64]int64           `json:"-"`
	FirstSeq, LastSeq uint64
	Messages, Lists   int64
	Grown             int64
	Seconds           float64
	Seqs              []uint64
	Ended             time.Time
	Whole             bool
	Sent, Blocked     []int64
	Held              int64
	Refused, Repeated int64
	Began             time.Time
}

// EachSeq gives do the number of each message of a load of sets sets that has one, with the message's place in
// the window.
func (l *Loaded) EachSeq(sets int, do func(message, set int, seq uint64)) {
	if l.Shared {
		for i, seq := range l.Seqs {
			do(i/sets, i%sets, seq)
		}
		return
	}
	for i, first := range l.Seqs {
		for set := range sets {
			do(i, set, first+uint64(set))
		}
	}
}

// Load writes the window into the rig's log in order, with each publish acknowledged. A load that keeps
// the day's pace waits for no answer before its next message. No message is sent again, since that would
// change the order of the log: a refused one, or one with no answer, ends the load, and Load gives what
// it wrote until then beside the error. It writes the lists in force at the start, and then each message
// and list as many times as the arrangement has sets. In a Shared log the names of its messages end with the
// log's last number at its start, since the log remembers those of an earlier load for days.
// Envelope messages keep their stored size, source, subject, forwarding class and header names.
// Records with no source remain unreadable at their stored size; the capture also includes control
// objects that are not message envelopes.
func Load(ctx context.Context, conn *nats.Conn, w *Window, cfg LoadConfig) (*Loaded, error) {
	switch {
	case cfg.Shared && !w.Arrangement.NoConditions:
		return nil, fmt.Errorf("%s names the last number of a subject, which another writer can change", w.Arrangement.Name)
	case cfg.Shared:
		w = w.withoutLists()
	}
	if cfg.InFlight <= 0 {
		cfg.InFlight = 4096
	}
	if w.Arrangement.Paced {
		cfg.InFlight = max(cfg.InFlight, w.Arrangement.Sets*(len(w.Standing)+len(w.Records)))
	}
	cfg.AnswerWithin = cmp.Or(cfg.AnswerWithin, answerWithin)
	js, err := jetstream.New(conn, jetstream.WithPublishAsyncMaxPending(cfg.InFlight), jetstream.WithPublishAsyncTimeout(cfg.AnswerWithin))
	if err != nil {
		return nil, err
	}
	starting, stop := context.WithTimeout(ctx, answerWithin)
	defer stop()
	log, err := openRead(starting, js, bus.Stream)
	if err != nil {
		return nil, err
	}
	if !cfg.Shared {
		if err := awaitLists(ctx, js); err != nil {
			return nil, err
		}
	}
	info, err := log.state(ctx)
	if err != nil {
		return nil, err
	}
	l := newLoader(ctx, js, w, cfg, info.State.LastSeq)
	if cfg.Shared {
		l.share()
	}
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
	l.began = cfg.Began
	err = l.records()
	l.loaded.Ended, l.loaded.Whole, l.loaded.Held = time.Now(), err == nil, l.blocked.Nanoseconds()
	if err != nil && !errors.Is(err, jetstream.ErrAsyncPublishTimeout) {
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
	within   time.Duration
	queue    []jetstream.PubAckFuture
	lastOn   map[string]uint64
	writes   map[string]string
	sessions map[string]bool
	pad      []byte
	blocked  time.Duration
	named    string
	loaded   *Loaded
	began    func(at time.Time)
}

func newLoader(ctx context.Context, js jetstream.JetStream, w *Window, cfg LoadConfig, last uint64) *loader {
	l := &loader{ctx: ctx, js: js, w: w, inFlight: cfg.InFlight, within: cfg.AnswerWithin, lastOn: map[string]uint64{}, writes: map[string]string{},
		sessions: map[string]bool{}, pad: bytes.Repeat([]byte{'x'}, 2<<20), loaded: &Loaded{FirstSeq: last + 1, LastSeq: last}}
	for _, session := range w.Sessions {
		l.sessions[session] = true
	}
	return l
}

func (l *loader) share() {
	l.named = "-" + strconv.FormatUint(l.loaded.LastSeq, 36)
	l.loaded.Shared, l.loaded.FirstSeq = true, 0
}

func (l *loader) id(seq uint64, set int) string {
	return messageID(seq, set, l.w.Arrangement.Sets) + l.named
}

func (l *loader) next() (seq uint64, text string) {
	if l.loaded.Shared {
		return l.loaded.LastSeq + 1, fmt.Sprintf("%d or a later one", l.loaded.LastSeq+1)
	}
	seq = l.loaded.LastSeq - uint64(len(l.queue)-1)
	return seq, strconv.FormatUint(seq, 10)
}

func (l *loader) standing() error {
	for _, list := range l.w.Standing {
		if err := l.list(list); err != nil {
			return err
		}
	}
	return nil
}

func (l *loader) records() error {
	l.loaded.Began = time.Now()
	if l.began != nil {
		l.began(l.loaded.Began)
	}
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
		case <-time.After(l.within):
			return l.answered(future, nil, jetstream.ErrAsyncPublishTimeout)
		case <-l.ctx.Done():
			return l.ctx.Err()
		}
	}
	return nil
}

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
	next, want := l.next()
	if errors.Is(err, jetstream.ErrAsyncPublishTimeout) {
		return fmt.Errorf("%w: no answer in %s to %s, which would be its number %s: %w", ErrAnswer, l.within, future.Msg().Subject, want, err)
	}
	l.queue = l.queue[1:]
	switch {
	case err != nil:
		l.loaded.Refused++
		return fmt.Errorf("%w: it refused %s, which would be its number %s: %w", ErrAnswer, future.Msg().Subject, want, err)
	case ack.Duplicate:
		l.loaded.Repeated++
		return fmt.Errorf("%w: it took %s, which would be its number %s, for the message at %d", ErrAnswer, future.Msg().Subject, want, ack.Sequence)
	case ack.Stream != bus.Stream || ack.Sequence < next || ack.Sequence > next && !l.loaded.Shared:
		return fmt.Errorf("%w: it stored %s at %s %d, want %s %s", ErrAnswer, future.Msg().Subject, ack.Stream, ack.Sequence, bus.Stream, want)
	}
	l.writeDown(future, ack.Sequence)
	return nil
}

func (l *loader) writeDown(future jetstream.PubAckFuture, seq uint64) {
	if !l.loaded.Shared {
		return
	}
	if l.loaded.FirstSeq == 0 {
		l.loaded.FirstSeq = seq
	}
	l.loaded.LastSeq = seq
	if future.Msg().Header.Get(FixtureListWriteHeader) == "" {
		l.loaded.Seqs = append(l.loaded.Seqs, seq)
	}
}

func (l *loader) countRest() {
	until := time.After(restWithin)
	for _, future := range l.queue {
		select {
		case ack := <-future.Ok():
			if ack.Duplicate {
				l.loaded.Repeated++
			} else if l.loaded.Refused+l.loaded.Repeated == 0 {
				l.writeDown(future, ack.Sequence)
			}
		case err := <-future.Err():
			if errors.Is(err, jetstream.ErrAsyncPublishTimeout) {
				return
			}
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
	if !l.loaded.Shared {
		l.loaded.LastSeq++
		l.lastOn[msg.Subject] = l.loaded.LastSeq
	}
	return nil
}

func (l *loader) list(list ReplayList) error {
	for set := range l.w.Arrangement.Sets {
		of, err := l.w.ListIn(set, list)
		if err != nil {
			return err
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
		of, id := m, l.id(m.Seq, set)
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
		if set == 0 && !l.loaded.Shared {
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

func (l *loader) checkHeaders() error {
	a := l.w.Arrangement
	seen := map[string]bool{}
	for _, r := range l.w.Records {
		if r.Message == nil {
			continue
		}
		for set := range a.Sets {
			header, err := dayHeader(*r.Message, l.id(r.Message.Seq, set), 1, a.NoConditions)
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

const (
	answerWithin = time.Minute
	restWithin   = 5 * time.Second
)

const (
	listsPoll                                  = 50 * time.Millisecond
	expectedStreamMismatch jetstream.ErrorCode = 10060
)

func awaitLists(ctx context.Context, js jetstream.JetStream) error {
	for {
		_, err := unanswered.Ask(ctx, js.Options().DefaultTimeout, func(ctx context.Context) (*jetstream.PubAck, error) {
			return js.Publish(ctx, native.SessionListPrefix+"load", nil, jetstream.WithExpectStream(bus.Stream+"_OTHER"), jetstream.WithRetryAttempts(0))
		})
		var refused *jetstream.APIError
		switch {
		case errors.As(err, &refused) && refused.ErrorCode == expectedStreamMismatch:
			return nil
		case !unanswered.Is(err):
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
	expectedPrefix      = "Nats-Expected-"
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

func dispatchEvent(topic string) (string, error) {
	rest, ofDispatch := strings.CutPrefix(topic, "notifications.dispatch.")
	tokens, project, typeAt := strings.Split(rest, "."), "", 3
	if _, legacy, _ := contracts.IssueEventKey(topic); legacy || tokens[0] == "project" {
		typeAt = 2
	}
	if ofDispatch && len(tokens) >= typeAt {
		project, _, _ = contracts.SubjectProject(topic)
	}
	if project == "" || project == contracts.NoProject {
		return "", nil
	}
	kind, payload := strings.Join(tokens[typeAt:], "."), map[string]string{}
	event := map[string]any{"id": 1, "type": kind, "issue_key": nil, "project": project, "actor": map[string]string{"kind": "user", "id": "alex"}, "payload": payload}
	if tokens[0] == "issue" || tokens[0] == "record" {
		event["issue_key"] = tokens[typeAt-1]
		if second := contracts.DispatchSecondIssueField(kind); second != "" {
			payload[second] = tokens[typeAt-1]
		}
	}
	encoded, err := json.Marshal(event)
	return string(encoded), err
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
	if m.Source == "dispatch" {
		var err error
		if envelope.Payload, err = dispatchEvent(m.Subject); err != nil {
			return nil, false, err
		}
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
