package state

import (
	"bytes"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestARowTakesTheStandingEntryAndNeverAnOlderOne(t *testing.T) {
	entry := func(seq, before, logSeq uint64) MailboxEntry {
		return MailboxEntry{Seq: seq, Before: before, At: int64(seq * 10), Header: native.CopyHeader{
			MailboxID: "mailbox", LogID: "log", LogSeq: logSeq, LogTime: int64(logSeq), MessageID: fmt.Sprintf("%064x", seq), Change: 2,
		}}
	}
	row := native.FanoutRow{LogID: "log", FromChange: 7, RemovalSeq: 12, ReadyOwed: &native.FanoutListID{LogSeq: 9, WriteID: "owed"}}
	for _, e := range []MailboxEntry{entry(1, 0, 2), entry(3, 1, 6), entry(6, 3, 12)} {
		ApplyEntry(&row, e)
	}
	if row.Copy != 6 || row.LogSeq != 12 || row.StoredAt != 60 || row.MessageID != fmt.Sprintf("%064x", 6) || !slices.Equal(row.Steps, []uint64{3, 1, 0}) {
		t.Errorf("the row after the entries 1, 3 and 6: %+v", row)
	}
	if row.FromChange != 7 || row.RemovalSeq != 12 || row.ReadyOwed.WriteID != "owed" {
		t.Errorf("an entry changed what the row notes beside the mailbox: %+v", row)
	}
	before := row
	before.Steps = slices.Clone(row.Steps)
	for _, e := range []MailboxEntry{entry(6, 3, 40), entry(3, 1, 40)} {
		if ApplyEntry(&row, e); !reflect.DeepEqual(row, before) {
			t.Errorf("entry %d changed a row that names 6: %+v", e.Seq, row)
		}
	}
	for seq := range uint64(native.FanoutStepsMax) {
		ApplyEntry(&row, entry(7+seq, 6+seq, 13+seq))
	}
	if len(row.Steps) != native.FanoutStepsMax || row.Steps[0] != row.Copy-1 || row.Steps[native.FanoutStepsMax-1] != 6 {
		t.Errorf("a full row names %d steps, from %d to %d", len(row.Steps), row.Steps[0], row.Steps[len(row.Steps)-1])
	}
}

func TestWhatEachEntryLeavesOfTheRowsNumber(t *testing.T) {
	type number struct {
		seq       uint64
		time, gap int64
	}
	entry := func(kind string, change uint64, logID string) MailboxEntry {
		return MailboxEntry{Seq: 6, Before: 5, At: 60, Header: native.CopyHeader{
			MailboxID: "mailbox", LogID: logID, MessageID: strings.Repeat("b", 64), Change: change, Kind: kind,
		}}
	}
	copied := func(kind string, seq uint64) MailboxEntry {
		e := entry(kind, 2, "log")
		e.Header.LogSeq, e.Header.LogTime = seq, int64(seq*10)
		return e
	}
	message := func(seq uint64) MailboxEntry { return copied(native.SessionMailCopyKindMessage, seq) }
	word := func(seq uint64) MailboxEntry { return copied(native.SessionMailCopyKindProjectRemoved, seq) }
	gap := func(change uint64, logID, reason string, last uint64) MailboxEntry {
		e := entry(native.SessionLiveGap, change, logID)
		e.Gap = native.FanoutGap{Reason: reason, LastLostLogSeq: last}
		return e
	}
	missing := gap(2, "log", native.FanoutGapCopyMissing, 0)
	missing.Gap.LogSeq, missing.Gap.LogTime = 24, 240
	none, byCopy, byGap := number{}, number{20, 200, 0}, number{20, 0, 50}
	for _, c := range []struct {
		name   string
		before number
		entry  MailboxEntry
		after  number
		gap    bool
	}{
		{"a copy", byCopy, message(24), number{24, 240, 0}, false},
		{"a copy behind a gap's number", byGap, message(24), number{24, 240, 0}, false},
		{"a copy of a number that is used again", byGap, message(12), number{12, 120, 0}, false},
		{"a word with a lower number", byCopy, word(12), byCopy, false},
		{"a word with a lower number than a gap's", byGap, word(12), byGap, true},
		{"a word with a higher number", byCopy, word(24), number{24, 240, 0}, false},
		{"a gap with a higher number", byCopy, gap(2, "log", native.FanoutGapStoodStill, 24), number{24, 0, 60}, true},
		{"a gap with a higher number than a gap's", byGap, gap(2, "log", native.FanoutGapStoodStill, 24), number{24, 0, 60}, true},
		{"copy_missing", byCopy, missing, byCopy, true},
		{"copy_missing behind a gap's number", byGap, missing, byGap, true},
		{"row_lost", byCopy, gap(2, "log", native.FanoutGapRowLost, 0), byCopy, true},
		{"subagent_mail_before_list", byCopy, gap(2, "log", native.FanoutGapSubagentMailBeforeList, 0), byCopy, true},
		{"a gap with the row's own number", byCopy, gap(2, "log", native.FanoutGapListMissing, 20), byCopy, true},
		{"a gap with a lower number", byCopy, gap(2, "log", native.FanoutGapListMissing, 12), byCopy, true},
		{"a gap of another stay", byCopy, gap(3, "log", native.FanoutGapListMissing, 24), none, true},
		{"a gap of another log", byCopy, gap(2, "new", native.FanoutGapListMissing, 24), none, true},
		{"a gap on a row without an entry", none, gap(2, "log", native.FanoutGapListMissing, 24), number{24, 0, 60}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			row := native.FanoutRow{LogID: "log", SubagentBeforeList: &native.FanoutSubagentBeforeList{LogSeq: 7, StoredAt: 1}}
			if c.before != none {
				row.Copy, row.StoredAt, row.MailboxID, row.MessageID, row.Change, row.Steps = 5, 50, "mailbox", strings.Repeat("a", 64), 2, []uint64{0}
				row.LogSeq, row.LogTime, row.GapAt, row.Gap = c.before.seq, c.before.time, c.before.gap, c.before.gap != 0
			}
			ApplyEntry(&row, c.entry)
			if got := (number{row.LogSeq, row.LogTime, row.GapAt}); got != c.after || row.Gap != c.gap {
				t.Errorf("after %s the row goes by %v (a gap: %t), want %v (a gap: %t)", c.name, got, row.Gap, c.after, c.gap)
			}
			if row.Copy != 6 || row.StoredAt != 60 || row.MessageID != c.entry.Header.MessageID || row.LogID != c.entry.Header.LogID || row.Change != c.entry.Header.Change {
				t.Errorf("after %s the row does not name that entry: %+v", c.name, row)
			}
			if told := c.entry.Gap.Reason == native.FanoutGapSubagentMailBeforeList; told != (row.SubagentBeforeList == nil) {
				t.Errorf("after %s the row notes the subagent's message as %+v", c.name, row.SubagentBeforeList)
			}
			if _, err := row.Encode(); err != nil {
				t.Errorf("the row after %s: %v", c.name, err)
			}
		})
	}
}

func TestARowKeepsEachListEntrysOwnNumbersAndWriter(t *testing.T) {
	const first, second = "fedcba9876543210fedcba9876543210", "0123456789abcdef0123456789abcdef"
	const want = `{"copy":"0","log_id":"log","list":{"log_seq":"9","write_id":"0123456789abcdef0123456789abcdef","first_seq":"3","stored_at":"123","log_id":"log","records_id":"records"},"previous_list":{"log_seq":"7","write_id":"fedcba9876543210fedcba9876543210","first_seq":"2","stored_at":"100","log_id":"log","records_id":"records"}}`
	var row native.FanoutRow
	for _, list := range []native.FanoutListEntry{
		{LogSeq: 7, FirstSeq: 2, WriteID: first, StoredAt: 100, LogID: "log", RecordsID: "records"},
		{LogSeq: 8, FirstSeq: 3, WriteID: second, StoredAt: 110, LogID: "log", RecordsID: "records"},
		{LogSeq: 9, FirstSeq: 3, WriteID: second, StoredAt: 123, LogID: "log", RecordsID: "records"},
	} {
		ApplyList(&row, list)
	}
	encoded, err := row.Encode()
	if err != nil || string(encoded) != want {
		t.Fatalf("the row of a list that was written again lost a number, a writer id or the entry before: %s, %v", encoded, err)
	}
	for _, field := range []string{`,"first_seq":"3"`, `,"write_id":"0123456789abcdef0123456789abcdef"`} {
		if _, err := native.DecodeFanoutRow(bytes.Replace(encoded, []byte(field), nil, 1)); err == nil {
			t.Errorf("a row without %s was read", field)
		}
	}
}
