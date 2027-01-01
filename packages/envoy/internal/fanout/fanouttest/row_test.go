package fanouttest

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/copywrite"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestRowNeverMovesBackForCoveredCopyResults(t *testing.T) {
	standing := copywrite.Result{
		Copy:   route.Copy{MessageID: "queued-10", Change: 1},
		Answer: copywrite.Answer{Outcome: copywrite.Stored, Seq: 2},
		Before: 1, At: 200,
		Header: native.CopyHeader{MailboxID: "mailbox", LogID: "log", LogSeq: 20, MessageID: "standing-20", Change: 2},
	}
	row := &rowSession{}
	row.apply(rowChange{seq: 10, copy: &standing})
	if row.row.Copy != 2 || row.row.MessageID != "standing-20" || row.row.Change != 2 {
		t.Fatalf("row used queued identity instead of standing copy: %+v", row.row)
	}
	row.apply(rowChange{seq: 15, copy: &copywrite.Result{
		Answer: copywrite.Answer{Outcome: copywrite.Stored, Seq: 3}, Before: 2, At: 300,
		Header: native.CopyHeader{MailboxID: "mailbox", Kind: native.SessionLiveGap},
	}})
	before := row.row
	before.Steps = slices.Clone(row.row.Steps)
	history := slices.Clone(row.history)
	row.apply(rowChange{seq: 20, copy: &standing})
	if !reflect.DeepEqual(row.row, before) || !slices.Equal(row.history, history) {
		t.Fatalf("covered copy moved row back or changed history: row=%+v history=%v", row.row, row.history)
	}
	row.apply(rowChange{seq: 21, copy: &copywrite.Result{Answer: copywrite.Answer{Outcome: copywrite.Stored, Seq: 3}, Header: standing.Header}})
	if !reflect.DeepEqual(row.row, before) || !slices.Equal(row.history, history) {
		t.Fatalf("equal copy rewrote row or history: row=%+v history=%v", row.row, row.history)
	}
	row.apply(rowChange{seq: 30, copy: &copywrite.Result{
		Answer: copywrite.Answer{Outcome: copywrite.Stored, Seq: 4}, Before: 3, At: 400,
		Header: native.CopyHeader{MailboxID: "mailbox", LogID: "log", LogSeq: 30, MessageID: "later-30", Change: 4},
	}})
	if row.row.Copy != 4 || row.row.LogSeq != 30 || row.row.MessageID != "later-30" || !slices.Equal(row.history, []uint64{3, 2}) {
		t.Fatalf("later copy did not advance row: %+v history=%v", row.row, row.history)
	}
}

func TestCoveredCopyMakesAStandingGapRow(t *testing.T) {
	for _, tc := range []struct {
		name, logID, reason          string
		change, copy, lastLost, want uint64
	}{
		{name: "match", logID: "log", change: 3, copy: 1, reason: native.FanoutGapListChainBroken, lastLost: 50, want: 50},
		{name: "other-log", logID: "old-log", change: 3, copy: 1, reason: native.FanoutGapListChainBroken, lastLost: 50},
		{name: "other-change", logID: "log", change: 1, copy: 1, reason: native.FanoutGapListChainBroken, lastLost: 50},
		{name: "empty-row", reason: native.FanoutGapListChainBroken, lastLost: 50, want: 50},
		{name: "subagent-before-list", logID: "log", change: 3, copy: 1, reason: native.FanoutGapSubagentMailBeforeList},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := &rowSession{row: native.FanoutRow{
				Copy: tc.copy, MailboxID: "mailbox", LogID: tc.logID, LogSeq: 10,
				LogTime: 100, StoredAt: 110, MessageID: strings.Repeat("a", 64), Change: tc.change,
			}}
			standing := copywrite.Result{
				Copy:   route.Copy{Kind: native.SessionMailCopyKindMessage, MessageID: strings.Repeat("b", 64), Change: 2},
				Answer: copywrite.Answer{Outcome: copywrite.Stored, Seq: 2},
				Before: 1, At: 200,
				Header: native.CopyHeader{MailboxID: "mailbox", MailboxBefore: 1, LogID: "log", Kind: native.SessionLiveGap, MessageID: strings.Repeat("c", 64), Change: 3},
			}
			standing.Gap = native.FanoutGap{Reason: tc.reason, LastLostLogSeq: tc.lastLost, Since: 1}
			row.apply(rowChange{seq: 40, copy: &standing})
			if !row.row.Gap || row.row.Copy != 2 || row.row.Change != 3 || row.row.MessageID != strings.Repeat("c", 64) || row.row.LogID != "log" || row.row.LogSeq != tc.want || row.row.LogTime != 0 || row.row.StoredAt != 200 {
				t.Fatalf("covered copy made a copy row instead of the standing gap: %+v", row.row)
			}
			if _, err := row.row.Encode(); err != nil {
				t.Fatalf("standing gap row is invalid: %v", err)
			}
			before := row.row
			before.Steps = slices.Clone(row.row.Steps)
			row.apply(rowChange{seq: 50, copy: &standing})
			if !reflect.DeepEqual(row.row, before) {
				t.Fatalf("same gap rewrote the row: %+v", row.row)
			}
			older := standing
			older.Answer.Seq = 1
			row.apply(rowChange{seq: 39, copy: &older})
			if !reflect.DeepEqual(row.row, before) {
				t.Fatalf("older gap rewrote the row: %+v", row.row)
			}
			later := copywrite.Result{
				Answer: copywrite.Answer{Outcome: copywrite.Stored, Seq: 3}, Before: 2, At: 300,
				Header: native.CopyHeader{MailboxID: "mailbox", LogID: "log", LogSeq: 51, LogTime: 250, Kind: native.SessionMailCopyKindMessage, MessageID: strings.Repeat("d", 64), Change: 3},
			}
			row.apply(rowChange{seq: 51, copy: &later})
			wantHistory := []uint64{2}
			if tc.copy != 0 {
				wantHistory = append(wantHistory, 1)
			}
			if row.row.Gap || row.row.LogSeq != 51 || row.row.LogTime != 250 || !slices.Equal(row.history, wantHistory) {
				t.Fatalf("copy after gap did not become a copy row: %+v history=%v", row.row, row.history)
			}
		})
	}
}
