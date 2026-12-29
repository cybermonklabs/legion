package sessionmailtest

import (
	"slices"

	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type settled struct {
	record record
	lists  listCopy
	base   *mailrules.LogPosition
}

func (s *Service) load(session string) (record, listCopy) {
	found, hasRecord := s.records.Sessions[session]
	lists, hasLists := s.records.Lists[session]
	known := hasRecord || hasLists || s.latestList(session) != nil || s.rows.Lists[session] != nil || len(s.mailboxes.Entries[session]) > 0
	if !hasRecord {
		found.MailboxID, found.LogID, found.RowsID, found.Place.LogID = s.mailboxes.ID, s.log.ID, s.rows.ID, s.log.ID
	}
	if !known {
		found.RecordsID, found.StatedRecordsID, lists.RecordsID = s.records.ID, s.records.ID, s.records.ID
	}
	return found, lists
}

func (s *Service) save(session string, noted record, lists listCopy) {
	s.records.Sessions[session], s.records.Lists[session] = noted, lists
}

func (s *Service) settle(session string, base *native.SessionListBase, start, whole bool) (settled, bool) {
	noted, lists := s.load(session)
	finished, latest, row := lists.Newest, s.latestList(session), s.rows.Lists[session]
	facts := mailrules.ReconcileFacts{
		LogID: s.log.ID, RecordLogID: noted.LogID, LogLast: s.log.Last, Now: s.now(), Start: start, Whole: whole,
		Finished: entryOf(finished), Before: entryOf(lists.Before), Newest: entryOf(latest), NewestRead: true,
		Row: positionOf(row), RowID: writeOf(row), RowKnown: true, Fanout: s.rows.Place, AllSlicesPlaced: true,
		WholeWanted: lists.WholeWanted, LastCount: lists.LastCount,
		RecordsCurrent: lists.RecordsID == s.records.ID, BackupReached: true,
		BothStoresChanged: noted.RecordsID != s.records.ID && s.logChangedSince(noted, latest),
		OpenLostGap:       hasOpenLoss(noted),
	}
	facts.AtFinished = entryOf(s.listAt(session, positionOf(finished).LogSeq))
	facts.AtRow = entryOf(s.listAt(session, facts.Row.LogSeq))
	facts.Base, facts.BaseWrite, facts.AtBase = s.baseFacts(base, finished, latest)
	decision := mailrules.ReconcileList(facts)
	if decision.Status != "take" && decision.Status != "no_list" && decision.Status != "repair" {
		return settled{}, false
	}
	if s.logIsBehind(lists, row, decision.Above) {
		if named := decision.Base; named != nil && (lists.NamedByBase == nil || lists.NamedByBase.LogID != named.LogID || lists.NamedByBase.LogSeq < named.LogSeq) {
			lists.NamedByBase = named
			s.records.Lists[session] = lists
		}
		return settled{}, false
	}
	if !s.noteLosses(session, &noted, decision.Gap) {
		return settled{}, false
	}
	s.records.Sessions[session] = noted
	lists.RecordsID, lists.WholeWanted, lists.LastCount = s.records.ID, decision.WholeWanted, decision.LastCount
	if decision.Status == "repair" {
		var ok bool
		if lists, ok = s.writeBack(session, lists, decision.Entry, &decision.Above); !ok {
			return settled{}, false
		}
	} else if decision.Entry != nil {
		lists.finish(withWrite(decision.Entry.WriteID, finished, latest, row).as(*decision.Entry))
	} else {
		lists.Newest, lists.Before = nil, finished
	}
	s.save(session, noted, lists)
	return settled{record: noted, lists: lists, base: decision.Base}, true
}

func (s *Service) logChangedSince(noted record, latest *storedList) bool {
	return noted.LogID != s.log.ID ||
		noted.RecordsID == "" && latest != nil && s.log.Recovery.Before != "" && latest.Entry.Number <= s.log.Recovery.Through
}

func (s *Service) baseFacts(base *native.SessionListBase, lists ...*storedList) (*mailrules.LogPosition, string, *mailrules.ListBaseRead) {
	if base == nil || base.LogID != s.log.ID {
		return nil, "", nil
	}
	write := ""
	for _, list := range lists {
		if write == "" && positionOf(list).LogSeq == base.ListSeq {
			write = writeOf(list)
		}
	}
	return &mailrules.LogPosition{LogID: base.LogID, LogSeq: base.ListSeq}, write,
		&mailrules.ListBaseRead{LogID: s.log.ID, Number: base.ListSeq, First: base.ListSeq + 1, Leader: true}
}

func (s *Service) logIsBehind(lists listCopy, row *storedList, above mailrules.LogPosition) bool {
	return mailrules.BeforeListSend(mailrules.ListSendFacts{
		Write: mailrules.ListWrite{LogID: s.log.ID}, LogID: s.log.ID, LogLast: s.log.Last,
		Finished: entryOf(lists.Newest), Before: entryOf(lists.Before), Fanout: s.rows.Place, Row: positionOf(row),
		Base: lists.NamedByBase, Above: &above, Lost: true, GapNoted: true,
	}).LogBehind != 0
}

func (s *Service) noteLosses(session string, noted *record, listLost bool) bool {
	mailboxesChanged, logChanged := noted.MailboxID != s.mailboxes.ID, noted.LogID != s.log.ID
	recordsChanged := noted.RecordsID != s.records.ID
	if mailboxesChanged {
		recovered := mailrules.RecoverMailbox(noted.MailboxNumbers, mailrules.MailboxRecoveryFacts{
			MailboxID: s.mailboxes.ID, Gap: s.recoveryGap(session, noted.MailboxID, s.mailboxes.Recovery),
			Parts: []mailrules.MailboxRecoveryPart{{
				PreviousPart: noted.MailboxID, Before: s.mailboxes.Recovery.Before, Through: s.mailboxes.Recovery.Through,
			}},
		})
		if s.gapsForbidden || !recovered.Write {
			return false
		}
		noted.MailboxNumbers = recovered.Record
	}
	if logChanged && !s.note(noted, mailrules.AddGap, s.recoveryGap(session, noted.LogID, s.log.Recovery)) {
		return false
	}
	if (recordsChanged || noted.RowsID != s.rows.ID) && !s.note(noted, mailrules.AddGap, s.lossOfUnknownStart(session)) {
		return false
	}
	if listLost && !logChanged && !recordsChanged && !s.note(noted, mailrules.AddListBaseGap, s.lossOfUnknownStart(session)) {
		return false
	}
	noted.LogID, noted.RecordsID, noted.RowsID = s.log.ID, s.records.ID, s.rows.ID
	return true
}

func (s *Service) note(noted *record, add func([]mailrules.Gap, mailrules.Gap) mailrules.GapDecision, gap mailrules.Gap) bool {
	if s.gapsForbidden {
		return false
	}
	decision := add(noted.Gaps, gap)
	if decision.Write {
		noted.Gaps = decision.Gaps
	}
	return decision.Write
}

func hasOpenLoss(noted record) bool {
	return slices.ContainsFunc(noted.Gaps, func(gap mailrules.Gap) bool { return gap.Kind == native.SessionMailGapKindLost })
}

func (s *Service) lossSince(session string, since int64) mailrules.Gap {
	return mailrules.Gap{Kind: native.SessionMailGapKindLost, Session: session, MailboxID: s.mailboxes.ID, Since: since}
}

func (s *Service) lossOfUnknownStart(session string) mailrules.Gap {
	gap := s.lossSince(session, s.now()-retentionMS)
	gap.OpenStart = true
	return gap
}

func (s *Service) recoveryGap(session, before string, store recovery) mailrules.Gap {
	if store.Before != before {
		return s.lossOfUnknownStart(session)
	}
	return s.lossSince(session, store.At)
}

func (s *Service) writeList(session string, list storedList, write mailrules.ListWrite) *storedList {
	send := mailrules.BeforeListSend(mailrules.ListSendFacts{Write: write, LogID: s.log.ID, LogLast: s.log.Last, Lost: true, GapNoted: true})
	if !send.Send || positionOf(s.latestList(session)).LogSeq != write.After {
		return nil
	}
	s.log.Last++
	entry := write.Entry
	entry.Number = s.log.Last
	stored := list.as(entry)
	s.log.Entries[s.log.Last] = logEntry{Session: session, List: stored, StoredAt: s.now()}
	return stored
}

func (s *Service) beginWrite(session string, now settled, kind string) mailrules.ListWrite {
	facts := mailrules.NewListWriteFacts{
		LogID: s.log.ID, LogLast: s.log.Last, WriteID: s.randomID(), Kind: kind, Before: entryOf(now.lists.Before),
		Landing: entryOf(s.latestList(session)), LastCount: now.lists.LastCount, Fanout: s.rows.Place,
		Row: positionOf(s.rows.Lists[session]), Base: now.base,
	}
	if now.lists.Newest != nil {
		facts.Finished = now.lists.Newest.Entry
	}
	if now.lists.WholeWanted != nil {
		facts.Above = &now.lists.WholeWanted.Above
	}
	return mailrules.BeginListWrite(facts)
}

func (s *Service) writeWasRefused(session string, now settled) {
	noted := now.record
	if !s.note(&noted, mailrules.AddListBaseGap, s.lossOfUnknownStart(session)) {
		return
	}
	s.records.Sessions[session] = noted
	var above *mailrules.LogPosition
	if now.lists.WholeWanted != nil {
		above = &now.lists.WholeWanted.Above
	}
	if lists, ok := s.writeBack(session, now.lists, nil, above); ok {
		s.save(session, noted, lists)
	}
}

func (s *Service) writeBack(session string, lists listCopy, recovered *mailrules.ListEntry, above *mailrules.LogPosition) (listCopy, bool) {
	finished, latest, row := lists.Newest, s.latestList(session), s.rows.Lists[session]
	landing := mailrules.BeforeListRewrite(mailrules.LandingFacts{
		LogID: s.log.ID, RecordLogID: s.log.ID, LogLast: s.log.Last, Finished: finished.Entry, Recovered: recovered,
		Before: entryOf(lists.Before), Landing: entryOf(latest), Fanout: s.rows.Place, Row: positionOf(row), RowID: writeOf(row), Above: above,
	})
	if landing.Take != nil {
		lists.finish(withWrite(landing.Take.WriteID, finished, latest, row).as(*landing.Take))
		return lists, true
	}
	stored := s.writeList(session, *withWrite(landing.Writing.Entry.WriteID, finished, latest, row), landing.Writing)
	if stored == nil {
		return lists, false
	}
	lists.finish(stored)
	return lists, true
}

func (lists *listCopy) finish(next *storedList) {
	if writeOf(lists.Newest) != next.Entry.WriteID {
		lists.Before = lists.Newest
	}
	lists.Newest, lists.LastCount = next, max(lists.LastCount, next.Entry.Count)
}

func (lists listCopy) inForce() *mailrules.List {
	if lists.Newest == nil || lists.Newest.List.Kind != "list" {
		return nil
	}
	return &lists.Newest.List
}

func (s *Service) listAt(session string, number uint64) *storedList {
	found := s.log.Entries[number]
	if found.List == nil || found.Session != session {
		return nil
	}
	entry := found.List.Entry
	entry.LogID = s.log.ID
	return found.List.as(entry)
}

func (s *Service) latestList(session string) *storedList {
	latest := uint64(0)
	for number, entry := range s.log.Entries {
		if entry.List != nil && entry.Session == session {
			latest = max(latest, number)
		}
	}
	return s.listAt(session, latest)
}

func (list storedList) as(entry mailrules.ListEntry) *storedList {
	list.Entry = entry
	list.List.LogID, list.List.Name, list.List.WriteID = entry.LogID, entry.Number, entry.WriteID
	return &list
}

func withWrite(id string, lists ...*storedList) *storedList {
	i := slices.IndexFunc(lists, func(list *storedList) bool { return writeOf(list) == id })
	return lists[i]
}

func entryOf(list *storedList) *mailrules.ListEntry {
	if list == nil {
		return nil
	}
	entry := list.Entry
	return &entry
}

func positionOf(list *storedList) mailrules.LogPosition {
	if list == nil {
		return mailrules.LogPosition{}
	}
	return mailrules.LogPosition{LogID: list.Entry.LogID, LogSeq: list.Entry.Number}
}

func writeOf(list *storedList) string {
	if list == nil {
		return ""
	}
	return list.Entry.WriteID
}
