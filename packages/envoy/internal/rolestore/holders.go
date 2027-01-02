package rolestore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	markReadIdle  = 250 * time.Millisecond
	markReadPause = markReadIdle / 2
)

var (
	markReaderTurn  atomic.Uint32
	errReadersInUse = errors.New("every reader of the holder marks is in use")
)

type holderMarks struct {
	conn *nats.Conn
	js   jetstream.JetStream
}

// Last reads the role's last mark through a consumer that the leader of the notification stream makes
// and serves itself (a direct consumer), whose one filter is the mark's subject and which delivers under
// natsgrant.RoleStorageMarkInbox. The consumer takes a free name of natsgrant.RoleStorageMarkReaders and
// ends markReadIdle after the read stops listening. While every name is in use, Last asks again each
// markReadPause until one is free or ctx ends.
func (m holderMarks) Last(ctx context.Context, role string) (roleservice.HolderMark, error) {
	for {
		mark, err := atLeader(ctx, func(ctx context.Context) (roleservice.HolderMark, error) { return lastMark(ctx, m.conn, role) })
		if err == nil {
			return mark, nil
		}
		if !errors.Is(err, errReadersInUse) {
			return roleservice.HolderMark{}, fmt.Errorf("read the last mark of the holder of role %s: %w", role, err)
		}
		select {
		case <-ctx.Done():
			return roleservice.HolderMark{}, fmt.Errorf("read the last mark of the holder of role %s: %w: %w", role, context.Cause(ctx), err)
		case <-time.After(markReadPause):
		}
	}
}

type markRead struct {
	Stream string         `json:"stream_name"`
	Config markReadConfig `json:"config"`
	Action string         `json:"action"`
}

type markReadConfig struct {
	Name              string        `json:"name"`
	DeliverSubject    string        `json:"deliver_subject"`
	DeliverPolicy     string        `json:"deliver_policy"`
	AckPolicy         string        `json:"ack_policy"`
	FilterSubject     string        `json:"filter_subject"`
	InactiveThreshold time.Duration `json:"inactive_threshold"`
	Direct            bool          `json:"direct"`
}

func lastMark(ctx context.Context, conn *nats.Conn, role string) (roleservice.HolderMark, error) {
	deliver := natsgrant.RoleStorageMarkInbox + "." + strings.TrimPrefix(nats.NewInbox(), nats.InboxPrefix)
	marks, err := conn.SubscribeSync(deliver)
	if err != nil {
		return roleservice.HolderMark{}, err
	}
	defer func() { _ = marks.Unsubscribe() }()
	subject := bus.HolderFenceSubject(role)
	names := natsgrant.RoleStorageMarkReaders()
	turn := int(markReaderTurn.Add(1))
	var made struct {
		Error      *jetstream.APIError `json:"error"`
		NumPending uint64              `json:"num_pending"`
	}
	var name string
	for k := range names {
		name = names[(turn+k)%len(names)]
		request, err := json.Marshal(markRead{Stream: bus.Stream, Action: "create", Config: markReadConfig{
			Name: name, DeliverSubject: deliver, DeliverPolicy: "last_per_subject", AckPolicy: "none", FilterSubject: subject,
			InactiveThreshold: markReadIdle, Direct: true,
		}})
		if err != nil {
			return roleservice.HolderMark{}, err
		}
		reply, err := onConn{conn}.RequestWithContext(ctx, "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+name+"."+subject, request)
		if err != nil {
			return roleservice.HolderMark{}, err
		}
		made.Error, made.NumPending = nil, 0
		if err := json.Unmarshal(reply.Data, &made); err != nil {
			return roleservice.HolderMark{}, err
		}
		if made.Error == nil || !inUse(made.Error) {
			break
		}
	}
	if made.Error != nil && inUse(made.Error) {
		return roleservice.HolderMark{}, fmt.Errorf("%w: %w", errReadersInUse, made.Error)
	}
	if made.Error != nil {
		return roleservice.HolderMark{}, made.Error
	}
	if made.NumPending == 0 {
		return roleservice.HolderMark{}, nil
	}
	delivered, err := marks.NextMsgWithContext(ctx)
	if err != nil {
		return roleservice.HolderMark{}, fmt.Errorf("the reader of %s delivered no mark: %w", subject, err)
	}
	return markOf(delivered, name, subject)
}

func inUse(refused *jetstream.APIError) bool {
	return refused.ErrorCode == jetstream.JSErrCodeConsumerAlreadyExists || refused.ErrorCode == jetstream.JSErrCodeConsumerExists
}

func markOf(delivered *nats.Msg, consumer, subject string) (roleservice.HolderMark, error) {
	meta, err := delivered.Metadata()
	if err != nil {
		return roleservice.HolderMark{}, fmt.Errorf("the mark on %s: %w", subject, err)
	}
	if meta.Stream != bus.Stream || meta.Consumer != consumer {
		return roleservice.HolderMark{}, fmt.Errorf("the mark on %s came from consumer %s of stream %s", subject, meta.Consumer, meta.Stream)
	}
	if delivered.Subject != subject {
		return roleservice.HolderMark{}, fmt.Errorf("the reader of the mark on %s delivered a message of %s", subject, delivered.Subject)
	}
	var move bus.HolderMove
	if err := json.Unmarshal(delivered.Data, &move); err != nil {
		return roleservice.HolderMark{}, fmt.Errorf("read the mark on %s at sequence %d: %w", subject, meta.Sequence.Stream, err)
	}
	return roleservice.HolderMark{Sequence: meta.Sequence.Stream, Next: move.Next, GiveUpAt: time.UnixMilli(move.GiveUpAt)}, nil
}

// Write stores the mark as bus.Client.WriteHolderMarker does.
func (m holderMarks) Write(ctx context.Context, move roleservice.HolderMove, after uint64) (uint64, error) {
	data, err := json.Marshal(bus.HolderMove{
		Role: move.Role, Previous: move.Previous, Next: move.Next, MovedAt: move.At.UnixMilli(), GiveUpAt: move.GiveUpAt.UnixMilli(),
	})
	if err != nil {
		return 0, err
	}
	subject := bus.HolderFenceSubject(move.Role)
	ctx, cancel := context.WithTimeout(ctx, storeLimit)
	defer cancel()
	ack, err := m.js.PublishMsg(ctx, &nats.Msg{Subject: subject, Data: data},
		jetstream.WithExpectStream(bus.Stream), jetstream.WithExpectLastSequencePerSubject(after), jetstream.WithRetryAttempts(0))
	if err != nil {
		return 0, fmt.Errorf("mark the holder of role %s after sequence %d: %w", move.Role, after, holderMarkRefusal(subject, after, err))
	}
	return ack.Sequence, nil
}

func holderMarkRefusal(subject string, after uint64, err error) error {
	var refused *jetstream.APIError
	switch {
	case after == 0 && bus.WrongLastSequenceAtZero(err):
		return bus.ExpectedEmptyRefusal(bus.Stream, subject, err)
	case errors.As(err, &refused) &&
		(refused.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequence || refused.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequenceConstant):
		return fmt.Errorf("%w: %w", roleservice.ErrHolderMoved, err)
	}
	return err
}
