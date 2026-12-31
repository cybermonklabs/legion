package slice

import (
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/fanout/copywrite"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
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
	marked.LogSeq, marked.GapAt, marked.StoredAt = 20, 50, 70
	message := func(seq uint64) route.Message { return route.Message{LogID: "log", Seq: seq} }
	stored := func(seq uint64, at int64) route.Message { return route.Message{LogID: "log", Seq: seq, StoredAt: at} }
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
		"stored before the gap":       {marked, "", route.Copy{Change: 2, MessageID: "x"}, stored(19, 50), nil, true},
		"stored after the gap":        {marked, "", route.Copy{Change: 2, MessageID: "x"}, stored(19, 51), nil, false},
		"at its number after the gap": {marked, "", route.Copy{Change: 2, MessageID: "x"}, stored(20, 51), nil, false},
		"the gap itself after it":     {marked, "", route.Copy{Change: 2, MessageID: "gap", Kind: native.SessionLiveGap}, stored(19, 51), nil, true},
		"an earlier stay after it":    {marked, "", route.Copy{Change: 1, MessageID: "x"}, stored(19, 51), nil, true},
		"gap without a number":        {gap, "", route.Copy{Change: 2, MessageID: "x"}, message(1), nil, false},
		"gap written again":           {gap, "", route.Copy{Change: 2, MessageID: "gap", Kind: native.SessionLiveGap}, message(30), nil, true},
	} {
		if got := covered(&c.row, c.source, c.copy, c.m, c.earlier); got != c.want {
			t.Errorf("%s: covered is %t, want %t", name, got, c.want)
		}
	}
}

func TestWhatEachEntryLeavesOfTheRowsNumber(t *testing.T) {
	type number struct {
		seq       uint64
		time, gap int64
	}
	entry := func(change uint64, logID string) copywrite.Result {
		return copywrite.Result{Answer: copywrite.Answer{Outcome: copywrite.Stored, Seq: 6}, Before: 5, At: 60, Header: native.CopyHeader{
			MailboxID: "mailbox", LogID: logID, MessageID: strings.Repeat("b", 64), Change: change,
		}}
	}
	copied := func(seq uint64) copywrite.Result {
		r := entry(2, "log")
		r.Header.LogSeq, r.Header.LogTime = seq, int64(seq*10)
		return r
	}
	gap := func(change uint64, logID, reason string, last uint64) copywrite.Result {
		r := entry(change, logID)
		r.Header.Kind, r.Gap = native.SessionLiveGap, native.FanoutGap{Reason: reason, LastLostLogSeq: last}
		return r
	}
	missing := gap(2, "log", native.FanoutGapCopyMissing, 0)
	missing.Gap.LogSeq, missing.Gap.LogTime = 24, 240
	byCopy, byGap := number{20, 200, 0}, number{20, 0, 50}
	var wrong []string
	for _, c := range []struct {
		name   string
		before number
		entry  copywrite.Result
		after  number
	}{
		{"a copy", byCopy, copied(24), number{24, 240, 0}},
		{"a copy behind a gap's number", byGap, copied(24), number{24, 240, 0}},
		{"a copy of a number that is used again", byGap, copied(12), number{12, 120, 0}},
		{"a gap with a higher number", byCopy, gap(2, "log", native.FanoutGapStoodStill, 24), number{24, 0, 60}},
		{"a gap with a higher number than a gap's", byGap, gap(2, "log", native.FanoutGapStoodStill, 24), number{24, 0, 60}},
		{"copy_missing", byCopy, missing, byCopy},
		{"row_lost", byCopy, gap(2, "log", native.FanoutGapRowLost, 0), byCopy},
		{"copy_missing behind a gap's number", byGap, missing, byGap},
		{"a gap with the row's own number", byCopy, gap(2, "log", native.FanoutGapListMissing, 20), byCopy},
		{"a gap with a lower number", byCopy, gap(2, "log", native.FanoutGapListMissing, 12), byCopy},
		{"a gap of another stay", byCopy, gap(3, "log", native.FanoutGapListMissing, 24), number{}},
		{"a gap of another log", byCopy, gap(2, "new", native.FanoutGapListMissing, 24), number{}},
	} {
		row := native.FanoutRow{
			Copy: 5, StoredAt: 50, MailboxID: "mailbox", MessageID: strings.Repeat("a", 64), LogID: "log", Change: 2, Steps: []uint64{0},
			LogSeq: c.before.seq, LogTime: c.before.time, GapAt: c.before.gap, Gap: c.before.gap != 0,
		}
		applyCopy(&row, c.entry)
		got, isGap := number{row.LogSeq, row.LogTime, row.GapAt}, c.entry.Header.Kind == native.SessionLiveGap
		if _, err := row.Encode(); err != nil || got != c.after || row.Gap != isGap || row.Copy != 6 || row.StoredAt != 60 {
			wrong = append(wrong, fmt.Sprintf("%s: %v", c.name, got))
		}
	}
	if len(wrong) != 0 {
		t.Fatalf("a row's number, its log time and its gap's time are wrong after %s", strings.Join(wrong, ", "))
	}
}

func TestACopyStoredAfterAGapKeepsTheRowWhenTheGapIsFoundLater(t *testing.T) {
	entry := func(seq, logSeq uint64, logTime, at int64) copywrite.Result {
		r := copywrite.Result{Answer: copywrite.Answer{Outcome: copywrite.Stored, Seq: seq}, Before: seq - 1, At: at, Header: native.CopyHeader{
			MailboxID: "mailbox", LogID: "log", LogSeq: logSeq, LogTime: logTime, MessageID: fmt.Sprintf("%064x", seq), Change: 2,
		}}
		if logTime == 0 {
			r.Header.Kind, r.Header.LogSeq, r.Gap.LastLostLogSeq = native.SessionLiveGap, 0, logSeq
		}
		return r
	}
	for name, c := range map[string]struct {
		logTime int64
		want    uint64
	}{"of an older message": {40, 100}, "of a message that the log stored after the gap": {60, 91}} {
		s := &session{row: native.FanoutRow{LogID: "log"}}
		s.take(entry(5, 91, c.logTime, 70))
		s.take(entry(4, 100, 0, 50))
		if _, err := s.row.Encode(); err != nil || s.row.LogSeq != c.want {
			t.Errorf("a copy %s stands above a gap that names 100, and the row goes by %d (%v), want %d", name, s.row.LogSeq, err, c.want)
		}
	}
}

func TestALateWordLeavesTheRowAtTheHigherNumber(t *testing.T) {
	entry := func(seq, logSeq uint64, kind, id string) copywrite.Result {
		r := copywrite.Result{Answer: copywrite.Answer{Outcome: copywrite.Stored, Seq: seq}, Before: seq - 1, At: int64(seq * 100), Header: native.CopyHeader{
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

func TestWhatStandsOfARowUnderALogThatEndedBelowItsNumbers(t *testing.T) {
	loss := strings.Repeat("d", 32)
	now := look.Identity{Stream: strings.Repeat("c", 32), Loss: loss}
	old := look.Identity{Stream: strings.Repeat("a", 32), Loss: loss}
	c := &core{logID: now.String(), mailboxID: "mailbox"}
	c.stores.Log.Ancestry = look.Ancestry{Now: now, StreamBefore: old.Stream, StreamThrough: 90}
	listed := &native.FanoutListEntry{LogSeq: 95, WriteID: strings.Repeat("e", 32), FirstSeq: 95, StoredAt: 1, LogID: old.String(), RecordsID: "records"}
	subagent := &native.FanoutSubagentBeforeList{LogSeq: 96, StoredAt: 1}
	copied := func(seq uint64, logTime, gapAt int64) native.FanoutRow {
		return native.FanoutRow{
			Copy: 5, StoredAt: 70, MailboxID: "mailbox", MessageID: strings.Repeat("7c", 32), Change: 2, Steps: []uint64{4, 0},
			LogID: old.String(), LogSeq: seq, LogTime: logTime, GapAt: gapAt, Gap: gapAt != 0 || seq == 0, List: listed, PreviousList: listed, SubagentBeforeList: subagent,
		}
	}
	with := func(row native.FanoutRow, edit func(*native.FanoutRow)) native.FanoutRow {
		row = cloneRow(row)
		edit(&row)
		return row
	}
	noted := func(row native.FanoutRow, removal, change, list uint64) native.FanoutRow {
		return with(row, func(r *native.FanoutRow) { r.RemovalSeq, r.FromChange, r.FromListLogSeq = removal, change, list })
	}
	uncopied := native.FanoutRow{LogID: old.String(), List: listed}
	for name, c := range map[string]struct {
		core      *core
		row, want native.FanoutRow
	}{
		"the last number that both logs have": {c, noted(copied(90, 60, 0), 90, 2, 90), noted(copied(90, 60, 0), 90, 2, 90)},
		"a higher number":                     {c, noted(copied(91, 60, 0), 91, 2, 91), with(copied(90, 0, 70), func(r *native.FanoutRow) { r.RemovalSeq = 90 })},
		"a gap's higher number":               {c, copied(100, 0, 50), copied(90, 0, 50)},
		"a gap without a number":              {c, copied(0, 0, 0), copied(0, 0, 0)},
		"no copy and a higher note":           {c, noted(uncopied, 0, 2, 95), uncopied},
		"an unknown log":                      {c, with(noted(copied(12, 60, 0), 9, 2, 9), func(r *native.FanoutRow) { r.LogID = look.Identity{Stream: "another", Loss: loss}.String() }), copied(0, 0, 0)},
		"another mailbox store": {
			&core{logID: c.logID, mailboxID: "new", stores: c.stores}, noted(copied(91, 60, 0), 91, 2, 90),
			noted(with(uncopied, func(r *native.FanoutRow) { r.PreviousList, r.SubagentBeforeList = listed, subagent }), 90, 2, 90),
		},
	} {
		c.want.LogID = now.String()
		got := c.core.underPresent(c.row)
		if _, err := got.Encode(); err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: under the present log the row is %+v (%v), want %+v", name, got, err, c.want)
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

type keptRows struct {
	State
	rows []native.FanoutRow
}

func (k *keptRows) WriteRow(_ context.Context, _ int, _ string, row native.FanoutRow, _ uint64) (state.Answer, error) {
	k.rows = append(k.rows, row)
	return state.Answer{Outcome: state.Stored, Seq: uint64(len(k.rows))}, nil
}

func TestARowThatItsFormRefusesIsLoggedAndWaitsForAnother(t *testing.T) {
	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
	kept := &keptRows{}
	c := New(Config{RowWrites: 1}, Dependencies{State: kept}).core
	c.ctx, c.stop = context.WithCancelCause(t.Context())
	t.Cleanup(c.workers.Wait)
	settled := func(what string) {
		t.Helper()
		testwait.Receive(t, what, c.r.queue.wake)
		for _, event := range c.r.queue.take() {
			event()
		}
	}
	served := make(map[string]int)
	owe := func(name string) *session {
		s := c.session(name)
		s.judged, s.row.LogID = true, strings.Repeat("a", 32)
		c.rowOwed(s, due{then: func() { served[name]++ }})
		return s
	}
	refused := c.session("alpha")
	refused.row.FromChange = 2
	owe("alpha")
	owe("bravo")
	settled("the end of the write of a row that names a move without its list")
	settled("the other session's row")
	if len(kept.rows) != 1 || served["alpha"] != 0 || served["bravo"] != 1 || !strings.Contains(logged.String(), "level=ERROR") {
		t.Fatalf("a row that its form refuses left %d rows stored, served %v and logged %q, want the other session's row alone and an error", len(kept.rows), served, logged.String())
	}
	refused.row.FromListLogSeq = 3
	owe("alpha")
	settled("the row that names both")
	if len(kept.rows) != 2 || served["alpha"] != 2 {
		t.Fatalf("after its next change the session has %d rows stored and %d of its 2 changes served", len(kept.rows)-1, served["alpha"])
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
