package rolestore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roleservice"
)

type holderMarks struct {
	conn *nats.Conn
	js   jetstream.JetStream
}

// Last reads the role's last mark from the leader of the notification stream, as bus.Client.ReadHolderFence does.
func (m holderMarks) Last(ctx context.Context, role string) (roleservice.HolderMark, error) {
	read, err := atLeader(ctx, func(ctx context.Context) (bus.SubjectRead, error) {
		return bus.ReadSubject(ctx, bus.JetStreamAPI{Requests: onConn{m.conn}}, bus.Stream, bus.HolderFenceSubject(role), unreadableWriter)
	})
	if err != nil {
		return roleservice.HolderMark{}, fmt.Errorf("read the last mark of the holder of role %s: %w", role, err)
	}
	if !read.Listed {
		return roleservice.HolderMark{}, nil
	}
	var move bus.HolderMove
	if err := json.Unmarshal([]byte(read.Value), &move); err != nil {
		return roleservice.HolderMark{}, fmt.Errorf("read the mark of the holder of role %s at sequence %d: %w", role, read.Seq, err)
	}
	return roleservice.HolderMark{Sequence: read.Seq, Next: move.Next, GiveUpAt: time.UnixMilli(move.GiveUpAt)}, nil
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
