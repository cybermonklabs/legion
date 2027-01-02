package oldlog

import (
	"encoding/json"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type session struct {
	name string
	turn uint64
	mark native.FanoutBehind

	from       uint64
	fromAt     int64
	on         bool
	joined     bool
	noRights   bool
	toldUnread bool
	notBefore  time.Time
	after      uint64

	own     bool
	ownRead ownRead
	prepaid bool
	near    bool

	list      *list
	handed    []*owed
	unwritten int
	written   *owed
	marked    time.Time
}

type list struct {
	raw                    json.RawMessage
	logID, writeID         string
	seq, countFrom, change uint64
}

type owed struct {
	logID  string
	seq    uint64
	at     int64
	copies []route.Copy
	list   *list
	done   bool
}

func newSession(name string, mark native.FanoutBehind, turn uint64, now time.Time) *session {
	return &session{
		name: name, turn: turn, mark: mark, from: mark.LogSeq, marked: now,
		noRights: mark.Reason == native.FanoutBehindRightsNotReadable,
		own:      mark.NewSession != nil && mark.LogSeq <= mark.ListLogSeq,
		list: &list{
			raw: mark.List, logID: mark.ListLogID, writeID: mark.ListWriteID,
			seq: mark.ListLogSeq, countFrom: mark.ListCountFrom, change: mark.Change,
		},
	}
}

func listOf(m route.Message, e route.ListEntry) *list {
	l := &list{raw: m.Data, logID: m.LogID, writeID: e.WriteID, seq: m.Seq, countFrom: e.FirstSeq, change: e.Change}
	if l.countFrom == 0 {
		l.countFrom = m.Seq
	}
	return l
}

func (s *session) waits(readable bool, now time.Time) bool {
	return !s.own && !s.on && !s.joined && len(s.handed) == 0 && !now.Before(s.notBefore) && (readable || !s.noRights)
}

func (s *session) late() bool {
	return s.noRights || s.mark.Reason == native.FanoutBehindCopiesInLine || s.mark.Reason == native.FanoutBehindRightsNotReadable
}

func (s *session) owedSince(readSeq uint64, readAt int64) int64 {
	switch {
	case len(s.handed) > 0:
		return s.handed[0].at
	case s.joined:
		return 0
	case s.on && readSeq >= s.from:
		return readAt
	}
	return s.fromAt
}

func (s *session) markAt(logID string, seq uint64, at int64, l *list) native.FanoutBehind {
	mark := s.mark
	mark.LogID, mark.LogSeq, mark.LogAt = logID, seq, at
	mark.List, mark.ListLogID, mark.ListWriteID = l.raw, l.logID, l.writeID
	mark.ListLogSeq, mark.ListCountFrom, mark.Change = l.seq, l.countFrom, l.change
	return mark
}
