package listenerside

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

const (
	readTry   = 250 * time.Millisecond
	readPause = 2 * time.Millisecond
	atOnce    = 16
)

type request func(ctx context.Context, message *nats.Msg) (*nats.Msg, error)

type leader struct {
	request request
	stream  string
}

type found struct {
	subject string
	seq     uint64
	at      time.Time
	header  nats.Header
	data    []byte
}

type streamState struct {
	Messages uint64            `json:"messages"`
	First    uint64            `json:"first_seq"`
	Last     uint64            `json:"last_seq"`
	LastAt   time.Time         `json:"last_ts"`
	Subjects map[string]uint64 `json:"subjects"`
	Deleted  []uint64          `json:"deleted"`
}

type answer struct {
	Error   *nats.APIError `json:"error"`
	Total   int            `json:"total"`
	State   *streamState   `json:"state"`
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

func noMessage(err error) bool { return refusedAs(err, nats.JSErrCodeMessageNotFound) }

func (l leader) ask(ctx context.Context, verb string, question any) (answer, error) {
	body, err := json.Marshal(question)
	if err != nil {
		return answer{}, err
	}
	for {
		said, err := l.askOnce(ctx, verb, body)
		if err == nil || noMessage(err) || refusedAs(err, nats.JSErrCodeStreamNotFound) || errors.Is(err, bus.ErrPublishDenied) {
			return said, err
		}
		if pause(ctx) != nil {
			return answer{}, fmt.Errorf("ask the leader of %s: %w", l.stream, err)
		}
	}
}

func (l leader) askOnce(ctx context.Context, verb string, body []byte) (answer, error) {
	ctx, cancel := context.WithTimeout(ctx, readTry)
	defer cancel()
	reply, err := l.request(ctx, &nats.Msg{Subject: "$JS.API.STREAM." + verb + "." + l.stream, Data: body})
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

func pause(ctx context.Context) error {
	wait := time.NewTimer(readPause)
	defer wait.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-wait.C:
		return nil
	}
}

func (l leader) state(ctx context.Context) (streamState, error) { return l.info(ctx, struct{}{}) }

func (l leader) withDeleted(ctx context.Context) (streamState, error) {
	return l.info(ctx, map[string]any{"deleted_details": true})
}

func (l leader) info(ctx context.Context, question any) (streamState, error) {
	said, err := l.ask(ctx, "INFO", question)
	if err != nil {
		return streamState{}, err
	}
	if said.State == nil {
		return streamState{}, fmt.Errorf("the answer about %s has no state", l.stream)
	}
	return *said.State, nil
}

func (l leader) subjects(ctx context.Context, filter string) (map[string]uint64, error) {
	held := map[string]uint64{}
	for offset := 0; ; {
		said, err := l.ask(ctx, "INFO", map[string]any{"subjects_filter": filter, "offset": offset})
		if err != nil {
			return nil, err
		}
		if said.State == nil {
			return nil, fmt.Errorf("the answer about %s has no state", l.stream)
		}
		for subject, count := range said.State.Subjects {
			held[subject] = count
		}
		offset += len(said.State.Subjects)
		if len(said.State.Subjects) == 0 || offset >= said.Total {
			return held, nil
		}
	}
}

func (l leader) at(ctx context.Context, seq uint64) (found, error) {
	return l.message(ctx, map[string]any{"seq": seq})
}

func (l leader) next(ctx context.Context, seq uint64, filter string) (found, error) {
	return l.message(ctx, map[string]any{"seq": seq, "next_by_subj": filter})
}

func (l leader) message(ctx context.Context, question any) (found, error) {
	said, err := l.ask(ctx, "MSG.GET", question)
	if err != nil {
		return found{}, err
	}
	if said.Message == nil {
		return found{}, fmt.Errorf("the answer of %s has no message", l.stream)
	}
	read := found{subject: said.Message.Subject, seq: said.Message.Seq, at: said.Message.Time, data: said.Message.Data}
	if len(said.Message.Header) > 0 {
		if read.header, err = nats.DecodeHeadersMsg(said.Message.Header); err != nil {
			return found{}, fmt.Errorf("read the headers of message %d in %s: %w", read.seq, l.stream, err)
		}
	}
	return read, nil
}
