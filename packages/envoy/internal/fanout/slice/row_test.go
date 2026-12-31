package slice

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/fanout/copywrite"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestRowUsesStoredIdentityAndPreservesAllCopySteps(t *testing.T) {
	r := native.FanoutRow{LogID: "log", FromChange: 7, RemovalSeq: 12, ReadyOwed: &native.FanoutListID{LogSeq: 9, WriteID: "owed"}}
	for _, seq := range []uint64{1, 3, 6} {
		applyCopy(&r, copywrite.Result{Answer: copywrite.Answer{Outcome: copywrite.Stored, Seq: seq}, Before: seq - 1, At: int64(seq * 10), Header: native.CopyHeader{MailboxID: "mailbox", LogID: "log", LogSeq: seq * 2, LogTime: int64(seq * 9), MessageID: "standing", Change: 2}})
	}
	if r.Copy != 6 || r.LogSeq != 12 || r.MessageID != "standing" || len(r.Steps) != 3 || r.Steps[0] != 3 || r.Steps[1] != 1 || r.Steps[2] != 0 || r.FromChange != 7 || r.RemovalSeq != 12 || r.ReadyOwed.WriteID != "owed" {
		t.Fatalf("coalesced row lost confirmed state or copy steps: %+v", r)
	}
	applyCopy(&r, copywrite.Result{Answer: copywrite.Answer{Outcome: copywrite.Stored, Seq: 3}})
	if r.Copy != 6 || r.LogSeq != 12 {
		t.Fatalf("covered result moved row backward: %+v", r)
	}
}

func TestAnEntryWrittenBackKeepsTheOneBeforeIt(t *testing.T) {
	row := native.FanoutRow{}
	applyList(&row, native.FanoutListEntry{LogSeq: 1, WriteID: "a", LogID: "log"})
	applyList(&row, native.FanoutListEntry{LogSeq: 4, WriteID: "b", LogID: "log"})
	applyList(&row, native.FanoutListEntry{LogSeq: 9, WriteID: "b", LogID: "log"})
	if row.List.LogSeq != 9 || row.PreviousList == nil || row.PreviousList.WriteID != "a" || row.LogID != "log" {
		t.Fatalf("row names %+v after %+v, want entry 9 after a", row.List, row.PreviousList)
	}
}

func TestCovered(t *testing.T) {
	row := native.FanoutRow{Copy: 5, LogID: "log", LogSeq: 20, Change: 2, MessageID: "second"}
	gap := native.FanoutRow{Copy: 6, LogID: "log", Change: 2, MessageID: "gap", Gap: true}
	marked := gap
	marked.LogSeq = 20
	message := func(seq uint64) route.Message { return route.Message{LogID: "log", Seq: seq} }
	for name, c := range map[string]struct {
		row     native.FanoutRow
		source  string
		copy    route.Copy
		m       route.Message
		earlier []string
		want    bool
	}{
		"message below":               {row, "second", route.Copy{Change: 2, MessageID: "x"}, message(19), nil, true},
		"message above":               {row, "second", route.Copy{Change: 2, MessageID: "x"}, message(21), nil, false},
		"same copy":                   {row, "second", route.Copy{Change: 2, MessageID: "second"}, message(20), []string{"first"}, true},
		"earlier copy of the message": {row, "second", route.Copy{Change: 2, MessageID: "first"}, message(20), nil, true},
		"later copy of the message":   {row, "second", route.Copy{Change: 2, MessageID: "third"}, message(20), []string{"first", "second"}, false},
		"a later stay":                {row, "second", route.Copy{Change: 3, MessageID: "x"}, message(19), nil, false},
		"an earlier stay":             {row, "second", route.Copy{Change: 1, MessageID: "x"}, message(21), nil, true},
		"another log":                 {row, "second", route.Copy{Change: 2, MessageID: "x"}, route.Message{LogID: "new", Seq: 19}, nil, false},
		"no copy yet":                 {native.FanoutRow{LogID: "log"}, "", route.Copy{MessageID: "x"}, message(1), nil, false},
		"first copy below a gap":      {marked, "", route.Copy{Change: 2, MessageID: "first"}, message(20), nil, true},
		"unknown later copy of it":    {marked, "", route.Copy{Change: 2, MessageID: "second"}, message(20), []string{"first"}, false},
		"known later copy of it":      {marked, "second", route.Copy{Change: 2, MessageID: "second"}, message(20), []string{"first"}, true},
		"gap without a number":        {gap, "", route.Copy{Change: 2, MessageID: "x"}, message(1), nil, false},
		"gap written again":           {gap, "", route.Copy{Change: 2, MessageID: "gap", Kind: native.SessionLiveGap}, message(30), nil, true},
	} {
		if got := covered(&c.row, c.source, c.copy, c.m, c.earlier); got != c.want {
			t.Errorf("%s: covered is %t, want %t", name, got, c.want)
		}
	}
}

func TestAGapKeepsTheSourceThatTheRowReached(t *testing.T) {
	row := native.FanoutRow{Copy: 5, LogID: "log", LogSeq: 20, LogTime: 7, Change: 2, MessageID: "copy"}
	gap := copywrite.Result{Answer: copywrite.Answer{Outcome: copywrite.Stored, Seq: 6}, Header: native.CopyHeader{LogID: "log", MessageID: "gap", Change: 2, Kind: native.SessionLiveGap}}
	applyCopy(&row, gap)
	if !row.Gap || row.LogSeq != 20 || row.LogTime != 7 || row.GapAt != 0 {
		t.Fatalf("after a gap without a number the row is %+v, want the source 20 and its time 7 of the copy below it", row)
	}
	gap.Answer.Seq, gap.Header.Change = 7, 3
	if applyCopy(&row, gap); row.LogSeq != 0 {
		t.Fatalf("a gap of another stay keeps the source %d, want none", row.LogSeq)
	}
}

func TestALateWordLeavesTheRowAtTheHigherNumber(t *testing.T) {
	entry := func(seq, logSeq uint64, kind, id string) copywrite.Result {
		r := copywrite.Result{Answer: copywrite.Answer{Outcome: copywrite.Stored, Seq: seq}, Before: seq - 1, At: int64(seq), Header: native.CopyHeader{
			MailboxID: "mailbox", LogID: "log", LogSeq: logSeq, LogTime: int64(logSeq * 10), MessageID: strings.Repeat(id, 32), Change: 2, Kind: kind,
		}}
		if kind == native.SessionLiveGap {
			r.Header.LogSeq, r.Header.LogTime, r.Gap.LastLostLogSeq = 0, 0, logSeq
		}
		return r
	}
	message := entry(4, 12, native.SessionMailCopyKindMessage, "aa")
	gap := entry(4, 12, native.SessionLiveGap, "bb")
	word := entry(5, 10, native.SessionMailCopyKindProjectRemoved, "cc")
	for name, c := range map[string]struct {
		taken          []copywrite.Result
		logTime, gapAt int64
		source         string
	}{
		"the word last":                    {[]copywrite.Result{message, word}, 120, 0, message.Header.MessageID},
		"the message below it found later": {[]copywrite.Result{word, message}, 120, 0, message.Header.MessageID},
		"a gap with a number below it":     {[]copywrite.Result{gap, word}, 0, gap.At, gap.Header.MessageID},
		"that gap found later":             {[]copywrite.Result{word, gap}, 0, gap.At, gap.Header.MessageID},
	} {
		s := &session{row: native.FanoutRow{LogID: "log"}}
		for _, r := range c.taken {
			s.take(r)
		}
		if _, err := s.row.Encode(); err != nil || s.row.Copy != 5 || s.row.MessageID != word.Header.MessageID || s.row.LogSeq != 12 || s.row.LogTime != c.logTime || s.row.GapAt != c.gapAt || s.source != c.source {
			t.Errorf("%s: the row is %+v (%v) with source %s, want the word's entry 5 with number 12 of %s", name, s.row, err, s.source, c.source)
		}
	}
}

func TestACopyFromAboveTheProvenNumberNamesNoMessage(t *testing.T) {
	old, now := look.Identity{Stream: strings.Repeat("a", 32), Loss: strings.Repeat("b", 32)}, look.Identity{Stream: strings.Repeat("c", 32), Loss: strings.Repeat("d", 32)}
	c := &core{logID: now.String(), mailboxID: now.String()}
	c.stores.Log.Ancestry = look.Ancestry{Now: now, StreamBefore: old.Stream, StreamThrough: 9, LossBefore: old.Loss, LossThrough: 9}
	for source, want := range map[uint64]native.FanoutRow{9: {LogSeq: 9, LogTime: 7}, 10: {LogSeq: 9, Gap: true, GapAt: 8}} {
		row := native.FanoutRow{LogID: c.logID}
		applyCopy(&row, c.sourceUnderPresent(copywrite.Result{
			Answer: copywrite.Answer{Outcome: copywrite.Stored, Seq: 3}, At: 8,
			Header: native.CopyHeader{MailboxID: old.String(), LogID: old.String(), LogSeq: source, LogTime: 7, MessageID: strings.Repeat("7c", 32), Change: 1, Kind: native.SessionMailCopyKindMessage},
		}))
		if _, err := row.Encode(); err != nil || row.LogSeq != want.LogSeq || row.LogTime != want.LogTime || row.GapAt != want.GapAt || row.Gap != want.Gap {
			t.Fatalf("a copy of the earlier log's message %d gives the row %+v (%v), want source %d at %d, a gap: %t", source, row, err, want.LogSeq, want.LogTime, want.Gap)
		}
	}
}

func TestCompareRow(t *testing.T) {
	list := func(seq uint64) *native.FanoutListEntry {
		return &native.FanoutListEntry{LogSeq: seq, WriteID: "0123456789abcdef0123456789abcdef", FirstSeq: seq, StoredAt: 1, LogID: "log", RecordsID: "records"}
	}
	own := native.FanoutRow{Copy: 5, StoredAt: 1, MailboxID: "mailbox", MessageID: strings.Repeat("7c", 32), LogID: "log", LogSeq: 4, LogTime: 1, Steps: []uint64{0}, List: list(3)}
	change := func(edit func(*native.FanoutRow)) *native.FanoutRow {
		row := cloneRow(own)
		edit(&row)
		return &row
	}
	for name, c := range map[string]struct {
		found *native.FanoutRow
		want  standing
	}{
		"none":                   {nil, standingOlder},
		"the same":               {change(func(*native.FanoutRow) {}), standingOwn},
		"an older copy":          {change(func(r *native.FanoutRow) { r.Copy = 4 }), standingOlder},
		"no copy":                {&native.FanoutRow{LogID: "log", List: list(3)}, standingOlder},
		"an older list":          {change(func(r *native.FanoutRow) { r.List = list(2) }), standingOlder},
		"less state":             {change(func(r *native.FanoutRow) { r.List = nil }), standingOlder},
		"a newer copy":           {change(func(r *native.FanoutRow) { r.Copy = 6 }), standingNewer},
		"a newer list":           {change(func(r *native.FanoutRow) { r.List = list(9) }), standingOther},
		"another copy, one name": {change(func(r *native.FanoutRow) { r.MessageID = strings.Repeat("a1", 32) }), standingOther},
		"another mailbox store":  {change(func(r *native.FanoutRow) { r.MailboxID = "new" }), standingOther},
		"another log":            {change(func(r *native.FanoutRow) { r.LogID = "new" }), standingOther},
	} {
		if got := compareRow(c.found, own, own.MailboxID); got != c.want {
			t.Errorf("%s: the standing row counts as %d, want %d", name, got, c.want)
		}
	}
}

func TestOnlyASessionsMailboxNamesASession(t *testing.T) {
	for subject, want := range map[string]string{
		native.SessionMailboxPrefix + "alpha.context": "alpha",
		native.RoleMailboxPrefix + "alpha.context":    "",
		native.MailboxFencePrefix + "alpha":           "",
	} {
		if name, ok := mailboxSession(subject); name != want || ok != (want != "") {
			t.Errorf("%s names session %q (%t), want %q", subject, name, ok, want)
		}
	}
}
