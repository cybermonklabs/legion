package slice

import (
	"bytes"
	"slices"

	"github.com/sjawhar/envoy/internal/fanout/copywrite"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func cloneRow(row native.FanoutRow) native.FanoutRow {
	row.Steps = slices.Clone(row.Steps)
	return row
}

type rowSource struct {
	logSeq         uint64
	logTime, gapAt int64
}

func sourceNamed(r copywrite.Result) rowSource {
	switch {
	case r.Header.Kind != native.SessionLiveGap:
		return rowSource{logSeq: r.Header.LogSeq, logTime: r.Header.LogTime}
	case r.Gap.LastLostLogSeq != 0:
		return rowSource{logSeq: r.Gap.LastLostLogSeq, gapAt: r.At}
	}
	return rowSource{}
}

func applyCopy(row *native.FanoutRow, r copywrite.Result) {
	if r.Answer.Seq <= row.Copy {
		return
	}
	steps := make([]uint64, 0, native.FanoutStepsMax)
	if row.Copy != 0 {
		steps = append(steps, row.Copy)
		steps = append(steps, row.Steps[:min(len(row.Steps), native.FanoutStepsMax-1)]...)
	} else {
		steps = append(steps, r.Before)
	}
	gap := r.Header.Kind == native.SessionLiveGap
	source, standing := sourceNamed(r), rowSource{logSeq: row.LogSeq, logTime: row.LogTime, gapAt: row.GapAt}
	switch {
	case gap && row.Copy != 0 && !sameStay(row, r):
		source = rowSource{}
	case gap && source.logSeq <= standing.logSeq:
		source = standing
	case r.Header.Kind == native.SessionMailCopyKindProjectRemoved && row.Copy != 0 && sameStay(row, r) && standing.logSeq > source.logSeq:
		source, gap = standing, row.Gap
	}
	row.Copy, row.StoredAt, row.Steps = r.Answer.Seq, r.At, steps
	row.MailboxID, row.MessageID = r.Header.MailboxID, r.Header.MessageID
	row.LogID, row.LogSeq, row.LogTime, row.GapAt = r.Header.LogID, source.logSeq, source.logTime, source.gapAt
	row.Change, row.Gap = r.Header.Change, gap
	if gap && r.Gap.Reason == native.FanoutGapSubagentMailBeforeList {
		row.SubagentBeforeList = nil
	}
}

func sameStay(row *native.FanoutRow, r copywrite.Result) bool {
	return row.LogID == r.Header.LogID && row.Change == r.Header.Change
}

func raiseSource(row *native.FanoutRow, r copywrite.Result) bool {
	source := sourceNamed(r)
	if !sameStay(row, r) || source.logSeq <= row.LogSeq || source.gapAt != 0 && row.LogTime > source.gapAt {
		return false
	}
	row.Gap = row.Gap || r.Header.Kind == native.SessionLiveGap
	row.LogSeq, row.LogTime, row.GapAt = source.logSeq, source.logTime, source.gapAt
	return true
}

func applyList(row *native.FanoutRow, list native.FanoutListEntry) {
	if row.List != nil && row.List.WriteID != list.WriteID {
		row.PreviousList = row.List
	}
	row.List, row.LogID = &list, list.LogID
}

func covered(row *native.FanoutRow, source string, c route.Copy, m route.Message, earlier []string) bool {
	if row.Copy == 0 || row.LogID != m.LogID || row.Change < c.Change {
		return false
	}
	if row.Change > c.Change || row.MessageID == c.MessageID {
		return true
	}
	if row.GapAt != 0 && m.StoredAt > row.GapAt {
		return false
	}
	if row.LogSeq != m.Seq || source == "" {
		return row.LogSeq > m.Seq || row.LogSeq == m.Seq && len(earlier) == 0
	}
	return !slices.Contains(earlier, source)
}

type standing int

const (
	standingOwn standing = iota
	standingOlder
	standingNewer
	standingOther
)

func compareRow(found *native.FanoutRow, own native.FanoutRow, mailboxID string) standing {
	if found == nil {
		return standingOlder
	}
	stored, storedErr := found.Encode()
	wanted, wantedErr := own.Encode()
	switch {
	case storedErr == nil && wantedErr == nil && bytes.Equal(stored, wanted):
		return standingOwn
	case found.LogID != own.LogID, found.Copy != 0 && found.MailboxID != mailboxID:
		return standingOther
	case found.Copy > own.Copy:
		return standingNewer
	case listSeq(found.List) > listSeq(own.List),
		found.Copy != 0 && found.Copy == own.Copy && found.MessageID != own.MessageID:
		return standingOther
	}
	return standingOlder
}

func listSeq(list *native.FanoutListEntry) uint64 {
	if list == nil {
		return 0
	}
	return list.LogSeq
}
