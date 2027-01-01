package look

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	logID   = "stream.loss"
	otherID = "stream.earlier-loss"
)

var now = time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

func ago(age time.Duration) int64 { return now.Add(-age).UnixNano() }

func bounds(first, last uint64) Bounds {
	return Bounds{ID: logID, First: first, Last: last, At: now}
}

func known(seq uint64, age time.Duration) Known {
	return Known{LogID: logID, Seq: seq, StoredAt: ago(age)}
}

func listed(seq uint64, age time.Duration, write string) Known {
	list := known(seq, age)
	list.Write = write
	return list
}

func TestNumber(t *testing.T) {
	const hour = time.Hour
	for _, c := range []struct {
		name     string
		known    Known
		standing *Known
		log      Bounds
		want     Verdict
	}{
		{"same-stored-time", known(50, hour), new(known(50, hour)), bounds(10, 90), NoLoss},
		{"same-stored-time-100-hours", known(50, 100*hour), new(known(50, 100*hour)), bounds(10, 90), NoLoss},
		{"same-stored-time-with-finer-digits", known(50, hour), new(known(50, hour-999_999)), bounds(10, 90), NoLoss},
		{"another-stored-time", known(50, hour), new(known(50, 2*hour)), bounds(10, 90), Sign},
		{"another-stored-time-by-one-millisecond", known(50, hour), new(known(50, hour-time.Millisecond)), bounds(10, 90), Sign},
		{"another-stored-time-100-hours", known(50, 100*hour), new(known(50, hour)), bounds(10, 90), Sign},
		{"above-last", known(91, hour), nil, bounds(10, 90), Sign},
		{"above-last-100-hours", known(91, 100*hour), nil, bounds(10, 90), Sign},
		{"above-an-empty-log", known(91, 100*hour), nil, bounds(91, 90), Sign},
		{"above-a-new-log", known(1, 100*hour), nil, bounds(0, 0), Sign},
		{"absent-at-first", known(10, 100*hour), nil, bounds(10, 90), Sign},
		{"absent-within", known(50, 100*hour), nil, bounds(10, 90), Sign},
		{"absent-at-last", known(90, hour), nil, bounds(10, 90), Sign},
		{"below-first-one-second-under-71-hours", known(9, 71*hour-time.Second), nil, bounds(10, 90), Sign},
		{"below-first-at-71-hours", known(9, 71*hour), nil, bounds(10, 90), EndedByAge},
		{"below-first-one-second-over-71-hours", known(9, 71*hour+time.Second), nil, bounds(10, 90), EndedByAge},
		{"below-first-at-100-hours", known(9, 100*hour), nil, bounds(10, 90), EndedByAge},
		{"untimed-above-last", Known{LogID: logID, Seq: 91}, nil, bounds(10, 90), Sign},
		{"untimed-and-another-message", Known{LogID: logID, Seq: 50}, new(known(50, hour)), bounds(10, 90), NoLoss},
		{"untimed-and-absent", Known{LogID: logID, Seq: 50}, nil, bounds(10, 90), NoLoss},
		{"untimed-below-first", Known{LogID: logID, Seq: 9}, nil, bounds(10, 90), NoLoss},
		{"a-list-by-its-write-at-another-time", listed(50, hour, "one"), new(listed(50, 2*hour, "one")), bounds(10, 90), NoLoss},
		{"a-list-by-its-write-without-a-time", Known{LogID: logID, Seq: 50, Write: "one"}, new(listed(50, hour, "one")), bounds(10, 90), NoLoss},
		{"another-list-at-the-same-time", listed(50, hour, "one"), new(listed(50, hour, "two")), bounds(10, 90), Sign},
		{"no-list-at-the-number-of-one-without-a-time", Known{LogID: logID, Seq: 50, Write: "one"}, new(known(50, hour)), bounds(10, 90), Sign},
		{"a-list-above-last", listed(91, hour, "one"), nil, bounds(10, 90), Sign},
		{"another-identity-untimed", Known{LogID: otherID, Seq: 91}, nil, bounds(10, 90), Uncounted},
		{"another-identity-absent", Known{LogID: otherID, Seq: 91, StoredAt: ago(hour)}, nil, bounds(10, 90), Uncounted},
		{"another-identity-another-time", Known{LogID: otherID, Seq: 50, StoredAt: ago(hour)}, new(known(50, 2*hour)), bounds(10, 90), Uncounted},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := NewJudge().Number(c.known, c.standing, c.log); got != c.want {
				t.Fatalf("%s: the number shows %q, want %q", c.name, got, c.want)
			}
		})
	}
}

func TestLimit(t *testing.T) {
	const hour = time.Hour
	at := func(age time.Duration) time.Time { return time.UnixMilli(ago(age) / 1e6) }
	for _, c := range []struct {
		name     string
		age      time.Duration
		standing *Known
		log      Bounds
		want     Verdict
	}{
		{"same-message", hour, new(known(50, hour)), bounds(10, 90), NoLoss},
		{"same-message-between-two-milliseconds", hour, new(known(50, hour-time.Microsecond)), bounds(10, 90), NoLoss},
		{"next-lower-message", hour, new(known(48, hour)), bounds(10, 90), NoLoss},
		{"another-message", hour, new(known(50, hour-time.Millisecond)), bounds(10, 90), Sign},
		{"another-old-message", 100 * hour, new(known(50, hour)), bounds(10, 90), Sign},
		{"log-ends-below", 100 * hour, nil, bounds(10, 49), Sign},
		{"log-begins-above-one-second-under-71-hours", 71*hour - time.Second, nil, bounds(51, 90), Sign},
		{"log-begins-above-at-71-hours", 71 * hour, nil, bounds(51, 90), EndedByAge},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := NewJudge().Limit(50, at(c.age), c.standing, c.log); got != c.want {
				t.Fatalf("%s: the last proven number shows %q, want %q", c.name, got, c.want)
			}
		})
	}
}

func TestCopy(t *testing.T) {
	const hour = time.Hour
	own := func(seq uint64, age time.Duration) Copy {
		return Copy{MailboxID: logID, Session: "ses_a", Seq: seq, MessageID: "one", StoredAt: ago(age)}
	}
	for _, c := range []struct {
		name     string
		own      Copy
		standing *Copy
		want     Verdict
	}{
		{"own-copy-with-another-time", own(50, hour), &Copy{Session: "ses_a", MessageID: "one", StoredAt: ago(2 * hour)}, NoLoss},
		{"another-session", own(50, hour), &Copy{Session: "ses_b", MessageID: "one", StoredAt: ago(hour)}, Sign},
		{"another-message", own(50, hour), &Copy{Session: "ses_a", MessageID: "two", StoredAt: ago(hour)}, Sign},
		{"above-last", own(91, 100*hour), nil, Above},
		{"absent-within", own(50, hour), nil, Missing},
		{"below-first-one-second-under-71-hours", own(9, 71*hour-time.Second), nil, Sign},
		{"below-first-at-71-hours", own(9, 71*hour), nil, EndedByAge},
		{"another-identity", Copy{MailboxID: otherID, Session: "ses_a", Seq: 50, MessageID: "one"}, nil, Uncounted},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := NewJudge().Copy(c.own, c.standing, bounds(10, 90)); got != c.want {
				t.Fatalf("%s: the copy shows %q, want %q", c.name, got, c.want)
			}
		})
	}
}

func TestSameNumber(t *testing.T) {
	for _, c := range []struct {
		name string
		a, b Known
		want Verdict
	}{
		{"one-number-two-times", known(50, time.Hour), known(50, 2*time.Hour), Sign},
		{"one-number-one-time", known(50, time.Hour), known(50, time.Hour), NoLoss},
		{"one-number-one-time-with-finer-digits", known(50, time.Hour), known(50, time.Hour-999_999), NoLoss},
		{"two-numbers", known(50, time.Hour), known(51, 2*time.Hour), NoLoss},
		{"another-identity", known(50, time.Hour), Known{LogID: otherID, Seq: 50, StoredAt: ago(2 * time.Hour)}, Uncounted},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, turned := SameNumber(c.a, c.b, logID), SameNumber(c.b, c.a, logID)
			if got != c.want || turned != c.want {
				t.Fatalf("%s: the two copies show %q and %q, want %q", c.name, got, turned, c.want)
			}
		})
	}
}

func TestPlace(t *testing.T) {
	const hour = time.Hour
	at := func(k Known, emptyAt int64) Place { return Place{Known: k, EmptyAt: emptyAt} }
	for _, c := range []struct {
		name     string
		place    Place
		standing *Known
		log      Bounds
		want     Verdict
		unread   Range
	}{
		{"stands", at(known(20, hour), 0), new(known(20, hour)), bounds(10, 90), NoLoss, Range{}},
		{"another-message", at(known(20, hour), 0), new(known(20, 2*hour)), bounds(10, 90), Sign, Range{}},
		{"lost-end", at(known(91, 100*hour), 0), nil, bounds(10, 90), Sign, Range{}},
		{"quiet-log-ended", at(known(20, 100*hour), ago(hour)), nil, bounds(21, 20), NoLoss, Range{}},
		{"nothing-ended-unread", at(known(20, 100*hour), 0), nil, bounds(21, 90), NoLoss, Range{}},
		{"one-ended-unread", at(known(20, 100*hour), 0), nil, bounds(22, 90), EndedByAge, Range{21, 21}},
		{"many-ended-unread", at(known(20, 100*hour), 0), nil, bounds(60, 90), EndedByAge, Range{21, 59}},
		{"nothing-left-over-71-hours-ago", at(known(20, 100*hour), ago(71*hour)), nil, bounds(60, 90), EndedByAge, Range{21, 59}},
		{"jump-in-a-quiet-log", at(known(20, 100*hour), ago(30*time.Minute)), nil, bounds(60, 90), Sign, Range{}},
		{"jump-one-second-under-71-hours", at(known(20, 100*hour), ago(71*hour-time.Second)), nil, bounds(60, 90), Sign, Range{}},
		{"jump-to-an-empty-log", at(known(20, 100*hour), ago(hour)), nil, bounds(60, 59), Sign, Range{}},
		{"jump-before-the-first-read", at(Known{LogID: logID}, ago(hour)), nil, bounds(3, 90), Sign, Range{}},
		{"jump-with-mail-left-to-read", at(known(20, hour), 0), new(known(20, hour)), bounds(60, 90), EndedByAge, Range{21, 59}},
		{"first-place-of-an-empty-log", at(Known{LogID: logID}, ago(hour)), nil, bounds(0, 0), NoLoss, Range{}},
		{"first-place-before-its-first-message", at(Known{LogID: logID}, ago(hour)), nil, bounds(1, 4), NoLoss, Range{}},
		{"ended-before-the-first-read", at(Known{LogID: logID}, ago(80*hour)), nil, bounds(5, 9), EndedByAge, Range{1, 4}},
		{"another-identity", at(Known{LogID: otherID, Seq: 20, StoredAt: ago(100 * hour)}, 0), nil, bounds(60, 90), Uncounted, Range{}},
		{"another-identity-before-the-first-read", at(Known{LogID: otherID}, 0), nil, bounds(60, 90), Uncounted, Range{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := NewJudge().Place(c.place, c.standing, c.log)
			if got.Verdict != c.want || got.Unread != c.unread || got.Store != c.log {
				t.Fatalf("%s: the place shows %q with %v unread, want %q with %v", c.name, got.Verdict, got.Unread, c.want, c.unread)
			}
		})
	}
}

func TestMark(t *testing.T) {
	later := bounds(60, 90)
	later.At = now.Add(time.Second)
	look := func(v Verdict) Look { return Look{Verdict: v, Store: later} }
	mark := Known{LogID: logID, Seq: 20}
	for _, c := range []struct {
		name   string
		mark   Known
		place  Look
		want   Verdict
		unread Range
	}{
		{"ended", mark, look(NoLoss), EndedByAge, Range{20, 59}},
		{"ended-with-the-place", mark, look(EndedByAge), EndedByAge, Range{20, 59}},
		{"owed-the-first", Known{LogID: logID}, look(NoLoss), EndedByAge, Range{1, 59}},
		{"just-below-the-first", Known{LogID: logID, Seq: 59}, look(NoLoss), EndedByAge, Range{59, 59}},
		{"at-the-first", Known{LogID: logID, Seq: 60}, look(NoLoss), NoLoss, Range{}},
		{"sign-at-the-place", mark, look(Sign), Sign, Range{}},
		{"sign-while-nothing-ended", Known{LogID: logID, Seq: 60}, look(Sign), Sign, Range{}},
		{"look-from-before-the-first-number", mark, Look{Verdict: NoLoss, Store: Bounds{ID: logID, First: 5, Last: 90, At: now.Add(-time.Second)}}, Uncounted, Range{}},
		{"no-look", mark, Look{}, Uncounted, Range{}},
		{"another-identity", Known{LogID: otherID, Seq: 20}, look(NoLoss), Uncounted, Range{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := Mark(c.mark, bounds(60, 90), c.place)
			if got.Verdict != c.want || got.Unread != c.unread {
				t.Fatalf("%s: the mark shows %q with %v unread, want %q with %v", c.name, got.Verdict, got.Unread, c.want, c.unread)
			}
		})
	}
}

func TestStart(t *testing.T) {
	const kept = 72 * time.Hour
	place := func(seq uint64, storedAt, emptyAt int64) Place {
		return Place{Known: Known{LogID: logID, Seq: seq, StoredAt: storedAt}, EmptyAt: emptyAt}
	}
	for _, c := range []struct {
		name     string
		log      Bounds
		backlog  *Known
		hadPlace bool
		want     Start
	}{
		{"first-start", bounds(10, 90), new(known(70, time.Hour)), false, Start{Place: place(70, ago(time.Hour), 0), LogLast: 90}},
		{"first-start-on-a-short-log", bounds(10, 90), nil, false, Start{Place: place(9, ago(kept), 0), LogLast: 90}},
		{"first-start-on-a-new-log", bounds(0, 0), nil, false, Start{Place: place(0, 0, ago(0))}},
		{"first-start-after-every-message-ended", bounds(91, 90), nil, false, Start{Place: place(90, ago(kept), ago(0)), LogLast: 90}},
		{"place-lost", bounds(10, 90), nil, true, Start{Place: place(9, ago(kept), 0), LogLast: 90, Lost: true}},
		{"place-lost-and-nothing-ended", bounds(1, 90), nil, true, Start{Place: place(0, 0, 0), LogLast: 90, Lost: true}},
		{"first-list-came-in-between", bounds(0, 0), nil, true, Start{Place: place(0, 0, 0), Lost: true}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := NewJudge().Start(c.log, c.backlog, c.hadPlace)
			if got != c.want {
				t.Fatalf("%s: the slice starts at %+v, want %+v", c.name, got, c.want)
			}
			at := got.Place
			form := native.FanoutPlace{LogID: at.LogID, LogSeq: at.Seq, LogAt: at.StoredAt, EmptyAt: at.EmptyAt, MailboxID: "mailbox", Began: &native.FanoutBegan{LogID: at.LogID, LogSeq: at.Seq}}
			if _, err := form.Encode(); err != nil {
				t.Fatalf("%s: no place can be written at the start: %v", c.name, err)
			}
			if look := NewJudge().Place(at, c.backlog, c.log); look.Verdict != NoLoss {
				t.Fatalf("%s: the first look at the start shows %q, want %q", c.name, look.Verdict, NoLoss)
			}
		})
	}
}

func TestMissingRow(t *testing.T) {
	began := func(logID string, seq uint64) *native.FanoutBegan {
		return &native.FanoutBegan{LogID: logID, LogSeq: seq}
	}
	for _, c := range []struct {
		name    string
		began   *native.FanoutBegan
		entries []Entry
		want    bool
	}{
		{"passed-since-began", began(logID, 100), []Entry{{Seq: 120}}, true},
		{"passed-at-began", began(logID, 120), []Entry{{Seq: 120}}, true},
		{"passed-before-began", began(logID, 121), []Entry{{Seq: 120}}, false},
		{"newest-of-two-passed", began(logID, 100), []Entry{{Seq: 90}, {Seq: 120, Before: 90}}, true},
		{"renewal-first-written-before-began", began(logID, 100), []Entry{{Seq: 120, FirstSeq: 40, Before: 110}}, true},
		{"rests-on-one-before-began", began(logID, 100), []Entry{{Seq: 120, Before: 110, RestsOn: 90}}, true},
		{"above-the-place", began(logID, 100), []Entry{{Seq: 90}, {Seq: 201, Before: 90}}, false},
		{"new-session", began(logID, 100), nil, false},
		{"new-session-above-the-place", began(logID, 100), []Entry{{Seq: 201}}, false},
		{"began-in-another-log", began(otherID, 500), []Entry{{Seq: 120}}, true},
		{"began-unreadable", nil, []Entry{{Seq: 120}}, true},
		{"new-session-began-in-another-log", began(otherID, 0), nil, false},
		{"new-session-began-unreadable", nil, nil, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := MissingRow(c.began, logID, 200, c.entries); got != c.want {
				t.Fatalf("%s: the missing row counts as lost: %t, want %t", c.name, got, c.want)
			}
		})
	}
}

func TestAMissingRowIsJudgedAsTheListsModelsJudgeIt(t *testing.T) {
	began := func(id string, seq uint64) *native.FanoutBegan { return &native.FanoutBegan{LogID: id, LogSeq: seq} }
	first := Entry{Kind: route.EntryList, Seq: 30}
	next := Entry{Kind: route.EntryList, Seq: 30, Before: 20, WriteBefore: "before"}
	renewal := Entry{Kind: route.EntryList, Seq: 30, FirstSeq: 5, FirstWrite: "first", Before: 20, WriteBefore: "before"}
	for _, c := range []struct {
		name   string
		began  *native.FanoutBegan
		next   Entry
		newest uint64
		want   bool
	}{
		{"the_entry_before_above_began", began(logID, 19), next, 0, true},
		{"the_entry_before_at_began", began(logID, 20), next, 0, true},
		{"the_entry_before_below_began", began(logID, 21), next, 0, false},
		{"began_missing", nil, next, 0, true},
		{"began_unread_in_the_current_log", began(logID, 0), next, 0, true},
		{"began_in_another_log", began(otherID, 21), next, 0, true},
		{"a_renewal_first_written_below_began", began(logID, 20), renewal, 0, true},
		{"a_renewal_of_an_entry_below_began", began(logID, 21), renewal, 0, false},
		{"a_first_list_after_began", began(logID, 1), first, 0, false},
		{"a_first_list_with_began_missing", nil, first, 0, false},
		{"a_list_that_names_a_former_writer_alone", began(logID, 0), Entry{Kind: route.EntryList, Seq: 30, WriteBefore: "before"}, 0, false},
		{"a_first_list_that_rests_on_another", nil, Entry{Kind: route.EntryList, Seq: 30, RestsOn: 10}, 0, true},
		{"a_list_with_a_first_number_alone", nil, Entry{Kind: route.EntryList, Seq: 30, FirstSeq: 10}, 0, true},
		{"a_list_with_a_first_writing_alone_under_a_new_log", began(otherID, 1), Entry{Kind: route.EntryList, Seq: 30, FirstWrite: "first"}, 0, true},
		{"an_end_without_an_entry_before", nil, Entry{Kind: route.EntryOwnEnd, Seq: 30}, 0, true},
		{"a_handover_without_an_entry_before", nil, Entry{Kind: route.EntryHandover, Seq: 30}, 0, true},
		{"a_first_list_beside_a_copy", began(logID, 1), first, 1, false},
		{"a_first_list_beside_a_copy_with_began_in_another_log", began(otherID, 1), first, 1, true},
	} {
		if got := FirstRowAt(c.began, logID, c.next, c.newest).Lost; got != c.want {
			t.Errorf("%s: the missing row counts as lost: %t, and the lists' models say %t", c.name, got, c.want)
		}
	}
}

func TestFirstRowAt(t *testing.T) {
	present, earlier := &native.FanoutBegan{LogID: logID, LogSeq: 100}, &native.FanoutBegan{LogID: otherID, LogSeq: 100}
	first := Entry{Kind: route.EntryList, Seq: 201}
	list := func(edit func(*Entry)) Entry {
		e := first
		edit(&e)
		return e
	}
	after := func(before uint64) Entry {
		return list(func(e *Entry) { e.Before, e.WriteBefore = before, "before" })
	}
	for _, c := range []struct {
		name   string
		began  *native.FanoutBegan
		entry  Entry
		newest uint64
		want   FirstRow
	}{
		{"new-session", present, first, 0, FirstRow{}},
		{"new-session-began-in-another-log", earlier, first, 0, FirstRow{}},
		{"new-session-began-unreadable", nil, first, 0, FirstRow{}},
		{"first-list-with-copies", present, first, 12, FirstRow{Copy: 12}},
		{"first-list-with-copies-began-unreadable", nil, first, 12, FirstRow{Lost: true, Copy: 12}},
		{"after-one-passed-since-began", present, after(120), 12, FirstRow{Lost: true, Copy: 12}},
		{"after-one-passed-at-began", present, after(100), 12, FirstRow{Lost: true, Copy: 12}},
		{"after-one-passed-with-an-empty-mailbox", present, after(120), 0, FirstRow{Lost: true}},
		{"after-one-before-began", present, after(99), 12, FirstRow{Copy: 12}},
		{"renewed-since-began", present, list(func(e *Entry) { e.Before, e.FirstSeq, e.FirstWrite = 120, 40, "first" }), 12, FirstRow{Lost: true, Copy: 12}},
		{"rests-on-and-first-seq-decide-nothing", present, list(func(e *Entry) { e.Before, e.RestsOn, e.FirstSeq = 90, 120, 130 }), 12, FirstRow{Copy: 12}},
		{"names-a-write-before", earlier, list(func(e *Entry) { e.WriteBefore = "before" }), 0, FirstRow{Lost: true}},
		{"names-a-first-number", earlier, list(func(e *Entry) { e.FirstSeq = 40 }), 0, FirstRow{Lost: true}},
		{"written-back-into-a-new-log", earlier, list(func(e *Entry) { e.FirstWrite = "first" }), 0, FirstRow{Lost: true}},
		{"rests-on-another", earlier, list(func(e *Entry) { e.RestsOn = 40 }), 0, FirstRow{Lost: true}},
		{"own-end", nil, Entry{Kind: route.EntryOwnEnd, Seq: 201}, 0, FirstRow{Lost: true}},
		{"handover", nil, Entry{Kind: route.EntryHandover, Successor: "ses_b", Seq: 201}, 0, FirstRow{Lost: true}},
		{"own-end-with-none-passed", present, Entry{Kind: route.EntryOwnEnd, Seq: 201}, 12, FirstRow{Copy: 12}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := FirstRowAt(c.began, logID, c.entry, c.newest); got != c.want {
				t.Fatalf("%s: the first row is %+v, want %+v", c.name, got, c.want)
			}
		})
	}
}

func TestRow(t *testing.T) {
	const hour = time.Hour
	list := func(id string, seq uint64, age time.Duration) native.FanoutListEntry {
		return native.FanoutListEntry{LogID: id, LogSeq: seq, StoredAt: ago(age)}
	}
	for _, c := range []struct {
		name   string
		list   native.FanoutListEntry
		passed Known
		want   RowState
	}{
		{"newest-passed", list(logID, 50, 10*hour), known(50, 10*hour), RowState{}},
		{"none-passed", list(logID, 50, 10*hour), Known{}, RowState{}},
		{"newer-passed", list(logID, 50, 10*hour), known(80, hour), RowState{Older: true}},
		{"one-second-under-71-hours", list(logID, 50, 71*hour-time.Second), Known{}, RowState{}},
		{"at-71-hours", list(logID, 50, 71*hour), Known{}, RowState{Lost: true}},
		{"old-and-newer-passed", list(logID, 50, 80*hour), known(80, hour), RowState{Lost: true, Older: true}},
		{"new-log-identity", list(otherID, 50, 10*hour), Known{}, RowState{}},
		{"new-log-identity-newer-passed", list(otherID, 50, 10*hour), known(80, hour), RowState{}},
		{"passed-in-another-log", list(logID, 50, 10*hour), Known{LogID: otherID, Seq: 80, StoredAt: ago(hour)}, RowState{}},
		{"new-log-identity-old", list(otherID, 50, 80*hour), Known{}, RowState{Lost: true}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := NewJudge().Row(c.list, c.passed, bounds(10, 90)); got != c.want {
				t.Fatalf("%s: the row's state is %+v, want %+v", c.name, got, c.want)
			}
		})
	}
}

func TestRowLostSinceCountsFromTheWriting(t *testing.T) {
	want := uint64(now.Add(-72 * time.Hour).UnixMilli())
	if got := NewJudge().RowLostSince(now); got != want {
		t.Fatalf("row_lost since %d, want %d", got, want)
	}
}

type fixedRights struct{}

func (fixedRights) Context() string    { return "context" }
func (fixedRights) Projects() []string { return nil }

type wholeText struct{}

func (wholeText) Judge(route.Judgement) visible.Verdict {
	return visible.Verdict{Answer: visible.Whole}
}

func TestHearsStoodStill(t *testing.T) {
	list := func(seq uint64) Entry { return Entry{Kind: route.EntryList, Seq: seq} }
	end := func(seq uint64) Entry { return Entry{Kind: route.EntryOwnEnd, Seq: seq} }
	moved := func(seq uint64) Entry { return Entry{Kind: route.EntryMoveBackEnd, Seq: seq} }
	to := func(successor string, seq, first uint64) Entry {
		return Entry{Kind: route.EntryHandover, Successor: successor, Seq: seq, FirstSeq: first}
	}
	subject, err := native.DispatchAgentSubject("ACME", "ses_a")
	if err != nil {
		t.Fatal(err)
	}
	envelope := []byte(`{"event_id":"one","source":"dispatch","source_event_id":"one","topic":"` + subject +
		`","dedupe_key":"one","issued_at":1798000000000,"payload_summary":"one","trace_id":"one","payload":"{}"}`)
	for _, c := range []struct {
		name    string
		entries map[string]Entry
		want    bool
	}{
		{"list", map[string]Entry{"ses_a": list(10)}, true},
		{"own-end", map[string]Entry{"ses_a": end(10)}, true},
		{"move-back-end", map[string]Entry{"ses_a": moved(10)}, false},
		{"no-entry", nil, false},
		{"handover-to-a-list", map[string]Entry{"ses_a": to("ses_b", 10, 0), "ses_b": list(9)}, false},
		{"handover-to-an-own-end", map[string]Entry{"ses_a": to("ses_b", 10, 0), "ses_b": end(12)}, false},
		{"handover-to-one-without-an-entry", map[string]Entry{"ses_a": to("ses_b", 10, 0)}, false},
		{"handover-along-a-chain", map[string]Entry{"ses_a": to("ses_b", 10, 0), "ses_b": to("ses_c", 11, 0), "ses_c": list(9)}, false},
		{"handover-to-one-moved-back", map[string]Entry{"ses_a": to("ses_b", 10, 0), "ses_b": moved(12)}, true},
		{"handover-to-an-older-handover", map[string]Entry{"ses_a": to("ses_b", 10, 0), "ses_b": to("ses_c", 8, 0), "ses_c": list(9)}, true},
		{"handover-to-an-older-one-written-again", map[string]Entry{"ses_a": to("ses_b", 10, 0), "ses_b": to("ses_c", 30, 8), "ses_c": list(9)}, true},
		{"handover-broken-behind-the-next", map[string]Entry{"ses_a": to("ses_b", 10, 0), "ses_b": to("ses_c", 11, 0), "ses_c": moved(12)}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := HearsStoodStill("ses_a", func(session string) (Entry, bool) {
				e, ok := c.entries[session]
				return e, ok
			})
			if got != c.want {
				t.Fatalf("%s: the session hears of the ended range: %t, want %t", c.name, got, c.want)
			}
			state := route.New(nil, wholeText{})
			for session, e := range c.entries {
				state.Load([]route.ListEntry{{Session: session, Kind: e.Kind, Successor: e.Successor, Seq: e.Seq, FirstSeq: e.FirstSeq, Rights: fixedRights{}}})
			}
			verdict, err := state.Apply(route.Message{LogID: logID, Seq: 100, StoredAt: now.UnixNano(), Subject: subject, Data: envelope})
			if err != nil {
				t.Fatal(err)
			}
			copied := len(verdict.Copies) == 1 && verdict.Copies[0].Session == "ses_a"
			if copied != c.want {
				t.Fatalf("%s: route copies the session's mail into its own mailbox: %t (%+v), want %t as it hears", c.name, copied, verdict, c.want)
			}
		})
	}
}
