package slice

import (
	"bytes"
	"reflect"
	"slices"

	"github.com/sjawhar/envoy/internal/fanout/copywrite"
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

type standing int

const (
	standingOwn standing = iota
	standingOlder
	standingNewer
	standingOther
)

// compareRow says how found, the row that stands, counts beside the slice's own. Two rows are the same where they are
// written the same, which writes each one out and reads it again. At a start nearly every row is its own equal, so that is
// looked at first.
func compareRow(found *native.FanoutRow, own native.FanoutRow, mailboxID string) standing {
	if found == nil {
		return standingOlder
	}
	if reflect.DeepEqual(*found, own) {
		return standingOwn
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
