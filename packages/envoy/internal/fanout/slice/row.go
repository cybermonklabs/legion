package slice

import (
	"bytes"
	"slices"

	"github.com/sjawhar/envoy/internal/fanout/copywrite"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func cloneRow(row native.FanoutRow) native.FanoutRow {
	row.Steps = slices.Clone(row.Steps)
	return row
}

func entryOf(r copywrite.Result) state.MailboxEntry {
	return state.MailboxEntry{Seq: r.Answer.Seq, Before: r.Before, At: r.At, Header: r.Header, Gap: r.Gap}
}

func sameStay(row *native.FanoutRow, r copywrite.Result) bool {
	return row.LogID == r.Header.LogID && row.Change == r.Header.Change
}

func raiseSource(row *native.FanoutRow, r copywrite.Result) bool {
	gap, source, gapAt := r.Header.Kind == native.SessionLiveGap, r.Header.LogSeq, int64(0)
	if gap {
		source, gapAt = r.Gap.LastLostLogSeq, r.At
	}
	if !sameStay(row, r) || source <= row.LogSeq || gap && row.LogTime > gapAt {
		return false
	}
	row.Gap = row.Gap || gap
	row.LogSeq, row.LogTime, row.GapAt = source, r.Header.LogTime, gapAt
	return true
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
