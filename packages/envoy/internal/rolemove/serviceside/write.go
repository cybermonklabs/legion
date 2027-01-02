package serviceside

import (
	"context"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/internal/rolemove/atleader"
	"github.com/sjawhar/envoy/internal/rolerecord"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

var emptyCutoff = []byte(`{"v":1}`)

func wrongSide(what string) rolemove.WriteResult {
	return rolemove.WriteResult{State: rolemove.WriteRefused, Failure: rolemove.FailureWrongSide, Cause: "the role service's side takes no " + what}
}

func (s *Side) condition(at rolemove.Store, revision uint64) bus.LastOn {
	if at.Kind == rolemove.StoreLeases {
		return bus.LastOn{Subject: leaseSubjects + contracts.CutoffKey(s.group), Sequence: revision}
	}
	return bus.LastOn{Subject: cutoffsIn(topology.RoleMailStream(at.Number), s.group), Sequence: revision}
}

// WriteCutoff writes a cutoff of this side over the value that write names.
func (s *Side) WriteCutoff(ctx context.Context, write rolemove.CutoffWrite) rolemove.WriteResult {
	if !ofSide(write.Store) {
		return wrongSide("such cutoff")
	}
	value := emptyCutoff
	if write.Number > 0 {
		value = contracts.CutoffValue(write.Number)
	}
	on := s.condition(write.Store, write.Over)
	subject := on.Subject
	if write.Store.Kind == rolemove.StoreMailbox {
		stream := uint64(write.Store.Number)
		subject = contracts.RoleMailboxCutoffSubject(stream, s.group, stream, write.Number)
	}
	return s.stores.Write(ctx, atleader.Conditioned(&nats.Msg{Subject: subject, Data: value}, on))
}

// WriteCopy stores a copy in the role's mail. A stream of role mail takes one message for each subject, so it refuses a
// copy that stands there already. The id that the sender gave goes into a header, since the text of a message that was
// never an envelope names another id, or none. The name of the message goes into one too.
func (s *Side) WriteCopy(ctx context.Context, write rolemove.CopyWrite) rolemove.WriteResult {
	m := write.Message
	number := topology.RoleMailStreamOf(m.Role.Project, m.Role.Name)
	switch {
	case write.Cutoff.Store != rolemove.Store{Kind: rolemove.StoreMailbox, Number: uint8(number)} || write.Cutoff.Revision == 0:
		return atleader.Refused("the copy names no cutoff of its own in the mail of its role")
	case m.StoredID == "" || strings.ContainsAny(m.StoredID, ".*> \t\r\n"):
		return atleader.Refused(fmt.Sprintf("%q is no id of a copy", m.StoredID))
	case m.Name == "" || m.ID == "" || m.Record.Move == 0 || m.First.IsZero():
		return atleader.Refused("the copy needs the name and the id of its message, the number of its move and its first time")
	}
	meta, err := rolerecord.Meta(m.Record)
	if err != nil {
		return atleader.Refused(err.Error())
	}
	header := nats.Header{}
	for name, value := range meta {
		header.Set(name, value)
	}
	header.Set(native.RoleMoveNameHeader, m.Name)
	header.Set(idHeader, base64.StdEncoding.EncodeToString([]byte(m.ID)))
	header.Set(bus.KeptSinceHeader, strconv.FormatInt(m.First.UnixMilli(), 10))
	subject := number.Prefix() + m.Role.Project + "." + m.Role.Name + "." + m.StoredID
	return s.stores.Write(ctx, atleader.Conditioned(&nats.Msg{Subject: subject, Header: header, Data: m.Frame}, s.condition(write.Cutoff.Store, write.Cutoff.Revision)))
}

// WriteHolder writes the lease of a role.
func (s *Side) WriteHolder(ctx context.Context, write rolemove.HolderWrite) rolemove.WriteResult {
	if write.Cutoff.Store != (rolemove.Store{Kind: rolemove.StoreLeases}) || write.Cutoff.Revision == 0 {
		return atleader.Refused("the holder names no cutoff of its own among the leases")
	}
	value, err := rolelease.EncodeLease(write.Holder.Lease)
	if err != nil {
		return atleader.Refused(err.Error())
	}
	return s.stores.Write(ctx, atleader.Conditioned(
		&nats.Msg{Subject: leaseSubjects + write.Holder.Lease.Role.Key(), Data: value}, s.condition(write.Cutoff.Store, write.Cutoff.Revision)))
}

// Delete takes a copy or an older cutoff out of a stream of role mail. One that is gone already is deleted. A server that
// cannot read a message deletes none and says so like one that had none, so the list decides.
func (s *Side) Delete(ctx context.Context, write rolemove.MailDelete) rolemove.WriteResult {
	if write.Store.Kind != rolemove.StoreMailbox || !ofSide(write.Store) {
		return wrongSide("deletion there")
	}
	number := topology.RoleMailStream(write.Store.Number)
	_, _, copied := copyIn(number, write.Subject)
	if strings.ContainsAny(write.Subject, "*> ") || !copied && !bus.SubjectContains(cutoffsIn(number, s.group), write.Subject) {
		return atleader.Refused(fmt.Sprintf("%q is no copy and no cutoff in %s", write.Subject, number.Name()))
	}
	from := atleader.Stream{Request: s.stores, Name: number.Name()}
	purged, result := from.Purge(ctx, write.Subject)
	isRefused := result.State == rolemove.WriteRefused
	if result.State == rolemove.WriteUnknown || purged > 0 {
		return result
	}
	listed, err := from.Count(ctx, write.Subject)
	switch {
	case err != nil && !isRefused:
		return rolemove.WriteResult{State: rolemove.WriteUnknown, Cause: err.Error()}
	case listed.Subjects[write.Subject] == 0:
		return result
	}
	if isRefused {
		if _, err := from.Last(ctx, write.Subject); !atleader.NoMessage(err) {
			return result
		}
	}
	return rolemove.WriteResult{
		State: rolemove.WriteRefused, Failure: rolemove.FailureCopyStays,
		Cause: strings.TrimSuffix(fmt.Sprintf("the leader of %s lists %s and cannot delete it: %s", number.Name(), write.Subject, result.Cause), ": "),
	}
}

// WriteNotice refuses: each notice lies in the log.
func (s *Side) WriteNotice(context.Context, rolemove.NoticeWrite) rolemove.WriteResult {
	return wrongSide("notice")
}

// MarkLane refuses: only the log has lanes.
func (s *Side) MarkLane(context.Context, rolemove.LaneWrite) rolemove.WriteResult {
	return wrongSide("mark of a lane")
}
