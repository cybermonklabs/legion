package listenerside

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
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/internal/rolemove/atleader"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const claimSubjects = "$KV." + bus.RoleClaimBucket + "."

func refused(cause string) rolemove.WriteResult {
	return rolemove.WriteResult{State: rolemove.WriteRefused, Cause: cause}
}

func wrongSide(what string) rolemove.WriteResult {
	return rolemove.WriteResult{State: rolemove.WriteRefused, Failure: rolemove.FailureWrongSide, Cause: "the listeners' log takes no " + what}
}

func on(message *nats.Msg, condition bus.LastOn) *nats.Msg {
	if message.Header == nil {
		message.Header = nats.Header{}
	}
	message.Header.Set(nats.ExpectedLastSubjSeqHdr, strconv.FormatUint(condition.Sequence, 10))
	message.Header.Set(jetstream.ExpectedLastSubjSeqSubjHeader, condition.Subject)
	return message
}

func (s *Side) send(ctx context.Context, message *nats.Msg) rolemove.WriteResult {
	if ctx.Err() != nil {
		return refused("not sent: " + ctx.Err().Error())
	}
	ctx, cancel := context.WithTimeout(ctx, atleader.AnswerLimit)
	defer cancel()
	reply, err := s.request(ctx, message)
	switch {
	case err == nil:
	case errors.Is(err, nats.ErrNoResponders):
		return refused("no stream takes " + message.Subject)
	case bus.RequestUnsent(err), errors.Is(err, bus.ErrPublishDenied), errors.Is(err, bus.ErrTooLarge):
		return refused("not stored: " + err.Error())
	default:
		return rolemove.WriteResult{State: rolemove.WriteUnknown, Cause: err.Error()}
	}
	var stored struct {
		Error *nats.APIError `json:"error"`
		Seq   uint64         `json:"seq"`
	}
	if err := json.Unmarshal(reply.Data, &stored); err != nil {
		return rolemove.WriteResult{State: rolemove.WriteUnknown, Cause: "the answer to the write cannot be read: " + err.Error()}
	}
	switch {
	case stored.Error == nil && stored.Seq > 0:
		return rolemove.WriteResult{State: rolemove.WriteDone, Revision: stored.Seq}
	case stored.Error == nil:
		return rolemove.WriteResult{State: rolemove.WriteUnknown, Cause: "the answer to the write names no sequence"}
	}
	result := refused(stored.Error.Error())
	if bus.LastOnBusy(stored.Error) {
		result.Failure = rolemove.FailureCutoffBusy
	}
	return result
}

func (s *Side) cutoffSubject(at rolemove.Store) (string, bool) {
	switch {
	case at.Kind == rolemove.StoreLog && int(at.Number) < int(topology.RoleMailStreams):
		return contracts.KeptCutoffSubject(s.group, uint64(at.Number)), true
	case at.Kind == rolemove.StoreClaims && at.Number == 0:
		return claimSubjects + contracts.CutoffKey(s.group), true
	}
	return "", false
}

func (s *Side) own(cutoff rolemove.OwnCutoff, kind rolemove.StoreKind, number uint8) (bus.LastOn, bool) {
	subject, known := s.cutoffSubject(cutoff.Store)
	return bus.LastOn{Subject: subject, Sequence: cutoff.Revision}, known && cutoff.Revision > 0 && cutoff.Store == rolemove.Store{Kind: kind, Number: number}
}

// WriteCutoff writes a cutoff of this side over the value that write names.
func (s *Side) WriteCutoff(ctx context.Context, write rolemove.CutoffWrite) rolemove.WriteResult {
	subject, known := s.cutoffSubject(write.Store)
	if !known {
		return wrongSide("such cutoff")
	}
	value := []byte(`{"v":1}`)
	if write.Number > 0 {
		value = contracts.CutoffValue(write.Number)
	}
	return s.send(ctx, on(&nats.Msg{Subject: subject, Data: value}, bus.LastOn{Subject: subject, Sequence: write.Over}))
}

// WriteCopy stores a copy in the default lane of its role.
func (s *Side) WriteCopy(ctx context.Context, write rolemove.CopyWrite) rolemove.WriteResult {
	m := write.Message
	condition, ours := s.own(write.Cutoff, rolemove.StoreLog, numberOf(m.Role))
	switch {
	case !ours:
		return refused("the copy names no cutoff of its own in the log")
	case m.StoredID == "" || m.Record.Move == 0 || m.First.IsZero():
		return refused("the copy needs an id, the number of its move and its first time")
	}
	header := nats.Header{}
	header.Set(nats.MsgIdHdr, m.StoredID)
	header.Set(bus.KeptSinceHeader, strconv.FormatInt(m.First.UnixMilli(), 10))
	header.Set(native.RoleMoveHeader, strconv.FormatUint(m.Record.Move, 10))
	if m.Record.Origin != "" {
		header.Set(native.HeaderOriginSubject, m.Record.Origin)
	}
	return s.send(ctx, on(&nats.Msg{Subject: bus.KeptRoleSubject(m.Role.Key()), Header: header, Data: m.Frame}, condition))
}

// WriteHolder writes the record of a role's holder, or the mark of its release.
func (s *Side) WriteHolder(ctx context.Context, write rolemove.HolderWrite) rolemove.WriteResult {
	condition, ours := s.own(write.Cutoff, rolemove.StoreClaims, 0)
	if !ours {
		return refused("the holder names no cutoff of its own among the holder records")
	}
	lease := write.Holder.Lease
	message := &nats.Msg{Subject: claimSubjects + lease.Role.Key()}
	if holder := lease.Holder; holder == nil {
		message.Header = store.ReleasedRoleHeader(lease.Epoch)
	} else {
		if holder.Session == "" || lease.Epoch == 0 {
			return refused("a holder needs a session and an epoch")
		}
		value, err := store.MovedRoleClaim(store.RoleClaim{
			HolderSessionID: holder.Session, ClientInstanceID: holder.Process, ClaimedAt: millis(holder.ClaimedAt), RenewedAt: millis(write.Holder.RenewedAt),
			RenewedWithoutProcess: write.Holder.NoProcess, HandedBack: write.Holder.HandedBack,
		}, lease.Epoch)
		if err != nil {
			return refused(err.Error())
		}
		message.Data = value
	}
	return s.send(ctx, on(message, condition))
}

func millis(at time.Time) int64 {
	if at.IsZero() {
		return 0
	}
	return at.UnixMilli()
}

// MarkLane says in the record of a lane that its messages up to Through are done.
func (s *Side) MarkLane(ctx context.Context, write rolemove.LaneWrite) rolemove.WriteResult {
	mark, lane := markOf(write.Subject)
	if !lane {
		return refused(fmt.Sprintf("%q is no lane of a role", write.Subject))
	}
	value, err := json.Marshal(bus.KeptRoleCursor{Kept: write.Through})
	if err != nil {
		return refused(err.Error())
	}
	return s.send(ctx, on(&nats.Msg{Subject: mark, Data: value}, bus.LastOn{Subject: mark, Sequence: write.Revision}))
}

// Delete refuses: nobody deletes a single message in the log.
func (s *Side) Delete(context.Context, rolemove.MailDelete) rolemove.WriteResult {
	return wrongSide("deletion of a single message")
}

// EndUnread refuses: only the role service keeps an outcome for each message.
func (s *Side) EndUnread(context.Context, rolemove.Unreadable) rolemove.WriteResult {
	return wrongSide("end of a message that nobody can read")
}
