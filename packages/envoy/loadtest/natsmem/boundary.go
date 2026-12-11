package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// boundaryControl uses the same normal Msg publish function for both packets. Its function
// parameters permit focused state/error tests without replacing the real packet constructors.
func boundaryControl(ctx context.Context, member MixtureMember, bound, longer *nats.Msg, maxPayload int64, maxMsgSize int32,
	publish func(context.Context, *nats.Msg) (*jetstream.PubAck, error), state func(context.Context) (StreamState, error),
) (BoundaryControl, error) {
	out := BoundaryControl{MemberID: member.ID, MaxPayload: maxPayload, MaxMsgSize: maxMsgSize}
	if err := errors.Join(checkPacketWidths(member, bound, false), checkPacketWidths(member, longer, true)); err != nil {
		return out, err
	}
	out.Bound, out.Longer = packetAccounting(bound), packetAccounting(longer)
	out.HeaderIDBudget = 65535 - 27 - out.Bound.ExtraHeaderBytes
	if out.Bound.HeaderBytes != 65535 || out.Longer.HeaderBytes <= 65535 {
		return out, fmt.Errorf("member %s is not the exact header boundary: bound=%+v longer=%+v", member.ID, out.Bound, out.Longer)
	}
	// Check both packets, not an old probe's body or a global mean. A tighter active bound must
	// return for review; it must never silently lower the selected source-form member.
	for _, packet := range []PacketAccounting{out.Bound, out.Longer} {
		if maxPayload-int64(packet.BodyBytes) < int64(packet.HeaderBytes) || maxMsgSize >= 0 && int64(maxMsgSize)-int64(packet.BodyBytes) < int64(packet.HeaderBytes) {
			return out, fmt.Errorf("member %s has a tighter payload/stream bound: packet=%+v MaxPayload=%d MaxMsgSize=%d", member.ID, packet, maxPayload, maxMsgSize)
		}
	}
	var err error
	out.Before, err = state(ctx)
	if err != nil {
		return out, err
	}
	ack, err := publish(ctx, bound)
	if err != nil {
		return out, fmt.Errorf("member %s bound packet was not acknowledged: %w", member.ID, err)
	}
	if ack == nil || ack.Duplicate {
		return out, fmt.Errorf("member %s bound packet received no fresh acknowledgement", member.ID)
	}
	out.Acknowledged, out.AcceptedSequence = true, ack.Sequence
	out.AfterBound, err = state(ctx)
	if err != nil {
		return out, err
	}
	if out.AfterBound.Messages != out.Before.Messages+1 || out.AfterBound.LastSeq != out.Before.LastSeq+1 || out.AfterBound.LastSeq != ack.Sequence {
		return out, fmt.Errorf("member %s bound ACK disagrees with stream state: before=%+v after=%+v sequence=%d", member.ID, out.Before, out.AfterBound, ack.Sequence)
	}
	_, refused := publish(ctx, longer)
	var apiErr *jetstream.APIError
	if errors.As(refused, &apiErr) {
		out.RefusalCode, out.RefusalErrorCode, out.RefusalDescription = apiErr.Code, uint16(apiErr.ErrorCode), apiErr.Description
	}
	out.AfterLonger, err = state(ctx)
	if err != nil {
		return out, err
	}
	out.Unchanged = out.AfterLonger.Messages == out.AfterBound.Messages && out.AfterLonger.LastSeq == out.AfterBound.LastSeq
	if refused == nil || apiErr == nil || apiErr.ErrorCode != 10097 || !out.Unchanged {
		return out, fmt.Errorf("member %s +1 control requires error 10097 and unchanged count/last_seq: refusal=%v before=%+v after=%+v", member.ID, refused, out.AfterBound, out.AfterLonger)
	}
	out.Passed = true
	return out, nil
}
