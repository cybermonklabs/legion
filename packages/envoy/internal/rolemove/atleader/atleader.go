// Package atleader reads a stream at its leader, and writes on a condition. Both sides of a move use it, without a
// consumer. After an election a former leader can still answer for a moment, so a caller that needs what it wrote looks
// for it in the answers.
package atleader

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/rolemove"
)

// AnswerLimit is how long a question waits for its answer, and a write for the word that it is stored. A mover that
// waits longer learns too late that its stop has lasted too long, and nobody serves the group in a stop. A whole reading
// has no limit, since the first one asks for every message of a log.
const AnswerLimit = 10 * time.Second

const (
	readTry   = 250 * time.Millisecond
	readPause = 2 * time.Millisecond
	lastWrite = time.Second
)

// Request sends a message and waits for its answer.
type Request func(ctx context.Context, message *nats.Msg) (*nats.Msg, error)

// On is the Request on conn. It sends a message once.
func On(conn *nats.Conn) Request {
	return func(ctx context.Context, message *nats.Msg) (*nats.Msg, error) {
		return bus.RequestConfirmedMsgOnConn(ctx, conn, message)
	}
}

// Stream is a stream that is asked at its leader.
type Stream struct {
	Request Request
	Name    string
}

// Found is a stored message.
type Found struct {
	Subject string
	Seq     uint64
	At      time.Time
	Header  nats.Header
	Data    []byte
}

// State is what the leader counts. Subjects has the number of messages for each subject that was asked for.
type State struct {
	Messages uint64            `json:"messages"`
	First    uint64            `json:"first_seq"`
	Last     uint64            `json:"last_seq"`
	LastAt   time.Time         `json:"last_ts"`
	Subjects map[string]uint64 `json:"subjects"`
	Metadata map[string]string `json:"-"`
	Servers  int               `json:"-"`
	Now      time.Time         `json:"-"`
}

type answer struct {
	Error  *nats.APIError `json:"error"`
	Total  int            `json:"total"`
	Now    time.Time      `json:"ts"`
	State  *State         `json:"state"`
	Config struct {
		Metadata map[string]string `json:"metadata"`
	} `json:"config"`
	Cluster struct {
		Replicas []struct{} `json:"replicas"`
	} `json:"cluster"`
	Message *struct {
		Subject string    `json:"subject"`
		Seq     uint64    `json:"seq"`
		Header  []byte    `json:"hdrs"`
		Data    []byte    `json:"data"`
		Time    time.Time `json:"time"`
	} `json:"message"`
}

func refusedAs(err error, code nats.ErrorCode) bool {
	refused, ok := errors.AsType[*nats.APIError](err)
	return ok && refused.ErrorCode == code
}

// NoMessage says that the leader has no such message, or cannot read it: its answer is the same for both.
func NoMessage(err error) bool { return refusedAs(err, nats.JSErrCodeMessageNotFound) }

// NoStream says that the servers have no such stream.
func NoStream(err error) bool { return refusedAs(err, nats.JSErrCodeStreamNotFound) }

// Pause waits for a moment before the next question, or for the end of ctx.
func Pause(ctx context.Context) error {
	wait := time.NewTimer(readPause)
	defer wait.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-wait.C:
		return nil
	}
}

// Patience is how long a caller looks for what a leader has to show, as its own last write. It begins with the first
// look in vain, and lasts as long as a question waits for its answer.
type Patience struct{ ends time.Time }

// Pause waits for a moment before the next look. It fails at the end of ctx, and once the patience is over.
func (p *Patience) Pause(ctx context.Context) error {
	now := time.Now()
	switch {
	case p.ends.IsZero():
		p.ends = now.Add(AnswerLimit)
	case now.After(p.ends):
		return context.DeadlineExceeded
	}
	return Pause(ctx)
}

func (s Stream) ask(ctx context.Context, verb string, question any) (answer, error) {
	body, err := json.Marshal(question)
	if err != nil {
		return answer{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, AnswerLimit)
	defer cancel()
	for {
		said, err := s.askOnce(ctx, verb, body)
		if err == nil || NoMessage(err) || NoStream(err) || errors.Is(err, bus.ErrPublishDenied) {
			return said, err
		}
		if Pause(ctx) != nil {
			return answer{}, fmt.Errorf("ask the leader of %s: %w", s.Name, err)
		}
	}
}

func (s Stream) askOnce(ctx context.Context, verb string, body []byte) (answer, error) {
	ctx, cancel := context.WithTimeout(ctx, readTry)
	defer cancel()
	reply, err := s.Request(ctx, &nats.Msg{Subject: "$JS.API.STREAM." + verb + "." + s.Name, Data: body})
	if err != nil {
		return answer{}, err
	}
	var said answer
	if err := json.Unmarshal(reply.Data, &said); err != nil {
		return answer{}, err
	}
	if said.Error != nil {
		return answer{}, said.Error
	}
	return said, nil
}

// Count is the leader's state with the number of messages for each subject under filter.
func (s Stream) Count(ctx context.Context, filter string) (State, error) {
	var whole State
	held := map[string]uint64{}
	for offset := 0; ; {
		said, err := s.ask(ctx, "INFO", map[string]any{"subjects_filter": filter, "offset": offset})
		if err != nil {
			return State{}, err
		}
		if said.State == nil {
			return State{}, fmt.Errorf("the answer about %s has no state", s.Name)
		}
		whole = *said.State
		whole.Metadata, whole.Servers, whole.Now = said.Config.Metadata, 1+len(said.Cluster.Replicas), said.Now
		for subject, count := range said.State.Subjects {
			held[subject] = count
		}
		offset += len(said.State.Subjects)
		if len(said.State.Subjects) == 0 || offset >= said.Total {
			whole.Subjects = held
			return whole, nil
		}
	}
}

// Next is the first message under filter from seq on. A leader that comes to a block of messages that it cannot read has no
// message for an answer (NoMessage), whatever lies behind the block. So that answer is no proof of the stream's end.
func (s Stream) Next(ctx context.Context, seq uint64, filter string) (Found, error) {
	return s.message(ctx, map[string]any{"seq": seq, "next_by_subj": filter})
}

// Last is the last message on subject.
func (s Stream) Last(ctx context.Context, subject string) (Found, error) {
	return s.message(ctx, map[string]any{"last_by_subj": subject})
}

func (s Stream) message(ctx context.Context, question any) (Found, error) {
	said, err := s.ask(ctx, "MSG.GET", question)
	if err != nil {
		return Found{}, err
	}
	if said.Message == nil {
		return Found{}, fmt.Errorf("the answer of %s has no message", s.Name)
	}
	read := Found{Subject: said.Message.Subject, Seq: said.Message.Seq, At: said.Message.Time, Data: said.Message.Data}
	if len(said.Message.Header) > 0 {
		if read.Header, err = nats.DecodeHeadersMsg(said.Message.Header); err != nil {
			return Found{}, fmt.Errorf("read the headers of message %d in %s: %w", read.Seq, s.Name, err)
		}
	}
	return read, nil
}

// Conditioned is message with the condition that its stream takes it only while condition holds.
func Conditioned(message *nats.Msg, condition bus.LastOn) *nats.Msg {
	if message.Header == nil {
		message.Header = nats.Header{}
	}
	message.Header.Set(nats.ExpectedLastSubjSeqHdr, strconv.FormatUint(condition.Sequence, 10))
	message.Header.Set(jetstream.ExpectedLastSubjSeqSubjHeader, condition.Subject)
	return message
}

// Refused is the result of a write that no store took.
func Refused(cause string) rolemove.WriteResult {
	return rolemove.WriteResult{State: rolemove.WriteRefused, Cause: cause}
}

func unknown(cause string) rolemove.WriteResult {
	return rolemove.WriteResult{State: rolemove.WriteUnknown, Cause: cause}
}

func (r Request) write(ctx context.Context, message *nats.Msg, answer any) (rolemove.WriteResult, bool) {
	if ctx.Err() != nil {
		return Refused("not sent: " + ctx.Err().Error()), false
	}
	ctx, cancel := context.WithTimeout(ctx, AnswerLimit)
	defer cancel()
	reply, err := r(ctx, message)
	for end, _ := ctx.Deadline(); errors.Is(err, nats.ErrNoResponders) && time.Until(end) > lastWrite && Pause(ctx) == nil; {
		reply, err = r(ctx, message)
	}
	switch {
	case err == nil:
	case errors.Is(err, nats.ErrNoResponders):
		return Refused("no stream takes " + message.Subject), false
	case errors.Is(err, bus.ErrPublishDenied):
		return rolemove.WriteResult{State: rolemove.WriteRefused, Failure: rolemove.FailureNoRight, Cause: "not stored: " + err.Error()}, false
	case bus.RequestUnsent(err), errors.Is(err, bus.ErrTooLarge):
		return Refused("not stored: " + err.Error()), false
	default:
		return unknown(err.Error()), false
	}
	if err := json.Unmarshal(reply.Data, answer); err != nil {
		return unknown("the answer to the write cannot be read: " + err.Error()), false
	}
	return rolemove.WriteResult{}, true
}

// Write stores message once, and says what became of it. While a stream elects its leader nobody takes a message, so Write
// sends it again as long as a second of AnswerLimit is left for the answer.
func (r Request) Write(ctx context.Context, message *nats.Msg) rolemove.WriteResult {
	var stored struct {
		Error *nats.APIError `json:"error"`
		Seq   uint64         `json:"seq"`
	}
	result, answered := r.write(ctx, message, &stored)
	switch {
	case !answered:
		return result
	case stored.Error != nil:
		result = Refused(stored.Error.Error())
		if bus.LastOnBusy(stored.Error) {
			result.Failure = rolemove.FailureCutoffBusy
		}
		return result
	case stored.Seq == 0:
		return unknown("the answer to the write names no sequence")
	}
	return rolemove.WriteResult{State: rolemove.WriteDone, Revision: stored.Seq}
}

// Purge deletes what the stream holds on subject, and says how many messages that were.
func (s Stream) Purge(ctx context.Context, subject string) (uint64, rolemove.WriteResult) {
	body, err := json.Marshal(map[string]string{"filter": subject})
	if err != nil {
		return 0, Refused(err.Error())
	}
	var purged struct {
		Error   *nats.APIError `json:"error"`
		Success bool           `json:"success"`
		Purged  uint64         `json:"purged"`
	}
	result, answered := s.Request.write(ctx, &nats.Msg{Subject: "$JS.API.STREAM.PURGE." + s.Name, Data: body}, &purged)
	switch {
	case !answered:
		return 0, result
	case purged.Error != nil:
		return 0, Refused(purged.Error.Error())
	case !purged.Success:
		return 0, unknown("the answer to the deletion does not say that it is done")
	}
	return purged.Purged, rolemove.WriteResult{State: rolemove.WriteDone}
}
