package state

import (
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// MailboxEntry is one entry that stands in a session's mailbox: its number, the number before it that it
// names, when the mailbox stored it, its header, and its body where it is a gap.
type MailboxEntry struct {
	Seq, Before uint64
	At          int64
	Header      native.CopyHeader
	Gap         native.FanoutGap
}

func (e MailboxEntry) isGap() bool { return e.Header.Kind == native.SessionLiveGap }

type rowSource struct {
	logSeq         uint64
	logTime, gapAt int64
}

func (e MailboxEntry) source() rowSource {
	switch {
	case !e.isGap():
		return rowSource{logSeq: e.Header.LogSeq, logTime: e.Header.LogTime}
	case e.Gap.LastLostLogSeq != 0:
		return rowSource{logSeq: e.Gap.LastLostLogSeq, gapAt: e.At}
	}
	return rowSource{}
}

// ApplyEntry makes e the newest entry that row names, and does nothing where row names e or a later one
// already. Of a gap, and of a project_removed word, row keeps the log number that it has where that one is
// of the same stay and log and not lower: neither says that the session got less.
func ApplyEntry(row *native.FanoutRow, e MailboxEntry) {
	if e.Seq <= row.Copy {
		return
	}
	steps := make([]uint64, 0, native.FanoutStepsMax)
	if row.Copy != 0 {
		steps = append(steps, row.Copy)
		steps = append(steps, row.Steps[:min(len(row.Steps), native.FanoutStepsMax-1)]...)
	} else {
		steps = append(steps, e.Before)
	}
	gap, source := e.isGap(), e.source()
	standing := rowSource{logSeq: row.LogSeq, logTime: row.LogTime, gapAt: row.GapAt}
	sameStay := row.LogID == e.Header.LogID && row.Change == e.Header.Change
	switch {
	case gap && row.Copy != 0 && !sameStay:
		source = rowSource{}
	case gap && source.logSeq <= standing.logSeq:
		source = standing
	case e.Header.Kind == native.SessionMailCopyKindProjectRemoved && row.Copy != 0 && sameStay && standing.logSeq > source.logSeq:
		source, gap = standing, row.Gap
	}
	row.Copy, row.StoredAt, row.Steps = e.Seq, e.At, steps
	row.MailboxID, row.MessageID = e.Header.MailboxID, e.Header.MessageID
	row.LogID, row.LogSeq, row.LogTime, row.GapAt = e.Header.LogID, source.logSeq, source.logTime, source.gapAt
	row.Change, row.Gap = e.Header.Change, gap
	if gap && e.Gap.Reason == native.FanoutGapSubagentMailBeforeList {
		row.SubagentBeforeList = nil
	}
}

// ApplyList makes list the newest list entry that row names. An entry that is written back keeps its
// write id, so the one before it stays the one before it.
func ApplyList(row *native.FanoutRow, list native.FanoutListEntry) {
	if row.List != nil && row.List.WriteID != list.WriteID {
		row.PreviousList = row.List
	}
	row.List, row.LogID = &list, list.LogID
}
