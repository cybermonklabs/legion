package listenerside

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/internal/rolemove/atleader"
	"github.com/sjawhar/envoy/internal/rolenotice"
	"github.com/sjawhar/envoy/internal/rolerecord"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

const (
	forwardedReason = "_unconfirmed"
	metadataReason  = "_metadata"
)

func fromDispatch(m *mail) bool { return m.item.Source == "dispatch" }

func daemonProject(m *mail) (string, bool) {
	project, daemon := strings.CutPrefix(m.item.SourceSession, contracts.LegionDaemonSessionPrefix)
	return project, daemon && project != "" && m.stored.Keep.Receipts
}

func (s *Side) sender(m *mail) (from rolelease.Sender, daemonLane string) {
	if fromDispatch(m) {
		return rolelease.Sender{Kind: rolelease.CallerDispatch, Principal: s.dispatch, Session: m.item.SourceSession}, ""
	}
	if project, daemon := daemonProject(m); daemon {
		if token, err := listenerwire.LegionProjectToken(project); err == nil {
			return rolelease.Sender{Kind: rolelease.CallerDaemon, Principal: token, Session: m.item.SourceSession}, rolerecord.DaemonLane(project, m.role)
		}
	}
	if m.item.SourceSession != "" {
		return rolelease.Sender{Kind: rolelease.CallerSession, Session: m.item.SourceSession}, ""
	}
	return rolelease.Sender{Kind: rolelease.CallerUnnamed}, ""
}

func (s *Side) publicIn(ctx context.Context, stopped bool) rolelease.Public {
	looked := stopped && s.public != nil
	return func(project string) rolelease.Answer {
		if !looked {
			ctx, cancel := context.WithTimeout(ctx, atleader.AnswerLimit)
			defer cancel()
			s.public, looked = rolemove.PublicBut(s.private(ctx)), true
		}
		return s.public(project)
	}
}

func (s *Side) record(m *mail, public rolelease.Public) rolelease.CopyRecord {
	from, lane := s.sender(m)
	origin := m.stored.Keep.Origin
	if origin == m.subject {
		origin = cmp.Or(m.item.Topic, origin)
	}
	said := rolelease.Message{
		To: m.role, Public: public, From: from, ID: m.id, Origin: origin, Mentions: rolerecord.Mentions(origin, m.frame),
		NoticeID: m.notice.Nonce, NoticeEventID: m.notice.EventID, DaemonLane: lane,
	}
	record, err := rolelease.NewCopy(said)
	if err != nil {
		said.From = rolelease.Sender{Kind: rolelease.CallerUnnamed}
		record, _ = rolelease.NewCopy(said)
	}
	record.Move = m.move
	return record
}

func (s *Side) nameOf(m *mail) string {
	return rolelease.CopyID(s.record(m, func(string) rolelease.Answer { return rolelease.Unknown }).From, m.id, m.role)
}

func (s *Side) message(m judged, public rolelease.Public) rolemove.Message {
	said := rolemove.Message{
		Role: m.role, ID: m.id, First: m.first, Record: s.record(m.mail, public), Store: rolemove.Store{Kind: rolemove.StoreLog, Number: numberOf(m.role)},
		StoredID: m.stored.MsgID, Subject: m.subject, Sequence: m.seq, At: m.at, End: m.end, Frame: m.frame,
	}
	if m.moved() {
		said.Name = m.name
	}
	return said
}

// WriteNotice tells the sender of a message how it ended. Where a listener had begun the end, the notice has the subject,
// the ids and the words that the listener would have given it, so that the log drops it as a repeat if the listener's own
// is there.
func (s *Side) WriteNotice(ctx context.Context, write rolemove.NoticeWrite) rolemove.WriteResult {
	m := write.Message
	condition, ours := s.own(write.Cutoff, rolemove.StoreLog, numberOf(m.Role))
	if !ours {
		return refused("the notice names no cutoff of its own in the log")
	}
	notice := &nats.Msg{Subject: write.Notice.Subject, Header: nats.Header{}}
	id := write.Notice.ID
	var err error
	if m.End != nil {
		notice.Subject, id, notice.Data, err = s.listenersNotice(m)
	} else {
		notice.Data, err = rolerecord.Notice(rolerecord.Ended{
			Role: m.Role, Body: m.Frame, Record: m.Record, Sequence: m.Sequence, First: m.First, At: s.now(),
		}, write.Notice)
	}
	if err != nil {
		return refused("the notice cannot be written: " + err.Error())
	}
	notice.Header.Set(nats.MsgIdHdr, id)
	return s.request.Write(ctx, on(notice, condition))
}

func (s *Side) held(seq uint64) *mail {
	s.mu.Lock()
	defer s.mu.Unlock()
	at := slices.IndexFunc(s.log.mail, func(m *mail) bool { return m.seq == seq })
	if at < 0 {
		return nil
	}
	return s.log.mail[at]
}

func dropFor(reason string, m *mail, role string) rolenotice.Drop {
	reason, forwarded := strings.CutSuffix(reason, forwardedReason)
	reason, metadata := strings.CutSuffix(reason, metadataReason)
	return rolenotice.Drop{
		Reason: rolenotice.Reason(reason), Forwarded: forwarded, Metadata: metadata,
		Former: bus.KeptCopyFormer(m.stored, m.item, role), KeepFor: m.stored.Keep.For,
	}
}

func (s *Side) listenersNotice(said rolemove.Message) (subject, id string, body []byte, err error) {
	m := s.held(said.Sequence)
	if m == nil || m.mark == "" || m.text == nil {
		return "", "", nil, fmt.Errorf("message %d is no unread one of a lane", said.Sequence)
	}
	role, _, _ := bus.ParseKeptRoleSubject(m.subject)
	drop := dropFor(said.End.Reason, m, role)
	if bus.ClassifyKeptCopyFor(m.item, m.stored.Keep.For).IsDispatch() {
		notice := bus.KeptCopyExpiry{
			EventID: m.item.EventID, SourceEventID: m.item.SourceEventID, Role: role, Attempt: 1, DedupeKey: m.id, Sequence: m.seq,
			KeptAt: m.first.UnixMilli(), DroppedAt: s.now().UnixMilli(), ForwardUnconfirmed: drop.Forwarded,
		}
		if attempt, _, known := bus.ValidatedKeptAttempt(m.stored, m.item, role); known {
			notice.Attempt = attempt
		}
		if m.stored.Keep.For > 0 {
			notice.KeepFor = m.stored.Keep.For.String()
		}
		body, err = json.Marshal(notice)
		return bus.KeptExpiredSubject(role), s.bus.KeptExpiryStorageID(role, m.seq), body, err
	}
	about := rolenotice.Notice{
		Role: role, Copy: m.item, Key: strings.TrimPrefix(m.id, bus.PublishDedupePrefix), KeptAt: m.first, DroppedAt: s.now(), Drop: drop,
	}
	if project, daemon := daemonProject(m); daemon {
		letter, key := rolenotice.ListenerDeadLetter(about, m.seq, bus.LegionReportSubject(project))
		body, err = json.Marshal(letter)
		return letter.Topic, s.bus.EnvelopeStorageID(key), body, err
	}
	if m.item.SourceSession == "" {
		return "", "", nil, errors.New("the message names no sender")
	}
	letter, _ := rolenotice.ListenerDeadLetter(about, m.seq, "")
	letter.EventID, letter.DedupeKey = m.notice.EventID, cmp.Or(m.notice.DedupeKey, bus.PublishDedupePrefix+m.notice.Nonce)
	if id, err = native.NoticeKeptMessageID(m.notice.Nonce); err != nil {
		return "", "", nil, err
	}
	if subject, err = native.NoticeSubject(contracts.NoProject, m.item.SourceSession); err != nil {
		subject = letter.Topic
	}
	body, err = json.Marshal(letter)
	return subject, id, body, err
}
