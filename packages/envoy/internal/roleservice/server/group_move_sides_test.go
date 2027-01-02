package server_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

// moveStores are the stores that a mover reads and writes, as the group rest sees them.
type moveStores struct {
	t      *testing.T
	p      *programs
	agents []*agent

	listeners *bus.Client
}

type (
	moveNotes   struct{ *moveStores }
	serviceSide struct{ *moveStores }
)

func (s *moveStores) write(ctx context.Context, message *nats.Msg) rolemove.WriteResult {
	stored, err := s.p.stream.PublishMsg(message, nats.Context(ctx))
	refused, isAnswer := errors.AsType[*nats.APIError](err)
	switch {
	case err == nil:
		return rolemove.WriteResult{State: rolemove.WriteDone, Revision: stored.Sequence}
	case isAnswer && strings.Contains(refused.Description, "maximum messages per subject"):
		return rolemove.WriteResult{State: rolemove.WriteDone}
	case bus.LastOnBusy(err):
		return rolemove.WriteResult{State: rolemove.WriteRefused, Failure: rolemove.FailureCutoffBusy, Cause: err.Error()}
	case isAnswer:
		return rolemove.WriteResult{State: rolemove.WriteRefused, Cause: err.Error()}
	}
	return rolemove.WriteResult{Cause: err.Error()}
}

func over(revision uint64) nats.Header {
	return nats.Header{nats.ExpectedLastSubjSeqHdr: {strconv.FormatUint(revision, 10)}}
}

func under(subject string, own rolemove.OwnCutoff) nats.Header {
	header := over(own.Revision)
	header.Set(jetstream.ExpectedLastSubjSeqSubjHeader, subject)
	return header
}

func keyed(bucket, key string) string { return "$KV." + bucket + "." + key }

func (s moveNotes) Read(ctx context.Context) rolemove.NotesRead {
	var read rolemove.NotesRead
	for i, bucket := range groupStores {
		for key, into := range map[string]*rolemove.NoteRead{bus.RoleGroupSmall: &read.Small[i], bus.RoleGroupRest: &read.Rest[i]} {
			stored, err := s.p.stream.GetLastMsg("KV_"+bucket, keyed(bucket, key), nats.Context(ctx))
			if err != nil {
				into.Cause = err.Error()
				continue
			}
			group, err := roles.DecodeGroup(key, stored.Data)
			if err != nil {
				into.Cause = err.Error()
				continue
			}
			*into = rolemove.NoteRead{
				State: rolemove.ReadFound, Revision: stored.Sequence, At: time.Now(),
				Answer: roles.GroupAnswer{Said: roles.GroupGood, Group: group, Read: group},
			}
		}
	}
	return read
}

func (s moveNotes) Write(ctx context.Context, w rolemove.NoteWrite) rolemove.WriteResult {
	value, err := roles.EncodeGroup(w.Group, w.Record)
	if err != nil {
		return rolemove.WriteResult{State: rolemove.WriteRefused, Cause: err.Error()}
	}
	return s.write(ctx, &nats.Msg{Subject: keyed(groupStores[w.Store], w.Group), Data: value, Header: over(w.Revision)})
}

func cutoffOf(stored readMessage) rolemove.CutoffValue {
	said := contracts.ReadCutoff(stored.Data)
	return rolemove.CutoffValue{Number: said.Number, Revision: stored.at, At: stored.time, Foreign: !said.Ours, Subject: stored.Subject}
}

func cutoffText(number uint64) []byte {
	if number == 0 {
		return []byte(`{"v":1}`)
	}
	return contracts.CutoffValue(number)
}

func (s *moveStores) all(t *testing.T, stream, subjects string) []readMessage {
	t.Helper()
	return s.p.read(t, stream, subjects, 1, func(_ *nats.Msg, _, behind uint64) bool { return behind == 0 })
}

// holders reads the records of one store of holders. of makes a holder of the newest value of a role.
func (s *moveStores) holders(bucket string, keeps int, small []string, of func(role rolelease.Role, stored readMessage) rolemove.Holder) (rolemove.CutoffRead, []rolemove.Holder) {
	kind := rolemove.StoreClaims
	if bucket == bus.RoleLeasesBucket {
		kind = rolemove.StoreLeases
	}
	cutoff := rolemove.CutoffRead{Store: rolemove.Store{Kind: kind}, Keeps: keeps}
	newest := map[string]readMessage{}
	for _, stored := range s.all(s.t, "KV_"+bucket, keyed(bucket, ">")) {
		switch key := strings.TrimPrefix(stored.Subject, keyed(bucket, "")); {
		case key == contracts.CutoffKey(contracts.CutoffRest):
			cutoff.Values = append(cutoff.Values, cutoffOf(stored))
		case !contracts.IsCutoffKey(key) && !slices.Contains(small, key):
			newest[key] = stored
		}
	}
	var holders []rolemove.Holder
	for _, key := range slices.Sorted(maps.Keys(newest)) {
		project, name := contracts.ParseRoleClaimKey(key)
		holders = append(holders, of(rolelease.Role{Project: project, Name: name}, newest[key]))
	}
	return cutoff, holders
}

func mailStoreOf(kind rolemove.StoreKind, role rolelease.Role) rolemove.Store {
	return rolemove.Store{Kind: kind, Number: uint8(topology.RoleMailStreamOf(role.Project, role.Name))}
}

func (s *moveStores) recordOf(role rolelease.Role, item contracts.Envelope) rolelease.CopyRecord {
	record, err := rolelease.NewCopy(rolelease.Message{
		To: role, Public: func(string) rolelease.Answer { return rolelease.No }, ID: item.DedupeKey, Origin: item.Topic,
		From:     rolelease.Sender{Kind: rolelease.CallerSession, Session: item.SourceSession},
		Mentions: rolelease.Mentions{Projects: []string{role.Project}, Placed: true}, NoticeID: id.New(), NoticeEventID: id.New(),
	})
	require.NoError(s.t, err)
	return record
}

func wrongSide() rolemove.WriteResult {
	return rolemove.WriteResult{State: rolemove.WriteRefused, Failure: rolemove.FailureWrongSide}
}

func (s serviceSide) Read(_ context.Context, request rolemove.ReadRequest) rolemove.SideRead {
	read := rolemove.SideRead{State: rolemove.ReadFound}
	for stream := range topology.RoleMailStreams {
		place := rolemove.Store{Kind: rolemove.StoreMailbox, Number: uint8(stream)}
		cutoff, position := rolemove.CutoffRead{Store: place, Keeps: 1}, rolemove.Position{Store: place}
		ours := strings.TrimSuffix(contracts.RoleMailboxCutoffFilter(uint64(stream), contracts.CutoffRest, uint64(stream)), "*")
		for _, stored := range s.all(s.t, stream.Name(), stream.Prefix()+">") {
			position.Sequence, position.At = stored.at, stored.time
			if contracts.IsRoleMailboxCutoff(stored.Subject) {
				if strings.HasPrefix(stored.Subject, ours) {
					cutoff.Values = append(cutoff.Values, cutoffOf(stored))
				}
				continue
			}
			if message, is := s.copyOf(stored, place, request.Small); is {
				read.Messages = append(read.Messages, message)
				position.Listed++
				position.Read++
			}
		}
		read.Cutoffs, read.Positions = append(read.Cutoffs, cutoff), append(read.Positions, position)
	}
	slices.SortStableFunc(read.Messages, func(a, b rolemove.Message) int { return a.First.Compare(b.First) })
	leases, holders := s.holders(bus.RoleLeasesBucket, 3, request.Small, func(role rolelease.Role, stored readMessage) rolemove.Holder {
		lease, err := rolelease.DecodeLease(role, stored.Data)
		require.NoError(s.t, err)
		return rolemove.Holder{Lease: lease}
	})
	read.Cutoffs, read.Holders = append(read.Cutoffs, leases), holders
	return read
}

func (s serviceSide) copyOf(stored readMessage, place rolemove.Store, small []string) (rolemove.Message, bool) {
	var item contracts.Envelope
	require.NoError(s.t, json.Unmarshal(stored.Data, &item), "%s: %s", stored.Subject, stored.Data)
	claim, err := contracts.RoleClaimOf(strings.TrimPrefix(item.Topic, contracts.RoleTopicPrefix))
	require.NoError(s.t, err)
	if slices.Contains(small, claim.Key) {
		return rolemove.Message{}, false
	}
	text, err := base64.StdEncoding.DecodeString(stored.Header.Get("Envoy-Role-Record"))
	require.NoError(s.t, err)
	kept, err := rolelease.DecodeCopy(text)
	require.NoError(s.t, err)
	role := rolelease.Role{Project: claim.Project, Name: claim.Role}
	record := s.recordOf(role, item)
	record.Move = kept.Move
	return rolemove.Message{
		Role: role, ID: item.DedupeKey, First: stored.time, Record: record, Store: place,
		StoredID: stored.Subject[strings.LastIndex(stored.Subject, ".")+1:], Subject: stored.Subject, Sequence: stored.at, At: stored.time, Frame: stored.Data,
	}, true
}

func (s serviceSide) WriteCutoff(ctx context.Context, w rolemove.CutoffWrite) rolemove.WriteResult {
	if w.Store.Kind == rolemove.StoreLeases {
		return s.write(ctx, &nats.Msg{Subject: keyed(bus.RoleLeasesBucket, contracts.CutoffKey(contracts.CutoffRest)), Data: cutoffText(w.Number), Header: over(w.Over)})
	}
	stream := uint64(w.Store.Number)
	return s.write(ctx, &nats.Msg{
		Subject: contracts.RoleMailboxCutoffSubject(stream, contracts.CutoffRest, stream, w.Number), Data: cutoffText(w.Number),
		Header: under(contracts.RoleMailboxCutoffFilter(stream, contracts.CutoffRest, stream), rolemove.OwnCutoff{Revision: w.Over}),
	})
}

func (s serviceSide) WriteCopy(ctx context.Context, w rolemove.CopyWrite) rolemove.WriteResult {
	stream := uint64(w.Cutoff.Store.Number)
	text, err := rolelease.EncodeCopy(w.Message.Record)
	require.NoError(s.t, err)
	header := under(contracts.RoleMailboxCutoffFilter(stream, contracts.CutoffRest, stream), w.Cutoff)
	header.Set("Envoy-Role-Record", base64.StdEncoding.EncodeToString(text))
	mailbox := strings.TrimPrefix(w.Message.Role.Mailbox(), native.RoleMailboxPrefix)
	return s.write(ctx, &nats.Msg{Subject: topology.RoleMailStream(stream).Prefix() + mailbox + "." + w.Message.StoredID, Data: w.Message.Frame, Header: header})
}

func (s serviceSide) WriteHolder(ctx context.Context, w rolemove.HolderWrite) rolemove.WriteResult {
	lease := w.Holder.Lease
	if lease.Holder != nil {
		holder := *lease.Holder
		for _, a := range s.agents {
			if a.identity == holder.Session && !holder.Sees.Known {
				holder.Sees = rolelease.Visibility{Known: true, Projects: a.scope.Projects}
			}
		}
		lease.Holder = &holder
	}
	value, err := rolelease.EncodeLease(lease)
	require.NoError(s.t, err, "%+v", lease)
	return s.write(ctx, &nats.Msg{
		Subject: keyed(bus.RoleLeasesBucket, lease.Role.Key()), Data: value,
		Header: under(keyed(bus.RoleLeasesBucket, contracts.CutoffKey(contracts.CutoffRest)), w.Cutoff),
	})
}

func (s serviceSide) Delete(ctx context.Context, w rolemove.MailDelete) rolemove.WriteResult {
	err := s.p.stream.PurgeStream(topology.RoleMailStream(w.Store.Number).Name(), &nats.StreamPurgeRequest{Subject: w.Subject}, nats.Context(ctx))
	if err != nil {
		return rolemove.WriteResult{Cause: err.Error()}
	}
	return rolemove.WriteResult{State: rolemove.WriteDone}
}

func (serviceSide) WriteNotice(context.Context, rolemove.NoticeWrite) rolemove.WriteResult {
	return wrongSide()
}
func (serviceSide) MarkLane(context.Context, rolemove.LaneWrite) rolemove.WriteResult {
	return wrongSide()
}

func (s serviceSide) EndUnread(_ context.Context, unread rolemove.Unreadable) rolemove.WriteResult {
	s.t.Errorf("the mover ends a copy as unread: %s", fmt.Sprint(unread))
	return rolemove.WriteResult{State: rolemove.WriteRefused}
}
