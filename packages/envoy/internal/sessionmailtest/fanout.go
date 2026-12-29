package sessionmailtest

import (
	"errors"
	"maps"
	"slices"

	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/routing"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Publish stores a message in the log and gives its number. Of message only the content and the message's id count.
// Fanout copies it to each session whose list has a topic that it matches.
func (s *Service) Publish(topic string, message native.SessionMailCopy) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.publish(topic, message)
}

func (s *Service) publish(topic string, message native.SessionMailCopy) uint64 {
	s.log.Last++
	s.log.Entries[s.log.Last] = logEntry{Topic: topic, Message: message, StoredAt: s.now()}
	return s.log.Last
}

// Copy lets fan-out reach the log's end, then stores a message in the log and at once in a session's mailbox,
// whatever the session follows, and gives its number there. A Fault of message stands for a damaged body. With the
// Kind native.SessionLiveGap it is fan-out's entry that mail may be missing: message.LogSeq is then the number in the
// log of the last message that is missing, or 0 where the entry names none.
func (s *Service) Copy(session string, message native.SessionMailCopy) (uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.fanout(); err != nil {
		return 0, err
	}
	list := s.rows.Lists[session]
	if list == nil || list.List.Kind != "list" {
		return 0, errors.New("sessionmailtest: a session without a list has no copies")
	}
	if message.Kind == native.SessionLiveGap {
		return s.storeCopy(session, list, message, message.LogSeq)
	}
	return s.storeCopy(session, list, message, s.publish("", message))
}

// Fanout lets fan-out read the log up to its end: it takes each list into its row, and copies each message by the
// lists that its rows have at that number.
func (s *Service) Fanout() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fanout()
}

func (s *Service) fanout() error {
	if s.rows.Place.LogID != s.log.ID {
		s.followNewLog()
	}
	for number := s.rows.Place.LogSeq + 1; number <= s.log.Last; number++ {
		entry := s.log.Entries[number]
		switch {
		case entry.List != nil:
			if err := s.readList(entry.Session, s.listAt(entry.Session, number)); err != nil {
				return err
			}
		case entry.Topic != "":
			if err := s.copyByTopic(entry, number); err != nil {
				return err
			}
		}
		s.rows.Place.LogSeq = number
	}
	return nil
}

func (s *Service) followNewLog() {
	place := mailrules.LogPosition{LogID: s.log.ID}
	if s.rows.Place.LogID == s.log.Recovery.Before {
		place.LogSeq = min(s.rows.Place.LogSeq, s.log.Recovery.Through)
	}
	s.rows.Place = place
	for session, row := range s.rows.Lists {
		position := mailrules.LogPosition{LogID: s.log.ID, LogSeq: row.Entry.Number}
		if kept, ok := mailrules.RowEntry(position, row.Entry.WriteID, entryOf(s.listAt(session, row.Entry.Number))); ok {
			s.rows.Lists[session] = row.as(kept)
		}
	}
}

func (s *Service) readList(session string, list *storedList) error {
	row := s.rows.Lists[session]
	s.rows.Lists[session] = list
	if row == nil || !mailrules.ListPredecessorLost(row.Entry.LogID, row.Entry.WriteID, list.Entry) {
		return nil
	}
	_, err := s.storeCopy(session, list, native.SessionMailCopy{Kind: native.SessionLiveGap}, 0)
	return err
}

func (s *Service) copyByTopic(entry logEntry, number uint64) error {
	for _, session := range slices.Sorted(maps.Keys(s.rows.Lists)) {
		list := s.rows.Lists[session]
		follows := func(topic string) bool { return routing.Match(topic, entry.Topic) }
		if !slices.ContainsFunc(list.List.Topics, follows) {
			continue
		}
		if _, err := s.storeCopy(session, list, entry.Message, number); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) storeCopy(session string, list *storedList, message native.SessionMailCopy, logSeq uint64) (uint64, error) {
	entries := s.mailboxes.Entries[session]
	stored := message
	stored.Session, stored.Seq, stored.Before = session, s.mailboxes.Last+1, 0
	stored.LogID, stored.LogSeq, stored.ListSeq = s.log.ID, logSeq, list.List.Name
	if len(entries) > 0 {
		before := entries[len(entries)-1].Copy
		stored.Before = before.Seq
		if logSeq == 0 {
			stored.LogID, stored.LogSeq = before.LogID, before.LogSeq
		}
	}
	frame, err := s.liveFrame(stored, list)
	if err != nil {
		return 0, err
	}
	s.mailboxes.Last = stored.Seq
	s.mailboxes.Entries[session] = append(entries, mailboxEntry{Copy: stored, StoredAt: s.now()})
	if stored.Kind == native.SessionLiveGap || maySee(stored, list.Scope) {
		s.live = append(s.live, frame)
	}
	return stored.Seq, nil
}

// Live gives every live copy that was sent since the last call, in their order, each on the live subject of the rights
// under which it was copied.
func (s *Service) Live() []Frame {
	s.mu.Lock()
	defer s.mu.Unlock()
	sent := s.live
	s.live = nil
	return sent
}

func (s *Service) liveFrame(stored native.SessionMailCopy, list *storedList) (Frame, error) {
	subject, err := native.SessionLiveSubject(stored.Session, list.List.ContextID)
	if err != nil {
		return Frame{}, err
	}
	mailbox, err := native.SessionMailboxSubject(stored.Session, list.List.ContextID)
	if err != nil {
		return Frame{}, err
	}
	frame := Frame{Subject: subject, Body: []byte("{}"), Headers: map[string][]string{
		native.HeaderMailboxID: {s.mailboxes.ID}, native.HeaderMailboxBefore: {native.FormatSequence(stored.Before)},
	}}
	if stored.Kind != native.SessionLiveGap {
		readable := stored
		readable.Fault = ""
		if !knownKind(stored.Kind) {
			readable.Kind = native.SessionMailCopyKindMessage
		}
		headers, body, err := native.EncodeSessionLiveCopy(native.SessionLiveCopy{MailboxID: s.mailboxes.ID, SessionMailCopy: readable})
		if err != nil {
			return Frame{}, err
		}
		frame.Headers, frame.Body = headers.Map(), body
	}
	if stored.Fault != "" {
		frame.Body = []byte("{")
	}
	frame.Headers[native.HeaderKind] = []string{stored.Kind}
	frame.Headers[native.HeaderNatsStream] = []string{native.MailboxStream}
	frame.Headers[native.HeaderNatsSubject] = []string{mailbox}
	frame.Headers[native.HeaderNatsSequence] = []string{native.FormatSequence(stored.Seq)}
	return frame, nil
}

func knownKind(kind string) bool {
	return kind == native.SessionMailCopyKindMessage || kind == native.SessionMailCopyKindTooLarge || kind == native.SessionMailCopyKindProjectRemoved
}

func maySee(stored native.SessionMailCopy, scope native.CanonicalScope) bool {
	return stored.Kind == native.SessionMailCopyKindProjectRemoved || stored.OriginProject == "" || slices.Contains(scope.Projects, stored.OriginProject)
}
