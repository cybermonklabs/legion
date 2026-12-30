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
	gap := r.Header.Kind == native.CopyKindGap
	logSeq := r.Header.LogSeq
	if gap {
		logSeq = 0
		if row.Copy == 0 || row.LogID == r.Header.LogID && row.Change == r.Header.Change {
			logSeq = r.Gap.LastLostLogSeq
		}
	}
	row.Copy, row.StoredAt, row.Steps = r.Answer.Seq, r.At, steps
	row.MailboxID, row.MessageID = r.Header.MailboxID, r.Header.MessageID
	row.LogID, row.LogSeq, row.LogTime = r.Header.LogID, logSeq, r.Header.LogTime
	row.Change, row.Gap = r.Header.Change, gap
}

func applyList(row *native.FanoutRow, list native.FanoutListEntry) {
	if row.List != nil && row.List.WriteID != list.WriteID {
		row.PreviousList = row.List
	}
	row.List, row.LogID = &list, list.LogID
}

func covered(row *native.FanoutRow, c route.Copy, m route.Message, earlier []string) bool {
	if row.Copy == 0 || row.LogID != m.LogID || row.Change != c.Change {
		return false
	}
	if row.MessageID == c.MessageID {
		return true
	}
	return row.LogSeq > m.Seq || row.LogSeq == m.Seq && !slices.Contains(earlier, row.MessageID)
}

type standing int

const (
	standingOwn standing = iota
	standingOlder
	standingOther
)

func compareRow(found *native.FanoutRow, own native.FanoutRow) standing {
	if found == nil {
		return standingOlder
	}
	stored, storedErr := found.Encode()
	wanted, wantedErr := own.Encode()
	switch {
	case storedErr == nil && wantedErr == nil && bytes.Equal(stored, wanted):
		return standingOwn
	case found.LogID != own.LogID, found.Copy != 0 && found.MailboxID != own.MailboxID,
		found.Copy > own.Copy, listSeq(found.List) > listSeq(own.List),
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
